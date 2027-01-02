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
	segmentURLs, variant, err := e.fetchPlaylist(ctx, streamURL, hdr)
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
		if err != nil {
			return err
		}
		recordedSource, err := e.Store.SegmentsSource(downloadID)
		if err != nil {
			return err
		}
		source := streamURL + "\n" + variant
		reuse := len(existingSegs) > 0 && canReuse(existingSegs, segmentURLs, recordedSource == source)
		if reuse {
			if reuse, err = e.savedSegmentMatches(ctx, partsDir, existingSegs, segmentURLs, hdr); err != nil {
				return fmt.Errorf("checking saved segments: %w", err)
			}
		}
		if reuse {
			if err := e.Store.SetPendingSegmentURLs(downloadID, segmentURLs); err != nil {
				return err
			}
			completedSet = make(map[int]bool)
			for _, seg := range existingSegs {
				if seg.Completed {
					completedSet[seg.Idx] = true
				}
			}
		} else {
			if err := e.Store.ResetSegments(downloadID, source); err != nil {
				return err
			}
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

// canReuse reports whether the recorded segments belong to the playlist segmentURLs came from. Within the same source only the paths must match, so a new token or host keeps them; otherwise the whole URLs must.
func canReuse(recorded []store.Segment, segmentURLs []string, sameSource bool) bool {
	if len(recorded) != len(segmentURLs) {
		return false
	}
	for i, seg := range recorded {
		if seg.URL != segmentURLs[i] && !(sameSource && urlPath(seg.URL) == urlPath(segmentURLs[i])) {
			return false
		}
	}
	return true
}

// savedSegmentMatches fetches the last completed segment whose URL changed and reports whether it still has the bytes saved in partsDir. Without such a segment it reports true and fetches nothing.
func (e *HLSEngine) savedSegmentMatches(ctx context.Context, partsDir string, recorded []store.Segment, segmentURLs []string, hdr Headers) (bool, error) {
	for i := len(recorded) - 1; i >= 0; i-- {
		if !recorded[i].Completed || recorded[i].URL == segmentURLs[i] {
			continue
		}
		fresh := filepath.Join(partsDir, "check.ts")
		defer os.Remove(fresh)
		if err := e.downloadSegment(ctx, segmentURLs[i], fresh, hdr); err != nil {
			return false, err
		}
		same, err := sameContent(fresh, filepath.Join(partsDir, fmt.Sprintf("seg_%05d.ts", i)))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return same, err
	}
	return true, nil
}

func sameContent(a, b string) (bool, error) {
	fa, err := safefile.Open(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := safefile.Open(b)
	if err != nil {
		return false, err
	}
	defer fb.Close()
	bufA, bufB := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		n, errA := io.ReadFull(fa, bufA)
		m, errB := io.ReadFull(fb, bufB)
		for _, err := range []error{errA, errB} {
			if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
				return false, err
			}
		}
		if !bytes.Equal(bufA[:n], bufB[:m]) {
			return false, nil
		}
		if errA != nil {
			return true, nil
		}
	}
}

func urlPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Path
}

const (
	maxPlaylistBytes = 10 << 20
	maxMasterDepth   = 5
)

// fetchPlaylist returns the segment URLs of the playlist at playlistURL, following a master playlist to its variant with the highest BANDWIDTH, and an identity for the variants it followed. It refuses a playlist whose segments the queue cannot fetch and join into a playable file.
func (e *HLSEngine) fetchPlaylist(ctx context.Context, playlistURL string, hdr Headers) (segments []string, variant string, err error) {
	for range maxMasterDepth + 1 {
		body, base, err := e.fetchPlaylistBody(ctx, playlistURL, hdr)
		if err != nil {
			return nil, "", err
		}
		segments, isMaster := parseM3U8(body, base.String())
		if !isMaster {
			if err := unsupportedMedia(body, base); err != nil {
				return nil, "", err
			}
			return segments, variant, nil
		}
		variants := masterVariants(body, base)
		if len(variants) == 0 {
			return nil, "", errors.New("master playlist lists no variant")
		}
		best := bestVariant(variants)
		if hasSeparateAudio(body, best.audioGroup) {
			return nil, "", errSeparateAudio
		}
		variant += variantIdentity(variants, best) + "\n"
		playlistURL = best.url
	}
	return nil, "", fmt.Errorf("master playlists are nested more than %d deep", maxMasterDepth)
}

// fetchPlaylistBody returns the playlist at playlistURL and the URL it was served from after redirects.
func (e *HLSEngine) fetchPlaylistBody(ctx context.Context, playlistURL string, hdr Headers) (string, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, playlistURL, nil)
	if err != nil {
		return "", nil, err
	}
	hdr.apply(req)

	resp, err := e.Client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", nil, fmt.Errorf("playlist status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPlaylistBytes+1))
	if err != nil {
		return "", nil, err
	}
	if len(body) > maxPlaylistBytes {
		return "", nil, fmt.Errorf("playlist is larger than %d bytes", maxPlaylistBytes)
	}
	if !isPlaylist(string(body)) {
		return "", nil, errors.New("the server's answer is not an HLS playlist")
	}
	return string(body), resp.Request.URL, nil
}

// isPlaylist reports whether body has an #EXTM3U line with only blank lines and # lines before it.
func isPlaylist(body string) bool {
	for _, line := range playlistLines(body) {
		if strings.HasPrefix(line, "#EXTM3U") {
			return true
		}
		if line != "" && !strings.HasPrefix(line, "#") {
			return false
		}
	}
	return false
}

var (
	errEncrypted             = errors.New("this stream is encrypted, which the download queue cannot decrypt: play it instead, or download it with -d, which goes through ffmpeg")
	errUnsupportedEncryption = errors.New("this stream is encrypted in a way lobster does not support (DRM, or a key tag it cannot read): choose another source")
	errInitSection           = errors.New("this stream keeps its header in a separate init section, which the download queue cannot join: play it instead, or download it with -d, which goes through ffmpeg")
	errByteRanges            = errors.New("this stream's segments are byte ranges of a larger file, which the download queue cannot cut: play it instead, or download it with -d, which goes through ffmpeg")
)

var errSeparateAudio = errors.New("this stream keeps its sound in a separate audio playlist, which the download queue cannot join: play it instead, or download it with -d, which goes through ffmpeg")

var (
	hlsAttrRe     = regexp.MustCompile(`([A-Z0-9-]+)\s*=\s*("[^"]*"|[^,"]*)`)
	hlsAttrListRe = regexp.MustCompile(`^(?:[^=,"]+=\s*(?:"[^"]*"|[^,"]*)\s*(?:,|$))*\s*$`)
)

func hlsAttrs(list string) map[string]string {
	attrs := map[string]string{}
	for _, m := range hlsAttrRe.FindAllStringSubmatch(list, -1) {
		attrs[m[1]] = strings.Trim(strings.TrimSpace(m[2]), `"`)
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
	url, attrs, audioGroup string
	bandwidth              uint64
}

// masterVariants returns the variants of a master playlist served from base. A missing or malformed BANDWIDTH counts as 0.
func masterVariants(master string, base *url.URL) []hlsVariant {
	var variants []hlsVariant
	var pending *hlsVariant
	for _, line := range playlistLines(master) {
		if list, isVariant := strings.CutPrefix(line, "#EXT-X-STREAM-INF:"); isVariant {
			attrs := hlsAttrs(list)
			pending = &hlsVariant{attrs: list, audioGroup: attrs["AUDIO"]}
			if n, err := strconv.ParseUint(attrs["BANDWIDTH"], 10, 64); err == nil {
				pending.bandwidth = n
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || pending == nil {
			continue
		}
		pending.url = resolveURL(base, line)
		variants = append(variants, *pending)
		pending = nil
	}
	return variants
}

// bestVariant returns the variant with the highest BANDWIDTH, the last of them when several are equal.
func bestVariant(variants []hlsVariant) hlsVariant {
	best := variants[0]
	for _, v := range variants[1:] {
		if v.bandwidth >= best.bandwidth {
			best = v
		}
	}
	return best
}

// variantIdentity names v by its attributes and URL path, which a new token leaves alone, or by its whole URL when another variant shares both.
func variantIdentity(variants []hlsVariant, v hlsVariant) string {
	for _, other := range variants {
		if other.url != v.url && other.attrs == v.attrs && urlPath(other.url) == urlPath(v.url) {
			return v.attrs + " " + v.url
		}
	}
	return v.attrs + " " + urlPath(v.url)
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

// unsupportedMedia returns why the queue cannot fetch and join the segments of a media playlist served from base, or nil.
func unsupportedMedia(playlist string, base *url.URL) error {
	if err := encryption(playlist); err != nil {
		return err
	}
	for _, line := range playlistLines(playlist) {
		if strings.HasPrefix(line, "#EXT-X-MAP:") {
			return errInitSection
		}
	}
	if hasPartialFiles(playlist, base) {
		return errByteRanges
	}
	return nil
}

// encryption returns errEncrypted for a playlist whose keys ffmpeg can use, errUnsupportedEncryption when any key tag is of another kind or malformed, and nil when every key tag says NONE.
func encryption(playlist string) error {
	var found error
	for _, line := range playlistLines(playlist) {
		list, isKey := strings.CutPrefix(line, "#EXT-X-KEY:")
		if !isKey {
			continue
		}
		methods := 0
		for _, m := range hlsAttrRe.FindAllStringSubmatch(list, -1) {
			if m[1] == "METHOD" {
				methods++
			}
		}
		attrs := hlsAttrs(list)
		format := attrs["KEYFORMAT"]
		switch {
		case methods != 1 || !hlsAttrListRe.MatchString(list):
			return errUnsupportedEncryption
		case strings.EqualFold(attrs["METHOD"], "NONE"):
		case attrs["METHOD"] == "AES-128" && (format == "" || format == "identity"):
			found = errEncrypted
		default:
			return errUnsupportedEncryption
		}
	}
	return found
}

// hasPartialFiles reports whether a segment of the media playlist is only part of its file: a byte range that starts past 0 or cannot be read, or a file with a byte range that is listed again.
func hasPartialFiles(playlist string, base *url.URL) bool {
	rangedByURL := map[string]bool{}
	ranged := false
	for _, line := range playlistLines(playlist) {
		if spec, isRange := strings.CutPrefix(line, "#EXT-X-BYTERANGE:"); isRange {
			length, offset, hasOffset := strings.Cut(spec, "@")
			if _, err := strconv.ParseUint(strings.TrimSpace(length), 10, 64); err != nil {
				return true
			}
			if n, err := strconv.ParseUint(strings.TrimSpace(offset), 10, 64); hasOffset && (err != nil || n != 0) {
				return true
			}
			ranged = true
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		file := resolveURL(base, line)
		earlier, seen := rangedByURL[file]
		if seen && (earlier || ranged) {
			return true
		}
		rangedByURL[file] = ranged
		ranged = false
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
