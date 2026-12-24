package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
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

func withHook(t *testing.T, hook func(name string)) {
	t.Helper()
	prev := BeforeOpen
	BeforeOpen = hook
	t.Cleanup(func() { BeforeOpen = prev })
}

func TestCreateMakesMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mkv")
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("video"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if got := readFile(t, path); got != "video" {
		t.Fatalf("content = %q", got)
	}
}

func TestCreateReplacesExistingRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mkv.part")
	writeFile(t, path, "stale partial")
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if got := readFile(t, path); got != "" {
		t.Fatalf("content = %q, want an empty file", got)
	}
}

func TestCreateRefusesSymlinkAndLeavesTargetAlone(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	path := filepath.Join(dir, "out.mkv")
	symlinkOrSkip(t, victim, path)

	f, err := Create(path, 0o666)
	if err == nil {
		f.Close()
		t.Fatal("Create followed a symlink at the final component")
	}
	if !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the planted link was removed or replaced: %v", err)
	}
}

func TestCreateRefusesDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(path, 0o666); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
}

func TestCreateKeepsHardLinkedFileIntact(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	path := filepath.Join(dir, "out.mkv")
	if err := os.Link(victim, path); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	f, err := Create(path, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("video")
	f.Close()
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
}

func TestCreateRefusesSymlinkPlantedAfterCheck(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	path := filepath.Join(dir, "out.mkv")
	writeFile(t, path, "stale partial")
	withHook(t, func(name string) {
		_ = os.Remove(name)
		symlinkOrSkip(t, victim, name)
	})

	f, err := Create(path, 0o666)
	if err == nil {
		f.Close()
		t.Fatal("Create opened a symlink planted between its check and its open")
	}
	if !Refused(err) {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
}

func TestOpenAppendAppendsToRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mkv.part")
	writeFile(t, path, "abc")
	f, err := OpenAppend(path)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("def")
	f.Close()
	if got := readFile(t, path); got != "abcdef" {
		t.Fatalf("content = %q", got)
	}
}

func TestOpenAppendRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	path := filepath.Join(dir, "out.mkv.part")
	symlinkOrSkip(t, victim, path)

	f, err := OpenAppend(path)
	if err == nil {
		f.WriteString("x")
		f.Close()
	}
	if !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
}

func TestOpenAppendRefusesFileReplacedAfterCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.mkv.part")
	writeFile(t, path, "abc")
	moved := filepath.Join(dir, "moved")
	withHook(t, func(name string) {
		if err := os.Rename(name, moved); err != nil {
			t.Fatal(err)
		}
		writeFile(t, name, "other")
	})

	f, err := OpenAppend(path)
	if err == nil {
		f.WriteString("x")
		f.Close()
		t.Fatal("OpenAppend opened a file other than the one it checked")
	}
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	if got := readFile(t, path); got != "other" {
		t.Fatalf("replacement = %q", got)
	}
}

func TestOpenAppendMissingFile(t *testing.T) {
	_, err := OpenAppend(filepath.Join(t.TempDir(), "nope"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want ErrNotExist", err)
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

func TestWriteFileWritesData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "concat.txt")
	if err := WriteFile(path, []byte("list"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "list" {
		t.Fatalf("content = %q", got)
	}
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
