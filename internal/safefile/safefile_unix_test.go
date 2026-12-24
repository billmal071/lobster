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
	dir := t.TempDir()
	path := filepath.Join(dir, "out.mkv")
	f, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	cmd := exec.Command("/bin/sh", "-c", `printf video > "$1"`, "sh")
	cmd.Args = append(cmd.Args, ChildPath(cmd, f))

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

func TestOpenAppendRefusesSymlinkPlantedAfterCheck(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	path := filepath.Join(dir, "out.mkv.part")
	writeFile(t, path, "abc")
	withHook(t, func(name string) {
		_ = os.Remove(name)
		symlinkOrSkip(t, victim, name)
	})

	f, err := OpenAppend(path)
	if err == nil {
		f.WriteString("x")
		f.Close()
		t.Fatal("OpenAppend opened a symlink planted between its check and its open")
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("err = %v, want ELOOP from a no-follow open", err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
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
