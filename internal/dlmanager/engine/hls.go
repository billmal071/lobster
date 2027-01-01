package engine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

func StagingDir(outputPath string) string {
	return safefile.WorkName(outputPath, "..parts")
}

// HLSEngine downloads HLS streams by fetching segments and muxing with ffmpeg.
type HLSEngine struct {
	Client         *http.Client
	Store          *store.Store
	RetryDelay     time.Duration // base delay for retries; 0 defaults to 2s
	MaxRetries     int           // max download attempts per segment; 0 defaults to 3
	SubtitleURL    string        // if set, embed subtitle during mux (requires ffmpeg)
	SegmentWorkers int           // number of parallel segment download workers; 0 defaults to 3

	Logf func(format string, args ...any) // receives staging cleanup failures; nil discards them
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

// downloadHLS locks outputPath, fetches the playlist, downloads the segments that are not both recorded as complete for downloadID and present there into StagingDir(outputPath), reporting progress per segment, then muxes them into outputPath and removes the files it staged, and the directory when nothing else is in it.
func (e *HLSEngine) downloadHLS(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc, downloadID int) error {
	lock, err := lockOutput(ctx, outputPath)
	if err != nil {
		return err
	}
	defer lock.Unlock()

	partsDir := StagingDir(outputPath)
	if err := os.MkdirAll(partsDir, 0755); err != nil {
		return fmt.Errorf("creating parts dir: %w", err)
	}
	staging, err := os.Lstat(partsDir)
	if err != nil {
		return fmt.Errorf("checking parts dir: %w", err)
	}
	if !staging.IsDir() {
		return fmt.Errorf("parts dir %s is not a directory", partsDir)
	}
	// On Windows an Lstat result reads its file ID by path on first SameFile; load it now.
	os.SameFile(staging, staging)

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
		if err == nil && len(existingSegs) > 0 {
			completedSet = make(map[int]bool)
			for _, seg := range existingSegs {
				if seg.Completed && isStaged(partsDir, seg.Idx) {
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

				segPath := segmentPath(partsDir, job.idx)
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

	e.removeStaging(partsDir, staging)

	return nil
}

func segmentPath(partsDir string, idx int) string {
	return filepath.Join(partsDir, fmt.Sprintf("seg_%05d.ts", idx))
}

func isStaged(partsDir string, idx int) bool {
	_, err := os.Lstat(segmentPath(partsDir, idx))
	return err == nil
}

var stagedFileName = regexp.MustCompile(`^(seg_\d{5,}\.ts|concat\.txt|\.(seg_\d{5,}\.ts|concat\.txt)\.[0-9a-f]{16}\.stage)$`)

func (e *HLSEngine) removeStaging(partsDir string, staging os.FileInfo) {
	if err := removeStagedFiles(partsDir, staging); err != nil {
		e.logCleanupFailure(err)
		return
	}
	if err := os.Remove(partsDir); !errors.Is(err, fs.ErrExist) {
		e.logCleanupFailure(err)
	}
}

func removeStagedFiles(partsDir string, staging os.FileInfo) error {
	root, err := os.OpenRoot(partsDir)
	if err != nil {
		return err
	}
	defer root.Close()

	opened, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(staging, opened) {
		return fmt.Errorf("%s was replaced during the download", partsDir)
	}

	entries, err := fs.ReadDir(root.FS(), ".")
	failures := []error{err}
	for _, entry := range entries {
		if stagedFileName.MatchString(entry.Name()) && !entry.IsDir() {
			failures = append(failures, root.Remove(entry.Name()))
		}
	}
	return errors.Join(failures...)
}

func (e *HLSEngine) logCleanupFailure(err error) {
	if err != nil && e.Logf != nil {
		e.Logf("hls: removing staged files: %v", err)
	}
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

// fetchPlaylist returns the segment URLs of the playlist at playlistURL, following a master playlist to its last variant.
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

	body, err := io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
	if err != nil {
		return nil, err
	}

	segments, isMaster := parseM3U8(string(body), playlistURL)

	if isMaster && len(segments) > 0 {
		// segments contains variant playlist URLs; fetch the best one (last = highest bandwidth).
		return e.fetchPlaylist(ctx, segments[len(segments)-1], hdr)
	}

	return segments, nil
}

// parseM3U8 parses an HLS playlist. Returns segment/variant URLs and whether it's a master playlist.
func parseM3U8(body string, baseURL string) (urls []string, isMaster bool) {
	base, _ := url.Parse(baseURL)

	scanner := bufio.NewScanner(strings.NewReader(body))
	isMaster = false

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())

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
		segPath := segmentPath(partsDir, i)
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

// parseBandwidth extracts BANDWIDTH from an EXT-X-STREAM-INF line.
func parseBandwidth(line string) int {
	for _, part := range strings.Split(line, ",") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "BANDWIDTH=") {
			val := strings.TrimPrefix(part, "BANDWIDTH=")
			n, _ := strconv.Atoi(val)
			return n
		}
	}
	return 0
}
