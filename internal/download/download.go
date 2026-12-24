// Package download provides secure ffmpeg-based media downloading.
// Uses exec.Command with explicit argument slices and validates
// output paths against directory traversal attacks.
package download

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"lobster/internal/hlsproxy"
	"lobster/internal/httputil"
	"lobster/internal/media"
)

const maxCapturedFFmpegStderrBytes = 64 * 1024

const maxDownloadRetries = 3

// Download fetches a stream to a local file using ffmpeg, making up to 3
// attempts. Each attempt starts over; only a file already at the output path
// that does not look complete (such as a partial left by an older lobster)
// is resumed with ffmpeg's -ss flag. While it runs, SIGINT or SIGTERM stops
// ffmpeg, removes this run's temporary files and exits the process with 130
// or 143.
func Download(stream *media.Stream, title string, outputDir string, subFile string) (string, error) {
	// Validate ffmpeg is available
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", fmt.Errorf("ffmpeg not found in PATH: %w", err)
	}

	// Create output directory if needed
	absDir, err := filepath.Abs(outputDir)
	if err != nil {
		return "", fmt.Errorf("resolving output directory: %w", err)
	}
	if err := os.MkdirAll(absDir, 0755); err != nil {
		return "", fmt.Errorf("creating output directory: %w", err)
	}

	// Sanitize filename and validate path
	filename := httputil.SanitizeFilename(title) + ".mkv"
	outputPath, err := httputil.SafeDownloadPath(absDir, filename)
	if err != nil {
		return "", fmt.Errorf("invalid output path: %w", err)
	}

	// Route fake-PNG-obfuscated HLS through the local proxy so ffmpeg receives
	// clean MPEG-TS (it cannot demux the PNG-wrapped segments either).
	stream, closeProxy, err := hlsproxy.Wrap(stream)
	if err != nil {
		return "", fmt.Errorf("starting de-obfuscation proxy: %w", err)
	}
	defer closeProxy()
	defer exitOnSignal()()

	// Skip if file already exists and appears complete.
	if info, err := os.Stat(outputPath); err == nil && info.Size() > 0 {
		if isCompleteDownload(outputPath, info.Size()) {
			fmt.Fprintf(os.Stderr, "Already exists, skipping: %s\n", outputPath)
			return outputPath, nil
		}
		fmt.Fprintf(os.Stderr, "Incomplete download detected, will resume: %s\n", outputPath)
	}

	var lastErr error
	for attempt := 0; attempt < maxDownloadRetries; attempt++ {
		if attempt > 0 {
			fmt.Fprintf(os.Stderr, "Retry %d/%d...\n", attempt, maxDownloadRetries-1)
		}

		lastErr = runFFmpegDownload(ffmpegPath, stream, title, subFile, outputPath)
		if lastErr == nil {
			return outputPath, nil
		}
		if interrupted() {
			return "", lastErr
		}

		fmt.Fprintf(os.Stderr, "Download attempt failed: %v\n", lastErr)
	}

	return "", fmt.Errorf("ffmpeg download failed after %d attempts: %w", maxDownloadRetries, lastErr)
}

// probeDuration returns the duration (in seconds) of a media file using ffprobe.
// Returns 0 if the file doesn't exist, ffprobe is unavailable, or the duration
// cannot be determined.
func probeDuration(path string) float64 {
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		return 0
	}

	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		return 0
	}

	cmd := exec.Command(ffprobePath,
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	)
	out, err := outputUnlessInterrupted(cmd)
	if err != nil {
		return 0
	}

	durationStr := strings.TrimSpace(string(out))
	if durationStr == "" || durationStr == "N/A" {
		return 0
	}

	duration, err := strconv.ParseFloat(durationStr, 64)
	if err != nil {
		return 0
	}
	return duration
}

// ffmpegHeaderArgs builds ffmpeg's -headers option for whatever of Referer and
// User-Agent the stream requires, or nothing when it requires neither.
//
// Both go into ONE -headers value. ffmpeg treats -headers as a single option,
// so a second one replaces the first and drops a header rather than adding to
// it. That is an ffmpeg constraint only, and the opposite of what mpv wants:
// -headers is a plain string that takes a CRLF-separated block verbatim,
// whereas mpv's equivalent (--demuxer-lavf-o=headers=) is a list option split
// on commas, which a browser User-Agent's ", like Gecko" makes unparseable. So
// internal/player/headers.go deliberately does NOT pack them together — it
// emits --referrer and --user-agent separately.
//
// The User-Agent is not optional where a source asks for one. ffmpeg defaults
// to "Lavf/<version>", and at least one CDN lobster reaches
// (cdn.animeonsen.xyz) denies that exact value with 403 while serving any
// other — so without this, a stream whose provider set UserAgent fails on its
// very first request, with an access error that reads like a dead host.
func ffmpegHeaderArgs(stream *media.Stream) []string {
	var b strings.Builder
	if stream.Referer != "" {
		b.WriteString("Referer: " + stream.Referer + "\r\n")
	}
	if stream.UserAgent != "" {
		b.WriteString("User-Agent: " + stream.UserAgent + "\r\n")
	}
	if b.Len() == 0 {
		return nil
	}
	return []string{"-headers", b.String()}
}

// ffmpegDownloadArgs builds the full ffmpeg command line for one download
// attempt.
//
// Separated from runFFmpegDownload so it can be asserted on without executing
// ffmpeg. That matters for more than tidiness: the headers below are the only
// thing standing between a CDN that requires them and a 403 on the first
// request, and a test that stopped at ffmpegHeaderArgs would prove the value
// is built correctly while saying nothing about whether it is passed. CI has
// no ffmpeg, so running it was never an option either.
func ffmpegDownloadArgs(stream *media.Stream, title, subFile, targetPath string, resumeFromSec float64) []string {
	args := []string{
		"-y", // Overwrite output (for partial/empty files)
	}

	// Pass whatever headers the CDN requires. See ffmpegHeaderArgs: both go
	// into one -headers value, and the User-Agent is load-bearing.
	args = append(args, ffmpegHeaderArgs(stream)...)

	// If resuming, seek past already-downloaded content on the input side.
	if resumeFromSec > 0 {
		// Back up 2 seconds to avoid missing frames at the boundary.
		seekSec := resumeFromSec - 2
		if seekSec < 0 {
			seekSec = 0
		}
		args = append(args, "-ss", strconv.FormatFloat(seekSec, 'f', 3, 64))
	}

	args = append(args, "-i", stream.URL)

	// Add subtitle if available
	if subFile != "" {
		args = append(args,
			"-i", subFile,
			"-c:s", "srt", // Convert subtitles to SRT for MKV
		)
	}

	args = append(args,
		"-c:v", "copy", // Copy video stream (no re-encoding)
		"-c:a", "copy", // Copy audio stream
	)

	if subFile != "" {
		args = append(args,
			"-map", "0:v", // Video from first input
			"-map", "0:a", // Audio from first input
			"-map", "1:s", // Subtitles from second input
		)
	}

	// Add metadata
	return append(args,
		"-metadata", fmt.Sprintf("title=%s", title),
		"-progress", "pipe:1",
		"-nostats",
		targetPath,
	)
}

// runFFmpegDownload runs a single ffmpeg download attempt into a temporary
// file. If a partial file already exists at outputPath, it seeks past the
// already-downloaded content with -ss and concatenates the parts into
// outputPath; otherwise it renames the temporary file to outputPath.
func runFFmpegDownload(ffmpegPath string, stream *media.Stream, title, subFile, outputPath string) error {
	resumeFromSec := probeDuration(outputPath)

	target, err := createOwnedTemp(outputPath, ".part.mkv")
	if err != nil {
		return err
	}
	defer target.discard()
	targetPath := target.f.Name()
	args := ffmpegDownloadArgs(stream, title, subFile, targetPath, resumeFromSec)

	cmd := exec.Command(ffmpegPath, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("creating ffmpeg stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("creating ffmpeg stderr pipe: %w", err)
	}

	if resumeFromSec > 0 {
		fmt.Fprintf(os.Stderr, "Resuming download from %s: %s\n",
			formatProgressTime(int64(resumeFromSec*1_000_000)), outputPath)
	} else {
		fmt.Fprintf(os.Stderr, "Downloading to: %s\n", outputPath)
	}

	if err := startUnlessInterrupted(cmd); err != nil {
		return fmt.Errorf("starting ffmpeg: %w", err)
	}
	defer forgetCmd()

	var stderrBuf bytes.Buffer
	stderrWriter := &tailLimitedBuffer{
		buf:   &stderrBuf,
		limit: maxCapturedFFmpegStderrBytes,
	}
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(stderrWriter, stderr)
	}()

	progress := &ffmpegProgress{}
	printedProgress := false
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		updated, _ := progress.updateFromLine(line)
		if !updated {
			continue
		}
		printedProgress = true
		fmt.Fprintf(os.Stderr, "\r%s", progress.renderLine())
	}
	if err := scanner.Err(); err != nil {
		_ = cmd.Process.Kill()
		<-stderrDone
		return fmt.Errorf("reading ffmpeg progress: %w", err)
	}

	runErr := cmd.Wait()
	<-stderrDone
	if printedProgress {
		fmt.Fprintln(os.Stderr)
	}

	if runErr != nil {
		errOutput := strings.TrimSpace(stderrBuf.String())
		if errOutput == "" {
			return fmt.Errorf("ffmpeg failed: %w", runErr)
		}
		return fmt.Errorf("ffmpeg failed: %w\n%s", runErr, errOutput)
	}

	if resumeFromSec > 0 {
		if err := concatMKVFiles(ffmpegPath, outputPath, targetPath); err != nil {
			return fmt.Errorf("concatenating resume parts: %w", err)
		}
		return nil
	}

	if err := target.publish(outputPath); err != nil {
		return fmt.Errorf("publishing download: %w", err)
	}
	return nil
}

const maxTempStemBytes = 100

type ownedTemp struct {
	f         *os.File
	mode      os.FileMode
	published bool
}

func createOwnedTemp(path, suffix string) (*ownedTemp, error) {
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if len(stem) > maxTempStemBytes {
		cut := maxTempStemBytes
		for cut > 0 && !utf8.RuneStart(stem[cut]) {
			cut--
		}
		stem = stem[:cut]
	}
	name := filepath.Join(filepath.Dir(path), stem+"."+strconv.FormatUint(rand.Uint64(), 36)+suffix)
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return nil, fmt.Errorf("creating temporary file: %w", err)
	}
	t := &ownedTemp{f: f}
	info, err := f.Stat()
	if err == nil {
		t.mode = info.Mode().Perm()
		err = f.Chmod(t.mode | 0o200)
	}
	if err != nil {
		t.discard()
		return nil, fmt.Errorf("creating temporary file: %w", err)
	}
	return t, nil
}

func (t *ownedTemp) publish(dst string) error {
	err := t.f.Chmod(t.mode)
	if closeErr := t.f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(t.f.Name(), dst); err != nil {
		return err
	}
	t.published = true
	return nil
}

func (t *ownedTemp) discard() {
	_ = t.f.Close()
	if !t.published {
		os.Remove(t.f.Name())
	}
}

var interruption struct {
	sync.Mutex
	sig os.Signal
	cmd *exec.Cmd
}

var exitProcess = os.Exit

var beforeStart = func(*exec.Cmd) {}

func startUnlessInterrupted(cmd *exec.Cmd) error {
	beforeStart(cmd)
	interruption.Lock()
	defer interruption.Unlock()
	if interruption.sig != nil {
		return fmt.Errorf("interrupted by %v", interruption.sig)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	interruption.cmd = cmd
	return nil
}

func outputUnlessInterrupted(cmd *exec.Cmd) ([]byte, error) {
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := startUnlessInterrupted(cmd); err != nil {
		return nil, err
	}
	err := cmd.Wait()
	forgetCmd()
	return out.Bytes(), err
}

func forgetCmd() {
	interruption.Lock()
	interruption.cmd = nil
	interruption.Unlock()
}

func interrupted() bool {
	interruption.Lock()
	defer interruption.Unlock()
	return interruption.sig != nil
}

func interruptDownload(sig os.Signal) {
	interruption.Lock()
	defer interruption.Unlock()
	interruption.sig = sig
	if interruption.cmd != nil {
		_ = interruption.cmd.Process.Kill()
	}
}

func exitOnSignal() (stop func()) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case sig := <-sigs:
			interruptDownload(sig)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(sigs)
		close(done)
		<-watcherDone
		finishSignals(sigs)
	}
}

func finishSignals(sigs <-chan os.Signal) {
	select {
	case sig := <-sigs:
		interruptDownload(sig)
	default:
	}
	interruption.Lock()
	sig := interruption.sig
	interruption.sig = nil
	interruption.Unlock()
	if sig == nil {
		return
	}
	code := 130
	if sig == syscall.SIGTERM {
		code = 143
	}
	exitProcess(code)
}

// concatMKVFiles concatenates two MKV files using ffmpeg's concat demuxer.
// The result replaces the first file; on failure the first file is untouched.
func concatMKVFiles(ffmpegPath, file1, file2 string) error {
	list, err := createOwnedTemp(file1, ".concat.txt")
	if err != nil {
		return err
	}
	defer list.discard()
	concatList := list.f.Name()
	content := fmt.Sprintf("file '%s'\nfile '%s'\n", file1, file2)
	if _, err := list.f.WriteString(content); err != nil {
		return fmt.Errorf("writing concat list: %w", err)
	}
	if err := list.f.Close(); err != nil {
		return fmt.Errorf("writing concat list: %w", err)
	}

	mergedTemp, err := createOwnedTemp(file1, ".merged.mkv")
	if err != nil {
		return err
	}
	defer mergedTemp.discard()
	merged := mergedTemp.f.Name()
	cmd := exec.Command(ffmpegPath,
		"-y",
		"-f", "concat",
		"-safe", "0",
		"-i", concatList,
		"-c", "copy",
		merged,
	)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := startUnlessInterrupted(cmd); err != nil {
		return fmt.Errorf("ffmpeg concat: %w", err)
	}
	err = cmd.Wait()
	forgetCmd()
	if err != nil {
		return fmt.Errorf("ffmpeg concat: %w\n%s", err, out.String())
	}
	return mergedTemp.publish(file1)
}

// isCompleteDownload checks if a downloaded file appears to be complete
// by verifying it meets a minimum size and ffprobe can read a valid duration.
func isCompleteDownload(path string, size int64) bool {
	// Files under 1 MiB are almost certainly incomplete for video
	const minSize = 1024 * 1024
	if size < minSize {
		return false
	}

	// Try ffprobe to check if the file has a valid duration
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		// ffprobe not available — fall back to size-only check
		return size >= minSize
	}

	cmd := exec.Command(ffprobePath,
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	)
	out, err := outputUnlessInterrupted(cmd)
	if err != nil {
		return false
	}

	durationStr := strings.TrimSpace(string(out))
	if durationStr == "" || durationStr == "N/A" {
		return false
	}

	duration, err := strconv.ParseFloat(durationStr, 64)
	if err != nil {
		return false
	}

	// A valid video should have at least 10 seconds of content
	return duration >= 10.0
}

type tailLimitedBuffer struct {
	buf   *bytes.Buffer
	limit int
}

func (t *tailLimitedBuffer) Write(p []byte) (int, error) {
	if t.limit <= 0 {
		return len(p), nil
	}
	if len(p) >= t.limit {
		t.buf.Reset()
		_, _ = t.buf.Write(p[len(p)-t.limit:])
		return len(p), nil
	}
	if t.buf.Len()+len(p) > t.limit {
		drop := t.buf.Len() + len(p) - t.limit
		if drop > 0 {
			existing := t.buf.Bytes()
			t.buf.Reset()
			if drop < len(existing) {
				_, _ = t.buf.Write(existing[drop:])
			}
		}
	}
	_, _ = t.buf.Write(p)
	return len(p), nil
}

type ffmpegProgress struct {
	outTimeMS int64
	totalSize int64
	speed     string
}

func (p *ffmpegProgress) updateFromLine(line string) (bool, bool) {
	key, value, ok := strings.Cut(line, "=")
	if !ok {
		return false, false
	}

	switch key {
	case "out_time_ms":
		ms, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return false, false
		}
		if ms != p.outTimeMS {
			p.outTimeMS = ms
			return true, false
		}
	case "total_size":
		size, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return false, false
		}
		if size != p.totalSize {
			p.totalSize = size
			return true, false
		}
	case "speed":
		if value != "" && value != p.speed {
			p.speed = value
			return true, false
		}
	case "progress":
		return false, value == "end"
	}

	return false, false
}

func (p *ffmpegProgress) renderLine() string {
	parts := []string{"Downloading"}
	if p.outTimeMS > 0 {
		parts = append(parts, fmt.Sprintf("time %s", formatProgressTime(p.outTimeMS)))
	}
	if p.totalSize > 0 {
		parts = append(parts, fmt.Sprintf("size %s", formatProgressBytes(p.totalSize)))
	}
	if p.speed != "" {
		parts = append(parts, fmt.Sprintf("speed %s", p.speed))
	}
	return strings.Join(parts, " | ")
}

func formatProgressTime(microseconds int64) string {
	totalSeconds := microseconds / 1_000_000
	hours := totalSeconds / 3600
	minutes := (totalSeconds % 3600) / 60
	seconds := totalSeconds % 60
	return fmt.Sprintf("%02d:%02d:%02d", hours, minutes, seconds)
}

func formatProgressBytes(size int64) string {
	const (
		kib = 1024
		mib = kib * 1024
		gib = mib * 1024
	)

	switch {
	case size >= gib:
		return fmt.Sprintf("%.1f GiB", float64(size)/float64(gib))
	case size >= mib:
		return fmt.Sprintf("%.1f MiB", float64(size)/float64(mib))
	case size >= kib:
		return fmt.Sprintf("%.0f KiB", float64(size)/float64(kib))
	default:
		return fmt.Sprintf("%d B", size)
	}
}
