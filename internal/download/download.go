// Package download provides secure ffmpeg-based media downloading.
// Uses exec.Command with explicit argument slices and validates
// output paths against directory traversal attacks.
package download

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"lobster/internal/concatlist"
	"lobster/internal/hlsproxy"
	"lobster/internal/httputil"
	"lobster/internal/media"
	"lobster/internal/safefile"
)

const maxCapturedFFmpegStderrBytes = 64 * 1024

const maxDownloadRetries = 3

var childPath = (*safefile.Stage).ChildPath

var runAttempt = runFFmpegDownload

var subtitleCheckTimeout = 30 * time.Second

// Working files of a -d download, named after the output. The queue keeps
// its own partial at <output>.part, which -d must not read or change.
const (
	partSuffix = ".dpart"
	restSuffix = ".rest.dpart"
	joinSuffix = ".join.dpart"
	listSuffix = ".concat.txt"
)

var workSuffixes = []string{partSuffix, restSuffix, joinSuffix, listSuffix}

// unpublished is a finished video in a working file whose rename over the
// output failed. Later attempts of the same run only retry that rename, and
// only of that file.
type unpublished struct {
	suffix      string
	file        os.FileInfo
	mode        os.FileMode
	noWiderThan []string
}

// Download fetches a stream to a local file using ffmpeg.
// It makes up to 3 attempts. A later one resumes from what this run already
// downloaded when runFFmpegDownload can join the two. Work files an
// earlier run left are removed first and never resumed from, and an incomplete video at the output is not resumed from either.
// The output file is replaced only by a finished download; a failed one
// leaves it as it was. When the last attempt fails, the partial kept
// between attempts is removed; a finished video that could not be renamed
// over the output is left in its working file. It returns safefile.ErrInUse,
// changing nothing, while another download is writing the output.
//
// When none of the 3 attempts with subFile finishes the video and ffmpeg cannot
// read subFile on its own either, one more runs without it, for the same video
// and audio streams.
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

	if fi, err := os.Lstat(outputPath); err == nil && !fi.Mode().IsRegular() {
		return "", fmt.Errorf("refusing to download to %s: %w", outputPath, safefile.ErrNotRegular)
	}

	// Skip if file already exists and appears complete.
	if info, err := os.Stat(outputPath); err == nil && info.Size() > 0 {
		if isCompleteDownload(outputPath, info.Size()) {
			fmt.Fprintf(os.Stderr, "Already exists, skipping: %s\n", outputPath)
			return outputPath, nil
		}
		fmt.Fprintf(os.Stderr, "Incomplete download detected, downloading again: %s\n", outputPath)
	}

	lock, err := safefile.LockOutput(outputPath)
	if err != nil {
		return "", err
	}
	defer lock.Unlock()

	if err := safefile.Discard(outputPath, workSuffixes...); err != nil {
		return "", fmt.Errorf("removing the work files of an earlier download: %w", err)
	}

	var lastErr error
	var finished *unpublished
	attempts := maxDownloadRetries
	run := runAttempt
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 && attempt < maxDownloadRetries {
			fmt.Fprintf(os.Stderr, "Retry %d/%d...\n", attempt, maxDownloadRetries-1)
		}

		if finished != nil {
			lastErr = publishFinished(outputPath, finished)
		} else {
			finished, lastErr = run(ffmpegPath, stream, title, subFile, outputPath)
		}
		if lastErr == nil {
			return outputPath, nil
		}
		if errors.Is(lastErr, safefile.ErrModeNotFinal) {
			fmt.Fprintf(os.Stderr, "Downloaded, but the file keeps owner read permission: %v\n", lastErr)
			removeWorkFiles(outputPath)
			return outputPath, nil
		}
		if safefile.Refused(lastErr) {
			return "", lastErr
		}

		fmt.Fprintf(os.Stderr, "Download attempt failed: %v\n", lastErr)

		if attempt == maxDownloadRetries-1 && finished == nil && subFile != "" && subtitleUnreadable(ffmpegPath, subFile) {
			fmt.Fprintf(os.Stderr, "Skipping the subtitle %s and downloading the video without it\n", subFile)
			run = runWithoutSubtitle
			attempts++
		}
	}

	if finished == nil {
		os.Remove(safefile.WorkName(outputPath, partSuffix))
	}
	return "", fmt.Errorf("ffmpeg download failed after %d attempts: %w", attempts, lastErr)
}

func subtitleUnreadable(ffmpegPath, subFile string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), subtitleCheckTimeout)
	defer cancel()
	err := exec.CommandContext(ctx, ffmpegPath, "-v", "error", "-nostdin", "-i", subFile, "-map", "0:s", "-c:s", "srt", "-f", "null", "-").Run()
	var exit *exec.ExitError
	return errors.As(err, &exit) && (exit.Exited() || ctx.Err() != nil)
}

// publishFinished renames a finished working file over outputPath and then
// removes the run's other working files.
func publishFinished(outputPath string, finished *unpublished) error {
	if err := safefile.Publish(outputPath, finished.suffix, finished.mode, finished.file, finished.noWiderThan...); err != nil {
		return fmt.Errorf("publishing the download: %w", err)
	}
	removeWorkFiles(outputPath)
	return nil
}

func removeWorkFiles(outputPath string) {
	for _, suffix := range workSuffixes {
		os.Remove(safefile.WorkName(outputPath, suffix))
	}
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
	out, err := cmd.Output()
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
// attempt. mapAll takes every video and audio stream, and makes ffmpeg fail
// when the source has no video or no audio.
//
// Separated from runFFmpegDownload so it can be asserted on without executing
// ffmpeg. That matters for more than tidiness: the headers below are the only
// thing standing between a CDN that requires them and a 403 on the first
// request, and a test that stopped at ffmpegHeaderArgs would prove the value
// is built correctly while saying nothing about whether it is passed. CI has
// no ffmpeg, so running it was never an option either.
func ffmpegDownloadArgs(stream *media.Stream, title, subFile, targetPath string, resumeFromSec float64, mapAll bool) []string {
	args := []string{
		"-y", // the target exists: lobster created it
	}

	// Pass whatever headers the CDN requires. See ffmpegHeaderArgs: both go
	// into one -headers value, and the User-Agent is load-bearing.
	args = append(args, ffmpegHeaderArgs(stream)...)

	// If resuming, seek past already-downloaded content on the input side.
	var seekArg string
	if resumeFromSec > 0 {
		// Back up 2 seconds so that the join finds where the two parts overlap.
		seekArg = strconv.FormatFloat(max(resumeFromSec-2, 0), 'f', 3, 64)
		args = append(args, "-ss", seekArg)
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

	if mapAll {
		args = append(args,
			"-map", "0:v", // Video from first input
			"-map", "0:a", // Audio from first input
		)
	}
	if subFile != "" {
		args = append(args, "-map", "1:s") // Subtitles from second input
	}

	if seekArg != "" {
		args = append(args, "-output_ts_offset", seekArg)
	}

	// Add metadata
	return append(args,
		"-metadata", fmt.Sprintf("title=%s", title),
		"-progress", "pipe:1",
		"-nostats",
		"-f", "matroska",
		targetPath,
	)
}

func runFFmpegDownload(ffmpegPath string, stream *media.Stream, title, subFile, outputPath string) (*unpublished, error) {
	return downloadAttempt(ffmpegPath, stream, title, subFile, outputPath, subFile != "")
}

func runWithoutSubtitle(ffmpegPath string, stream *media.Stream, title, _, outputPath string) (*unpublished, error) {
	return downloadAttempt(ffmpegPath, stream, title, "", outputPath, true)
}

// downloadAttempt runs a single download attempt and replaces outputPath
// only when it succeeds. It resumes from outputPath+partSuffix when an earlier
// attempt of this run kept one with a readable duration: ffmpeg seeks to
// near its end with -ss and the remainder is joined to it. When the two
// cannot be joined exactly, the same attempt starts over. Otherwise ffmpeg
// writes that file, which is kept after a failure, for the next attempt,
// only if its duration can be read. With mapAll, set for a download with a
// subtitle file or one that dropped it, it never resumes and starts again from
// the beginning: the seek moves the video's timestamps and not the captions'. When the video is finished and only its
// rename over outputPath failed, the working file that holds it is returned.
func downloadAttempt(ffmpegPath string, stream *media.Stream, title, subFile, outputPath string, mapAll bool) (*unpublished, error) {
	part, _, err := safefile.ResumeAs(outputPath, partSuffix, 0o666)
	if err != nil {
		return nil, fmt.Errorf("creating download target: %w", err)
	}
	defer part.Abort()
	partPath := part.File().Name()

	if !mapAll && probeDuration(partPath) > 0 {
		if err := part.Keep(); err != nil {
			return nil, fmt.Errorf("keeping the earlier partial: %w", err)
		}
		finished, err := downloadRemainder(ffmpegPath, stream, title, subFile, outputPath, partPath)
		if err == nil {
			os.Remove(partPath)
			return nil, nil
		}
		if !errors.Is(err, errCannotJoin) {
			return finished, err
		}
		fmt.Fprintf(os.Stderr, "Starting over: %v\n", err)
		part, _, err = safefile.ResumeAs(outputPath, partSuffix, 0o666)
		if err != nil {
			return nil, fmt.Errorf("creating download target: %w", err)
		}
		defer part.Abort()
	}

	if err := part.Truncate(); err != nil {
		return nil, fmt.Errorf("creating download target: %w", err)
	}
	fmt.Fprintf(os.Stderr, "Downloading to: %s\n", outputPath)
	if err := runFFmpeg(ffmpegPath, part, stream, title, subFile, 0, mapAll); err != nil {
		if probeDuration(partPath) > 0 {
			part.Keep()
		}
		return nil, err
	}
	if err := part.Commit(); err != nil {
		return &unpublished{suffix: partSuffix, file: part.Info(), mode: part.Mode()}, fmt.Errorf("publishing the download: %w", err)
	}
	return nil, nil
}

// downloadRemainder downloads what base does not hold yet into a stage, joins
// it to base and replaces outputPath with the result. base is not
// modified. Both stages have fixed names and are kept no wider than base. The
// join is refused if the remainder's name no longer names the file ffmpeg
// was given. It returns errCannotJoin when the two do not join exactly.
func downloadRemainder(ffmpegPath string, stream *media.Stream, title, subFile, outputPath, base string) (*unpublished, error) {
	rest, err := safefile.BeginAt(outputPath, restSuffix, 0o666, base)
	if err != nil {
		return nil, fmt.Errorf("creating download target: %w", err)
	}
	defer rest.Abort()

	basePackets, err := readJoinable(ffmpegPath, base)
	if err != nil {
		return nil, err
	}

	resumeFromSec := basePackets.firstStreamEnd()
	fmt.Fprintf(os.Stderr, "Resuming download from %s: %s\n",
		formatProgressTime(int64(resumeFromSec*1_000_000)), outputPath)
	if err := runFFmpeg(ffmpegPath, rest, stream, title, subFile, resumeFromSec, false); err != nil {
		return nil, err
	}
	if err := rest.Verify(); err != nil {
		return nil, fmt.Errorf("checking the downloaded remainder: %w", err)
	}
	restPackets, err := readPackets(rest.File().Name())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errCannotJoin, err)
	}
	plan, err := planJoin(basePackets, restPackets)
	if err != nil {
		return nil, err
	}
	finished, err := concatMKVFiles(ffmpegPath, outputPath, base, rest.File().Name(), plan)
	if err != nil {
		return finished, fmt.Errorf("concatenating resume parts: %w", err)
	}
	return nil, nil
}

// runFFmpeg runs ffmpeg writing to target and prints its progress. It does
// not commit, keep or remove target.
func runFFmpeg(ffmpegPath string, target *safefile.Stage, stream *media.Stream, title, subFile string, resumeFromSec float64, mapAll bool) error {
	cmd := exec.Command(ffmpegPath)
	targetArg, err := childPath(target, cmd)
	if err != nil {
		return fmt.Errorf("preparing download target: %w", err)
	}
	cmd.Args = append(cmd.Args, ffmpegDownloadArgs(stream, title, subFile, targetArg, resumeFromSec, mapAll)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("creating ffmpeg stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("creating ffmpeg stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting ffmpeg: %w", err)
	}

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
		_ = cmd.Wait()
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
	return nil
}

// concatMKVFiles joins first and second as plan says with ffmpeg's concat
// demuxer into a stage kept no wider than first, checks its packets against
// the plan and replaces dest with the result. When only that last rename
// fails, the joined video stays in its working file, which is returned.
func concatMKVFiles(ffmpegPath, dest, first, second string, plan joinPlan) (*unpublished, error) {
	concatList := safefile.WorkName(dest, listSuffix)
	os.Remove(concatList)
	var content strings.Builder
	for i, input := range []string{first, second} {
		line, err := concatlist.Entry(input)
		if err != nil {
			return nil, fmt.Errorf("writing concat list: %w", err)
		}
		content.WriteString(line + "\n")
		if i == 0 {
			fmt.Fprintf(&content, "duration %.6f\n", plan.restStart)
		}
	}
	if err := safefile.WritePrivate(concatList, []byte(content.String())); err != nil {
		return nil, fmt.Errorf("writing concat list: %w", err)
	}
	defer os.Remove(concatList)

	merged, _, err := safefile.ResumeAs(dest, joinSuffix, 0o666, first)
	if err != nil {
		return nil, fmt.Errorf("creating concat output: %w", err)
	}
	defer merged.Abort()
	if err := merged.Truncate(); err != nil {
		return nil, fmt.Errorf("creating concat output: %w", err)
	}

	cmd := exec.Command(ffmpegPath)
	mergedArg, err := childPath(merged, cmd)
	if err != nil {
		return nil, fmt.Errorf("preparing concat output: %w", err)
	}
	cmd.Args = append(cmd.Args,
		"-y",
		"-f", "concat",
		"-safe", "0",
		"-auto_convert", "0", // the concat demuxer otherwise rewrites H.264 packets
		"-i", concatList,
		"-c", "copy",
	)
	cmd.Args = append(cmd.Args, plan.filterArgs()...)
	cmd.Args = append(cmd.Args, "-f", "matroska", mergedArg)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ffmpeg concat: %w\n%s", err, string(out))
	}
	if err := merged.Verify(); err != nil {
		return nil, fmt.Errorf("checking the joined video: %w", err)
	}
	joined, err := readPackets(merged.File().Name())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errCannotJoin, err)
	}
	if err := plan.check(joined); err != nil {
		return nil, err
	}
	if err := merged.Commit(); err != nil {
		return &unpublished{suffix: joinSuffix, file: merged.Info(), mode: merged.Mode(), noWiderThan: []string{first}}, fmt.Errorf("publishing concat output: %w", err)
	}
	return nil, nil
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
	out, err := cmd.Output()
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
