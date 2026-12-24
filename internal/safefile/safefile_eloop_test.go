//go:build linux || darwin

package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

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
	if !Refused(err) {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if got := readFile(t, victim); got != "keep me" {
		t.Fatalf("victim = %q", got)
	}
}
