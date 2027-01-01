//go:build unix

package download

import (
	"bufio"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"lobster/internal/media"
	"lobster/internal/safefile"
	"lobster/internal/safefile/devfdtest"
)

type realFFmpeg struct {
	path string
	log  string
}

func requireFFmpeg(t *testing.T) realFFmpeg {
	t.Helper()
	real, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	if real, err = filepath.Abs(real); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	if out, err := exec.Command(real, "-h", "encoder=libx264").CombinedOutput(); err != nil || !strings.Contains(string(out), "Encoder libx264") {
		t.Skip("ffmpeg has no libx264")
	}
	if out, _ := exec.Command(real, "-h", "bsf=noise").CombinedOutput(); !strings.Contains(string(out), "-drop ") {
		t.Skip("ffmpeg cannot drop packets by number")
	}
	dir := t.TempDir()
	f := realFFmpeg{path: filepath.Join(dir, "ffmpeg"), log: filepath.Join(dir, "log")}
	t.Setenv("LOGGED_FFMPEG", real)
	t.Setenv("FFMPEG_LOG", f.log)
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$FFMPEG_LOG\"\nexec \"$LOGGED_FFMPEG\" \"$@\"\n"
	if err := os.WriteFile(f.path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f realFFmpeg) run(t *testing.T, args ...string) {
	t.Helper()
	f.runIn(t, "", args...)
}

func (f realFFmpeg) runIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"-v", "error", "-nostdin", "-y"}, args...)
	cmd := exec.Command(f.path, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
	}
}

func (f realFFmpeg) clip(t *testing.T, name string, gop int, extra ...string) string {
	t.Helper()
	return f.clipOf(t, name, "testsrc2=s=160x90:r=25:d=30", "sine=f=440:b=3:d=30", gop, extra...)
}

func (f realFFmpeg) clipOf(t *testing.T, name, video, audio string, gop int, extra ...string) string {
	t.Helper()
	dir := t.TempDir()
	args := []string{"-f", "lavfi", "-i", video, "-f", "lavfi", "-i", audio,
		"-c:v", "libx264", "-preset", "ultrafast", "-bf", "2", "-sc_threshold", "0",
		"-g", strconv.Itoa(gop), "-keyint_min", strconv.Itoa(gop), "-c:a", "aac"}
	// ffmpeg expands a % anywhere in the playlist path it is given when it names HLS segments.
	f.runIn(t, dir, append(append(args, extra...), name)...)
	return filepath.Join(dir, name)
}

// countRuns returns how many logged ffmpeg runs contain text.
func (f realFFmpeg) countRuns(t *testing.T, text string) int {
	t.Helper()
	log, err := os.ReadFile(f.log)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(log), "\n") {
		if strings.Contains(line, text) {
			n++
		}
	}
	return n
}

type seenPacket struct {
	at   float64
	hash string
}

func packetsOf(t *testing.T, path string) map[string][]seenPacket {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-show_packets", "-show_data_hash", "MD5",
		"-show_entries", "packet=stream_index,pts_time,data_hash", "-of", "default=noprint_wrappers=1", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	got := map[string][]seenPacket{}
	var stream string
	var last *seenPacket
	requireHash := func() {
		if last != nil && last.hash == "" {
			t.Fatalf("%s: a packet of stream %s has no hash", path, stream)
		}
	}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		key, value, _ := strings.Cut(sc.Text(), "=")
		switch key {
		case "stream_index":
			requireHash()
			stream = value
			got[stream] = append(got[stream], seenPacket{})
			last = &got[stream][len(got[stream])-1]
		case "pts_time":
			if last.at, err = strconv.ParseFloat(value, 64); err != nil {
				t.Fatalf("%s: %q", path, sc.Text())
			}
		case "data_hash":
			last.hash = value
		}
	}
	requireHash()
	return got
}

func assertSamePlayback(t *testing.T, got, want string) {
	t.Helper()
	g, w := packetsOf(t, got), packetsOf(t, want)
	if len(g) != len(w) || len(w) == 0 {
		t.Fatalf("%d streams, want %d", len(g), len(w))
	}
	shift := g["0"][0].at - w["0"][0].at
	if math.Abs(shift) > 0.1 {
		t.Fatalf("the video starts %.3fs off", shift)
	}
	for s := range w {
		if len(g[s]) != len(w[s]) {
			t.Fatalf("stream %s has %d packets, want the %d of an uninterrupted download", s, len(g[s]), len(w[s]))
		}
		for i := range w[s] {
			if g[s][i].hash != w[s][i].hash {
				t.Fatalf("stream %s packet %d differs from an uninterrupted download", s, i)
			}
			if d := g[s][i].at - w[s][i].at - shift; math.Abs(d) > 0.0025 {
				t.Fatalf("stream %s packet %d plays %.3fs off an uninterrupted download", s, i, d)
			}
		}
	}
}

// resumeFrom downloads src twice, once uninterrupted and once resumed from
// a part that makePart writes, and checks that both play the same packets
// at the same times.
func resumeFrom(t *testing.T, f realFFmpeg, src string, makePart func(part string)) {
	t.Helper()
	dir := t.TempDir()
	whole, resumed := filepath.Join(dir, "Whole.mkv"), filepath.Join(dir, "Film.mkv")
	stream := &media.Stream{URL: src}
	if _, err := runFFmpegDownload(f.path, stream, "Film", "", whole); err != nil {
		t.Fatal(err)
	}
	makePart(resumed + partSuffix)
	if err := os.Remove(f.log); err != nil {
		t.Fatal(err)
	}
	if _, err := runFFmpegDownload(f.path, stream, "Film", "", resumed); err != nil {
		t.Fatal(err)
	}
	assertSamePlayback(t, resumed, whole)
	assertOnly(t, dir, "Film.mkv", "Whole.mkv")
}

// assertResumedIfSeekable checks the runs of the last download of src: only
// a remainder when ffmpeg can seek src, and otherwise a remainder and then
// the whole video. ffmpeg 5.1 writes an empty file for -ss on
// fragmented-MP4 HLS.
func assertResumedIfSeekable(t *testing.T, f realFFmpeg, src string) {
	t.Helper()
	remainders, downloads := f.countRuns(t, "-ss "), f.countRuns(t, "-i "+src+" -c:v copy")
	out, err := exec.Command(f.path, "-v", "error", "-nostdin", "-ss", "10", "-i", src, "-c", "copy", "-f", "framecrc", "-").Output()
	if err != nil {
		t.Fatalf("seeking %s: %v", src, err)
	}
	want := 2
	for _, line := range strings.Split(string(out), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			want = 1
			break
		}
	}
	if remainders != 1 || downloads != want {
		t.Fatalf("%d remainders and %d downloads in all, want 1 and %d", remainders, downloads, want)
	}
}

func cutAt(t *testing.T, f realFFmpeg, src, seconds string) func(string) {
	return func(part string) {
		f.run(t, "-i", src, "-c:v", "copy", "-c:a", "copy", "-t", seconds, "-f", "matroska", part)
	}
}

func TestResumedDownloadPlaysLikeAnUninterruptedOne(t *testing.T) {
	f := requireFFmpeg(t)
	ts := []string{"-hls_time", "4", "-hls_list_size", "0"}
	fmp4 := append([]string{"-hls_segment_type", "fmp4"}, ts...)
	clips := []struct {
		name, src string
	}{
		{"keyframe every second", f.clip(t, "a.mp4", 25)},
		{"keyframes ten seconds apart", f.clip(t, "a.mkv", 250)},
		{"open GOP", f.clip(t, "open.mkv", 125, "-x264-params", "open-gop=1")},
		{"HLS", f.clip(t, "ts.m3u8", 100, ts...)},
		{"fragmented MP4 HLS", f.clip(t, "fmp4.m3u8", 100, fmp4...)},
		{"variable frame rate", f.clip(t, "vfr.mkv", 100, "-vf", "select='not(eq(mod(n,7),3))'")},
		{"no audio", f.clip(t, "silent.mp4", 125, "-an")},
		{"still picture and silence", f.clipOf(t, "still.mp4", "color=black:s=160x90:r=25:d=30", "anullsrc=d=30", 50, "-t", "30")},
	}
	for _, clip := range clips {
		for _, seconds := range []string{"11.9", "20", "23.37"} {
			t.Run(clip.name+" cut at "+seconds, func(t *testing.T) {
				resumeFrom(t, f, clip.src, cutAt(t, f, clip.src, seconds))
				assertResumedIfSeekable(t, f, clip.src)
			})
		}
	}
}

func TestResumedDownloadKeepsAPartWhoseAudioAndVideoEndASegmentApart(t *testing.T) {
	f := requireFFmpeg(t)
	src := f.clip(t, "fmp4.m3u8", 100, "-hls_segment_type", "fmp4", "-hls_time", "4", "-hls_list_size", "0")
	for name, ends := range map[string]struct{ video, audio string }{
		"audio ends first": {"20", "15.5"},
		"video ends first": {"15.5", "20"},
	} {
		t.Run(name, func(t *testing.T) {
			resumeFrom(t, f, src, func(part string) {
				f.run(t, "-i", src, "-c", "copy",
					"-bsf:v", "noise=drop='gt(dts*tb,"+ends.video+")'",
					"-bsf:a", "noise=drop='gt(dts*tb,"+ends.audio+")'", "-f", "matroska", part)
			})
			assertResumedIfSeekable(t, f, src)
		})
	}
}

func TestResumedDownloadReplacesAPacketThePartHoldsCutShort(t *testing.T) {
	f := requireFFmpeg(t)
	src := f.clip(t, "a.ts", 25, "-b:v", "2M")
	resumeFrom(t, f, src, func(part string) {
		whole, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		short := filepath.Join(t.TempDir(), "short.ts")
		if err := os.WriteFile(short, whole[:len(whole)/2/188*188], 0o600); err != nil {
			t.Fatal(err)
		}
		f.run(t, "-i", short, "-c", "copy", "-f", "matroska", part)
	})
	if f.countRuns(t, "-ss ") != 1 || f.countRuns(t, "-i "+src) != 1 {
		t.Fatal("the video was downloaded again from the start")
	}
}

func TestDownloadStartsOverWhenTheRemainderBeginsAfterThePartEnds(t *testing.T) {
	f := requireFFmpeg(t)
	src := f.clip(t, "sparse.ts", 130)
	resumeFrom(t, f, src, cutAt(t, f, src, "20"))
	if f.countRuns(t, "-i "+src) != 2 {
		t.Fatal("want the remainder and then the whole video downloaded")
	}
}

func TestDownloadStartsOverWhenThePartIsOfAnotherVideo(t *testing.T) {
	f := requireFFmpeg(t)
	src := f.clip(t, "a.mp4", 50)
	other := f.clipOf(t, "b.mp4", "testsrc=s=160x90:r=25:d=30", "sine=f=880:d=30", 50)
	resumeFrom(t, f, src, cutAt(t, f, other, "20"))
}

func TestDownloadStartsOverAPartWithASubtitleStream(t *testing.T) {
	f := requireFFmpeg(t)
	dir := t.TempDir()
	captions := filepath.Join(dir, "c.srt")
	if err := os.WriteFile(captions, []byte("1\n00:00:15,000 --> 00:00:19,000\nhello\n\n2\n00:00:25,000 --> 00:00:26,000\nbye\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "subs.mkv")
	f.run(t, "-i", f.clip(t, "a.mkv", 50), "-i", captions, "-c", "copy", src)
	resumeFrom(t, f, src, cutAt(t, f, src, "20"))
	if f.countRuns(t, "-ss ") != 0 {
		t.Fatal("a remainder was downloaded for a part that cannot be joined")
	}
}

func TestDownloadStartsOverWhenTheJoinedPacketsAreNotThePlannedOnes(t *testing.T) {
	tools := installFakeTools(t)
	failFirstAttempt(t)
	t.Setenv("FAKE_JOINED", "8=a 10=b 13=d")
	dir := t.TempDir()

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertContent(t, out, "video")
	if n := len(tools.calls(t)); n != 4 {
		t.Fatalf("ffmpeg ran %d times, want the failed attempt, the remainder, the join and the whole video", n)
	}
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadDoesNotResumeWithAnFFmpegThatCannotDropPackets(t *testing.T) {
	tools := installFakeTools(t)
	failFirstAttempt(t)
	t.Setenv("FAKE_NOISE_HELP", "  -dropamount <int>")
	dir := t.TempDir()

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertContent(t, out, "video")
	calls := tools.calls(t)
	if len(calls) != 2 || argAfter(calls[1], "-ss") != "" {
		t.Fatalf("ffmpeg calls = %q, want the failed attempt and a download from the start", calls)
	}
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadResumeRefusesAJoinedStageSwappedWhileFFmpegRan(t *testing.T) {
	devfdtest.Require(t)
	installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	t.Setenv("FAKE_VICTIM", victim)
	t.Setenv("FAKE_SWAP", filepath.Join(dir, "Film.mkv.join.dpart"))
	t.Setenv("FAKE_JOINED", "8=other")

	if _, err := Download(testStream(), "Film", dir, ""); !errors.Is(err, safefile.ErrChanged) {
		t.Fatalf("Download = %v, want ErrChanged", err)
	}
	assertIntact(t, victim)
}

func TestDownloadDoesNotStartOverWhenFFmpegFailsToJoin(t *testing.T) {
	tools := installFakeTools(t)
	failFirstAttempt(t)
	t.Setenv("FAKE_CONCAT_FAIL", "1")

	if _, err := Download(testStream(), "Film", t.TempDir(), ""); err == nil || !strings.Contains(err.Error(), "ffmpeg concat") {
		t.Fatalf("Download = %v, want the failed join", err)
	}
	calls := tools.calls(t)
	if len(calls) != 5 {
		t.Fatalf("ffmpeg ran %d times, want the failed attempt and two remainders and joins", len(calls))
	}
	for _, call := range calls[1:] {
		if argAfter(call, "-ss") == "" && argAfter(call, "-safe") == "" {
			t.Fatalf("the video was downloaded from the start: %q", call)
		}
	}
}
