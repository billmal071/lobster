package engine

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lobster/internal/dlmanager/store"
)

const defaultSegmentWorkers = 3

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
	return e.downloadHLS(ctx, streamURL, outputPath, hdr, progressFn, Job{})
}

// Resume continues an HLS download from where it left off using segment tracking.
func (e *HLSEngine) Resume(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	// Extract download ID from store by matching output path.
	return e.downloadHLS(ctx, streamURL, outputPath, hdr, progressFn, Job{})
}

// ResumeWithID continues the HLS download job, tracking its segments in the store under job.ID.
func (e *HLSEngine) ResumeWithID(ctx context.Context, job Job, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	if err := job.valid(); err != nil {
		return err
	}
	return e.downloadHLS(ctx, streamURL, outputPath, hdr, progressFn, job)
}

// downloadHLS fetches the playlist, downloads the segments not already on disk for job into its staging folder, reporting progress per segment, then muxes them into outputPath and removes the staging folder. A zero job stages in a temporary folder and records nothing in the store.
func (e *HLSEngine) downloadHLS(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc, job Job) error {
	downloadID := job.ID
	var existingSegs []store.Segment
	if downloadID > 0 {
		var err error
		if existingSegs, err = e.Store.GetSegments(downloadID); err != nil {
			return fmt.Errorf("reading saved segments: %w", err)
		}
	}
	partsDir, err := e.prepareStaging(outputPath, job, len(existingSegs) > 0)
	if err != nil {
		return err
	}
	if downloadID <= 0 {
		defer removeStaging(partsDir)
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

	var completedSet map[int]bool
	if downloadID > 0 {
		if len(existingSegs) > 0 {
			completedSet = make(map[int]bool)
			for _, seg := range existingSegs {
				if seg.Completed && fileExists(segmentPath(partsDir, seg.Idx)) {
					completedSet[seg.Idx] = true
				}
			}
		} else {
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

	removeStaging(partsDir)
	return nil
}

// prepareStaging creates the folder job's segments go in. A job that
// already recorded segments adopts the outputPath+".parts" folder an earlier
// release used; a download without a job gets a fresh folder of its own.
func (e *HLSEngine) prepareStaging(outputPath string, job Job, started bool) (string, error) {
	if job.ID <= 0 {
		root := filepath.Join(filepath.Dir(outputPath), stagingRoot)
		if err := os.MkdirAll(root, 0755); err != nil {
			return "", fmt.Errorf("creating parts dir: %w", err)
		}
		dir, err := os.MkdirTemp(root, tempStagingPrefix)
		if err != nil {
			return "", fmt.Errorf("creating parts dir: %w", err)
		}
		return dir, nil
	}
	dir := StagingDir(outputPath, job)
	if started {
		if err := adoptLegacy(outputPath+".parts", dir); err != nil {
			return "", fmt.Errorf("adopting parts dir: %w", err)
		}
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("creating parts dir: %w", err)
	}
	return dir, nil
}

func segmentPath(partsDir string, idx int) string {
	return filepath.Join(partsDir, fmt.Sprintf("seg_%05d.ts", idx))
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// downloadSegment downloads one segment, retrying with exponential backoff up to MaxRetries attempts (three when unset) and stopping early when ctx is cancelled.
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
	}
	return fmt.Errorf("after %d attempts: %w", maxRetries, lastErr)
}

// doSegmentDownload makes one attempt to fetch segURL into segPath, failing on any status other than 200.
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

	tmpPath := segPath + ".tmp"
	f, err := os.Create(tmpPath)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, resp.Body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, segPath)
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
	return e.concatDirect(partsDir, outputPath, totalSegments)
}

// muxWithFFmpeg uses ffmpeg to concatenate segments and optionally embed subtitles.
func (e *HLSEngine) muxWithFFmpeg(ctx context.Context, partsDir, outputPath string, totalSegments int) error {
	absOutput, err := filepath.Abs(outputPath)
	if err != nil {
		return fmt.Errorf("resolving output path: %w", err)
	}

	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		// Fallback to direct concat (subtitles won't be embedded).
		return e.concatDirect(partsDir, outputPath, totalSegments)
	}

	concatPath := filepath.Join(partsDir, "concat.txt")
	var lines []string
	for i := 0; i < totalSegments; i++ {
		lines = append(lines, "file '"+fmt.Sprintf("seg_%05d.ts", i)+"'")
	}
	if err := os.WriteFile(concatPath, []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
		return fmt.Errorf("writing concat file: %w", err)
	}

	args := []string{"-y", "-f", "concat", "-safe", "0", "-i", concatPath}

	if e.SubtitleURL != "" {
		args = append(args, "-i", e.SubtitleURL, "-c:v", "copy", "-c:a", "copy", "-c:s", "srt",
			"-map", "0:v", "-map", "0:a", "-map", "1:s")
	} else {
		args = append(args, "-c", "copy")
	}

	args = append(args, absOutput)

	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	cmd.Dir = partsDir
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg mux: %w\n%s", err, string(output))
	}

	return nil
}

// concatDirect concatenates .ts files directly when ffmpeg is unavailable.
func (e *HLSEngine) concatDirect(partsDir, outputPath string, totalSegments int) error {
	out, err := os.Create(outputPath)
	if err != nil {
		return err
	}
	defer out.Close()

	for i := 0; i < totalSegments; i++ {
		f, err := os.Open(segmentPath(partsDir, i))
		if err != nil {
			return fmt.Errorf("opening segment %d: %w", i, err)
		}
		if _, err := io.Copy(out, f); err != nil {
			f.Close()
			return fmt.Errorf("copying segment %d: %w", i, err)
		}
		f.Close()
	}

	return nil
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
