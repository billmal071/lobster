package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func withBeforeOpen(t *testing.T, hook func(name string)) {
	t.Helper()
	prev := beforeOpen
	beforeOpen = hook
	t.Cleanup(func() { beforeOpen = prev })
}

func fixSuffix(t *testing.T, suffix string) {
	t.Helper()
	prev := randSuffix
	randSuffix = func() (string, error) { return suffix, nil }
	t.Cleanup(func() { randSuffix = prev })
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func assertOnly(t *testing.T, dir string, want ...string) {
	t.Helper()
	if got := names(t, dir); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("directory holds %v, want %v", got, want)
	}
}

func begin(t *testing.T, dest, content string) *Stage {
	t.Helper()
	s, err := Begin(dest, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Abort)
	if _, err := s.File().WriteString(content); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCommitCreatesAMissingDestination(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	s := begin(t, dest, "video")
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the destination exists before Commit: %v", err)
	}
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
	assertOnly(t, dir, "out.mkv")
}

func TestCommitReplacesAnExistingDestination(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	s := begin(t, dest, "video")
	if got := readFile(t, dest); got != "old" {
		t.Fatalf("destination before Commit = %q, want it untouched", got)
	}
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
	assertOnly(t, dir, "out.mkv")
}

func TestCommitTwiceFails(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	s := begin(t, dest, "video")
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(); err == nil {
		t.Fatal("a second Commit succeeded")
	}
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestBeginRefusesSymlinkAndLeavesItAndItsTarget(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	symlinkOrSkip(t, victim, dest)

	s, err := Begin(dest, 0o666)
	if err == nil {
		s.Abort()
		t.Fatal("Begin accepted a symlink at the destination")
	}
	if !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
	if fi, err := os.Lstat(dest); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was removed or replaced: %v", err)
	}
	assertOnly(t, dir, "out.mkv", "victim")
}

func TestBeginRefusesDirectory(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Begin(dest, 0o666); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	assertOnly(t, dir, "out.mkv")
}

func TestCommitLeavesTheOtherLinkOfAHardLinkedDestinationIntact(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	if err := os.Link(victim, dest); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	s := begin(t, dest, "video")
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestBeginReturnsErrChangedWhenItsStageNameIsTaken(t *testing.T) {
	fixSuffix(t, "taken")
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	planted := filepath.Join(dir, ".out.mkv.taken.stage")
	writeFile(t, planted, "planted")

	s, err := Begin(dest, 0o666)
	if err == nil {
		s.Abort()
		t.Fatal("Begin opened a file already at its stage name")
	}
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	if got := readFile(t, planted); got != "planted" {
		t.Fatalf("planted file = %q", got)
	}
}

func TestBeginDoesNotFollowASymlinkAtItsStageName(t *testing.T) {
	fixSuffix(t, "taken")
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	symlinkOrSkip(t, victim, filepath.Join(dir, ".out.mkv.taken.stage"))

	s, err := Begin(filepath.Join(dir, "out.mkv"), 0o666)
	if err == nil {
		s.File().WriteString("video")
		s.Abort()
	}
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
}

func TestBeginNamesEachStageDifferently(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	a := begin(t, dest, "a")
	b := begin(t, dest, "b")
	if a.File().Name() == b.File().Name() {
		t.Fatalf("two stages share the name %s", a.File().Name())
	}
}

func TestBeginKeepsAStageNameWithinTheNameLimit(t *testing.T) {
	dir := t.TempDir()
	base := strings.Repeat("é", 120) + ".mkv"
	dest := filepath.Join(dir, base)
	s := begin(t, dest, "video")
	stage := filepath.Base(s.File().Name())
	if len(stage) > 255 {
		t.Fatalf("stage name is %d bytes", len(stage))
	}
	if !utf8.ValidString(stage) {
		t.Fatalf("stage name %q splits a character", stage)
	}
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	assertOnly(t, dir, base)
}

func TestAbortLeavesTheDestinationAndNoStage(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	s := begin(t, dest, "half a video")
	s.Abort()
	s.Abort()
	if got := readFile(t, dest); got != "old" {
		t.Fatalf("destination = %q, want it untouched", got)
	}
	assertOnly(t, dir, "out.mkv")
	if err := s.Commit(); err == nil {
		t.Fatal("Commit succeeded after Abort")
	}
}

func TestAbortAfterCommitKeepsTheResult(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	s := begin(t, dest, "video")
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	s.Abort()
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestCommitReplacesASymlinkSwappedInAtTheDestination(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	s := begin(t, dest, "video")
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, victim, dest)

	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
	fi, err := os.Lstat(dest)
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("destination is not the committed file: %v", err)
	}
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestCommitRefusesADirectorySwappedInAndRemovesTheStage(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	s := begin(t, dest, "video")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	assertOnly(t, dir, "out.mkv")
}

func TestCommitRunsBeforeCommitWithTheStageAndDestination(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	s := begin(t, dest, "video")
	var stage, to string
	prev := BeforeCommit
	BeforeCommit = func(a, b string) { stage, to = a, b }
	t.Cleanup(func() { BeforeCommit = prev })
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if stage != s.File().Name() || to != dest {
		t.Fatalf("BeforeCommit(%q, %q), want (%q, %q)", stage, to, s.File().Name(), dest)
	}
}

func TestWriteFileRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	path := filepath.Join(dir, "concat.txt")
	symlinkOrSkip(t, victim, path)

	if err := WriteFile(path, []byte("list"), 0o644); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
}

func TestWriteFileReplacesTheFileAndLeavesNoStage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "concat.txt")
	writeFile(t, path, "a longer earlier list")
	if err := WriteFile(path, []byte("list"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "list" {
		t.Fatalf("content = %q", got)
	}
	assertOnly(t, dir, "concat.txt")
}

func TestOpenReadsRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seg_00000.ts")
	writeFile(t, path, "segment")
	f, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, 16)
	n, _ := f.Read(b)
	if string(b[:n]) != "segment" {
		t.Fatalf("read %q", b[:n])
	}
}

func TestOpenRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	path := filepath.Join(dir, "seg_00000.ts")
	symlinkOrSkip(t, victim, path)

	f, err := Open(path)
	if err == nil {
		f.Close()
	}
	if !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
}

func TestOpenMissingFile(t *testing.T) {
	_, err := Open(filepath.Join(t.TempDir(), "nope"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want ErrNotExist", err)
	}
}

func TestOpenRefusesFileReplacedAfterCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seg_00000.ts")
	writeFile(t, path, "abc")
	withBeforeOpen(t, func(name string) {
		if err := os.Rename(name, filepath.Join(dir, "moved")); err != nil {
			t.Fatal(err)
		}
		writeFile(t, name, "other")
	})

	f, err := Open(path)
	if err == nil {
		f.Close()
		t.Fatal("Open opened a file other than the one it checked")
	}
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
}

func resume(t *testing.T, dest string) (*Stage, int64) {
	t.Helper()
	s, size, err := Resume(dest, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Keep() })
	return s, size
}

func TestResumeCreatesAMissingPart(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	s, size := resume(t, dest)
	if size != 0 {
		t.Fatalf("size = %d, want 0", size)
	}
	if got := s.File().Name(); got != dest+".part" {
		t.Fatalf("stage name = %q, want %q", got, dest+".part")
	}
	assertOnly(t, dir, "out.mkv.part")
}

func TestResumeAppendsToThePartAnEarlierRunKept(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	first, _ := resume(t, dest)
	first.File().WriteString("abc")
	if err := first.Keep(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest+".part"); got != "abc" {
		t.Fatalf("kept part = %q", got)
	}

	second, size := resume(t, dest)
	if size != 3 {
		t.Fatalf("size = %d, want 3", size)
	}
	second.File().WriteString("def")
	if err := second.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); got != "abcdef" {
		t.Fatalf("content = %q", got)
	}
	assertOnly(t, dir, "out.mkv")
}

func TestTruncateRestartsTheStageFromItsBeginning(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	writeFile(t, dest+".part", "stale bytes")
	s, _ := resume(t, dest)
	if err := s.Truncate(); err != nil {
		t.Fatal(err)
	}
	s.File().WriteString("new")
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); got != "new" {
		t.Fatalf("content = %q", got)
	}
}

func TestResumeDiscardsASymlinkedPartAndLeavesItsTarget(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	symlinkOrSkip(t, victim, dest+".part")

	s, size := resume(t, dest)
	if size != 0 {
		t.Fatalf("size = %d, want a fresh start", size)
	}
	s.File().WriteString("video")
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestResumeRefusesAPartThatIsANonEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	if err := os.MkdirAll(filepath.Join(dest+".part", "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	s, _, err := Resume(dest, 0o666)
	if err == nil {
		s.Keep()
		t.Fatal("Resume succeeded with a non-empty directory at .part")
	}
	if !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
}

func TestResumeRefusesSymlinkAtTheDestination(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	symlinkOrSkip(t, victim, dest)

	s, _, err := Resume(dest, 0o666)
	if err == nil {
		s.Abort()
	}
	if !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	assertOnly(t, dir, "out.mkv", "victim")
}

func TestResumeDiscardsAPartReplacedAfterItsCheck(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".part", "abc")
	moved := filepath.Join(dir, "moved")
	withBeforeOpen(t, func(name string) {
		if err := os.Rename(name, moved); err != nil {
			t.Fatal(err)
		}
		writeFile(t, name, "other")
	})

	s, size := resume(t, dest)
	if size != 0 {
		t.Fatalf("size = %d, want a fresh start", size)
	}
	s.File().WriteString("x")
	if got := readFile(t, moved); got != "abc" {
		t.Fatalf("the checked file = %q", got)
	}
}

func TestCommitAfterKeepFailsAndLeavesThePart(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	s, _ := resume(t, dest)
	s.File().WriteString("abc")
	if err := s.Keep(); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(); err == nil {
		t.Fatal("Commit succeeded after Keep")
	}
	assertOnly(t, dir, "out.mkv.part")
}

func TestAbortAfterKeepLeavesThePart(t *testing.T) {
	dir := t.TempDir()
	s, _ := resume(t, filepath.Join(dir, "out.mkv"))
	if err := s.Keep(); err != nil {
		t.Fatal(err)
	}
	s.Abort()
	assertOnly(t, dir, "out.mkv.part")
}

func TestKeepAfterAbortDoesNothing(t *testing.T) {
	dir := t.TempDir()
	s, _ := resume(t, filepath.Join(dir, "out.mkv"))
	s.Abort()
	if err := s.Keep(); err != nil {
		t.Fatalf("Keep after Abort = %v", err)
	}
	assertOnly(t, dir)
}

func TestCommitFailureKeepsAFinishedPart(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	s, _ := resume(t, dest)
	s.File().WriteString("finished")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	if got := readFile(t, dest+".part"); got != "finished" {
		t.Fatalf(".part = %q, want the finished download", got)
	}
}

func TestBeginAtReplacesAStageAKilledRunLeft(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".join", "left by a killed run, longer than the video")
	s, err := BeginAt(dest, ".join", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if got := s.File().Name(); got != dest+".join" {
		t.Fatalf("stage name = %q, want %q", got, dest+".join")
	}
	s.File().WriteString("video")
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
	assertOnly(t, dir, "out.mkv")
}

func TestBeginAtUnlinksASymlinkAtItsNameAndLeavesTheTarget(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	symlinkOrSkip(t, victim, dest+".join")
	s, err := BeginAt(dest, ".join", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	s.File().WriteString("video")
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
}

func TestBeginAtRefusesSymlinkAtTheDestinationAndKeepsItsLeftover(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	symlinkOrSkip(t, victim, dest)
	writeFile(t, dest+".join", "leftover")
	if _, err := BeginAt(dest, ".join", 0o666); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	if got := readFile(t, dest+".join"); got != "leftover" {
		t.Fatalf("leftover = %q", got)
	}
}

func TestAbortRemovesABeginAtStage(t *testing.T) {
	dir := t.TempDir()
	s, err := BeginAt(filepath.Join(dir, "out.mkv"), ".join", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	s.Abort()
	assertOnly(t, dir)
}

func TestResumeAsUsesItsOwnSuffixAndLeavesAPartAlone(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".part", "someone else's bytes")
	s, size, err := ResumeAs(dest, ".dpart", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if size != 0 || s.File().Name() != dest+".dpart" {
		t.Fatalf("stage %q size %d, want an empty %q", s.File().Name(), size, dest+".dpart")
	}
	s.File().WriteString("video")
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest+".part"); got != "someone else's bytes" {
		t.Fatalf(".part = %q", got)
	}
	assertOnly(t, dir, "out.mkv", "out.mkv.part")
}

func TestCommitRefusesADirectorySwappedInAndRemovesABeginAtStage(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	s, err := BeginAt(dest, ".join", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	s.File().WriteString("video")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	assertOnly(t, dir, "out.mkv")
}

func TestOpenRefusesHardLinkedFile(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	path := filepath.Join(dir, "seg_00000.ts")
	if err := os.Link(victim, path); err != nil {
		t.Fatal(err)
	}
	f, err := Open(path)
	if err == nil {
		f.Close()
	}
	if !errors.Is(err, ErrNotOwned) {
		t.Fatalf("err = %v, want ErrNotOwned", err)
	}
}

func TestResumeRestartsAHardLinkedPartAndLeavesTheOtherLink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	if err := os.Link(victim, dest+".part"); err != nil {
		t.Fatal(err)
	}

	s, size := resume(t, dest)
	if size != 0 {
		t.Fatalf("size = %d, want a fresh start", size)
	}
	s.File().WriteString("video")
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
	if got := readFile(t, dest); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestBeginAtFailsForAMissingFileItMustBeNoWiderThan(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	if _, err := BeginAt(dest, ".join", 0o666, filepath.Join(dir, "nope")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want ErrNotExist", err)
	}
	assertOnly(t, dir)
}

func TestBeginAtRefusesASymlinkAsTheFileItMustBeNoWiderThan(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	base := filepath.Join(dir, "out.mkv.dpart")
	symlinkOrSkip(t, victim, base)
	writeFile(t, filepath.Join(dir, "out.mkv.join"), "leftover")
	if _, err := BeginAt(filepath.Join(dir, "out.mkv"), ".join", 0o666, base); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	assertOnly(t, dir, "out.mkv.dpart", "out.mkv.join", "victim")
}

func TestWorkNameKeepsShortNamesAndBoundsLongOnes(t *testing.T) {
	dir := t.TempDir()
	short := filepath.Join(dir, "out.mkv")
	if got := WorkName(short, ".dpart"); got != short+".dpart" {
		t.Fatalf("WorkName = %q, want the plain name", got)
	}
	fits := filepath.Join(dir, strings.Repeat("a", 245)+".mkv")
	if got := WorkName(fits, ".dpart"); got != fits+".dpart" {
		t.Fatalf("a 255-byte working name was changed to %q", filepath.Base(got))
	}
	long := filepath.Join(dir, strings.Repeat("a", 246)+".mkv")
	other := filepath.Join(dir, strings.Repeat("a", 246)+".mp4")
	got := WorkName(long, ".dpart")
	if n := len(filepath.Base(got)); n != 255 {
		t.Fatalf("bounded name is %d bytes, want 255", n)
	}
	if got != WorkName(long, ".dpart") {
		t.Fatal("WorkName is not the same on every call")
	}
	if got == WorkName(other, ".dpart") {
		t.Fatal("two destinations that differ past the cut share a working name")
	}
	if filepath.Dir(got) != dir {
		t.Fatalf("working name left the directory: %q", got)
	}
}

func TestOnlyALinkCountAboveOneIsAHardLink(t *testing.T) {
	for count, want := range map[uint32]bool{0: false, 1: false, 2: true, 7: true} {
		if got := hardLinked(count); got != want {
			t.Errorf("hardLinked(%d) = %v, want %v", count, got, want)
		}
	}
}

func TestPublishCommitsAKeptFile(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	writeFile(t, dest+".dpart", "finished")
	if err := Publish(dest, ".dpart", 0o666, infoAt(dest, ".dpart")); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); got != "finished" {
		t.Fatalf("content = %q", got)
	}
	assertOnly(t, dir, "out.mkv")
}

func TestPublishFailsAndCreatesNothingWhenThereIsNoKeptFile(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest, "old")
	if err := Publish(dest, ".dpart", 0o666, infoAt(dest, ".dpart")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want ErrNotExist", err)
	}
	if got := readFile(t, dest); got != "old" {
		t.Fatalf("destination = %q, want it untouched", got)
	}
	assertOnly(t, dir, "out.mkv")
}

func TestPublishRefusesASymlinkAndLeavesIt(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	symlinkOrSkip(t, victim, dest+".dpart")
	if err := Publish(dest, ".dpart", 0o666, infoAt(dest, ".dpart")); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	assertOnly(t, dir, "out.mkv.dpart", "victim")
}

func TestPublishRefusesASymlinkAtTheDestination(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	symlinkOrSkip(t, victim, dest)
	writeFile(t, dest+".dpart", "finished")
	if err := Publish(dest, ".dpart", 0o666, infoAt(dest, ".dpart")); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
	if got := readFile(t, dest+".dpart"); got != "finished" {
		t.Fatalf("kept file = %q", got)
	}
}

func TestPublishKeepsTheFileWhenItsCommitFails(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".dpart", "finished")
	prev := BeforeCommit
	BeforeCommit = func(_, to string) {
		if err := os.Mkdir(to, 0o755); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { BeforeCommit = prev })
	if err := Publish(dest, ".dpart", 0o666, infoAt(dest, ".dpart")); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	if got := readFile(t, dest+".dpart"); got != "finished" {
		t.Fatalf("kept file = %q", got)
	}
}

func TestDiscardRemovesAWorkingFileAnEarlierRunLeft(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".dpart", "left by an earlier run")
	if err := Discard(dest, ".dpart"); err != nil {
		t.Fatal(err)
	}
	assertOnly(t, dir)
	if err := Discard(dest, ".dpart"); err != nil {
		t.Fatalf("Discard with nothing there = %v", err)
	}
}

func TestDiscardRefusesWhatIsNotARegularFileAndLeavesIt(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	symlinkOrSkip(t, victim, dest+".dpart")
	if err := os.Mkdir(dest+".rest.dpart", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".dpart", ".rest.dpart"} {
		if err := Discard(dest, suffix); !errors.Is(err, ErrNotRegular) {
			t.Fatalf("Discard(%s) = %v, want ErrNotRegular", suffix, err)
		}
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
	assertOnly(t, dir, "out.mkv.dpart", "out.mkv.rest.dpart", "victim")
}

func TestDiscardRefusesAHardLinkedFileAndLeavesBothNames(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	if err := os.Link(victim, dest+".dpart"); err != nil {
		t.Fatal(err)
	}
	if err := Discard(dest, ".dpart"); !errors.Is(err, ErrNotOwned) {
		t.Fatalf("err = %v, want ErrNotOwned", err)
	}
	assertOnly(t, dir, "out.mkv.dpart", "victim")
}

func TestDiscardUsesTheBoundedWorkingName(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, strings.Repeat("a", 246)+".mkv")
	writeFile(t, WorkName(dest, ".dpart"), "left by an earlier run")
	if err := Discard(dest, ".dpart"); err != nil {
		t.Fatal(err)
	}
	assertOnly(t, dir)
}

func TestPublishUsesTheBoundedWorkingName(t *testing.T) {
	dir := t.TempDir()
	base := strings.Repeat("a", 246) + ".mkv"
	dest := filepath.Join(dir, base)
	writeFile(t, WorkName(dest, ".dpart"), "finished")
	if err := Publish(dest, ".dpart", 0o666, infoAt(dest, ".dpart")); err != nil {
		t.Fatal(err)
	}
	assertOnly(t, dir, base)
}

func TestDiscardRemovesNothingWhenOneNameIsRefused(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".dpart", "left by an earlier run")
	if err := os.Mkdir(dest+".rest.dpart", 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dest+".join.dpart", "left by an earlier run")
	if err := Discard(dest, ".dpart", ".rest.dpart", ".join.dpart"); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	assertOnly(t, dir, "out.mkv.dpart", "out.mkv.join.dpart", "out.mkv.rest.dpart")
}

func TestDiscardRemovesEveryNameGiven(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".dpart", "left by an earlier run")
	writeFile(t, dest+".join.dpart", "left by an earlier run")
	if err := Discard(dest, ".dpart", ".rest.dpart", ".join.dpart"); err != nil {
		t.Fatal(err)
	}
	assertOnly(t, dir)
}

// infoAt describes the file at the working name of dest, nil when nothing
// is. It reads it from a handle, which fixes the file's identity at once on
// every system.
func infoAt(dest, suffix string) os.FileInfo {
	f, err := os.Open(WorkName(dest, suffix))
	if err != nil {
		return nil
	}
	defer f.Close()
	fi, _ := f.Stat()
	return fi
}

func TestPublishRefusesAnotherFileThanTheOneKept(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".dpart", "finished")
	kept := infoAt(dest, ".dpart")
	other := filepath.Join(dir, "other")
	writeFile(t, other, "not the download")
	if err := os.Rename(other, dest+".dpart"); err != nil {
		t.Fatal(err)
	}
	if err := Publish(dest, ".dpart", 0o666, kept); !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	if got := readFile(t, dest+".dpart"); got != "not the download" {
		t.Fatalf("file at the working name = %q, want it left alone", got)
	}
	assertOnly(t, dir, "out.mkv.dpart")
}

func TestStageInfoDescribesItsFile(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	s, _, err := ResumeAs(dest, ".dpart", 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Abort()
	if !os.SameFile(s.Info(), infoAt(dest, ".dpart")) {
		t.Fatal("Info is not the file at the stage's name")
	}
}

var errSetup = errors.New("setup step failed")

// failSetup makes the named step of setting up a stage fail.
func failSetup(t *testing.T, step string) {
	t.Helper()
	stat, seek := statStage, seekEnd
	t.Cleanup(func() { statStage, seekEnd = stat, seek })
	switch step {
	case "stat":
		statStage = func(*os.File) (os.FileInfo, error) { return nil, errSetup }
	case "seek":
		seekEnd = func(*os.File) (int64, error) { return 0, errSetup }
	default:
		t.Fatalf("unknown step %q", step)
	}
}

func TestBeginRemovesItsFileWhenSetupFails(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	failSetup(t, "stat")
	if _, err := Begin(dest, 0o666); !errors.Is(err, errSetup) {
		t.Fatalf("Begin = %v, want the setup failure", err)
	}
	if _, err := BeginAt(dest, ".rest.dpart", 0o666); !errors.Is(err, errSetup) {
		t.Fatalf("BeginAt = %v, want the setup failure", err)
	}
	assertOnly(t, dir)
}

func TestResumeAsLeavesAPartThatWasThereWhenSetupFails(t *testing.T) {
	for _, step := range []string{"stat", "seek"} {
		t.Run(step, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "out.mkv")
			writeFile(t, dest+".part", "earlier work")
			failSetup(t, step)
			if _, _, err := ResumeAs(dest, ".part", 0o666); !errors.Is(err, errSetup) {
				t.Fatalf("ResumeAs = %v, want the setup failure", err)
			}
			if got := readFile(t, dest+".part"); got != "earlier work" {
				t.Fatalf("part = %q, want it left as it was", got)
			}
			assertOnly(t, dir, "out.mkv.part")
		})
	}
}

func TestResumeAsRemovesAPartItCreatedWhenSetupFails(t *testing.T) {
	for _, step := range []string{"stat", "seek"} {
		t.Run(step, func(t *testing.T) {
			dir := t.TempDir()
			failSetup(t, step)
			if _, _, err := ResumeAs(filepath.Join(dir, "out.mkv"), ".part", 0o666); !errors.Is(err, errSetup) {
				t.Fatalf("ResumeAs = %v, want the setup failure", err)
			}
			assertOnly(t, dir)
		})
	}
}

func TestPublishLeavesTheFinishedFileWhenSetupFails(t *testing.T) {
	for _, step := range []string{"stat", "seek"} {
		t.Run(step, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "out.mkv")
			writeFile(t, dest+".dpart", "finished")
			kept := infoAt(dest, ".dpart")
			failSetup(t, step)
			if err := Publish(dest, ".dpart", 0o666, kept); !errors.Is(err, errSetup) {
				t.Fatalf("Publish = %v, want the setup failure", err)
			}
			if got := readFile(t, dest+".dpart"); got != "finished" {
				t.Fatalf("finished file = %q, want it left as it was", got)
			}
			assertOnly(t, dir, "out.mkv.dpart")
		})
	}
}
