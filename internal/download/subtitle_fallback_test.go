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
