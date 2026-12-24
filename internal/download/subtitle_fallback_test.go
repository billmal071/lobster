package download

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"lobster/internal/media"
)

const fakeFFmpeg = `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_FFMPEG_LOG"
for last; do :; done
case "$FAKE_FFMPEG_MODE" in
fail) printf 'partial' > "$last"; exit 1 ;;
esac
case " $* " in
*" -f concat "*) printf 'merged' > "$last"; exit 0 ;;
*" -map 1:s "*)
	case "$FAKE_FFMPEG_MODE" in partial | locked) printf 'subtitled-partial' > "$last" ;; esac
	[ "$FAKE_FFMPEG_MODE" = locked ] && /bin/chmod 555 "${last%/*}"
	echo "Invalid data found when processing input" >&2; exit 1 ;;
esac
case "$FAKE_FFMPEG_MODE" in
killed)
	printf 'partial' > "$last"
	[ -e "$FAKE_FFMPEG_FINAL" ] && echo "$FAKE_FFMPEG_FINAL" >> "$FAKE_FFMPEG_LOG.final"
	exit 1 ;;
blockfinal) printf 'video' > "$last"; /bin/mkdir -p "$FAKE_FFMPEG_FINAL/x"; exit 0 ;;
swap) printf 'video' > "$last"; /bin/rm "$last"; /bin/ln -s "$FAKE_FFMPEG_SENTINEL" "$last"; exit 0 ;;
esac
printf 'video' > "$last"
`

func installFakeFFmpeg(t *testing.T, mode string) (logPath string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a shell script")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte(fakeFFmpeg), 0o755); err != nil {
		t.Fatal(err)
	}
	logPath = filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("PATH", bin)
	t.Setenv("FAKE_FFMPEG_LOG", logPath)
	t.Setenv("FAKE_FFMPEG_MODE", mode)
	return logPath
}

func ffmpegCalls(t *testing.T, logPath string) []string {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func TestDownloadSkipsASubtitleFFmpegCannotRead(t *testing.T) {
	logPath := installFakeFFmpeg(t, "")
	sub := filepath.Join(t.TempDir(), "sub.srt")
	if err := os.WriteFile(sub, []byte("<html>not a subtitle</html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", t.TempDir(), sub)
	if err != nil {
		t.Fatalf("Download with an unreadable subtitle failed: %v", err)
	}
	if body, err := os.ReadFile(out); err != nil || string(body) != "video" {
		t.Fatalf("output %s = %q, %v; want the video", out, body, err)
	}
	calls := ffmpegCalls(t, logPath)
	last := calls[len(calls)-1]
	if strings.Contains(last, "-i "+sub) || strings.Contains(last, "1:s") {
		t.Errorf("last ffmpeg call still carries the subtitle: %s", last)
	}
	if len(calls) != maxDownloadRetries+1 {
		t.Errorf("ffmpeg ran %d times, want %d with the subtitle and one without it", len(calls), maxDownloadRetries+1)
	}
}

func TestDownloadStillFailsWhenTheVideoFails(t *testing.T) {
	logPath := installFakeFFmpeg(t, "fail")
	installFakeFFprobe(t)
	sub := filepath.Join(t.TempDir(), "sub.srt")
	if err := os.WriteFile(sub, []byte("1\n00:00:01,000 --> 00:00:02,000\nhi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Movie.mkv"), []byte("earlier-partial"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", dir, sub); err == nil {
		t.Fatal("Download succeeded although every ffmpeg run failed")
	}
	if _, err := os.Stat(filepath.Join(dir, "Movie.mkv")); !os.IsNotExist(err) {
		t.Errorf("partial output left behind after a failed download: %v", err)
	}
	if calls := ffmpegCalls(t, logPath); len(calls) != maxDownloadRetries+1 {
		t.Errorf("ffmpeg ran %d times, want %d", len(calls), maxDownloadRetries+1)
	}
}

func TestDownloadWithoutSubtitleMakesNoExtraAttempt(t *testing.T) {
	logPath := installFakeFFmpeg(t, "fail")
	if _, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", t.TempDir(), ""); err == nil {
		t.Fatal("Download succeeded although every ffmpeg run failed")
	}
	if calls := ffmpegCalls(t, logPath); len(calls) != maxDownloadRetries {
		t.Errorf("ffmpeg ran %d times without a subtitle, want %d", len(calls), maxDownloadRetries)
	}
}

const fakeFFprobe = `#!/bin/sh
for last; do :; done
[ -s "$last" ] || exit 1
echo 10.0
`

func installFakeFFprobe(t *testing.T) {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Dir(ffmpeg)
	if err := os.WriteFile(filepath.Join(bin, "ffprobe"), []byte(fakeFFprobe), 0o755); err != nil {
		t.Fatal(err)
	}
}

func subtitleFreeCall(t *testing.T, calls []string) string {
	t.Helper()
	for i := len(calls) - 1; i >= 0; i-- {
		if strings.Contains(calls[i], "-progress") && !strings.Contains(calls[i], "1:s") {
			return calls[i]
		}
	}
	t.Fatalf("no subtitle-free download call in %q", calls)
	return ""
}

func TestDownloadWithoutSubtitleStartsCleanAfterSubtitledAttemptsLeftAPartial(t *testing.T) {
	logPath := installFakeFFmpeg(t, "partial")
	installFakeFFprobe(t)
	sub := filepath.Join(t.TempDir(), "sub.srt")
	if err := os.WriteFile(sub, []byte("<html>not a subtitle</html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", t.TempDir(), sub)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if body, _ := os.ReadFile(out); string(body) != "video" {
		t.Errorf("output = %q, want the subtitle-free video alone", body)
	}
	if call := subtitleFreeCall(t, ffmpegCalls(t, logPath)); strings.Contains(call, "-ss ") {
		t.Errorf("subtitle-free attempt resumed from a partial the subtitled attempts wrote: %s", call)
	}
}

func TestDownloadWithoutSubtitleDoesNotResumeAPartialFromAnEarlierRun(t *testing.T) {
	logPath := installFakeFFmpeg(t, "partial")
	installFakeFFprobe(t)
	sub := filepath.Join(t.TempDir(), "sub.srt")
	if err := os.WriteFile(sub, []byte("<html>not a subtitle</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Movie.mkv"), []byte("earlier-partial"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", dir, sub)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if body, _ := os.ReadFile(out); string(body) != "video" {
		t.Errorf("output = %q, want the subtitle-free video alone", body)
	}
	if call := subtitleFreeCall(t, ffmpegCalls(t, logPath)); strings.Contains(call, "-ss ") {
		t.Errorf("subtitle-free attempt resumed a partial whose streams may include a subtitle: %s", call)
	}
}

func TestDownloadSkipsTheSubtitleFreeAttemptWhenThePartialCannotBeRemoved(t *testing.T) {
	if runtime.GOOS != "windows" && os.Geteuid() == 0 {
		t.Skip("root removes files from a read-only directory")
	}
	logPath := installFakeFFmpeg(t, "locked")
	installFakeFFprobe(t)
	sub := filepath.Join(t.TempDir(), "sub.srt")
	if err := os.WriteFile(sub, []byte("<html>not a subtitle</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	if _, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", dir, sub); err == nil {
		t.Fatal("Download succeeded although the subtitled partial could not be removed")
	}
	calls := ffmpegCalls(t, logPath)
	for _, call := range calls {
		if strings.Contains(call, "-progress") && !strings.Contains(call, "1:s") {
			t.Errorf("subtitle-free attempt ran over a subtitled partial it could not remove: %s", call)
		}
	}
	if len(calls) != maxDownloadRetries {
		t.Errorf("ffmpeg ran %d times, want only the %d subtitled attempts", len(calls), maxDownloadRetries)
	}
}

func writeUnreadableSubtitle(t *testing.T) string {
	t.Helper()
	sub := filepath.Join(t.TempDir(), "sub.srt")
	if err := os.WriteFile(sub, []byte("<html>not a subtitle</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	return sub
}

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestDownloadWithoutSubtitleLeavesNothingAtTheFinalPathWhileItRuns(t *testing.T) {
	logPath := installFakeFFmpeg(t, "killed")
	installFakeFFprobe(t)
	dir := t.TempDir()
	t.Setenv("FAKE_FFMPEG_FINAL", filepath.Join(dir, "Movie.mkv"))

	if _, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", dir, writeUnreadableSubtitle(t)); err == nil {
		t.Fatal("Download succeeded although the subtitle-free attempt failed")
	}
	subtitleFreeCall(t, ffmpegCalls(t, logPath))
	if seen, err := os.ReadFile(logPath + ".final"); err == nil {
		t.Errorf("final path held a file while the subtitle-free attempt ran, so a killed run leaves a partial there: %s", seen)
	}
	if names := dirEntries(t, dir); len(names) != 0 {
		t.Errorf("files left after the subtitle-free attempt failed: %q", names)
	}
}

func TestDownloadWithoutSubtitleMovesTheVideoToTheFinalPathAndLeavesNoTemp(t *testing.T) {
	installFakeFFmpeg(t, "")
	dir := t.TempDir()

	out, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", dir, writeUnreadableSubtitle(t))
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if body, err := os.ReadFile(out); err != nil || string(body) != "video" {
		t.Fatalf("output %s = %q, %v; want the video", out, body, err)
	}
	if names := dirEntries(t, dir); len(names) != 1 || names[0] != "Movie.mkv" {
		t.Errorf("output directory = %q, want only Movie.mkv", names)
	}
}

func TestDownloadWithoutSubtitleLeavesASiblingNamedLikeItsTempAlone(t *testing.T) {
	logPath := installFakeFFmpeg(t, "")
	installFakeFFprobe(t)
	dir := t.TempDir()
	sibling := filepath.Join(dir, "lobster-nosub.part.mkv")
	if err := os.WriteFile(sibling, []byte("another video"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", dir, writeUnreadableSubtitle(t))
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if body, _ := os.ReadFile(out); string(body) != "video" {
		t.Errorf("output = %q, want the subtitle-free video alone", body)
	}
	if call := subtitleFreeCall(t, ffmpegCalls(t, logPath)); strings.Contains(call, "-ss ") {
		t.Errorf("subtitle-free attempt resumed an existing file: %s", call)
	}
	if body, err := os.ReadFile(sibling); err != nil || string(body) != "another video" {
		t.Errorf("sibling %s = %q, %v; want it untouched", sibling, body, err)
	}
	if names := dirEntries(t, dir); len(names) != 2 {
		t.Errorf("output directory = %q, want only Movie.mkv and the sibling", names)
	}
}

func TestDownloadSkipsTheSubtitleFreeAttemptWhenItsTempCannotBeCreated(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root creates files in a read-only directory")
	}
	logPath := installFakeFFmpeg(t, "")
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	if _, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", dir, writeUnreadableSubtitle(t)); err == nil {
		t.Fatal("Download succeeded although no temp file could be created")
	}
	if calls := ffmpegCalls(t, logPath); len(calls) != maxDownloadRetries {
		t.Errorf("ffmpeg ran %d times, want only the %d subtitled attempts", len(calls), maxDownloadRetries)
	}
}

func TestDownloadWithoutSubtitleFailsAndRemovesTheTempWhenTheMoveFails(t *testing.T) {
	installFakeFFmpeg(t, "blockfinal")
	dir := t.TempDir()
	t.Setenv("FAKE_FFMPEG_FINAL", filepath.Join(dir, "Movie.mkv"))

	if _, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", dir, writeUnreadableSubtitle(t)); err == nil {
		t.Fatal("Download succeeded although the video could not be moved to the final path")
	}
	if names := dirEntries(t, dir); len(names) != 1 || names[0] != "Movie.mkv" {
		t.Errorf("output directory = %q, want only the directory blocking Movie.mkv", names)
	}
}

func TestDownloadWithoutSubtitleLeavesTheModeOfAFileSwappedInForItsTempAlone(t *testing.T) {
	installFakeFFmpeg(t, "swap")
	sentinel := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(sentinel, []byte("secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sentinel, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_FFMPEG_SENTINEL", sentinel)

	if _, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, "Movie", t.TempDir(), writeUnreadableSubtitle(t)); err != nil {
		t.Fatalf("Download: %v", err)
	}

	info, err := os.Stat(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("file swapped in for the temp has mode %v, want 0700 untouched", info.Mode().Perm())
	}
}

func TestDownloadWithoutSubtitleWorksForATitleNearTheFilenameLimit(t *testing.T) {
	installFakeFFmpeg(t, "")
	dir := t.TempDir()
	title := strings.Repeat("a", 250)

	out, err := Download(&media.Stream{URL: "https://cdn.example/v.m3u8"}, title, dir, writeUnreadableSubtitle(t))
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if body, err := os.ReadFile(out); err != nil || string(body) != "video" {
		t.Fatalf("output %s = %q, %v; want the video", out, body, err)
	}
}

func TestDownloadWithoutSubtitleGivesTheVideoTheSameModeAsAnOrdinaryDownload(t *testing.T) {
	installFakeFFmpeg(t, "")
	dir := t.TempDir()
	stream := &media.Stream{URL: "https://cdn.example/v.m3u8"}

	ordinary, err := Download(stream, "Ordinary", dir, "")
	if err != nil {
		t.Fatalf("ordinary Download: %v", err)
	}
	fallback, err := Download(stream, "Fallback", dir, writeUnreadableSubtitle(t))
	if err != nil {
		t.Fatalf("fallback Download: %v", err)
	}
	want, err := os.Stat(ordinary)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.Stat(fallback)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode().Perm() != want.Mode().Perm() {
		t.Errorf("fallback video mode = %v, want %v like an ordinary download", got.Mode().Perm(), want.Mode().Perm())
	}
}
