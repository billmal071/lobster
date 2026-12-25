//go:build unix

package download

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"lobster/internal/media"
	"lobster/internal/safefile"
	"lobster/internal/safefile/devfdtest"
)

const guardFakeFFmpeg = `#!/bin/sh
printf '%s\n' "$@" >> "$FAKE_ARGS"
printf -- '--\n' >> "$FAKE_ARGS"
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
	printf merged > "$last"
	if [ -n "$FAKE_KEEP" ]; then cp -p "$7" "$FAKE_KEEP"; fi
	if [ -n "$FAKE_SWAP_CONCAT" ]; then
		rm -f "$FAKE_SWAP_CONCAT"
		ln -s "$FAKE_VICTIM" "$FAKE_SWAP_CONCAT"
	fi ;;
*) printf video > "$last" ;;
esac
`

const guardFakeFFprobe = `#!/bin/sh
if [ -n "$FAKE_DURATION" ]; then echo "$FAKE_DURATION"; else echo N/A; fi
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
	t.Setenv("FAKE_SWAP_CONCAT", "")
	t.Setenv("FAKE_VICTIM", "")
	t.Setenv("FAKE_KEEP", "")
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

func TestDownloadHandsFFmpegTheFileItCreated(t *testing.T) {
	devfdtest.Require(t)
	tools := installFakeTools(t)
	dir := t.TempDir()

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); string(got) != "video" {
		t.Fatalf("output = %q", got)
	}
	calls := tools.calls(t)
	if len(calls) != 1 {
		t.Fatalf("ffmpeg ran %d times, want 1", len(calls))
	}
	if last := calls[0][len(calls[0])-1]; !strings.HasPrefix(last, "/dev/fd/") {
		t.Fatalf("ffmpeg output argument = %q, want a /dev/fd path", last)
	}
}

func TestDownloadSurvivesSymlinkSwappedInBeforeFFmpegOpens(t *testing.T) {
	devfdtest.Require(t)
	installFakeTools(t)
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	t.Setenv("FAKE_SWAP", filepath.Join(dir, "Film.mkv"))
	t.Setenv("FAKE_VICTIM", victim)

	_, err := Download(testStream(), "Film", dir, "")
	if !errors.Is(err, safefile.ErrChanged) {
		t.Fatalf("Download = %v, want ErrChanged: the video went to a file no longer at the output path", err)
	}
	assertIntact(t, victim)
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

func TestDownloadKeepsHardLinkedOutputIntact(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	if err := os.Link(victim, filepath.Join(dir, "Film.mkv")); err != nil {
		t.Fatal(err)
	}

	if _, err := Download(testStream(), "Film", dir, ""); err != nil {
		t.Fatal(err)
	}
	assertIntact(t, victim)
}

func assertPartialKept(t *testing.T, partial string) {
	t.Helper()
	got, err := os.ReadFile(partial)
	if err != nil {
		t.Fatalf("the existing partial is gone: %v", err)
	}
	if string(got) != "partial" {
		t.Fatalf("partial = %q, want the earlier run's bytes", got)
	}
}

func writePartial(t *testing.T, dir string) string {
	t.Helper()
	partial := filepath.Join(dir, "Film.mkv")
	if err := os.WriteFile(partial, []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	return partial
}

func TestDownloadResumeRefusesSymlinkAtPart(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	partial := writePartial(t, dir)
	if err := os.Symlink(victim, partial+".part"); err != nil {
		t.Fatal(err)
	}

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("resume succeeded through a symlinked .part")
	}
	assertIntact(t, victim)
	assertPartialKept(t, partial)
}

func TestDownloadResumeRefusesSymlinkAtMerged(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	partial := writePartial(t, dir)
	if err := os.Symlink(victim, partial+".merged.mkv"); err != nil {
		t.Fatal(err)
	}

	_, _ = Download(testStream(), "Film", dir, "")
	assertIntact(t, victim)
	assertPartialKept(t, partial)
}

func TestDownloadResumeRefusesSymlinkAtConcatList(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	partial := writePartial(t, dir)
	if err := os.Symlink(victim, partial+".concat.txt"); err != nil {
		t.Fatal(err)
	}

	_, _ = Download(testStream(), "Film", dir, "")
	assertIntact(t, victim)
	assertPartialKept(t, partial)
}

func TestDownloadResumeConcatenatesThroughHandles(t *testing.T) {
	devfdtest.Require(t)
	tools := installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	partial := writePartial(t, dir)

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); string(got) != "merged" {
		t.Fatalf("output = %q, want the concat result", got)
	}
	for _, call := range tools.calls(t) {
		for _, a := range call {
			if a == partial+".part" || a == partial+".merged.mkv" {
				t.Fatalf("ffmpeg was given %q by name: %q", a, call)
			}
		}
	}
	for _, leftover := range []string{".part", ".merged.mkv", ".concat.txt"} {
		if _, err := os.Lstat(partial + leftover); !os.IsNotExist(err) {
			t.Errorf("%s left behind: %v", leftover, err)
		}
	}
}

func TestDownloadWritesUnderAUmaskThatDropsOwnerWrite(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	old := syscall.Umask(0o277)
	t.Cleanup(func() { syscall.Umask(old) })

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(out)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o400 {
		t.Fatalf("mode = %o, want the umask's 0400", got)
	}
}

func TestDownloadResumesUnderAUmaskThatDropsOwnerWrite(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	writePartial(t, dir)
	old := syscall.Umask(0o277)
	t.Cleanup(func() { syscall.Umask(old) })

	out, err := Download(testStream(), "Film", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); string(got) != "merged" {
		t.Fatalf("output = %q, want the concat result", got)
	}
	fi, err := os.Lstat(out)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o400 {
		t.Fatalf("mode = %o, want the umask's 0400", got)
	}
}

func TestDownloadResumeRefusesMergedOutputSwappedWhileFFmpegRan(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	partial := writePartial(t, dir)
	t.Setenv("FAKE_VICTIM", victim)
	t.Setenv("FAKE_SWAP_CONCAT", partial+".merged.mkv")

	_, err := Download(testStream(), "Film", dir, "")
	if !errors.Is(err, safefile.ErrChanged) {
		t.Fatalf("Download = %v, want ErrChanged", err)
	}
	assertIntact(t, victim)
	assertPartialKept(t, partial)
	if _, err := os.Lstat(partial + ".merged.mkv"); !os.IsNotExist(err) {
		t.Fatalf("the swapped-in .merged.mkv was left behind: %v", err)
	}
}

func TestDownloadResumeRefusesMergedOutputSwappedBeforeItsRename(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	writePartial(t, dir)
	prev := beforePublish
	beforePublish = func(name string) {
		_ = os.Remove(name)
		if err := os.Symlink(victim, name); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { beforePublish = prev })

	_, err := Download(testStream(), "Film", dir, "")
	if !errors.Is(err, safefile.ErrChanged) {
		t.Fatalf("Download = %v, want ErrChanged", err)
	}
	assertIntact(t, victim)
}

func failChildPathFor(t *testing.T, suffix string) {
	t.Helper()
	prev := childPath
	childPath = func(cmd *exec.Cmd, f *os.File) (string, func() error, error) {
		if strings.HasSuffix(f.Name(), suffix) {
			return "", nil, errors.New("injected ChildPath failure")
		}
		return prev(cmd, f)
	}
	t.Cleanup(func() { childPath = prev })
}

func TestDownloadRemovesThePartWhenChildPathFails(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	partial := writePartial(t, dir)
	failChildPathFor(t, ".part")

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("Download succeeded with a failing ChildPath")
	}
	if _, err := os.Lstat(partial + ".part"); !os.IsNotExist(err) {
		t.Fatalf(".part left behind: %v", err)
	}
}

func TestDownloadRemovesTheMergedFileWhenChildPathFails(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	partial := writePartial(t, dir)
	failChildPathFor(t, ".merged.mkv")

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("Download succeeded with a failing ChildPath")
	}
	if _, err := os.Lstat(partial + ".merged.mkv"); !os.IsNotExist(err) {
		t.Fatalf(".merged.mkv left behind: %v", err)
	}
}

func TestDownloadResumeKeepsPartialWhenMergedIsCreatedDuringItsOpen(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	partial := writePartial(t, dir)
	merged := partial + ".merged.mkv"
	prev := safefile.BeforeOpen
	safefile.BeforeOpen = func(name string) {
		if name == merged {
			if err := os.WriteFile(name, []byte("planted"), 0o644); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { safefile.BeforeOpen = prev })

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("resume succeeded although .merged.mkv appeared during its exclusive create")
	}
	assertPartialKept(t, partial)
}

func TestDownloadResumeKeepsConcatListPermissionsUnderAGroupWritableUmask(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	dir := t.TempDir()
	kept := filepath.Join(t.TempDir(), "concat-copy")
	t.Setenv("FAKE_KEEP", kept)
	writePartial(t, dir)
	old := syscall.Umask(0o002)
	t.Cleanup(func() { syscall.Umask(old) })

	if _, err := Download(testStream(), "Film", dir, ""); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(kept)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o644 {
		t.Fatalf(".concat.txt mode = %o, want 644", got)
	}
}

func TestDownloadRemovesThePartWhenFFmpegCannotStart(t *testing.T) {
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "30")
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ffmpeg, []byte("#!/nonexistent/interp\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	partial := writePartial(t, dir)

	if _, err := Download(testStream(), "Film", dir, ""); err == nil {
		t.Fatal("download succeeded with an ffmpeg that cannot start")
	}
	if _, err := os.Lstat(partial + ".part"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".part left behind after ffmpeg failed to start: %v", err)
	}
}

func TestRunFFmpegDownloadKeepsTheOldOutputWhenFFmpegCannotStart(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	output := writePartial(t, dir)

	err := runFFmpegDownload("/nonexistent/ffmpeg", testStream(), "Film", "", output)
	if err == nil {
		t.Fatal("download succeeded with an ffmpeg that cannot start")
	}
	assertPartialKept(t, output)
	if _, err := os.Lstat(output + ".part"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".part left behind: %v", err)
	}
}

func TestRunFFmpegDownloadKeepsTheOldOutputWhenFFmpegFailsMidRun(t *testing.T) {
	installFakeTools(t)
	failing := "#!/bin/sh\nfor a; do last=$a; done\nprintf half > \"$last\"\nexit 1\n"
	if err := os.WriteFile(mustLookPath(t, "ffmpeg"), []byte(failing), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	output := writePartial(t, dir)

	if err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err == nil {
		t.Fatal("download succeeded though ffmpeg exited non-zero")
	}
	assertPartialKept(t, output)
	if _, err := os.Lstat(output + ".part"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".part left behind: %v", err)
	}
}

func TestRunFFmpegDownloadReplacesAnUnreadableOutputOnceFFmpegSucceeds(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	output := writePartial(t, dir)

	if err := runFFmpegDownload(mustLookPath(t, "ffmpeg"), testStream(), "Film", "", output); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(output); string(got) != "video" {
		t.Fatalf("output = %q, want the new download", got)
	}
	if _, err := os.Lstat(output + ".part"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".part left behind: %v", err)
	}
}

func mustLookPath(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
