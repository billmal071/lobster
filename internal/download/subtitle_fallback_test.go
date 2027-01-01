//go:build unix

package download

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lobster/internal/media"
	"lobster/internal/safefile"
)

const subtitleRejectingFFmpeg = `#!/bin/sh
case " $* " in
*" -h "*) echo "  -drop <string>"; exit ;;
*" -f null "*)
	case "$FAKE_SUBTITLE_CHECK" in
	readable) exit 0 ;;
	killed) kill -9 $$ ;;
	esac
	exit 183 ;;
esac
printf '%s\n' "$@" >> "$FAKE_ARGS"
printf -- '--\n' >> "$FAKE_ARGS"
for last; do :; done
case " $* " in
*" -map 1:s "*)
	if [ -n "$FAKE_SUBTITLED_PART" ]; then printf subtitled > "$last"; fi
	echo "Invalid data found when processing input" >&2
	exit 1 ;;
esac
if [ -n "$FAKE_LS" ]; then ls "$FAKE_LS_DIR" >> "$FAKE_LS"; fi
if [ -n "$FAKE_FAIL" ]; then printf half > "$last"; exit 1; fi
printf video > "$last"
if [ -n "$FAKE_SWAP" ]; then rm -f "$FAKE_SWAP"; ln -s "$FAKE_VICTIM" "$FAKE_SWAP"; fi
`

func installSubtitleRejectingFFmpeg(t *testing.T) fakeTools {
	t.Helper()
	tools := installFakeTools(t)
	t.Setenv("FAKE_SUBTITLED_PART", "")
	t.Setenv("FAKE_SUBTITLE_CHECK", "")
	replaceFFmpeg(t, subtitleRejectingFFmpeg)
	if err := os.WriteFile(tools.args, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return tools
}

func writeUnreadableSubtitle(t *testing.T) string {
	t.Helper()
	sub := filepath.Join(t.TempDir(), "sub.srt")
	if err := os.WriteFile(sub, []byte("<html>not a subtitle</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	return sub
}

func assertOneCallWithoutSubtitleAfterThoseWithIt(t *testing.T, calls [][]string) {
	t.Helper()
	if len(calls) != maxDownloadRetries+1 {
		t.Fatalf("ffmpeg ran %d times, want %d with the subtitle and one without it: %q", len(calls), maxDownloadRetries, calls)
	}
	for i, call := range calls {
		withSubtitle := strings.Contains(strings.Join(call, " "), "-map 1:s")
		if want := i < maxDownloadRetries; withSubtitle != want {
			t.Errorf("call %d carries the subtitle = %v, want %v: %q", i+1, withSubtitle, want, call)
		}
	}
}

func TestDownloadSkipsASubtitleFFmpegCannotRead(t *testing.T) {
	tools := installSubtitleRejectingFFmpeg(t)
	dir := t.TempDir()

	out, err := Download(testStream(), "Film", dir, writeUnreadableSubtitle(t))
	if err != nil {
		t.Fatalf("Download with an unreadable subtitle failed: %v", err)
	}
	assertContent(t, out, "video")
	assertOnly(t, dir, "Film.mkv")
	assertOneCallWithoutSubtitleAfterThoseWithIt(t, tools.calls(t))
}

func TestDownloadKeepsThePreviousOutputWhenTheSubtitleFreeAttemptFailsToo(t *testing.T) {
	tools := installSubtitleRejectingFFmpeg(t)
	t.Setenv("FAKE_FAIL", "1")
	dir := t.TempDir()
	previous := writePartial(t, dir)

	_, err := Download(testStream(), "Film", dir, writeUnreadableSubtitle(t))
	if err == nil {
		t.Fatal("Download succeeded although every ffmpeg run failed")
	}
	if !strings.Contains(err.Error(), "after 4 attempts") {
		t.Errorf("error = %q, want it to count the subtitle-free attempt", err)
	}
	assertOneCallWithoutSubtitleAfterThoseWithIt(t, tools.calls(t))
	assertPartialKept(t, previous)
	assertOnly(t, dir, filepath.Base(previous))
}

func TestDownloadWithoutSubtitleMakesNoExtraAttempt(t *testing.T) {
	tools := installSubtitleRejectingFFmpeg(t)
	t.Setenv("FAKE_FAIL", "1")
	if _, err := Download(testStream(), "Film", t.TempDir(), ""); err == nil {
		t.Fatal("Download succeeded although every ffmpeg run failed")
	}
	if n := len(tools.calls(t)); n != maxDownloadRetries {
		t.Errorf("ffmpeg ran %d times without a subtitle, want %d", n, maxDownloadRetries)
	}
}

func TestSubtitleFreeAttemptPutsNothingAtTheOutputWhileFFmpegRuns(t *testing.T) {
	installSubtitleRejectingFFmpeg(t)
	dir := t.TempDir()
	seen := filepath.Join(t.TempDir(), "seen")
	t.Setenv("FAKE_LS", seen)
	t.Setenv("FAKE_LS_DIR", dir)

	if _, err := Download(testStream(), "Film", dir, writeUnreadableSubtitle(t)); err != nil {
		t.Fatalf("Download: %v", err)
	}
	assertContent(t, seen, "Film.mkv.dpart\nFilm.mkv.lock\n")
}

func TestSubtitleFreeAttemptKeepsASecondDownloadOut(t *testing.T) {
	installSubtitleRejectingFFmpeg(t)
	dir := t.TempDir()
	path := childPath
	t.Cleanup(func() { childPath = path })
	runs := 0
	childPath = func(s *safefile.Stage, cmd *exec.Cmd) (string, error) {
		if runs++; runs == maxDownloadRetries+1 {
			if _, err := Download(testStream(), "Film", dir, ""); !errors.Is(err, safefile.ErrInUse) {
				t.Errorf("second Download during the subtitle-free attempt = %v, want ErrInUse", err)
			}
		}
		return path(s, cmd)
	}

	out, err := Download(testStream(), "Film", dir, writeUnreadableSubtitle(t))
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if runs != maxDownloadRetries+1 {
		t.Fatalf("ffmpeg ran %d times, want %d", runs, maxDownloadRetries+1)
	}
	assertContent(t, out, "video")
}

func TestSubtitleFreeAttemptDoesNotFollowASymlinkSwappedInForItsWorkFile(t *testing.T) {
	installSubtitleRejectingFFmpeg(t)
	dir := t.TempDir()
	victim := plantVictim(t, t.TempDir())
	if err := os.Chmod(victim, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SWAP", filepath.Join(dir, "Film.mkv"+partSuffix))
	t.Setenv("FAKE_VICTIM", victim)

	if _, err := Download(testStream(), "Film", dir, writeUnreadableSubtitle(t)); !errors.Is(err, safefile.ErrChanged) {
		t.Fatalf("Download = %v, want ErrChanged", err)
	}
	assertContent(t, victim, "keep me")
	assertMode(t, victim, 0o700)
	assertGone(t, filepath.Join(dir, "Film.mkv"))
}

func TestDownloadKeepsAFinishedVideoWithItsSubtitleWhenOnlyItsRenameFails(t *testing.T) {
	tools := installFakeTools(t)
	dir := t.TempDir()
	failRenamesUntil(t, dir, partSuffix, 0)

	_, err := Download(testStream(), "Film", dir, writeUnreadableSubtitle(t))
	if err == nil {
		t.Fatal("Download succeeded although the video could not be renamed into place")
	}
	if !strings.Contains(err.Error(), "after 3 attempts") {
		t.Errorf("error = %q, want no subtitle-free attempt counted", err)
	}
	if n := len(tools.calls(t)); n != 1 {
		t.Errorf("ffmpeg ran %d times, want the one that finished the video with its subtitle", n)
	}
	assertContent(t, filepath.Join(dir, "Film.mkv"+partSuffix), "video")
}

func TestDownloadMakesNoSubtitleFreeAttemptAfterARefusal(t *testing.T) {
	tools := installFakeTools(t)
	dir := t.TempDir()
	t.Setenv("FAKE_SWAP", filepath.Join(dir, "Film.mkv"+partSuffix))
	t.Setenv("FAKE_VICTIM", plantVictim(t, t.TempDir()))

	if _, err := Download(testStream(), "Film", dir, writeUnreadableSubtitle(t)); !errors.Is(err, safefile.ErrChanged) {
		t.Fatalf("Download = %v, want ErrChanged", err)
	}
	if n := len(tools.calls(t)); n != 1 {
		t.Errorf("ffmpeg ran %d times, want 1", n)
	}
}

func TestDownloadWithoutSubtitleWorksForATitleNearTheFilenameLimit(t *testing.T) {
	installSubtitleRejectingFFmpeg(t)

	out, err := Download(testStream(), strings.Repeat("a", 250), t.TempDir(), writeUnreadableSubtitle(t))
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	assertContent(t, out, "video")
}

func TestSubtitleFreeVideoGetsTheModeOfAnOrdinaryDownload(t *testing.T) {
	for _, tc := range []struct {
		name  string
		umask int
		want  os.FileMode
	}{{"usual umask", 0o022, 0o644}, {"umask without owner write", 0o222, 0o444}} {
		t.Run(tc.name, func(t *testing.T) {
			installSubtitleRejectingFFmpeg(t)
			dir := t.TempDir()
			sub := writeUnreadableSubtitle(t)
			withUmask(t, tc.umask)

			ordinary, err := Download(testStream(), "Ordinary", dir, "")
			if err != nil {
				t.Fatalf("ordinary Download: %v", err)
			}
			fallback, err := Download(testStream(), "Fallback", dir, sub)
			if err != nil {
				t.Fatalf("fallback Download: %v", err)
			}
			assertContent(t, fallback, "video")
			assertMode(t, ordinary, tc.want)
			assertMode(t, fallback, tc.want)
		})
	}
}

func TestSubtitleFreeAttemptKeepsEveryAudioTrack(t *testing.T) {
	f := requireFFmpeg(t)
	src := filepath.Join(t.TempDir(), "two-audio.mkv")
	f.run(t, "-i", f.clip(t, "a.mkv", 25), "-f", "lavfi", "-i", "sine=f=880:d=30",
		"-map", "0:v", "-map", "0:a", "-map", "1:a", "-c:v", "copy", "-c:a", "aac", src)

	out, err := Download(&media.Stream{URL: src}, "Film", t.TempDir(), writeUnreadableSubtitle(t))
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if got, want := len(packetsOf(t, out)), len(packetsOf(t, src)); got != want {
		t.Errorf("video without its subtitle has %d streams, want the source's %d", got, want)
	}
}

func TestSubtitleFreeAttemptRequiresVideoAndAudioLikeTheSubtitledOnes(t *testing.T) {
	for _, tc := range []struct{ name, drop string }{{"no video", "-vn"}, {"no audio", "-an"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := requireFFmpeg(t)
			src := filepath.Join(t.TempDir(), "src.mkv")
			f.run(t, "-i", f.clip(t, "a.mkv", 25), "-c", "copy", tc.drop, src)
			dir := t.TempDir()

			if _, err := Download(&media.Stream{URL: src}, "Film", dir, writeUnreadableSubtitle(t)); err == nil {
				t.Errorf("Download succeeded from a source with %s", tc.name)
			}
			assertOnly(t, dir)
		})
	}
}

func TestSubtitleFreeAttemptMapsTheStreamsTheSubtitledOnesDo(t *testing.T) {
	tools := installSubtitleRejectingFFmpeg(t)
	if _, err := Download(testStream(), "Film", t.TempDir(), writeUnreadableSubtitle(t)); err != nil {
		t.Fatalf("Download: %v", err)
	}
	calls := tools.calls(t)
	assertOneCallWithoutSubtitleAfterThoseWithIt(t, calls)
	if last := strings.Join(calls[len(calls)-1], " "); !strings.Contains(last, "-map 0:v -map 0:a") {
		t.Errorf("subtitle-free call leaves the choice of streams to ffmpeg: %q", last)
	}
}

func TestDownloadWithoutASubtitleLeavesTheChoiceOfStreamsToFFmpeg(t *testing.T) {
	tools := installFakeTools(t)
	if _, err := Download(testStream(), "Film", t.TempDir(), ""); err != nil {
		t.Fatalf("Download: %v", err)
	}
	calls := tools.calls(t)
	if len(calls) != 1 || indexOfArg(calls[0], "-map") >= 0 {
		t.Errorf("ffmpeg calls = %q, want one without -map", calls)
	}
}

func TestDownloadKeepsAReadableSubtitleWhenTheSourceFails(t *testing.T) {
	f := requireFFmpeg(t)
	src := f.clip(t, "a.mkv", 25)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) <= maxDownloadRetries {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		http.ServeFile(w, r, src)
	}))
	defer srv.Close()
	sub := filepath.Join(t.TempDir(), "sub.srt")
	if err := os.WriteFile(sub, []byte("1\n00:00:01,000 --> 00:00:02,000\nhi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	_, err := Download(&media.Stream{URL: srv.URL + "/a.mkv"}, "Film", dir, sub)
	if err == nil {
		t.Error("Download succeeded without the readable subtitle")
	} else if !strings.Contains(err.Error(), "after 3 attempts") {
		t.Errorf("error = %q, want it to count 3 attempts", err)
	}
	if n := requests.Load(); n != maxDownloadRetries {
		t.Errorf("the source was asked %d times, want %d", n, maxDownloadRetries)
	}
	assertOnly(t, dir)
}

func TestDownloadMakesNoSubtitleFreeAttemptUnlessFFmpegRejectsTheSubtitle(t *testing.T) {
	for _, check := range []string{"readable", "killed"} {
		t.Run(check, func(t *testing.T) {
			tools := installSubtitleRejectingFFmpeg(t)
			t.Setenv("FAKE_SUBTITLE_CHECK", check)
			if _, err := Download(testStream(), "Film", t.TempDir(), writeUnreadableSubtitle(t)); err == nil {
				t.Error("Download dropped a subtitle ffmpeg did not reject")
			}
			if n := len(tools.calls(t)); n != maxDownloadRetries {
				t.Errorf("ffmpeg ran %d times, want %d", n, maxDownloadRetries)
			}
		})
	}
}

func TestDownloadSkipsASubtitleItCannotReach(t *testing.T) {
	f := requireFFmpeg(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	gone := srv.URL + "/sub.srt"
	srv.Close()
	for name, sub := range map[string]string{"url": gone, "file": filepath.Join(t.TempDir(), "gone.srt")} {
		t.Run(name, func(t *testing.T) {
			src := f.clip(t, "a.mkv", 25)
			out, err := Download(&media.Stream{URL: src}, "Film", t.TempDir(), sub)
			if err != nil {
				t.Fatalf("Download: %v", err)
			}
			if got, want := len(packetsOf(t, out)), len(packetsOf(t, src)); got != want {
				t.Errorf("video has %d streams, want the source's %d", got, want)
			}
		})
	}
}

func TestSubtitleFreeAttemptNeverResumes(t *testing.T) {
	tools := installSubtitleRejectingFFmpeg(t)
	t.Setenv("FAKE_SUBTITLED_PART", "1")
	t.Setenv("FAKE_PART_DURATION", "12")

	out, err := Download(testStream(), "Film", t.TempDir(), writeUnreadableSubtitle(t))
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	assertContent(t, out, "video")
	calls := tools.calls(t)
	assertOneCallWithoutSubtitleAfterThoseWithIt(t, calls)
	if call := calls[len(calls)-1]; argAfter(call, "-ss") != "" {
		t.Errorf("subtitle-free attempt resumed: %q", call)
	}
}

func TestDownloadSkipsASubtitleURLThatNeverAnswers(t *testing.T) {
	f := requireFFmpeg(t)
	src := f.clip(t, "a.mkv", 25)
	var requests atomic.Int32
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) <= maxDownloadRetries {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		http.ServeFile(w, r, src)
	}))
	defer source.Close()
	release := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer silent.Close()
	stop := time.AfterFunc(20*time.Second, func() { close(release) })
	defer func() {
		if stop.Stop() {
			close(release)
		}
	}()
	timeout := subtitleCheckTimeout
	t.Cleanup(func() { subtitleCheckTimeout = timeout })
	subtitleCheckTimeout = time.Second

	started := time.Now()
	out, err := Download(&media.Stream{URL: source.URL + "/a.mkv"}, "Film", t.TempDir(), silent.URL+"/sub.srt")
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if took := time.Since(started); took > 15*time.Second {
		t.Errorf("Download took %v, want the subtitle check cut short", took)
	}
	if got, want := len(packetsOf(t, out)), len(packetsOf(t, src)); got != want {
		t.Errorf("video has %d streams, want the source's %d", got, want)
	}
}

func TestSubtitleIsNotUnreadableWhenFFmpegCannotStart(t *testing.T) {
	if subtitleUnreadable(filepath.Join(t.TempDir(), "no-ffmpeg"), writeUnreadableSubtitle(t)) {
		t.Error("the subtitle was blamed for an ffmpeg that could not start")
	}
}
