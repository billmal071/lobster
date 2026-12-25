//go:build unix

package safefile

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"lobster/internal/safefile/devfdtest"
)

func TestOpenAppendRefusesHardLinkedFile(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	path := filepath.Join(dir, "out.mkv.part")
	if err := os.Link(victim, path); err != nil {
		t.Fatal(err)
	}

	f, err := OpenAppend(path)
	if err == nil {
		f.WriteString("x")
		f.Close()
	}
	if !errors.Is(err, ErrLinked) {
		t.Fatalf("err = %v, want ErrLinked", err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
}

func TestChildPathHandsTheOpenFileToTheChild(t *testing.T) {
	devfdtest.Require(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "out.mkv")
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	cmd := exec.Command("/bin/sh", "-c", `printf video > "$1"`, "sh")
	path2, _, err := ChildPath(cmd, f)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Args = append(cmd.Args, path2)

	moved := filepath.Join(dir, "moved.mkv")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, "planted after create")

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if got := readFile(t, moved); got != "video" {
		t.Fatalf("created file = %q, want the child's output", got)
	}
	if got := readFile(t, path); got != "planted after create" {
		t.Fatalf("file now at the name = %q, the child wrote by name", got)
	}
}

func TestOpenAppendDoesNotBlockOnFIFOPlantedAfterCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.mkv.part")
	staged := filepath.Join(dir, "staged")
	writeFile(t, staged, "abc")
	if err := os.Rename(staged, path); err != nil {
		t.Fatal(err)
	}
	withHook(t, func(name string) {
		if err := os.Rename(name, filepath.Join(dir, "moved")); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(name, 0o666); err != nil {
			t.Fatal(err)
		}
	})

	done := make(chan error, 1)
	go func() {
		f, err := OpenAppend(path)
		if err == nil {
			f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("OpenAppend opened a FIFO")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OpenAppend blocked opening a FIFO with no reader")
	}
}

func withUmask(t *testing.T, mask int) {
	t.Helper()
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

func runChild(t *testing.T, f *os.File) (finish func() error) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", `printf video > "$1"`, "sh")
	arg, finish, err := ChildPath(cmd, f)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Args = append(cmd.Args, arg)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	return finish
}

func TestChildPathLetsTheChildWriteUnderAUmaskThatDropsOwnerWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mkv")
	withUmask(t, 0o277)
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	finish := runChild(t, f)
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o400 {
		t.Fatalf("mode after finish = %o, want the umask's 0400", got)
	}
	if got := readFile(t, path); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestChildPathFinishRefusesANameReplacedWhileTheChildRan(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.mkv")
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	finish := runChild(t, f)
	if err := os.Rename(path, filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, "planted")
	if err := finish(); !errors.Is(err, ErrChanged) {
		t.Fatalf("finish = %v, want ErrChanged", err)
	}
}

func TestChildPathFallsBackToTheNameWithoutDevFD(t *testing.T) {
	prev := devFD
	devFD = filepath.Join(t.TempDir(), "no-dev-fd")
	t.Cleanup(func() { devFD = prev })

	path := filepath.Join(t.TempDir(), "out.mkv")
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	cmd := exec.Command("/bin/sh", "-c", `printf video > "$1"`, "sh")
	arg, finish, err := ChildPath(cmd, f)
	if err != nil {
		t.Fatal(err)
	}
	if arg != path {
		t.Fatalf("path = %q, want the file's name %q", arg, path)
	}
	cmd.Args = append(cmd.Args, arg)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestChildPathFinishRefusesANameRemovedWhileTheChildRan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mkv")
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	finish := runChild(t, f)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := finish(); !errors.Is(err, ErrChanged) {
		t.Fatalf("finish = %v, want ErrChanged", err)
	}
}

func TestChildPathFallsBackWhenDevFDDoesNotNameTheFile(t *testing.T) {
	prev := devFD
	devFD = t.TempDir()
	t.Cleanup(func() { devFD = prev })

	path := filepath.Join(t.TempDir(), "out.mkv")
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	cmd := exec.Command("/bin/sh", "-c", `printf video > "$1"`, "sh")
	arg, _, err := ChildPath(cmd, f)
	if err != nil {
		t.Fatal(err)
	}
	if arg != path {
		t.Fatalf("path = %q, want the file's name %q when %s/N does not name the file", arg, path, devFD)
	}
	if len(cmd.ExtraFiles) != 0 {
		t.Fatalf("ExtraFiles = %d, want none on the fallback", len(cmd.ExtraFiles))
	}
}

func TestCreateKeepsTheRestrictiveModeOfTheFileItReplaces(t *testing.T) {
	withUmask(t, 0o022)
	path := filepath.Join(t.TempDir(), "out.mkv.part")
	writeFile(t, path, "old")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	f, err := Create(path, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %o, want 600", got)
	}
}

func TestCreateOfAMissingFileUsesTheRequestedModeUnderTheUmask(t *testing.T) {
	withUmask(t, 0o022)
	path := filepath.Join(t.TempDir(), "out.mkv.part")

	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o644 {
		t.Fatalf("mode = %o, want 644", got)
	}
}

func stubGroups(t *testing.T, oldSize int64, oldGid uint32, chown func(*os.File, uint32) error) {
	t.Helper()
	realGroup, realChown := groupOf, chownGroup
	groupOf = func(fi os.FileInfo) (uint32, bool) {
		g, ok := realGroup(fi)
		if fi.Size() == oldSize {
			return oldGid, true
		}
		return g, ok
	}
	chownGroup = chown
	t.Cleanup(func() { groupOf, chownGroup = realGroup, realChown })
}

func replaceWithGroupBits(t *testing.T) (string, os.FileInfo) {
	t.Helper()
	withUmask(t, 0)
	path := filepath.Join(t.TempDir(), "out.mkv.part")
	writeFile(t, path, "old data")
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, fi
}

func TestCreateSkipsTheChownWhenTheReplacementHasTheSameGroup(t *testing.T) {
	path, _ := replaceWithGroupBits(t)
	realChown := chownGroup
	chowns := 0
	chownGroup = func(f *os.File, gid uint32) error { chowns++; return realChown(f, gid) }
	t.Cleanup(func() { chownGroup = realChown })
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if chowns != 0 {
		t.Fatalf("chown called %d times, want 0 when the group matches", chowns)
	}
	fi, _ := os.Stat(path)
	if got := fi.Mode().Perm(); got != 0o640 {
		t.Fatalf("mode = %o, want 640", got)
	}
}

func TestCreateHasNoGroupBitsWhenTheChownRuns(t *testing.T) {
	path, old := replaceWithGroupBits(t)
	want, _ := groupOf(old)
	var seen os.FileMode
	stubGroups(t, old.Size(), want+1, func(f *os.File, gid uint32) error {
		fi, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		seen = fi.Mode().Perm()
		return nil
	})
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if seen&0o070 != 0 {
		t.Fatalf("mode at chown = %o, want no group bits", seen)
	}
}

func TestCreateKeepsNoGroupBitsTheUmaskStrips(t *testing.T) {
	path, _ := replaceWithGroupBits(t)
	withUmask(t, 0o077)
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	fi, _ := os.Stat(path)
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %o, want 600 under umask 077", got)
	}
}

func TestCreateRestoresTheOldGroupWhenTheReplacementGotAnother(t *testing.T) {
	path, old := replaceWithGroupBits(t)
	want, _ := groupOf(old)
	var chowned []uint32
	stubGroups(t, old.Size(), want+1, func(f *os.File, gid uint32) error {
		chowned = append(chowned, gid)
		return nil
	})
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if len(chowned) != 1 || chowned[0] != want+1 {
		t.Fatalf("chown calls = %v, want [%d]", chowned, want+1)
	}
	fi, _ := os.Stat(path)
	if got := fi.Mode().Perm(); got != 0o640 {
		t.Fatalf("mode = %o, want 640 when the group was restored", got)
	}
}

func TestCreateDropsGroupBitsWhenTheOldGroupCannotBeRestored(t *testing.T) {
	path, old := replaceWithGroupBits(t)
	want, _ := groupOf(old)
	stubGroups(t, old.Size(), want+1, func(*os.File, uint32) error { return syscall.EPERM })
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	fi, _ := os.Stat(path)
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %o, want 600", got)
	}
}
