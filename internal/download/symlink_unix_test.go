//go:build unix

package download

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"

	"lobster/internal/media"
	"lobster/internal/safefile"
	"lobster/internal/safefile/devfdtest"
)

const guardFakeFFmpeg = `#!/bin/sh
case " $* " in *" -h "*) echo "${FAKE_NOISE_HELP:-  -drop <string>}"; exit ;; esac
printf '%s\n' "$@" >> "$FAKE_ARGS"
printf -- '--\n' >> "$FAKE_ARGS"
for a; do out=$a; done
if [ -n "$FAKE_LS" ]; then ls -a "$FAKE_LS_DIR" >> "$FAKE_LS"; fi
if [ -n "$FAKE_FAIL_ONCE" ] && [ ! -e "$FAKE_FAIL_ONCE" ]; then
	: > "$FAKE_FAIL_ONCE"
	printf half > "$out"
	exit 1
fi
if [ -n "$FAKE_FAIL" ]; then
	printf half > "$out"
	exit 1
fi
if [ -n "$FAKE_SWAP" ]; then
	rm -f "$FAKE_SWAP"
	ln -s "$FAKE_VICTIM" "$FAKE_SWAP"
fi
f1= f2= last=
for a; do f1=$f2; f2=$last; last=$a; done
if [ "$f1 $f2" != "-f matroska" ]; then
	echo "Unable to choose an output format for '$last'" >&2
	exit 1
fi
case " $* " in
*" concat "*)
	if [ -n "$FAKE_CONCAT_FAIL" ]; then exit 1; fi
	list=$(printf '%s\n' "$@" | sed -n '/^-i$/{n;p;}')
	while read -r line; do
		case "$line" in "duration "*) continue ;; esac
		eval "input=${line#file }"
		cat "$input" > /dev/null || exit 1
	done < "$list" || exit 1
	printf merged > "$last"
	if [ -n "$FAKE_KEEP" ]; then cp -p "$list" "$FAKE_KEEP"; fi
	;;
*) printf video > "$last" ;;
esac
`

const guardFakeFFprobe = `#!/bin/sh
for a; do file=$a; done
case " $* " in
*" -show_data_hash "*)
	case "$file" in
	*.rest.dpart) packets="10=b 12=c 13=d" ;;
	*.join.dpart) packets=${FAKE_JOINED:-"8=a 10=b 12=c 13=d"} ;;
	*) packets="8=a 10=b 12=c" ;;
	esac
	echo "index=0|codec_type=video"
	for p in $packets; do echo "stream_index=0|pts_time=${p%=*}|data_hash=MD5:${p#*=}"; done
	first=${packets%% *}
	echo "start_time=${first%=*}"
	exit
	;;
esac
case "$file" in
*.dpart) d=$FAKE_PART_DURATION ;;
*.part) d=$FAKE_QUEUE_DURATION ;;
*) d=$FAKE_DURATION ;;
esac
if [ -n "$d" ]; then echo "$d"; else echo N/A; fi
`

type fakeTools struct {
	args string
}

func installFakeTools(t *testing.T) fakeTools {
	t.Helper()
	bin := t.TempDir()
	for name, script := range map[string]string{"ffmpeg": guardFakeFFmpeg, "ffprobe": guardFakeFFprobe} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	args := filepath.Join(bin, "args")
	t.Setenv("FAKE_ARGS", args)
	t.Setenv("FAKE_SWAP", "")
	t.Setenv("FAKE_FAIL_ONCE", "")
	t.Setenv("FAKE_FAIL", "")
	t.Setenv("FAKE_CONCAT_FAIL", "")
	t.Setenv("FAKE_PART_DURATION", "")
	t.Setenv("FAKE_QUEUE_DURATION", "")
	t.Setenv("FAKE_LS", "")
	t.Setenv("FAKE_LS_DIR", "")
	t.Setenv("FAKE_VICTIM", "")
	t.Setenv("FAKE_KEEP", "")
	t.Setenv("FAKE_JOINED", "")
	t.Setenv("FAKE_NOISE_HELP", "")
	t.Setenv("FAKE_DURATION", "")
	return fakeTools{args: args}
}

func (f fakeTools) calls(t *testing.T) [][]string {
	t.Helper()
	b, err := os.ReadFile(f.args)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for _, call := range strings.Split(string(b), "--\n") {
		if call = strings.TrimSuffix(call, "\n"); call != "" {
			out = append(out, strings.Split(call, "\n"))
		}
	}
	return out
}

func plantVictim(t *testing.T, dir string) string {
	t.Helper()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	return victim
}

func assertIntact(t *testing.T, victim string) {
	t.Helper()
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep me" {
		t.Fatalf("victim = %q, the download wrote through a link", got)
	}
}

func testStream() *media.Stream {
	return &media.Stream{URL: "http://127.0.0.1:9/stream.m3u8"}
}

func outputArg(call []string) string { return call[len(call)-1] }

func argAfter(call []string, flag string) string {
	for i, a := range call {
		if a == flag && i+1 < len(call) {
			return call[i+1]
		}
	}
	return ""
}

func assertContent(t *testing.T, path, want string) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("%s is not a regular file: %v", filepath.Base(path), fi.Mode())
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s = %q, want %q", filepath.Base(path), got, want)
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %o, want %o", filepath.Base(path), got, want)
	}
}

func assertGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s left behind: %v", filepath.Base(path), err)
	}
}

func assertOnly(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("directory holds %v, want %v", got, want)
	}
}

func withUmask(t *testing.T, mask int) {
	t.Helper()
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

func writePartial(t *testing.T, dir string) string {
	t.Helper()
	partial := filepath.Join(dir, "Film.mkv")
	if err := os.WriteFile(partial, []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	return partial
}

// failFirstAttempt makes the first ffmpeg run fail and leave a part whose
// duration can be read, so the next attempt of the same run resumes from it.
func concatQuoted(path string) string { return strings.ReplaceAll(path, `'`, `'\''`) }

func failFirstAttempt(t *testing.T) {
	t.Helper()
	t.Setenv("FAKE_FAIL_ONCE", filepath.Join(t.TempDir(), "failed"))
	t.Setenv("FAKE_PART_DURATION", "12")
}

// writeKeptPart leaves the part an earlier attempt of this run would have
// kept and returns the output path it belongs to.
func writeKeptPart(t *testing.T, dir string) string {
	t.Helper()
	t.Setenv("FAKE_PART_DURATION", "12")
	output := filepath.Join(dir, "Film.mkv")
	if err := os.WriteFile(output+".dpart", []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	return output
}

func writePrivatePartial(t *testing.T, dir string) string {
	t.Helper()
	withUmask(t, 0o022)
	partial := writePartial(t, dir)
	if err := os.Chmod(partial, 0o600); err != nil {
		t.Fatal(err)
	}
	return partial
}

func mustLookPath(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func replaceFFmpeg(t *testing.T, script string) {
	t.Helper()
	if err := os.WriteFile(mustLookPath(t, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadHandsFFmpegTheFileItCreated(t *testing.T) {
	devfdtest.Require(t)
	tools := installFakeTools(t)
	dir := t.TempDir()

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertContent(t, out, "video")
	calls := tools.calls(t)
	if len(calls) != 1 {
		t.Fatalf("ffmpeg ran %d times, want 1", len(calls))
	}
	if last := outputArg(calls[0]); !strings.HasPrefix(last, "/dev/fd/") {
		t.Fatalf("ffmpeg output argument = %q, want a /dev/fd path", last)
	}
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadReplacesASymlinkSwappedInAtTheOutputWhileFFmpegRan(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	t.Setenv("FAKE_SWAP", filepath.Join(dir, "Film.mkv"))
	t.Setenv("FAKE_VICTIM", victim)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertIntact(t, victim)
	assertContent(t, out, "video")
}

func TestDownloadFailsWhenItsPartIsSwappedWhileFFmpegRan(t *testing.T) {
	devfdtest.Require(t)
	tools := installFakeTools(t)
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	previous := writePartial(t, dir)
	t.Setenv("FAKE_SWAP", previous+".dpart")
	t.Setenv("FAKE_VICTIM", victim)

	_, err := Download(testStream(), "Film", dir, "")
	if !errors.Is(err, safefile.ErrChanged) {
		t.Fatalf("Download = %v, want ErrChanged", err)
	}
	assertIntact(t, victim)
	assertPartialKept(t, previous)
	if n := len(tools.calls(t)); n != 1 {
		t.Fatalf("ffmpeg ran %d times, want 1: a refusal was retried", n)
	}
	if target, err := os.Readlink(previous + ".dpart"); err != nil || target != victim {
		t.Fatalf("the link swapped in at .dpart = %q, %v, want it left alone after a refusal", target, err)
	}
}

func TestDownloadRefusesSymlinkAtOutput(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	if err := os.Symlink(victim, filepath.Join(dir, "Film.mkv")); err != nil {
		t.Fatal(err)
	}

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("download succeeded with a symlink at the output path")
	}
	assertIntact(t, victim)
	if n := len(tools.calls(t)); n != 0 {
		t.Fatalf("ffmpeg ran %d times on a symlinked output", n)
	}
}

func TestRunFFmpegDownloadRefusesSymlinkAtOutput(t *testing.T) {
	tools := installFakeTools(t)
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	output := filepath.Join(dir, "Film.mkv")
	if err := os.Symlink(victim, output); err != nil {
		t.Fatal(err)
	}

	_, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output)
	if !errors.Is(err, safefile.ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	assertIntact(t, victim)
	if n := len(tools.calls(t)); n != 0 {
		t.Fatalf("ffmpeg ran %d times on a symlinked output", n)
	}
}

func TestDownloadKeepsHardLinkedOutputIntact(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	if err := os.Link(victim, filepath.Join(dir, "Film.mkv")); err != nil {
		t.Fatal(err)
	}

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertIntact(t, victim)
	assertContent(t, out, "video")
}

func assertPartialKept(t *testing.T, partial string) {
	t.Helper()
	got, err := os.ReadFile(partial)
	if err != nil {
		t.Fatalf("the existing file is gone: %v", err)
	}
	if string(got) != "partial" {
		t.Fatalf("existing file = %q, want the earlier run's bytes", got)
	}
}

func TestDownloadResumeJoinsThePartAnEarlierAttemptKept(t *testing.T) {
	devfdtest.Require(t)
	tools := installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	list := filepath.Join(t.TempDir(), "concat-copy")
	t.Setenv("FAKE_KEEP", list)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertContent(t, out, "merged")
	calls := tools.calls(t)
	if len(calls) != 3 {
		t.Fatalf("ffmpeg ran %d times, want the failed attempt, the remainder and the join", len(calls))
	}
	if got := argAfter(calls[1], "-ss"); got != "10.000" {
		t.Fatalf("-ss = %q, want 10.000", got)
	}
	for _, call := range calls {
		if last := outputArg(call); !strings.HasPrefix(last, "/dev/fd/") {
			t.Fatalf("ffmpeg output argument = %q, want a /dev/fd path", last)
		}
	}
	listed, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(listed), "file '"+concatQuoted(out)+".dpart'\n") {
		t.Fatalf("concat list = %q, want the kept part first", listed)
	}
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadWritesUnderAUmaskThatDropsOwnerWrite(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	withUmask(t, 0o277)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertMode(t, out, 0o400)
}

func TestDownloadResumesUnderAUmaskThatDropsOwnerWrite(t *testing.T) {
	installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	withUmask(t, 0o277)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertMode(t, out, 0o400)
	if err := os.Chmod(out, 0o600); err != nil {
		t.Fatal(err)
	}
	assertContent(t, out, "merged")
}

func TestDownloadResumeRefusesAJoinedStageSwappedBeforeItsRename(t *testing.T) {
	installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	prev := safefile.BeforeCommit
	safefile.BeforeCommit = func(stage, dest string) {
		if !strings.HasSuffix(stage, ".join.dpart") {
			return
		}
		_ = os.Remove(stage)
		if err := os.Symlink(victim, stage); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { safefile.BeforeCommit = prev })

	_, err := Download(testStream(), "Film", dir, "")
	if !errors.Is(err, safefile.ErrChanged) {
		t.Fatalf("Download = %v, want ErrChanged", err)
	}
	assertIntact(t, victim)
	assertContent(t, filepath.Join(dir, "Film.mkv.dpart"), "half")
	assertOnly(t, dir, "Film.mkv.dpart", "Film.mkv.join.dpart", "victim")
}

func failChildPathOnCall(t *testing.T, n int) {
	t.Helper()
	prev := childPath
	calls := 0
	childPath = func(s *safefile.Stage, cmd *exec.Cmd) (string, error) {
		if calls++; calls == n {
			return "", errors.New("injected ChildPath failure")
		}
		return prev(s, cmd)
	}
	t.Cleanup(func() { childPath = prev })
}

func TestDownloadRemovesThePartWhenChildPathFails(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	partial := writePartial(t, dir)
	failChildPathOnCall(t, 1)

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", partial); err == nil {
		t.Fatal("download succeeded with a failing ChildPath")
	}
	assertPartialKept(t, partial)
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadResumeRemovesTheRemainderWhenChildPathFails(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	output := writeKeptPart(t, dir)
	failChildPathOnCall(t, 1)

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err == nil {
		t.Fatal("download succeeded with a failing ChildPath")
	}
	assertPartialKept(t, output+".dpart")
	assertOnly(t, dir, "Film.mkv.dpart")
}

func TestDownloadResumeRemovesTheJoinedStageWhenChildPathFails(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	output := writeKeptPart(t, dir)
	failChildPathOnCall(t, 2)

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err == nil {
		t.Fatal("download succeeded with a failing ChildPath")
	}
	assertPartialKept(t, output+".dpart")
	assertOnly(t, dir, "Film.mkv.dpart")
}

func TestDownloadResumeKeepsConcatListPermissionsUnderAGroupWritableUmask(t *testing.T) {
	installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	kept := filepath.Join(t.TempDir(), "concat-copy")
	t.Setenv("FAKE_KEEP", kept)
	withUmask(t, 0o002)

	if _, err := Download(testStream(), "Film", dir, ""); err != nil {
		t.Fatal(err)
	}
	assertMode(t, kept, 0o600)
}

func TestDownloadResumeRemovesTheRemainderWhenFFmpegCannotStart(t *testing.T) {
	installFakeTools(t)
	replaceFFmpeg(t, "#!/nonexistent/interp\n")
	dir := t.TempDir()
	output := writeKeptPart(t, dir)

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err == nil {
		t.Fatal("download succeeded with an ffmpeg that cannot start")
	}
	assertPartialKept(t, output+".dpart")
	assertOnly(t, dir, "Film.mkv.dpart")
}

func TestRunFFmpegDownloadKeepsAPrivateOutputWhenFFmpegCannotStart(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	output := writePrivatePartial(t, dir)

	_, err := runFFmpegDownload("/nonexistent/ffmpeg", testStream(), "Film", "", output)
	if err == nil {
		t.Fatal("download succeeded with an ffmpeg that cannot start")
	}
	assertPartialKept(t, output)
	assertMode(t, output, 0o600)
	assertOnly(t, dir, "Film.mkv")
}

func TestRunFFmpegDownloadKeepsAPrivateOutputWhenFFmpegFailsMidRun(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_FAIL", "1")
	dir := t.TempDir()
	output := writePrivatePartial(t, dir)

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err == nil {
		t.Fatal("download succeeded though ffmpeg exited non-zero")
	}
	assertPartialKept(t, output)
	assertMode(t, output, 0o600)
	assertOnly(t, dir, "Film.mkv")
}

func TestRunFFmpegDownloadKeepsAPrivateOutputPrivateWhenItHasNoDuration(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	output := writePrivatePartial(t, dir)

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err != nil {
		t.Fatal(err)
	}
	assertContent(t, output, "video")
	assertMode(t, output, 0o600)
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadKeepsAPrivateOutputPrivateWhenALaterAttemptResumes(t *testing.T) {
	installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	output := writePrivatePartial(t, dir)

	if _, err := Download(testStream(), "Film", dir, ""); err != nil {
		t.Fatal(err)
	}
	assertContent(t, output, "merged")
	assertMode(t, output, 0o600)
}

func TestRunFFmpegDownloadKeepsAPlayablePartPrivateWhenFFmpegFailsMidRun(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_FAIL", "1")
	t.Setenv("FAKE_PART_DURATION", "12")
	dir := t.TempDir()
	output := writePrivatePartial(t, dir)

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err == nil {
		t.Fatal("download succeeded though ffmpeg exited non-zero")
	}
	assertPartialKept(t, output)
	assertContent(t, output+".dpart", "half")
	assertMode(t, output+".dpart", 0o600)
}

func TestDownloadLeavesThePreviousOutputWhenEveryAttemptFails(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_FAIL", "1")
	dir := t.TempDir()
	output := writePartial(t, dir)

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("Download succeeded though every ffmpeg run failed")
	}
	assertPartialKept(t, output)
	assertOnly(t, dir, "Film.mkv")
	if n := len(tools.calls(t)); n != maxDownloadRetries {
		t.Fatalf("ffmpeg ran %d times, want %d", n, maxDownloadRetries)
	}
}

func TestDownloadLeavesNoWorkFileWhenEveryAttemptFails(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_FAIL", "1")
	t.Setenv("FAKE_PART_DURATION", "12")
	dir := t.TempDir()
	previous := filepath.Join(dir, "Film.mkv")
	if err := os.WriteFile(previous, []byte("previous"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(previous, 0o640); err != nil {
		t.Fatal(err)
	}

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("Download succeeded though every ffmpeg run failed")
	}
	assertContent(t, previous, "previous")
	assertMode(t, previous, 0o640)
	assertOnly(t, dir, "Film.mkv")
	calls := tools.calls(t)
	if len(calls) != maxDownloadRetries {
		t.Fatalf("ffmpeg ran %d times, want %d", len(calls), maxDownloadRetries)
	}
	if got := argAfter(calls[1], "-ss"); got != "10.000" {
		t.Fatalf("second attempt -ss = %q, want 10.000 from the first attempt's .dpart", got)
	}
}

func TestDownloadRemovesAKilledRunsPartWhenEveryAttemptFails(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_FAIL", "1")
	t.Setenv("FAKE_PART_DURATION", "12")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Film.mkv.dpart"), []byte("left by a killed run"), 0o644); err != nil {
		t.Fatal(err)
	}
	queued := writeQueuePart(t, dir)

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("Download succeeded though every ffmpeg run failed")
	}
	assertContent(t, queued, "queue bytes")
	assertOnly(t, dir, "Film.mkv.part")
}

func TestDownloadResumesFromThePartAFailedAttemptKept(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_FAIL_ONCE", filepath.Join(t.TempDir(), "failed"))
	t.Setenv("FAKE_PART_DURATION", "12")
	list := filepath.Join(t.TempDir(), "concat-copy")
	t.Setenv("FAKE_KEEP", list)
	dir := t.TempDir()

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertContent(t, out, "merged")
	calls := tools.calls(t)
	if len(calls) != 3 {
		t.Fatalf("ffmpeg ran %d times, want the failed run, the remainder and the join", len(calls))
	}
	if got := argAfter(calls[0], "-ss"); got != "" {
		t.Fatalf("first attempt -ss = %q, want none", got)
	}
	if got := argAfter(calls[1], "-ss"); got != "10.000" {
		t.Fatalf("second attempt -ss = %q, want 10.000", got)
	}
	listed, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(listed), "file '"+concatQuoted(out)+".dpart'\n") {
		t.Fatalf("concat list = %q, want the kept .part first", listed)
	}
	assertOnly(t, dir, "Film.mkv")
}

func TestRunFFmpegDownloadResumesFromAPlayablePartAndNotTheOutput(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	t.Setenv("FAKE_PART_DURATION", "12")
	dir := t.TempDir()
	output := writePartial(t, dir)
	if err := os.WriteFile(output+".dpart", []byte("newer partial"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err != nil {
		t.Fatal(err)
	}
	if got := argAfter(tools.calls(t)[0], "-ss"); got != "10.000" {
		t.Fatalf("-ss = %q, want 10.000 from the .dpart", got)
	}
	assertContent(t, output, "merged")
	assertOnly(t, dir, "Film.mkv")
}

func TestRunFFmpegDownloadStartsOverAPartWithNoDuration(t *testing.T) {
	tools := installFakeTools(t)
	dir := t.TempDir()
	output := filepath.Join(dir, "Film.mkv")
	if err := os.WriteFile(output+".dpart", []byte("garbage longer than the video"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err != nil {
		t.Fatal(err)
	}
	if got := argAfter(tools.calls(t)[0], "-ss"); got != "" {
		t.Fatalf("-ss = %q, want none", got)
	}
	assertContent(t, output, "video")
	assertOnly(t, dir, "Film.mkv")
}

func TestRunFFmpegDownloadKeepsThePartWhenTheJoinFails(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_PART_DURATION", "12")
	t.Setenv("FAKE_CONCAT_FAIL", "1")
	dir := t.TempDir()
	output := filepath.Join(dir, "Film.mkv")
	if err := os.WriteFile(output+".dpart", []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err == nil {
		t.Fatal("download succeeded though the join failed")
	}
	assertContent(t, output+".dpart", "kept")
	assertOnly(t, dir, "Film.mkv.dpart")
}

func TestRunFFmpegDownloadReplacesAnUnreadableOutputOnceFFmpegSucceeds(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	output := writePartial(t, dir)

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err != nil {
		t.Fatal(err)
	}
	assertContent(t, output, "video")
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadKeepsEveryStageOfAPrivateOutputPrivate(t *testing.T) {
	installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	writePrivatePartial(t, dir)
	prev := childPath
	var modes []os.FileMode
	childPath = func(s *safefile.Stage, cmd *exec.Cmd) (string, error) {
		fi, err := s.File().Stat()
		if err != nil {
			t.Error(err)
			return prev(s, cmd)
		}
		modes = append(modes, fi.Mode().Perm())
		return prev(s, cmd)
	}
	t.Cleanup(func() { childPath = prev })

	if _, err := Download(testStream(), "Film", dir, ""); err != nil {
		t.Fatal(err)
	}
	if len(modes) != 3 || modes[0] != 0o600 || modes[1] != 0o600 || modes[2] != 0o600 {
		t.Fatalf("stage modes = %o, want the part, the remainder and the join all 600", modes)
	}
}

func TestRunFFmpegDownloadKeepsTheResultNoWiderThanAPrivatePartWithNoOutput(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_PART_DURATION", "12")
	withUmask(t, 0o022)
	dir := t.TempDir()
	output := filepath.Join(dir, "Film.mkv")
	if err := os.WriteFile(output+".dpart", []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := childPath
	var modes []os.FileMode
	childPath = func(s *safefile.Stage, cmd *exec.Cmd) (string, error) {
		fi, err := s.File().Stat()
		if err != nil {
			t.Error(err)
			return prev(s, cmd)
		}
		modes = append(modes, fi.Mode().Perm())
		return prev(s, cmd)
	}
	t.Cleanup(func() { childPath = prev })

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err != nil {
		t.Fatal(err)
	}
	if len(modes) != 2 || modes[0] != 0o600 || modes[1] != 0o600 {
		t.Fatalf("stage modes = %o, want the remainder and the join both 600", modes)
	}
	assertContent(t, output, "merged")
	assertMode(t, output, 0o600)
}

func TestDownloadRemainderFailsBeforeFFmpegWhenItsBaseIsGone(t *testing.T) {
	tools := installFakeTools(t)
	dir := t.TempDir()
	output := filepath.Join(dir, "Film.mkv")

	_, err := downloadRemainder(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output, output+".dpart", false)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want ErrNotExist", err)
	}
	if n := len(tools.calls(t)); n != 0 {
		t.Fatalf("ffmpeg ran %d times without a base to join", n)
	}
	assertOnly(t, dir)
}

func writeQueuePart(t *testing.T, dir string) string {
	t.Helper()
	queued := filepath.Join(dir, "Film.mkv.part")
	if err := os.WriteFile(queued, []byte("queue bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	return queued
}

func TestDownloadDoesNotResumeFromAQueuePartWithADuration(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_QUEUE_DURATION", "30")
	dir := t.TempDir()
	queued := writeQueuePart(t, dir)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	calls := tools.calls(t)
	if len(calls) != 1 || argAfter(calls[0], "-ss") != "" {
		t.Fatalf("ffmpeg calls = %q, want one download from the start", calls)
	}
	assertContent(t, out, "video")
	assertContent(t, queued, "queue bytes")
	assertOnly(t, dir, "Film.mkv", "Film.mkv.part")
}

func TestDownloadLeavesAQueuePartWithNoDurationAlone(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	queued := writeQueuePart(t, dir)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertContent(t, out, "video")
	assertContent(t, queued, "queue bytes")
}

func TestFailedDownloadLeavesAQueuePartAlone(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_FAIL", "1")
	dir := t.TempDir()
	queued := writeQueuePart(t, dir)

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("Download succeeded though every ffmpeg run failed")
	}
	assertContent(t, queued, "queue bytes")
	assertOnly(t, dir, "Film.mkv.part")
}

func TestResumedDownloadHasNoRandomlyNamedFileWhileFFmpegRuns(t *testing.T) {
	installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	listing := filepath.Join(t.TempDir(), "ls")
	t.Setenv("FAKE_LS", listing)
	t.Setenv("FAKE_LS_DIR", dir)

	if _, err := Download(testStream(), "Film", dir, ""); err != nil {
		t.Fatal(err)
	}
	seen, err := os.ReadFile(listing)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range strings.Fields(string(seen)) {
		switch name {
		case ".", "..", "Film.mkv", "Film.mkv.dpart", "Film.mkv.rest.dpart", "Film.mkv.join.dpart", "Film.mkv.concat.txt", "Film.mkv.lock":
		default:
			t.Fatalf("%s existed while ffmpeg ran: a kill there would leave a file no later run reuses", name)
		}
	}
	if !strings.Contains(string(seen), "Film.mkv.rest.dpart") || !strings.Contains(string(seen), "Film.mkv.join.dpart") {
		t.Fatalf("listing = %q, want the fixed remainder and join names", seen)
	}
	assertOnly(t, dir, "Film.mkv")
}

func leaveIntermediates(t *testing.T, output string) {
	t.Helper()
	for _, suffix := range []string{".rest.dpart", ".join.dpart", ".concat.txt"} {
		if err := os.WriteFile(output+suffix, []byte("left by a killed run"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFreshDownloadRemovesIntermediatesAKilledRunLeft(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	leaveIntermediates(t, filepath.Join(dir, "Film.mkv"))

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertContent(t, out, "video")
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadRefusesASymlinkToACompleteVideo(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	complete := filepath.Join(t.TempDir(), "complete.mkv")
	if err := os.WriteFile(complete, make([]byte, 2<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(complete, filepath.Join(dir, "Film.mkv")); err != nil {
		t.Fatal(err)
	}

	if _, err := Download(testStream(), "Film", dir, ""); !errors.Is(err, safefile.ErrNotRegular) {
		t.Fatalf("Download = %v, want ErrNotRegular, not a skip of an existing file", err)
	}
	if n := len(tools.calls(t)); n != 0 {
		t.Fatalf("ffmpeg ran %d times", n)
	}
}

func TestDownloadResumeRefusesARemainderSwappedWhileFFmpegRan(t *testing.T) {
	devfdtest.Require(t)
	tools := installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	t.Setenv("FAKE_SWAP", filepath.Join(dir, "Film.mkv.rest.dpart"))
	t.Setenv("FAKE_VICTIM", victim)

	_, err := Download(testStream(), "Film", dir, "")
	if !errors.Is(err, safefile.ErrChanged) {
		t.Fatalf("Download = %v, want ErrChanged", err)
	}
	if n := len(tools.calls(t)); n != 2 {
		t.Fatalf("ffmpeg ran %d times, want 2: the swapped remainder was joined or the refusal retried", n)
	}
	assertIntact(t, victim)
	assertContent(t, filepath.Join(dir, "Film.mkv.dpart"), "half")
}

func TestDownloadWorksForATitleWhoseWorkingNamesWouldBeTooLong(t *testing.T) {
	tools := installFakeTools(t)
	dir := t.TempDir()
	title := strings.Repeat("a", 246)
	for _, suffix := range []string{".rest.dpart", ".join.dpart", ".concat.txt"} {
		leftover := safefile.WorkName(filepath.Join(dir, title+".mkv"), suffix)
		if err := os.WriteFile(leftover, []byte("left by a killed run"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	out, err := Download(testStream(), title, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(out) != title+".mkv" {
		t.Skipf("the title was shortened to %d bytes before the download", len(filepath.Base(out)))
	}
	assertContent(t, out, "video")
	assertOnly(t, dir, title+".mkv")

	failFirstAttempt(t)
	if _, err := Download(testStream(), title, dir, ""); err != nil {
		t.Fatal(err)
	}
	assertContent(t, out, "merged")
	assertOnly(t, dir, title+".mkv")
	for _, call := range tools.calls(t) {
		if name := filepath.Base(outputArg(call)); len(name) > 255 {
			t.Fatalf("ffmpeg was given a %d-byte name", len(name))
		}
	}
}

func TestDownloadLeavesNoWorkFileForALongTitleWhenEveryAttemptFails(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_FAIL", "1")
	t.Setenv("FAKE_PART_DURATION", "12")
	dir := t.TempDir()
	title := strings.Repeat("a", 246)

	if _, err := Download(testStream(), title, dir, ""); err == nil {
		t.Fatal("Download succeeded though every ffmpeg run failed")
	}
	if safefile.WorkName(filepath.Join(dir, title+".mkv"), ".dpart") == filepath.Join(dir, title+".mkv.dpart") {
		t.Skip("the title was shortened before the download")
	}
	assertOnly(t, dir)
}

func TestDownloadDiscardsWorkFilesAnEarlierRunLeft(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_PART_DURATION", "12")
	dir := t.TempDir()
	for _, suffix := range []string{".dpart", ".rest.dpart", ".join.dpart", ".concat.txt"} {
		if err := os.WriteFile(filepath.Join(dir, "Film.mkv"+suffix), []byte("left by an earlier run"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	calls := tools.calls(t)
	if len(calls) != 1 || argAfter(calls[0], "-ss") != "" {
		t.Fatalf("ffmpeg calls = %q, want one download from the start", calls)
	}
	assertContent(t, out, "video")
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadDoesNotResumeFromAnIncompleteVideoAtTheOutput(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	writePartial(t, dir)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	calls := tools.calls(t)
	if len(calls) != 1 || argAfter(calls[0], "-ss") != "" {
		t.Fatalf("ffmpeg calls = %q, want one download from the start", calls)
	}
	assertContent(t, out, "video")
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadRefusesAWorkFileOfAnEarlierRunThatIsNotItsOwnRegularFile(t *testing.T) {
	for _, suffix := range []string{".dpart", ".rest.dpart", ".join.dpart", ".concat.txt"} {
		for _, kind := range []string{"symlink", "hard link"} {
			tools := installFakeTools(t)
			dir := t.TempDir()
			victim := plantVictim(t, dir)
			name := filepath.Join(dir, "Film.mkv"+suffix)
			want := safefile.ErrNotRegular
			link := os.Symlink
			if kind == "hard link" {
				want, link = safefile.ErrNotOwned, os.Link
			}
			if err := link(victim, name); err != nil {
				t.Fatal(err)
			}
			own := ".dpart"
			if suffix == own {
				own = ".rest.dpart"
			}
			if err := os.WriteFile(filepath.Join(dir, "Film.mkv"+own), []byte("left by an earlier run"), 0o644); err != nil {
				t.Fatal(err)
			}

			if _, err := Download(testStream(), "Film", dir, ""); !errors.Is(err, want) {
				t.Fatalf("%s at %s: Download = %v, want %v", kind, suffix, err, want)
			}
			if n := len(tools.calls(t)); n != 0 {
				t.Fatalf("%s at %s: ffmpeg ran %d times", kind, suffix, n)
			}
			assertIntact(t, victim)
			left := []string{"Film.mkv" + own, "Film.mkv" + suffix, "victim"}
			sort.Strings(left)
			assertOnly(t, dir, left...)
		}
	}
}

func failRenamesUntil(t *testing.T, dir, stageSuffix string, succeedOn int) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root renames inside a read-only directory")
	}
	prev := safefile.BeforeCommit
	commits := 0
	safefile.BeforeCommit = func(stage, dest string) {
		if !strings.HasSuffix(stage, stageSuffix) {
			return
		}
		commits++
		mode := os.FileMode(0o555)
		if commits == succeedOn {
			mode = 0o755
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() {
		safefile.BeforeCommit = prev
		os.Chmod(dir, 0o755)
	})
}

func TestDownloadRetriesOnlyTheRenameOfAFinishedDownload(t *testing.T) {
	tools := installFakeTools(t)
	dir := t.TempDir()
	failRenamesUntil(t, dir, ".dpart", 2)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(tools.calls(t)); n != 1 {
		t.Fatalf("ffmpeg ran %d times, want 1: only the rename is retried", n)
	}
	assertContent(t, out, "video")
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadKeepsAFinishedDownloadWhoseRenameKeepsFailing(t *testing.T) {
	tools := installFakeTools(t)
	dir := t.TempDir()
	failRenamesUntil(t, dir, ".dpart", 0)

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("Download succeeded though no rename did")
	}
	if n := len(tools.calls(t)); n != 1 {
		t.Fatalf("ffmpeg ran %d times, want 1", n)
	}
	assertContent(t, filepath.Join(dir, "Film.mkv.dpart"), "video")
	assertOnly(t, dir, "Film.mkv.dpart", "Film.mkv.lock")
}

func TestDownloadRetriesOnlyTheRenameOfAFinishedJoin(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_FAIL_ONCE", filepath.Join(t.TempDir(), "failed"))
	t.Setenv("FAKE_PART_DURATION", "12")
	dir := t.TempDir()
	failRenamesUntil(t, dir, ".join.dpart", 2)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(tools.calls(t)); n != 3 {
		t.Fatalf("ffmpeg ran %d times, want 3: the failed run, the remainder and one join", n)
	}
	assertContent(t, out, "merged")
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadKeepsAFinishedJoinWhoseRenameKeepsFailing(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_FAIL_ONCE", filepath.Join(t.TempDir(), "failed"))
	t.Setenv("FAKE_PART_DURATION", "12")
	dir := t.TempDir()
	failRenamesUntil(t, dir, ".join.dpart", 0)

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("Download succeeded though no rename did")
	}
	if n := len(tools.calls(t)); n != 3 {
		t.Fatalf("ffmpeg ran %d times, want 3", n)
	}
	assertContent(t, filepath.Join(dir, "Film.mkv.join.dpart"), "merged")
}

func TestDownloadPublishesAFinishedJoinNoWiderThanItsPart(t *testing.T) {
	installFakeTools(t)
	failFirstAttempt(t)
	withUmask(t, 0o022)
	dir := t.TempDir()
	failRenamesUntil(t, dir, ".join.dpart", 2)
	hook := safefile.BeforeCommit
	commits := 0
	safefile.BeforeCommit = func(stage, dest string) {
		if strings.HasSuffix(stage, ".join.dpart") {
			commits++
		}
		if commits == 2 {
			if err := os.Chmod(filepath.Join(dir, "Film.mkv.dpart"), 0o600); err != nil {
				t.Error(err)
			}
		}
		hook(stage, dest)
	}

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertContent(t, out, "merged")
	assertMode(t, out, 0o600)
}

func TestConcatReplacesAJoinedStageLeftAtItsName(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	output := writeKeptPart(t, dir)
	if err := os.WriteFile(output+".join.dpart", []byte("left by an attempt that could not remove it"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err != nil {
		t.Fatal(err)
	}
	assertContent(t, output, "merged")
	assertOnly(t, dir, "Film.mkv")
}

// allowNoNewDescriptorAtCommit makes every Commit of a stage whose name ends
// in stageSuffix, and every later open, fail for want of a descriptor, in a
// directory that still allows removing files. It returns the function that
// lifts the limit.
func allowNoNewDescriptorAtCommit(t *testing.T, stageSuffix string) func() {
	t.Helper()
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	prev := safefile.BeforeCommit
	safefile.BeforeCommit = func(stage, _ string) {
		if !strings.HasSuffix(stage, stageSuffix) {
			return
		}
		none := limit
		none.Cur = 0
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &none); err != nil {
			t.Error(err)
		}
	}
	restore := func() {
		safefile.BeforeCommit = prev
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(restore)
	return restore
}

func TestDownloadKeepsAFinishedDownloadItCouldNotPublishInADirectoryItCanStillRemoveFrom(t *testing.T) {
	tools := installFakeTools(t)
	dir := t.TempDir()
	restore := allowNoNewDescriptorAtCommit(t, "Film.mkv.dpart")

	_, err := Download(testStream(), "Film", dir, "")
	restore()
	if err == nil {
		t.Fatal("Download succeeded though no descriptor could be opened to publish")
	}
	if n := len(tools.calls(t)); n != 1 {
		t.Fatalf("ffmpeg ran %d times, want 1", n)
	}
	assertContent(t, filepath.Join(dir, "Film.mkv.dpart"), "video")
	assertOnly(t, dir, "Film.mkv.dpart")
}

func TestDownloadKeepsAFinishedJoinItCouldNotPublishInADirectoryItCanStillRemoveFrom(t *testing.T) {
	tools := installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	restore := allowNoNewDescriptorAtCommit(t, ".join.dpart")

	_, err := Download(testStream(), "Film", dir, "")
	restore()
	if err == nil {
		t.Fatal("Download succeeded though no descriptor could be opened to publish")
	}
	if n := len(tools.calls(t)); n != 3 {
		t.Fatalf("ffmpeg ran %d times, want 3: the failed attempt, the remainder and one join", n)
	}
	assertContent(t, filepath.Join(dir, "Film.mkv.join.dpart"), "merged")
	assertOnly(t, dir, "Film.mkv.dpart", "Film.mkv.join.dpart")
}

func TestDownloadLeavesWorkFilesAloneWhenTheVideoIsAlreadyComplete(t *testing.T) {
	tools := installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Film.mkv"), make([]byte, 2<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Film.mkv.dpart"), []byte("left by an earlier run"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Download(testStream(), "Film", dir, ""); err != nil {
		t.Fatal(err)
	}
	if n := len(tools.calls(t)); n != 0 {
		t.Fatalf("ffmpeg ran %d times", n)
	}
	assertContent(t, filepath.Join(dir, "Film.mkv.dpart"), "left by an earlier run")
	assertOnly(t, dir, "Film.mkv", "Film.mkv.dpart")
}

func TestConcatUnlinksASymlinkAtItsListNameAndLeavesItsTarget(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	output := writeKeptPart(t, dir)
	if err := os.Symlink(victim, output+".concat.txt"); err != nil {
		t.Fatal(err)
	}

	if _, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err != nil {
		t.Fatal(err)
	}
	assertIntact(t, victim)
	assertContent(t, output, "merged")
	assertOnly(t, dir, "Film.mkv", "victim")
}

func TestRunFFmpegDownloadReportsTheFinishedFileItCouldNotRename(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	output := filepath.Join(dir, "Film.mkv")
	failRenamesUntil(t, dir, ".dpart", 0)

	finished, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output)
	if err == nil || finished == nil {
		t.Fatalf("runFFmpegDownload = %v, %v, want the finished file and an error", finished, err)
	}
	at, err := os.Lstat(output + finished.suffix)
	if err != nil {
		t.Fatal(err)
	}
	if finished.suffix != ".dpart" || !os.SameFile(finished.file, at) {
		t.Fatalf("finished = %+v, want the file at Film.mkv.dpart", finished)
	}
}

func TestRunFFmpegDownloadReportsTheFinishedJoinItCouldNotRename(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	output := writeKeptPart(t, dir)
	failRenamesUntil(t, dir, ".join.dpart", 0)

	finished, err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output)
	if err == nil || finished == nil {
		t.Fatalf("runFFmpegDownload = %v, %v, want the finished join and an error", finished, err)
	}
	at, err := os.Lstat(output + finished.suffix)
	if err != nil {
		t.Fatal(err)
	}
	if finished.suffix != ".join.dpart" || !os.SameFile(finished.file, at) {
		t.Fatalf("finished = %+v, want the file at Film.mkv.join.dpart", finished)
	}
}

func TestPublishFinishedRefusesAnotherFileAtTheWorkingName(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "Film.mkv")
	if err := os.WriteFile(output+".dpart", []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	kept, err := os.Lstat(output + ".dpart")
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, []byte("not the download"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, output+".dpart"); err != nil {
		t.Fatal(err)
	}

	err = publishFinished(output, &unpublished{suffix: ".dpart", file: kept})
	if !errors.Is(err, safefile.ErrChanged) {
		t.Fatalf("publishFinished = %v, want ErrChanged", err)
	}
	assertContent(t, output+".dpart", "not the download")
	assertOnly(t, dir, "Film.mkv.dpart")
}

func TestDownloadGivesARetriedRenameTheModeTheFirstRenameIntended(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	failRenamesUntil(t, dir, "Film.mkv.dpart", 2)
	withUmask(t, 0o277)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertMode(t, out, 0o400)
}

func TestDownloadGivesARetriedRenameOfAJoinTheModeTheFirstRenameIntended(t *testing.T) {
	installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	failRenamesUntil(t, dir, ".join.dpart", 2)
	withUmask(t, 0o277)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertMode(t, out, 0o400)
}

func TestDownloadTreatsAVideoWhoseFinalModeCouldNotBeSetAsDownloaded(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	attempts := 0
	prev := runAttempt
	runAttempt = func(_ string, _ *media.Stream, _, _, outputPath string) (*unpublished, error) {
		attempts++
		for _, name := range []string{outputPath, outputPath + ".dpart"} {
			if err := os.WriteFile(name, []byte("merged"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return nil, fmt.Errorf("concatenating resume parts: publishing concat output: %w", safefile.ErrModeNotFinal)
	}
	t.Cleanup(func() { runAttempt = prev })

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatalf("Download = %v, want the published video reported as downloaded", err)
	}
	if attempts != 1 {
		t.Fatalf("%d attempts, want 1: nothing is left to download or rename", attempts)
	}
	assertContent(t, out, "merged")
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadResumesATitleWithAnApostrophe(t *testing.T) {
	tools := installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	list := filepath.Join(t.TempDir(), "concat-copy")
	t.Setenv("FAKE_KEEP", list)

	out, err := Download(testStream(), "Schindler's List", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(out) != "Schindler's List.mkv" {
		t.Fatalf("output = %q, want the apostrophe kept in the name", out)
	}
	if n := len(tools.calls(t)); n != 3 {
		t.Fatalf("ffmpeg ran %d times, want the failed attempt, the remainder and the join", n)
	}
	listed, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	quoted := filepath.Join(concatQuoted(dir), `Schindler'\''s List.mkv`)
	if want := "file '" + quoted + ".dpart'\nduration 2.000000\nfile '" + quoted + ".rest.dpart'\n"; string(listed) != want {
		t.Fatalf("concat list = %q, want %q", listed, want)
	}
	assertContent(t, out, "merged")
	assertOnly(t, dir, "Schindler's List.mkv")
}

func TestDownloadDoesNotJoinATitleWithALineBreak(t *testing.T) {
	tools := installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	list := filepath.Join(t.TempDir(), "concat-copy")
	t.Setenv("FAKE_KEEP", list)

	_, err := Download(testStream(), "Two\nLines", dir, "")
	if err == nil || !strings.Contains(err.Error(), "cannot be written on one line") {
		t.Fatalf("Download = %v, want the concat list refused", err)
	}
	for _, call := range tools.calls(t) {
		if strings.Contains(strings.Join(call, " "), "concat") {
			t.Fatalf("ffmpeg was given a concat list: %q", call)
		}
	}
	if _, err := os.Lstat(list); !os.IsNotExist(err) {
		t.Fatalf("a concat list was written (%v)", err)
	}
	assertOnly(t, dir)
}

func TestDownloadWithSubtitlesStartsAgainAfterAFailedAttempt(t *testing.T) {
	tools := installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	sub := filepath.Join(t.TempDir(), "en.vtt")
	if err := os.WriteFile(sub, []byte("WEBVTT\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := Download(testStream(), "Film", dir, sub)
	if err != nil {
		t.Fatal(err)
	}
	calls := tools.calls(t)
	if len(calls) != 2 {
		t.Fatalf("ffmpeg ran %d times, want the failed attempt and one whole download: %q", len(calls), calls)
	}
	for _, call := range calls {
		if argAfter(call, "-ss") != "" {
			t.Fatalf("ffmpeg was told to seek, which shifts the video and not the captions: %q", call)
		}
		if indexOfArg(call, sub) < 0 {
			t.Fatalf("ffmpeg was not given the subtitle file: %q", call)
		}
	}
	assertContent(t, out, "video")
	assertOnly(t, dir, "Film.mkv")
}

func TestDownloadResumesUnderAUmaskThatDropsRead(t *testing.T) {
	installFakeTools(t)
	failFirstAttempt(t)
	dir := t.TempDir()
	withUmask(t, 0o444)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	assertMode(t, out, 0o222)
	if err := os.Chmod(out, 0o600); err != nil {
		t.Fatal(err)
	}
	assertContent(t, out, "merged")
	assertOnly(t, dir, "Film.mkv")
}
