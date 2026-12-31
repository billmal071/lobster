//go:build unix

package safefile

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"lobster/internal/safefile/devfdtest"
)

func withUmask(t *testing.T, mask int) {
	t.Helper()
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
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

func stageMode(t *testing.T, s *Stage) os.FileMode {
	t.Helper()
	fi, err := s.File().Stat()
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func stubOwner(t *testing.T, change func(fi os.FileInfo, o *owner)) {
	t.Helper()
	real := ownerOf
	ownerOf = func(fi os.FileInfo) owner {
		o := real(fi)
		change(fi, &o)
		return o
	}
	t.Cleanup(func() { ownerOf = real })
}

func childWrites(t *testing.T, s *Stage) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", `printf video > "$1"`, "sh")
	arg, err := s.ChildPath(cmd)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Args = append(cmd.Args, arg)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	return arg
}

func recordCreates(t *testing.T) *[]os.FileMode {
	t.Helper()
	var modes []os.FileMode
	real := openNew
	openNew = func(name string, mode os.FileMode) (*os.File, error) {
		f, err := real(name, mode)
		if err == nil {
			fi, statErr := f.Stat()
			if statErr != nil {
				t.Fatal(statErr)
			}
			modes = append(modes, fi.Mode().Perm())
		}
		return f, err
	}
	t.Cleanup(func() { openNew = real })
	return &modes
}

func TestBeginRefusesFIFO(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	if err := syscall.Mkfifo(dest, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := Begin(dest, 0o666); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	assertOnly(t, dir, "out.mkv")
}

func TestBeginKeepsAPrivateDestinationPrivate(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o600)

	creates := recordCreates(t)
	s := begin(t, dest, "video")
	if len(*creates) != 1 || (*creates)[0] != 0o600 {
		t.Fatalf("modes at creation = %o, want one file created 600", *creates)
	}
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o600)
}

func TestBeginOfAMissingDestinationUsesTheRequestedModeUnderTheUmask(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	s := begin(t, dest, "video")
	assertOnly(t, dir, filepath.Base(s.File().Name()))
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o644)
}

func groupReadableDest(t *testing.T) string {
	t.Helper()
	withUmask(t, 0)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old data")
	chmod(t, dest, 0o640)
	return dest
}

func TestBeginKeepsGroupBitsWhenTheGroupIsTheDestinations(t *testing.T) {
	dest := groupReadableDest(t)
	s := begin(t, dest, "video")
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o640)
}

func TestBeginDropsGroupBitsBeforeTheFirstWriteWhenTheGroupDiffers(t *testing.T) {
	dest := groupReadableDest(t)
	stubOwner(t, func(fi os.FileInfo, o *owner) {
		if fi.Size() == int64(len("old data")) {
			o.gid++
		}
	})
	creates := recordCreates(t)
	dir := filepath.Dir(dest)
	s, err := Begin(dest, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if len(*creates) != 2 || (*creates)[1] != 0o600 {
		t.Fatalf("modes at creation = %o, want a second file created 600", *creates)
	}
	assertOnly(t, dir, filepath.Base(s.File().Name()), "out.mkv")
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o600)
}

func TestResumeCreatesAPartWithoutGroupBitsWhenTheGroupDiffers(t *testing.T) {
	dest := groupReadableDest(t)
	stubOwner(t, func(fi os.FileInfo, o *owner) {
		if fi.Size() == int64(len("old data")) {
			o.gid++
		}
	})
	creates := recordCreates(t)
	s, _ := resume(t, dest)
	if len(*creates) != 2 || (*creates)[1] != 0o600 {
		t.Fatalf("modes at creation = %o, want a second file created 600", *creates)
	}
	if got := stageMode(t, s); got != 0o600 {
		t.Fatalf(".part mode = %o, want 600", got)
	}
}

func TestResumeDropsGroupBitsFromAKeptPartWhenTheGroupDiffers(t *testing.T) {
	dest := groupReadableDest(t)
	writeFile(t, dest+".part", "abc")
	chmod(t, dest+".part", 0o640)
	stubOwner(t, func(fi os.FileInfo, o *owner) {
		if fi.Size() == int64(len("old data")) {
			o.gid++
		}
	})
	s, size := resume(t, dest)
	if size != 3 {
		t.Fatalf("size = %d, want the kept part", size)
	}
	if got := stageMode(t, s); got != 0o600 {
		t.Fatalf(".part mode = %o, want 600", got)
	}
}

func TestCommitNarrowsToADestinationMadePrivateDuringTheWrite(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	s := begin(t, dest, "video")
	chmod(t, dest, 0o600)
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o600)
}

func TestCommitDoesNotWidenToADestinationOpenedUpDuringTheWrite(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o600)
	s := begin(t, dest, "video")
	chmod(t, dest, 0o666)
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o600)
}

func TestCommitRefusesAStageSwappedAtItsName(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	s := begin(t, dest, "video")
	name := s.File().Name()
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, victim, name)

	if err := s.Commit(); !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	if got := readFile(t, dest); got != "old" {
		t.Fatalf("destination = %q, want it untouched", got)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
	assertOnly(t, dir, filepath.Base(name), "out.mkv", "victim")
}

func TestCommitRefusesAStageRemovedFromItsName(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	s := begin(t, dest, "video")
	if err := os.Remove(s.File().Name()); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(); !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
}

func TestChildPathHandsTheOpenFileToTheChild(t *testing.T) {
	devfdtest.Require(t)
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	s, err := Begin(dest, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()

	cmd := exec.Command("/bin/sh", "-c", `printf video > "$1"`, "sh")
	arg, err := s.ChildPath(cmd)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Args = append(cmd.Args, arg)

	name := s.File().Name()
	moved := filepath.Join(dir, "moved.mkv")
	if err := os.Rename(name, moved); err != nil {
		t.Fatal(err)
	}
	writeFile(t, name, "planted after create")

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if got := readFile(t, moved); got != "video" {
		t.Fatalf("stage file = %q, want the child's output", got)
	}
	if got := readFile(t, name); got != "planted after create" {
		t.Fatalf("file now at the name = %q, the child wrote by name", got)
	}
}

func TestChildPathLetsTheChildWriteUnderAUmaskThatDropsOwnerWrite(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	withUmask(t, 0o277)
	s, err := Begin(dest, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()

	childWrites(t, s)
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o400)
	chmod(t, dest, 0o600)
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestKeepLeavesThePartOwnerReadWriteUnderAUmaskThatDropsThem(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	withUmask(t, 0o277)
	s, _, err := Resume(dest, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	childWrites(t, s)
	if err := s.Keep(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest+".part", 0o600)
}

func TestChildPathFallsBackToTheNameWithoutDevFD(t *testing.T) {
	prev := devFD
	devFD = filepath.Join(t.TempDir(), "no-dev-fd")
	t.Cleanup(func() { devFD = prev })

	dest := filepath.Join(t.TempDir(), "out.mkv")
	s, err := Begin(dest, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()

	if arg := childWrites(t, s); arg != s.File().Name() {
		t.Fatalf("path = %q, want the stage's name %q", arg, s.File().Name())
	}
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestChildPathFallsBackWhenDevFDDoesNotNameTheFile(t *testing.T) {
	prev := devFD
	devFD = t.TempDir()
	t.Cleanup(func() { devFD = prev })
	for n := 0; n < 256; n++ {
		writeFile(t, filepath.Join(devFD, strconv.Itoa(n)), "another file")
	}

	s, err := Begin(filepath.Join(t.TempDir(), "out.mkv"), 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()

	cmd := exec.Command("/bin/sh", "-c", `printf video > "$1"`, "sh")
	arg, err := s.ChildPath(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if arg != s.File().Name() {
		t.Fatalf("path = %q, want the stage's name when %s/N does not name the file", arg, devFD)
	}
	if len(cmd.ExtraFiles) != 0 {
		t.Fatalf("ExtraFiles = %d, want none on the fallback", len(cmd.ExtraFiles))
	}
}

func TestOpenReadsAFileReportedAsAnotherUsers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seg_00000.ts")
	writeFile(t, path, "segment")
	stubOwner(t, func(_ os.FileInfo, o *owner) { o.uid++ })
	f, err := Open(path)
	if err != nil {
		t.Fatalf("Open = %v, want the file: a read needs no owner check", err)
	}
	f.Close()
}

func TestOpenDoesNotBlockOnFIFOPlantedAfterCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seg_00000.ts")
	writeFile(t, path, "abc")
	withBeforeOpen(t, func(name string) {
		if err := os.Rename(name, filepath.Join(dir, "moved")); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(name, 0o666); err != nil {
			t.Fatal(err)
		}
	})

	done := make(chan error, 1)
	go func() {
		f, err := Open(path)
		if err == nil {
			f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Open opened a FIFO")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Open blocked opening a FIFO with no writer")
	}
}

func TestResumeRestartsAPartOwnedByAnotherUser(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest+".part", "theirs")
	stubOwner(t, func(fi os.FileInfo, o *owner) {
		if fi.Size() == int64(len("theirs")) {
			o.uid++
		}
	})
	if _, size := resume(t, dest); size != 0 {
		t.Fatalf("size = %d, want a fresh start", size)
	}
}

func TestResumeReplacesAFIFOAtPart(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	if err := syscall.Mkfifo(dest+".part", 0o666); err != nil {
		t.Fatal(err)
	}
	s, _ := resume(t, dest)
	fi, err := os.Lstat(s.File().Name())
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf(".part is not a regular file: %v", err)
	}
}

func TestResumeNarrowsAPartWiderThanTheDestination(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o600)
	writeFile(t, dest+".part", "abc")

	s, size := resume(t, dest)
	if size != 3 {
		t.Fatalf("size = %d, want 3", size)
	}
	if got := stageMode(t, s); got != 0o600 {
		t.Fatalf(".part mode = %o, want 600", got)
	}
}

func TestResumeNarrowsAPartWiderThanTheRequestedMode(t *testing.T) {
	withUmask(t, 0)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest+".part", "abc")
	chmod(t, dest+".part", 0o666)

	s, _, err := Resume(dest, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Keep()
	if got := stageMode(t, s); got != 0o644 {
		t.Fatalf(".part mode = %o, want 644", got)
	}
}

func TestKeepAfterACommitThatNarrowedTheModeDoesNothing(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	s := begin(t, dest, "video")
	chmod(t, dest, 0o600)
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.Keep(); err != nil {
		t.Fatalf("Keep after Commit = %v", err)
	}
}

func TestAKeptPartOfAReadOnlyDestinationStaysResumable(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o444)

	first, _ := resume(t, dest)
	if got := stageMode(t, first); got != 0o644 {
		t.Fatalf(".part mode while open = %o, want 644 so a killed run can resume it", got)
	}
	first.File().WriteString("abc")
	if err := first.Keep(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest+".part", 0o644)

	second, size := resume(t, dest)
	if size != 3 {
		t.Fatalf("size = %d, want the kept 3 bytes", size)
	}
	second.File().WriteString("def")
	if err := second.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o444)
	if got := readFile(t, dest); got != "abcdef" {
		t.Fatalf("content = %q", got)
	}
}

func TestAPartWhoseRenameFailedStaysResumable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root renames inside a read-only directory")
	}
	withUmask(t, 0o022)
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o444)
	s, _ := resume(t, dest)
	s.File().WriteString("finished")
	chmod(t, dir, 0o555)
	err := s.Commit()
	chmod(t, dir, 0o755)
	if err == nil {
		t.Fatal("Commit succeeded in a read-only directory")
	}
	if got := readFile(t, dest); got != "old" {
		t.Fatalf("destination = %q, want it untouched", got)
	}
	assertMode(t, dest+".part", 0o644)
	if _, size := resume(t, dest); size != int64(len("finished")) {
		t.Fatalf("size = %d, want the finished download", size)
	}
}

func TestCommitLeavesWhatWasSwappedInAtThePartName(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	s, _ := resume(t, dest)
	if err := os.Remove(dest + ".part"); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, victim, dest+".part")
	if err := s.Commit(); !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
	assertOnly(t, dir, "out.mkv.part", "victim")
}

func TestBeginAtNarrowsLikeBegin(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o600)
	s, err := BeginAt(dest, ".join", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if got := stageMode(t, s); got != 0o600 {
		t.Fatalf("stage mode = %o, want 600", got)
	}
}

func TestAPartKeptAfterAFailedRenameKeepsTheNarrowingOfItsCommit(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root renames inside a read-only directory")
	}
	withUmask(t, 0o022)
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	s, _ := resume(t, dest)
	s.File().WriteString("finished")
	chmod(t, dest, 0o600)
	chmod(t, dir, 0o555)
	err := s.Commit()
	chmod(t, dir, 0o755)
	if err == nil {
		t.Fatal("Commit succeeded in a read-only directory")
	}
	assertMode(t, dest+".part", 0o600)
}

func TestAFailedRenameDoesNotChangeTheModeOfAFileSwappedInAtThePartName(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root renames inside a read-only directory")
	}
	withUmask(t, 0o022)
	dir := t.TempDir()
	other := filepath.Join(t.TempDir(), "other")
	writeFile(t, other, "another file")
	chmod(t, other, 0o400)
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o444)
	s, _ := resume(t, dest)
	prev := BeforeCommit
	BeforeCommit = func(stage, _ string) {}
	t.Cleanup(func() { BeforeCommit = prev })
	realRename := renameFile
	renameFile = func(from, to string) error {
		if err := os.Remove(from); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(other, from); err != nil {
			t.Fatal(err)
		}
		return errors.New("injected rename failure")
	}
	t.Cleanup(func() { renameFile = realRename })

	if err := s.Commit(); err == nil {
		t.Fatal("Commit succeeded with a failing rename")
	}
	assertMode(t, other, 0o400)
}

func TestBeginAtStageGetsNoOwnerBitsItsDestinationLacks(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o444)
	s, err := BeginAt(dest, ".join", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if got := stageMode(t, s); got != 0o444 {
		t.Fatalf("stage mode = %o, want 444: only a resumable stage stays owner-writable", got)
	}
}

func commitWithNameSwappedDuringRename(t *testing.T, swap func(name string) error) {
	t.Helper()
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o444)
	s, _ := resume(t, dest)
	failed := errors.New("injected rename failure")
	var swapErr error
	realRename := renameFile
	renameFile = func(from, _ string) error {
		if swapErr = os.Remove(from); swapErr == nil {
			swapErr = swap(from)
		}
		return failed
	}
	t.Cleanup(func() { renameFile = realRename })

	done := make(chan error, 1)
	go func() { done <- s.Commit() }()
	select {
	case err := <-done:
		if swapErr != nil {
			t.Fatal(swapErr)
		}
		if !errors.Is(err, failed) {
			t.Fatalf("Commit = %v, want the rename failure", err)
		}
	case <-time.After(5 * time.Second):
		if w, err := os.OpenFile(dest+".part", os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
		<-done
		t.Fatal("Commit blocked opening what was swapped in at the stage name")
	}
}

func makeFIFO(t *testing.T) string {
	t.Helper()
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o666); err != nil {
		t.Fatal(err)
	}
	return fifo
}

func TestAFailedRenameDoesNotBlockOnAFIFOSwappedInAtThePartName(t *testing.T) {
	fifo := makeFIFO(t)
	commitWithNameSwappedDuringRename(t, func(name string) error { return os.Rename(fifo, name) })
}

func TestAFailedRenameDoesNotFollowASymlinkSwappedInAtThePartName(t *testing.T) {
	fifo := makeFIFO(t)
	commitWithNameSwappedDuringRename(t, func(name string) error { return os.Symlink(fifo, name) })
}

func TestWorkingNamesFitTheNameLimitForLongDestinations(t *testing.T) {
	names := map[string]string{
		"249 bytes":      strings.Repeat("a", 245) + ".mkv",
		"250 bytes":      strings.Repeat("a", 246) + ".mkv",
		"255 bytes":      strings.Repeat("a", 251) + ".mkv",
		"250 bytes of é": strings.Repeat("é", 123) + ".mkv",
		"253 bytes of 日": strings.Repeat("日", 83) + ".mkv",
	}
	for label, base := range names {
		t.Run(label, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, base)
			first, _, err := ResumeAs(dest, ".dpart", 0o666)
			if err != nil {
				t.Fatalf("ResumeAs = %v", err)
			}
			first.File().WriteString("abc")
			if err := first.Keep(); err != nil {
				t.Fatal(err)
			}
			second, size, err := ResumeAs(dest, ".dpart", 0o666)
			if err != nil || size != 3 {
				t.Fatalf("second ResumeAs = size %d, %v, want the kept 3 bytes", size, err)
			}
			second.Abort()

			for _, suffix := range []string{".rest.dpart", ".join.dpart", ".part"} {
				s, err := BeginAt(dest, suffix, 0o666)
				if err != nil {
					t.Fatalf("BeginAt(%s) = %v", suffix, err)
				}
				name := filepath.Base(s.File().Name())
				if len(name) > 255 || !utf8.ValidString(name) || !strings.HasSuffix(name, suffix) {
					t.Fatalf("stage name %q (%d bytes)", name, len(name))
				}
				s.File().WriteString("video")
				if err := s.Commit(); err != nil {
					t.Fatal(err)
				}
			}
			if err := WriteFile(WorkName(dest, ".concat.txt"), []byte("x"), 0o644); err != nil {
				t.Fatalf("WriteFile at the list's working name = %v", err)
			}
			if got := readFile(t, dest); got != "video" {
				t.Fatalf("content = %q", got)
			}
		})
	}
}

func TestAPartForAWriteOnlyDestinationSurvivesAFailedRename(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root renames inside a read-only directory")
	}
	withUmask(t, 0o022)
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o200)
	s, _ := resume(t, dest)
	s.File().WriteString("finished")
	chmod(t, dir, 0o555)
	err := s.Commit()
	chmod(t, dir, 0o755)
	if err == nil {
		t.Fatal("Commit succeeded in a read-only directory")
	}
	assertMode(t, dest+".part", 0o600)
	if _, size := resume(t, dest); size != int64(len("finished")) {
		t.Fatalf("size = %d, want the finished download", size)
	}
}

func TestBeginAtIsNoWiderThanTheFilesNamed(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	base := filepath.Join(dir, "out.mkv.dpart")
	writeFile(t, base, "abc")
	chmod(t, base, 0o600)
	s, err := BeginAt(filepath.Join(dir, "out.mkv"), ".rest", 0o666, base)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if got := stageMode(t, s); got != 0o600 {
		t.Fatalf("stage mode = %o, want 600", got)
	}
}

func TestBeginAtDropsGroupBitsWhenAFileNamedIsInAnotherGroup(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	base := filepath.Join(dir, "out.mkv.dpart")
	writeFile(t, base, "abc")
	chmod(t, base, 0o640)
	stubOwner(t, func(fi os.FileInfo, o *owner) {
		if fi.Name() == "out.mkv.dpart" {
			o.gid++
		}
	})
	var modes []os.FileMode
	realOpen := openNew
	openNew = func(name string, mode os.FileMode) (*os.File, error) {
		modes = append(modes, mode)
		return realOpen(name, mode)
	}
	t.Cleanup(func() { openNew = realOpen })

	s, err := BeginAt(filepath.Join(dir, "out.mkv"), ".rest", 0o666, base)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if got := stageMode(t, s); got != 0o600 {
		t.Fatalf("stage mode = %o, want 600: the base's group cannot read this one", got)
	}
	if len(modes) != 2 || modes[1] != 0o600 {
		t.Fatalf("created with modes %o, want a second create at 600 before any data", modes)
	}
}

func TestCommitNarrowsToAFileNamedThatWasMadeStricterMeanwhile(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	base := filepath.Join(dir, "out.mkv.dpart")
	writeFile(t, base, "abc")
	dest := filepath.Join(dir, "out.mkv")
	s, err := BeginAt(dest, ".join", 0o666, base)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	chmod(t, base, 0o600)
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o600)
}

func TestCommitDropsGroupBitsWhenAFileNamedChangedGroupMeanwhile(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	base := filepath.Join(dir, "out.mkv.dpart")
	writeFile(t, base, "abc")
	dest := filepath.Join(dir, "out.mkv")
	s, err := BeginAt(dest, ".join", 0o666, base)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	stubOwner(t, func(fi os.FileInfo, o *owner) {
		if fi.Name() == "out.mkv.dpart" {
			o.gid++
		}
	})
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o604)
}

func TestCommitKeepsItsModeWhenAFileNamedIsGone(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	base := filepath.Join(dir, "out.mkv.dpart")
	writeFile(t, base, "abc")
	chmod(t, base, 0o640)
	dest := filepath.Join(dir, "out.mkv")
	s, err := BeginAt(dest, ".join", 0o666, base)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if err := os.Remove(base); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o640)
}

func openDescriptors(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Skip("no /dev/fd to count descriptors with")
	}
	return len(entries)
}

func TestAFailedCommitLeavesNoDescriptorOpen(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root renames inside a read-only directory")
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	before := openDescriptors(t)
	s, _ := resume(t, dest)
	chmod(t, dir, 0o555)
	err := s.Commit()
	chmod(t, dir, 0o755)
	if err == nil {
		t.Fatal("Commit succeeded in a read-only directory")
	}
	if after := openDescriptors(t); after != before {
		t.Fatalf("%d descriptors open after the failed Commit, %d before", after, before)
	}
}

func TestCommitLeavesNoDescriptorOpen(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	before := openDescriptors(t)
	s, _ := resume(t, dest)
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if after := openDescriptors(t); after != before {
		t.Fatalf("%d descriptors open after Commit, %d before", after, before)
	}
}

func TestCommitFailsWhenAFileItMustBeNoWiderThanCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(sub, "base")
	writeFile(t, base, "abc")
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	s, err := BeginAt(dest, ".join", 0o666, base)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	writeFile(t, sub, "a file where the directory was")

	if err := s.Commit(); err == nil {
		t.Fatal("Commit published without reading the file it must be no wider than")
	}
	if got := readFile(t, dest); got != "old" {
		t.Fatalf("destination = %q, want it untouched", got)
	}
}

func TestAbortLeavesAnotherFileNowAtItsStageName(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	first, err := BeginAt(dest, ".join", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	second, err := BeginAt(dest, ".join", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Abort()
	second.File().WriteString("the other run's join")

	first.Abort()

	if got := readFile(t, dest+".join"); got != "the other run's join" {
		t.Fatalf("the other stage = %q", got)
	}
}

func TestVerifyReportsAStageWhoseNameWasSwapped(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	s, err := BeginAt(dest, ".rest", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if err := s.Verify(); err != nil {
		t.Fatalf("Verify of an untouched stage = %v", err)
	}
	if err := os.Remove(dest + ".rest"); err != nil {
		t.Fatal(err)
	}
	if err := s.Verify(); !errors.Is(err, ErrChanged) {
		t.Fatalf("Verify with the name gone = %v, want ErrChanged", err)
	}
	writeFile(t, dest+".rest", "swapped in")
	if err := s.Verify(); !errors.Is(err, ErrChanged) {
		t.Fatalf("Verify with another file at the name = %v, want ErrChanged", err)
	}
}

func TestBeginAtNeverCreatesWiderThanAnyFileNamed(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	open := filepath.Join(dir, "open")
	writeFile(t, open, "abc")
	private := filepath.Join(dir, "private")
	writeFile(t, private, "abc")
	chmod(t, private, 0o600)
	var modes []os.FileMode
	realOpen := openNew
	openNew = func(name string, mode os.FileMode) (*os.File, error) {
		modes = append(modes, mode)
		return realOpen(name, mode)
	}
	t.Cleanup(func() { openNew = realOpen })

	s, err := BeginAt(dest, ".rest", 0o666, open, private)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if len(modes) == 0 {
		t.Fatal("the stage was not created through openNew")
	}
	for _, mode := range modes {
		if mode&^0o600 != 0 {
			t.Fatalf("created with mode %o, wider than the 600 file it must be no wider than", mode)
		}
	}
}

func keptPartWithMode(t *testing.T, dest string, mode os.FileMode) {
	t.Helper()
	writeFile(t, dest+".part", "finished")
	chmod(t, dest+".part", mode)
}

func TestResumeRepairsItsOwnPartThatLacksOwnerBits(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a file whatever its mode")
	}
	for _, mode := range []os.FileMode{0o400, 0o200, 0o444} {
		t.Run(fmt.Sprintf("%03o", mode), func(t *testing.T) {
			withUmask(t, 0o022)
			dest := filepath.Join(t.TempDir(), "out.mkv")
			writeFile(t, dest, "old")
			chmod(t, dest, 0o444)
			keptPartWithMode(t, dest, mode)

			s, size := resume(t, dest)
			if size != int64(len("finished")) {
				t.Fatalf("size = %d, want the kept bytes", size)
			}
			if got := stageMode(t, s); got != mode|0o600 {
				t.Fatalf("mode while open = %o, want %o", got, mode|0o600)
			}
			if err := s.Commit(); err != nil {
				t.Fatal(err)
			}
			assertMode(t, dest, mode&0o444)
			if got := readFile2(t, dest); got != "finished" {
				t.Fatalf("content = %q", got)
			}
		})
	}
}

func readFile2(t *testing.T, path string) string {
	t.Helper()
	chmod(t, path, 0o600)
	return readFile(t, path)
}

func TestResumeDoesNotRepairAHardLinkedPart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a file whatever its mode")
	}
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	chmod(t, victim, 0o400)
	dest := filepath.Join(dir, "out.mkv")
	if err := os.Link(victim, dest+".part"); err != nil {
		t.Fatal(err)
	}

	s, size := resume(t, dest)
	defer s.Abort()
	if size != 0 {
		t.Fatalf("size = %d, want a fresh start", size)
	}
	assertMode(t, victim, 0o400)
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
}

func TestResumeDoesNotRepairAPartOwnedByAnotherUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a file whatever its mode")
	}
	dest := filepath.Join(t.TempDir(), "out.mkv")
	keptPartWithMode(t, dest, 0o400)
	stubOwner(t, func(_ os.FileInfo, o *owner) { o.uid++ })
	var created []string
	realOpen := openNew
	openNew = func(name string, mode os.FileMode) (*os.File, error) {
		created = append(created, name)
		return realOpen(name, mode)
	}
	t.Cleanup(func() { openNew = realOpen })

	s, size := resume(t, dest)
	defer s.Abort()
	if size != 0 || len(created) != 1 {
		t.Fatalf("size = %d, created %q, want the part replaced by a new file", size, created)
	}
}

func TestCommitFailsAndKeepsThePartWhenItCannotHoldARollbackDescriptor(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o444)
	s, _ := resume(t, dest)
	s.File().WriteString("finished")
	realDup := dupFD
	dupFD = func(uintptr) (int, error) { return 0, syscall.EMFILE }
	t.Cleanup(func() { dupFD = realDup })

	if err := s.Commit(); !errors.Is(err, syscall.EMFILE) {
		t.Fatalf("Commit = %v, want the descriptor error", err)
	}
	if got := readFile(t, dest); got != "old" {
		t.Fatalf("destination = %q, want it untouched", got)
	}
	assertMode(t, dest+".part", 0o644)
	if got := readFile(t, dest+".part"); got != "finished" {
		t.Fatalf(".part = %q", got)
	}
}

func TestCommitOfAStageThatIsNotKeptNeedsNoRollbackDescriptor(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	s := begin(t, dest, "video")
	realDup := dupFD
	dupFD = func(uintptr) (int, error) { return 0, syscall.EMFILE }
	t.Cleanup(func() { dupFD = realDup })
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestGiveOwnerReadWriteLeavesWhatIsNotARegularSingleLinkFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a file whatever its mode")
	}
	for _, mode := range []os.FileMode{0o400, 0o000} {
		dir := t.TempDir()
		fifo := filepath.Join(dir, "fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
		victim := filepath.Join(dir, "victim")
		writeFile(t, victim, "keep me")
		linked := filepath.Join(dir, "linked")
		if err := os.Link(victim, linked); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{fifo, linked} {
			chmod(t, name, mode)
			if _, ok := giveOwnerReadWrite(name); ok {
				t.Errorf("%s at %03o was given owner bits", filepath.Base(name), mode)
			}
			assertMode(t, name, mode)
		}
	}
}

func TestResumeReplacesItsOwnPartThatCannotBeOpenedAtAll(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a file whatever its mode")
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	keptPartWithMode(t, dest, 0o000)

	s, size := resume(t, dest)
	defer s.Abort()
	if size != 0 {
		t.Fatalf("size = %d, want a fresh start: the mode of a name is never changed", size)
	}
	if _, err := s.File().WriteString("video"); err != nil {
		t.Fatal(err)
	}
}

func TestResumeNeverChangesTheModeOfAHardLinkSwappedInAtThePartName(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a file whatever its mode")
	}
	for _, mode := range []os.FileMode{0o000, 0o400, 0o555} {
		dir := t.TempDir()
		victim := filepath.Join(t.TempDir(), "victim")
		writeFile(t, victim, "keep me")
		chmod(t, victim, mode)
		dest := filepath.Join(dir, "out.mkv")
		keptPartWithMode(t, dest, 0o000)
		realBefore := beforeOpen
		beforeOpen = func(name string) {
			beforeOpen = realBefore
			if err := os.Remove(name); err != nil {
				t.Error(err)
			}
			if err := os.Link(victim, name); err != nil {
				t.Error(err)
			}
		}
		t.Cleanup(func() { beforeOpen = realBefore })

		s, size := resume(t, dest)
		if size != 0 {
			t.Fatalf("victim %03o: size = %d, want a fresh start", mode, size)
		}
		s.Abort()
		assertMode(t, victim, mode)
	}
}

func TestCommitKeepsAPartReadableByItsOwnerUntilTheRename(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o200)
	s, _ := resume(t, dest)
	s.File().WriteString("finished")
	var atRename os.FileMode
	realRename := renameFile
	renameFile = func(from, to string) error {
		fi, err := os.Lstat(from)
		if err != nil {
			return err
		}
		atRename = fi.Mode().Perm()
		return realRename(from, to)
	}
	t.Cleanup(func() { renameFile = realRename })

	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if atRename != 0o600 {
		t.Fatalf("mode at the rename = %o, want 600: owner-readable so a killed run can resume it, nothing for group or other that the destination lacks under the umask", atRename)
	}
	assertMode(t, dest, 0o200)
}

func TestGiveOwnerReadWriteLeavesAFileOfAnotherUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a file whatever its mode")
	}
	name := filepath.Join(t.TempDir(), "out.mkv.part")
	writeFile(t, name, "abc")
	chmod(t, name, 0o400)
	stubOwner(t, func(_ os.FileInfo, o *owner) { o.uid++ })
	if _, ok := giveOwnerReadWrite(name); ok {
		t.Error("a file reported as another user's was given owner bits")
	}
	assertMode(t, name, 0o400)
}

func TestCommitOfAStageThatIsNotKeptAddsNoOwnerRead(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o200)
	s := begin(t, dest, "video")
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o200)
}

func TestDiscardRefusesAFileOfAnotherUser(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".dpart", "someone else's")
	stubOwner(t, func(_ os.FileInfo, o *owner) { o.uid++ })
	if err := Discard(dest, ".dpart"); !errors.Is(err, ErrNotOwned) {
		t.Fatalf("err = %v, want ErrNotOwned", err)
	}
	assertOnly(t, dir, "out.mkv.dpart")
}

func TestResumeAsIsNoWiderThanTheFilesNamedAtCreationAndAtCommit(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	base := filepath.Join(dir, "out.mkv.dpart")
	writeFile(t, base, "abc")
	chmod(t, base, 0o640)
	dest := filepath.Join(dir, "out.mkv")
	s, _, err := ResumeAs(dest, ".join.dpart", 0o666, base)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if got := stageMode(t, s); got != 0o640 {
		t.Fatalf("stage mode = %o, want 640", got)
	}
	chmod(t, base, 0o600)
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o600)
}

func TestResumeAsFailsForAMissingFileItMustBeNoWiderThan(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := ResumeAs(filepath.Join(dir, "out.mkv"), ".join.dpart", 0o666, filepath.Join(dir, "nope")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want ErrNotExist", err)
	}
	assertOnly(t, dir)
}

func TestPublishNarrowsToTheDestinationAndTheFilesNamed(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	writeFile(t, base, "abc")
	chmod(t, base, 0o640)
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".join.dpart", "finished")
	if err := Publish(dest, ".join.dpart", 0o666, infoAt(dest, ".join.dpart"), base); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o640)
}

func TestPublishFailsForAMissingFileItMustBeNoWiderThan(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".join.dpart", "finished")
	if err := Publish(dest, ".join.dpart", 0o666, infoAt(dest, ".join.dpart"), filepath.Join(dir, "nope")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want ErrNotExist", err)
	}
	assertOnly(t, dir, "out.mkv.join.dpart")
}

func TestPublishRefusesAFileOfAnotherUser(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".dpart", "someone else's")
	stubOwner(t, func(_ os.FileInfo, o *owner) { o.uid++ })
	if err := Publish(dest, ".dpart", 0o666, infoAt(dest, ".dpart")); !errors.Is(err, ErrNotOwned) {
		t.Fatalf("err = %v, want ErrNotOwned", err)
	}
	assertOnly(t, dir, "out.mkv.dpart")
}

func TestDiscardFailsWhenAFileCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes from a read-only directory")
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".dpart", "left by an earlier run")
	chmod(t, dir, 0o555)
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if err := Discard(dest, ".dpart"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("err = %v, want a permission error", err)
	}
}

func failChmod(t *testing.T) {
	t.Helper()
	prev := chmodStage
	chmodStage = func(*os.File, os.FileMode) error { return errSetup }
	t.Cleanup(func() { chmodStage = prev })
}

func TestAFileThatWasThereSurvivesAFailedChmodAtSetup(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".dpart", "finished")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o600)
	kept := infoAt(dest, ".dpart")
	failChmod(t)

	if _, _, err := ResumeAs(dest, ".dpart", 0o666); !errors.Is(err, errSetup) {
		t.Fatalf("ResumeAs = %v, want the setup failure", err)
	}
	if err := Publish(dest, ".dpart", 0o666, kept); !errors.Is(err, errSetup) {
		t.Fatalf("Publish = %v, want the setup failure", err)
	}
	if got := readFile(t, dest+".dpart"); got != "finished" {
		t.Fatalf("file = %q, want it left as it was", got)
	}
	assertOnly(t, dir, "out.mkv", "out.mkv.dpart")
}

func TestCommitReportsAFinalModeItCouldNotSetAndIsPublished(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o200)
	s, _, err := ResumeAs(dest, ".part", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.File().WriteString("video"); err != nil {
		t.Fatal(err)
	}
	failChmod(t)

	err = s.Commit()
	if !errors.Is(err, ErrModeNotFinal) || Refused(err) {
		t.Fatalf("Commit = %v, want ErrModeNotFinal and not a refusal", err)
	}
	if err := s.Commit(); err == nil || errors.Is(err, ErrModeNotFinal) || Refused(err) {
		t.Fatalf("second Commit = %v, want only that the stage is finished", err)
	}
	s.Abort()
	assertMode(t, dest, 0o600)
	chmod(t, dest, 0o600)
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("destination = %q, want the new file", got)
	}
	assertOnly(t, dir, "out.mkv")
}

func TestPublishGivesTheModeTheFailedCommitIntended(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	withUmask(t, 0o277)
	s, _, err := ResumeAs(dest, ".dpart", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	prev := BeforeCommit
	BeforeCommit = func(_, to string) {
		BeforeCommit = prev
		if err := os.Mkdir(to, 0o755); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { BeforeCommit = prev })
	if err := s.Commit(); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("Commit = %v, want ErrNotRegular", err)
	}
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	if got := s.Mode(); got != 0o400 {
		t.Fatalf("Mode = %o, want 400", got)
	}
	assertMode(t, dest+".dpart", 0o600)

	if err := Publish(dest, ".dpart", s.Mode(), s.Info()); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o400)
}

func TestCommitSucceedsWithoutAChmodWhenTheModeIsAlreadyFinal(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	s, _, err := ResumeAs(dest, ".part", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	failChmod(t)
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o644)
}

func TestTruncateLeavesAFileThatIsNoLongerAtTheStagesName(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".part", "published by another worker")
	s, _, err := ResumeAs(dest, ".part", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if err := os.Rename(dest+".part", dest); err != nil {
		t.Fatal(err)
	}

	if err := s.Truncate(); !errors.Is(err, ErrChanged) {
		t.Fatalf("Truncate = %v, want ErrChanged", err)
	}
	if got := readFile(t, dest); got != "published by another worker" {
		t.Fatalf("file = %q, want it untouched", got)
	}
}

func TestKeepLeavesTheModeOfAFileThatIsNoLongerAtTheStagesName(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	withUmask(t, 0o277)
	s, _, err := ResumeAs(dest, ".part", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	prev := dupFD
	dupFD = func(uintptr) (int, error) {
		if err := os.Rename(dest+".part", dest); err != nil {
			t.Error(err)
		}
		return 0, errSetup
	}
	t.Cleanup(func() { dupFD = prev })

	if err := s.Commit(); !errors.Is(err, errSetup) {
		t.Fatalf("Commit = %v, want the failure to hold a second descriptor", err)
	}
	assertMode(t, dest, 0o400)
}

func TestResumePublishesAPartAtTheModeItHadBeforeItWasMadeWritable(t *testing.T) {
	cases := []struct {
		part, perm, want os.FileMode
	}{
		{0o200, 0o644, 0o200},
		{0o400, 0o644, 0o400},
		{0o444, 0o644, 0o444},
		{0o220, 0o666, 0o220},
		{0o220, 0o644, 0o200},
		{0o640, 0o644, 0o640},
		{0o600, 0o644, 0o600},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%o under %o", c.part, c.perm), func(t *testing.T) {
			withUmask(t, 0o022)
			dest := filepath.Join(t.TempDir(), "out.mkv")
			writeFile(t, dest+".part", "abc")
			chmod(t, dest+".part", c.part)

			s, size, err := ResumeAs(dest, ".part", c.perm)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Abort()
			if size != 3 {
				t.Fatalf("size = %d, want the 3 bytes of the earlier run", size)
			}
			if got := stageMode(t, s); got&0o600 != 0o600 {
				t.Fatalf("working mode = %o, want owner read and write", got)
			}
			if _, err := s.File().WriteString("def"); err != nil {
				t.Fatal(err)
			}
			if err := s.Commit(); err != nil {
				t.Fatal(err)
			}
			assertMode(t, dest, c.want)
			chmod(t, dest, 0o600)
			if got := readFile(t, dest); got != "abcdef" {
				t.Fatalf("content = %q", got)
			}
		})
	}
}

func TestFailedCommitLeavesTheModeOfAPartAnotherHolderPublished(t *testing.T) {
	withUmask(t, 0o022)
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest, "old")
	chmod(t, dest, 0o444)
	s, _ := resume(t, dest)
	realRename := renameFile
	renameFile = func(from, to string) error {
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
		chmod(t, to, 0o444)
		return errors.New("injected: the part was gone")
	}
	t.Cleanup(func() { renameFile = realRename })

	if err := s.Commit(); err == nil {
		t.Fatal("Commit succeeded with a failing rename")
	}
	assertMode(t, dest, 0o444)
}

func TestChildPathKeepsTheStageOwnerReadableUntilCommit(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	withUmask(t, 0o444)
	s, err := BeginAt(dest, ".rest", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if got := stageMode(t, s); got != 0o222 {
		t.Fatalf("stage mode = %o, want 222 before a child is given it", got)
	}

	childWrites(t, s)
	if got := stageMode(t, s); got != 0o622 {
		t.Fatalf("stage mode = %o, want 622: a later process reads it by name", got)
	}
	if got := readFile(t, s.File().Name()); got != "video" {
		t.Fatalf("content = %q", got)
	}
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dest, 0o222)
}

func TestWritePrivateIsOwnerReadWriteWhateverTheUmask(t *testing.T) {
	dir := t.TempDir()
	for _, mask := range []int{0o444, 0o022, 0o777} {
		name := filepath.Join(dir, fmt.Sprintf("list-%o.txt", mask))
		withUmask(t, mask)
		if err := WritePrivate(name, []byte("lines")); err != nil {
			t.Fatalf("umask %o: %v", mask, err)
		}
		assertMode(t, name, 0o600)
		if got := readFile(t, name); got != "lines" {
			t.Fatalf("umask %o: content = %q", mask, got)
		}
	}
}

func TestWritePrivateIsNoWiderThanTheFileItReplaces(t *testing.T) {
	withUmask(t, 0o022)
	name := filepath.Join(t.TempDir(), "list.txt")
	writeFile(t, name, "old")
	chmod(t, name, 0o440)

	if err := WritePrivate(name, []byte("lines")); err != nil {
		t.Fatal(err)
	}
	assertMode(t, name, 0o400)
	if got := readFile(t, name); got != "lines" {
		t.Fatalf("content = %q", got)
	}
}

func TestWriteFileKeepsItsModeUnderTheUmask(t *testing.T) {
	name := filepath.Join(t.TempDir(), "list.txt")
	withUmask(t, 0o027)
	if err := WriteFile(name, []byte("lines"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertMode(t, name, 0o640)
}

func TestWritePrivateKeepsTheLimitOfAFileRemovedBeforeCommit(t *testing.T) {
	for _, mask := range []int{0o022, 0o444} {
		dir := t.TempDir()
		name := filepath.Join(dir, "list.txt")
		writeFile(t, name, "old")
		chmod(t, name, 0o400)
		prev := BeforeCommit
		BeforeCommit = func(_, dest string) {
			if err := os.Remove(dest); err != nil {
				t.Fatal(err)
			}
		}
		old := syscall.Umask(mask)
		err := WritePrivate(name, []byte("lines"))
		syscall.Umask(old)
		BeforeCommit = prev
		if err != nil {
			t.Fatalf("umask %o: %v", mask, err)
		}
		assertMode(t, name, 0o400)
		if got := readFile(t, name); got != "lines" {
			t.Fatalf("umask %o: content = %q", mask, got)
		}
	}
}
