//go:build linux || darwin

package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestOpenRefusesSymlinkPlantedAfterCheck(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	path := filepath.Join(dir, "seg_00000.ts")
	writeFile(t, path, "abc")
	withBeforeOpen(t, func(name string) {
		_ = os.Remove(name)
		symlinkOrSkip(t, victim, name)
	})

	f, err := Open(path)
	if err == nil {
		f.Close()
		t.Fatal("Open followed a symlink planted between its check and its open")
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("err = %v, want ELOOP from a no-follow open", err)
	}
	if !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
}

func TestResumeDiscardsASymlinkPlantedAfterItsCheck(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep me")
	dest := filepath.Join(dir, "out.mkv")
	writeFile(t, dest+".part", "abc")
	withBeforeOpen(t, func(name string) {
		_ = os.Remove(name)
		symlinkOrSkip(t, victim, name)
	})

	s, size := resume(t, dest)
	if size != 0 {
		t.Fatalf("size = %d, want a fresh start", size)
	}
	s.File().WriteString("video")
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
}
