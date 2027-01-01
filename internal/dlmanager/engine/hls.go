package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lobster/internal/concatlist"
	"lobster/internal/dlmanager/store"
	"lobster/internal/safefile"
)

const defaultSegmentWorkers = 3

// ffmpegWaitDelay is how long a cancelled mux waits for ffmpeg to end: when
// ffmpeg is a wrapper, a child of it can outlive the kill.
const ffmpegWaitDelay = 2 * time.Second

// HLSEngine downloads HLS streams by fetching segments and muxing with ffmpeg.
type HLSEngine struct {
	Client         *http.Client
	Store          *store.Store
	RetryDelay     time.Duration // base delay for retries; 0 defaults to 2s
	MaxRetries     int           // max download attempts per segment; 0 defaults to 3
	SubtitleURL    string        // if set, embed subtitle during mux (requires ffmpeg)
	SegmentWorkers int           // number of parallel segment download workers; 0 defaults to 3
}

func (e *HLSEngine) Type() string { return "hls" }

// Download fetches an HLS stream: parse m3u8, download segments, mux to output.
func (e *HLSEngine) Download(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	return e.downloadHLS(ctx, streamURL, outputPath, hdr, progressFn, 0)
}

// Resume continues an HLS download from where it left off using segment tracking.
func (e *HLSEngine) Resume(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	// Extract download ID from store by matching output path.
	return e.downloadHLS(ctx, streamURL, outputPath, hdr, progressFn, 0)
}

// ResumeWithID continues an HLS download using a known download ID for segment tracking.
func (e *HLSEngine) ResumeWithID(ctx context.Context, downloadID int, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	return e.downloadHLS(ctx, streamURL, outputPath, hdr, progressFn, downloadID)
}

// downloadHLS locks outputPath, fetches the playlist, downloads the segments that are not already recorded as complete for downloadID into outputPath+".parts", reporting progress per segment, then muxes them into outputPath and removes the parts directory.
func (e *HLSEngine) downloadHLS(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc, downloadID int) error {
	lock, err := lockOutput(ctx, outputPath)
	if err != nil {
		return err
	}
	defer lock.Unlock()

	partsDir := outputPath + ".parts"
	if err := os.MkdirAll(partsDir, 0755); err != nil {
		return fmt.Errorf("creating parts dir: %w", err)
	}
	if fi, err := os.Lstat(partsDir); err != nil {
		return fmt.Errorf("checking parts dir: %w", err)
	} else if !fi.IsDir() {
		return fmt.Errorf("parts dir %s is not a directory", partsDir)
	}

	// Fetch and parse the m3u8 playlist.
	segmentURLs, err := e.fetchPlaylist(ctx, streamURL, hdr)
	if err != nil {
		return fmt.Errorf("fetching playlist: %w", err)
	}
	if len(segmentURLs) == 0 {
		return fmt.Errorf("no segments found in playlist")
	}

	totalSegments := len(segmentURLs)

	// If we have a download ID, use segment tracking from the store.
	var completedSet map[int]bool
	if downloadID > 0 {
		existingSegs, err := e.Store.GetSegments(downloadID)
		if err == nil && !recordedFrom(existingSegs, segmentURLs) {
			if err := e.Store.DeleteSegments(downloadID); err != nil {
				return fmt.Errorf("discarding segments of another playlist: %w", err)
			}
			existingSegs = nil
		}
		if err == nil && len(existingSegs) > 0 {
			completedSet = make(map[int]bool)
			for _, seg := range existingSegs {
				if seg.Completed {
					completedSet[seg.Idx] = true
				}
			}
		} else {
			// First time: insert segments into store.
			segs := make([]store.Segment, totalSegments)
			for i, u := range segmentURLs {
				segs[i] = store.Segment{Idx: i, URL: u}
			}
			if err := e.Store.InsertSegments(downloadID, segs); err != nil {
				return fmt.Errorf("inserting segments: %w", err)
			}
		}
	}

	// Download segments using parallel workers for faster throughput.
	// Segments are written to individual numbered files, so download order
	// doesn't affect the final assembly order.
	workers := e.SegmentWorkers
	if workers <= 0 {
		workers = defaultSegmentWorkers
	}

	var doneCount int64
	if completedSet != nil {
		doneCount = int64(len(completedSet))
	}

	type segJob struct {
		idx int
		url string
	}

	dlCtx, dlCancel := context.WithCancelCause(ctx)
	defer dlCancel(nil)

	// Build the work queue, skipping already-completed segments.
	// The producer checks dlCtx.Done() so it stops sending when a worker
	// triggers cancellation via dlCancel.
	jobs := make(chan segJob, workers)
	go func() {
		defer close(jobs)
		for i, segURL := range segmentURLs {
			if completedSet != nil && completedSet[i] {
				continue
			}
			select {
			case jobs <- segJob{idx: i, url: segURL}:
			case <-dlCtx.Done():
				return
			}
		}
	}()

	// Mutex guarding both the completed-segment count and the progress
	// callback, since progressFn may not be safe for concurrent invocation
	// and the count it is handed has to match the delivery order.
	var progressMu sync.Mutex

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				if dlCtx.Err() != nil {
					return
				}

				segPath := filepath.Join(partsDir, fmt.Sprintf("seg_%05d.ts", job.idx))
				if err := e.downloadSegment(dlCtx, job.url, segPath, hdr); err != nil {
					dlCancel(fmt.Errorf("downloading segment %d: %w", job.idx, err))
					return
				}

				// Mark segment done in store.
				if downloadID > 0 {
					e.Store.MarkSegmentDone(downloadID, job.idx)
				}

				if progressFn == nil {
					atomic.AddInt64(&doneCount, 1)
					continue
				}

				// Count and report under the same lock. Sampling the
				// counter outside it lets a worker that counted later
				// win the lock first, so the worker that counted
				// earlier then reports a smaller number and the
				// download UI's progress bar jumps backwards.
				progressMu.Lock()
				done := atomic.AddInt64(&doneCount, 1)
				progressFn(done, int64(totalSegments))
				progressMu.Unlock()
			}
		}()
	}
	wg.Wait()

	if err := context.Cause(dlCtx); err != nil && err != ctx.Err() {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Mux segments into final file using ffmpeg.
	if err := e.muxSegments(ctx, partsDir, outputPath, totalSegments); err != nil {
		return fmt.Errorf("muxing segments: %w", err)
	}

	// Clean up parts directory.
	os.RemoveAll(partsDir)

	return nil
}

// downloadSegment downloads one segment, retrying with exponential backoff up to MaxRetries attempts (three when unset), stopping early when ctx is cancelled and at once on a safefile refusal.
func (e *HLSEngine) downloadSegment(ctx context.Context, segURL, segPath string, hdr Headers) error {
	base := e.RetryDelay
	if base == 0 {
		base = 2 * time.Second
	}

	maxRetries := e.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 3
	}

	var lastErr error
	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			delay := base * time.Duration(1<<uint(attempt-1))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}

		lastErr = e.doSegmentDownload(ctx, segURL, segPath, hdr)
		if lastErr == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if safefile.Refused(lastErr) {
			return lastErr
		}
	}
	return fmt.Errorf("after %d attempts: %w", maxRetries, lastErr)
}

// doSegmentDownload makes one attempt to fetch segURL into segPath, failing on any status other than 200. The body goes to a stage that replaces segPath only once it is complete.
func (e *HLSEngine) doSegmentDownload(ctx context.Context, segURL, segPath string, hdr Headers) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, segURL, nil)
	if err != nil {
		return err
	}
	hdr.apply(req)

	resp, err := e.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("segment status %d", resp.StatusCode)
	}

	seg, err := safefile.Begin(segPath, 0o666)
	if err != nil {
		return err
	}
	defer seg.Abort()

	if _, err := io.Copy(seg.File(), resp.Body); err != nil {
		return err
	}
	return seg.Commit()
}

// recordedFrom reports whether every recorded segment has the path of the segment at its index in segmentURLs. Hosts and queries are not compared: a CDN can change them between two fetches of one playlist.
func recordedFrom(recorded []store.Segment, segmentURLs []string) bool {
	for _, seg := range recorded {
		if seg.Idx >= len(segmentURLs) || urlPath(seg.URL) != urlPath(segmentURLs[seg.Idx]) {
			return false
		}
	}
	return true
}

func urlPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Path
}

// fetchPlaylist returns the segment URLs of the playlist at playlistURL, following a master playlist to its variant with the highest BANDWIDTH. It refuses a status other than 2xx, a master whose picked variant has separate audio, and a playlist with encrypted segments.
func (e *HLSEngine) fetchPlaylist(ctx context.Context, playlistURL string, hdr Headers) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, playlistURL, nil)
	if err != nil {
		return nil, err
	}
	hdr.apply(req)

	resp, err := e.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("playlist status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
	if err != nil {
		return nil, err
	}

	segments, isMaster := parseM3U8(string(body), resp.Request.URL.String())

	if isMaster {
		variant, ok := bestVariant(string(body))
		if !ok {
			return nil, errors.New("master playlist lists no variant")
		}
		if hasSeparateAudio(string(body), variant.audioGroup) {
			return nil, errSeparateAudio
		}
		return e.fetchPlaylist(ctx, resolveURL(resp.Request.URL, variant.uri), hdr)
	}
	if hasEncryptedSegments(string(body)) {
		return nil, errEncrypted
	}

	return segments, nil
}

var errEncrypted = errors.New("this stream is encrypted, which the download queue cannot decrypt: play it instead, or download it with -d, which goes through ffmpeg")

var errSeparateAudio = errors.New("this stream keeps its sound in a separate audio playlist, which the download queue cannot join: play it instead, or download it with -d, which goes through ffmpeg")

var hlsAttrRe = regexp.MustCompile(`([A-Z0-9-]+)=("[^"]*"|[^,"]*)`)

func hlsAttrs(list string) map[string]string {
	attrs := map[string]string{}
	for _, m := range hlsAttrRe.FindAllStringSubmatch(list, -1) {
		attrs[m[1]] = strings.Trim(m[2], `"`)
	}
	return attrs
}

// playlistLines returns body's lines trimmed of surrounding space, without a leading BOM.
func playlistLines(body string) []string {
	lines := strings.Split(strings.TrimPrefix(body, "\ufeff"), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return lines
}

type hlsVariant struct {
	uri, audioGroup string
	bandwidth       uint64
}

// bestVariant returns the master playlist's variant with the highest BANDWIDTH, the last of them when several are equal. A missing or malformed BANDWIDTH counts as 0.
func bestVariant(master string) (best hlsVariant, ok bool) {
	var pending *hlsVariant
	for _, line := range playlistLines(master) {
		if list, isVariant := strings.CutPrefix(line, "#EXT-X-STREAM-INF:"); isVariant {
			attrs := hlsAttrs(list)
			pending = &hlsVariant{audioGroup: attrs["AUDIO"]}
			if n, err := strconv.ParseUint(attrs["BANDWIDTH"], 10, 64); err == nil {
				pending.bandwidth = n
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || pending == nil {
			continue
		}
		pending.uri = line
		if !ok || pending.bandwidth >= best.bandwidth {
			best, ok = *pending, true
		}
		pending = nil
	}
	return best, ok
}

// hasSeparateAudio reports whether every rendition of the master playlist's audio group has its own playlist. A rendition without one is carried in the variant itself.
func hasSeparateAudio(master, group string) bool {
	separate := false
	for _, line := range playlistLines(master) {
		list, isMedia := strings.CutPrefix(line, "#EXT-X-MEDIA:")
		if !isMedia {
			continue
		}
		if a := hlsAttrs(list); group != "" && a["TYPE"] == "AUDIO" && a["GROUP-ID"] == group {
			if a["URI"] == "" {
				return false
			}
			separate = true
		}
	}
	return separate
}

// hasEncryptedSegments reports whether the media playlist has a key tag with any METHOD but NONE, a missing one included.
func hasEncryptedSegments(playlist string) bool {
	for _, line := range playlistLines(playlist) {
		if list, isKey := strings.CutPrefix(line, "#EXT-X-KEY:"); isKey && hlsAttrs(list)["METHOD"] != "NONE" {
			return true
		}
	}
	return false
}

// parseM3U8 parses an HLS playlist. Returns segment/variant URLs and whether it's a master playlist.
func parseM3U8(body string, baseURL string) (urls []string, isMaster bool) {
	base, _ := url.Parse(baseURL)

	for _, line := range playlistLines(body) {
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF:") {
			isMaster = true
			continue
		}

		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}

		// This is a URL line (segment or variant playlist).
		resolved := resolveURL(base, line)
		urls = append(urls, resolved)
	}

	return urls, isMaster
}

// resolveURL resolves a potentially relative URL against a base.
func resolveURL(base *url.URL, ref string) string {
	refURL, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return base.ResolveReference(refURL).String()
}

// muxSegments concatenates .ts segments into a single output file.
// Uses ffmpeg when subtitles need embedding; otherwise concatenates directly.
func (e *HLSEngine) muxSegments(ctx context.Context, partsDir, outputPath string, totalSegments int) error {
	// Use ffmpeg only when we need subtitle embedding.
	if e.SubtitleURL != "" {
		return e.muxWithFFmpeg(ctx, partsDir, outputPath, totalSegments)
	}
	return e.concatDirect(ctx, partsDir, outputPath, totalSegments)
}

// muxWithFFmpeg uses ffmpeg to concatenate segments and optionally embed subtitles. ffmpeg writes a stage that replaces outputPath only once ffmpeg has succeeded and ctx is still live.
func (e *HLSEngine) muxWithFFmpeg(ctx context.Context, partsDir, outputPath string, totalSegments int) error {
	absOutput, err := filepath.Abs(outputPath)
	if err != nil {
		return fmt.Errorf("resolving output path: %w", err)
	}

	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		// Fallback to direct concat (subtitles won't be embedded).
		return e.concatDirect(ctx, partsDir, outputPath, totalSegments)
	}

	concatPath := filepath.Join(partsDir, "concat.txt")
	var lines []string
	for i := 0; i < totalSegments; i++ {
		line, err := concatlist.Entry(fmt.Sprintf("seg_%05d.ts", i))
		if err != nil {
			return fmt.Errorf("writing concat file: %w", err)
		}
		lines = append(lines, line)
	}
	if err := safefile.WriteFile(concatPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return fmt.Errorf("writing concat file: %w", err)
	}

	out, err := safefile.Begin(absOutput, 0o666)
	if err != nil {
		return err
	}
	defer out.Abort()

	cmd := exec.CommandContext(ctx, ffmpegPath)
	args := []string{"-y", "-f", "concat", "-safe", "0", "-i", concatPath}

	if e.SubtitleURL != "" {
		args = append(args, "-i", e.SubtitleURL, "-c:v", "copy", "-c:a", "copy", "-c:s", "srt",
			"-map", "0:v", "-map", "0:a", "-map", "1:s")
	} else {
		args = append(args, "-c", "copy")
	}

	outArg, err := out.ChildPath(cmd)
	if err != nil {
		return err
	}
	args = append(args, "-f", "matroska", outArg)

	cmd.Args = append(cmd.Args, args...)
	cmd.Dir = partsDir
	if err := runUntilCancelled(ctx, cmd); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := out.Commit(); err != nil {
		return fmt.Errorf("publishing mux output: %w", err)
	}

	return nil
}

// concatDirect concatenates .ts files directly when ffmpeg is unavailable, into a stage that replaces outputPath only once every segment is copied and ctx is still live. A cancel stops it between chunks of a segment and leaves the segments as they are.
func (e *HLSEngine) concatDirect(ctx context.Context, partsDir, outputPath string, totalSegments int) error {
	stage, err := safefile.Begin(outputPath, 0o666)
	if err != nil {
		return err
	}
	defer stage.Abort()
	out := stage.File()

	for i := 0; i < totalSegments; i++ {
		segPath := filepath.Join(partsDir, fmt.Sprintf("seg_%05d.ts", i))
		f, err := safefile.Open(segPath)
		if err != nil {
			return fmt.Errorf("opening segment %d: %w", i, err)
		}
		err = copyUntilCancelled(ctx, out, f)
		f.Close()
		if err != nil {
			return fmt.Errorf("copying segment %d: %w", i, err)
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	return stage.Commit()
}

// runUntilCancelled runs cmd, made with ctx, until it and every child that
// holds its output have ended. After a cancel it waits only ffmpegWaitDelay
// for them. exec.Cmd's WaitDelay would also cut off a child still writing
// the video after its wrapper exited.
func runUntilCancelled(ctx context.Context, cmd *exec.Cmd) error {
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("ffmpeg mux: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	finished := func(err error) error {
		if err != nil {
			return fmt.Errorf("ffmpeg mux: %w\n%s", err, output.String())
		}
		return nil
	}
	select {
	case err := <-done:
		return finished(err)
	case <-ctx.Done():
	}
	select {
	case err := <-done:
		return finished(err)
	case <-time.After(ffmpegWaitDelay):
		return ctx.Err()
	}
}

const joinChunk = 4 << 20

// copyUntilCancelled copies src to dst, checking ctx before every joinChunk
// bytes.
func copyUntilCancelled(ctx context.Context, dst io.Writer, src io.Reader) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := io.CopyN(dst, src, joinChunk); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
	}
}
