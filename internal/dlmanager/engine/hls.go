package engine

import (
	"bufio"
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

	"lobster/internal/dlmanager/store"
)

const defaultSegmentWorkers = 3

// StagingSuffix has ".." because no name httputil.SanitizeFilename returns contains it, so no directory dlmanager's path builders name can end in this suffix.
const StagingSuffix = "..parts"

// StagingDir returns the directory an HLS download of outputPath keeps its segments in until they are muxed.
func StagingDir(outputPath string) string {
	return outputPath + StagingSuffix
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

// downloadHLS fetches the playlist, downloads into StagingDir(outputPath) the segments that are not both recorded as complete for downloadID and present there, reporting progress per segment, then muxes them into outputPath, removes the files it staged there and removes the parts directory when nothing else is left in it.
func (e *HLSEngine) downloadHLS(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc, downloadID int) error {
	partsDir := StagingDir(outputPath)
	if err := os.MkdirAll(partsDir, 0755); err != nil {
		return fmt.Errorf("creating parts dir: %w", err)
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
		if err == nil && len(existingSegs) > 0 {
			completedSet = make(map[int]bool)
			for _, seg := range existingSegs {
				if seg.Completed && isStagedSegment(partsDir, seg.Idx) {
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

	e.removeStagedFiles(partsDir)

	return nil
}

func segmentPath(partsDir string, idx int) string {
	return filepath.Join(partsDir, fmt.Sprintf("seg_%05d.ts", idx))
}

func isStagedSegment(partsDir string, idx int) bool {
	info, err := os.Lstat(segmentPath(partsDir, idx))
	return err == nil && info.Mode().IsRegular()
}

var stagedFileName = regexp.MustCompile(`^(seg_\d{5,}\.ts(\.\d+\.tmp)?|concat(-\d+)?\.txt)$`)

// removeStagedFiles removes partsDir itself and nothing inside it when partsDir is not a real directory (a symlink, say). Otherwise it removes the entries of partsDir named like a segment, a segment's temporary file or a concat list (concat.txt, concat-N.txt) that are regular files or symlinks, never directories, and then partsDir when that leaves it empty. It finds and removes the entries through one opened handle and touches nothing when that handle is not the directory it checked. Failures go to Logf, apart from a path that is already gone and a directory that is not empty.
func (e *HLSEngine) removeStagedFiles(partsDir string) {
	info, err := os.Lstat(partsDir)
	if err != nil {
		e.logCleanupFailure(err)
		return
	}
	if !info.IsDir() {
		e.logCleanupFailure(os.Remove(partsDir))
		return
	}
	if e.removeStagedEntries(partsDir, info) {
		e.logCleanupFailure(os.Remove(partsDir))
	}
}

func (e *HLSEngine) removeStagedEntries(partsDir string, checked os.FileInfo) bool {
	root, err := os.OpenRoot(partsDir)
	if err != nil {
		e.logCleanupFailure(err)
		return false
	}
	defer root.Close()

	opened, err := root.Stat(".")
	if err != nil {
		e.logCleanupFailure(err)
		return false
	}
	if !os.SameFile(checked, opened) {
		e.logCleanupFailure(fmt.Errorf("%s was replaced during cleanup", partsDir))
		return false
	}

	entries, err := fs.ReadDir(root.FS(), ".")
	e.logCleanupFailure(err)
	for _, entry := range entries {
		name := entry.Name()
		if stagedFileName.MatchString(name) && (entry.Type().IsRegular() || entry.Type()&os.ModeSymlink != 0) {
			e.logCleanupFailure(root.Remove(name))
		}
	}
	return true
}

func (e *HLSEngine) logCleanupFailure(err error) {
	if err == nil || e.Logf == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) {
		return
	}
	e.Logf("hls: cleaning up staging directory: %v", err)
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

// doSegmentDownload makes one attempt to fetch segURL, failing on any status other than 200. It writes to a temporary file beside segPath and renames it onto segPath once the whole body is saved.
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

	tmp, err := os.CreateTemp(filepath.Dir(segPath), filepath.Base(segPath)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = io.Copy(tmp, resp.Body)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), segPath)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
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

	var lines []string
	for i := 0; i < totalSegments; i++ {
		lines = append(lines, "file '"+fmt.Sprintf("seg_%05d.ts", i)+"'")
	}
	concatFile, err := os.CreateTemp(partsDir, "concat-*.txt")
	if err != nil {
		return fmt.Errorf("creating concat file: %w", err)
	}
	defer os.Remove(concatFile.Name())
	_, err = concatFile.WriteString(strings.Join(lines, "\n") + "\n")
	if closeErr := concatFile.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("writing concat file: %w", err)
	}

	args := []string{"-y", "-f", "concat", "-safe", "0", "-i", filepath.Base(concatFile.Name())}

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
		segPath := segmentPath(partsDir, i)
		f, err := os.Open(segPath)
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
