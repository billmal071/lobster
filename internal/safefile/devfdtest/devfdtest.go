//go:build unix

// Package devfdtest skips tests that need /dev/fd/N to reopen an open file.
package devfdtest

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// Require skips t unless /dev/fd/N reopens the file open as descriptor N.
func Require(t testing.TB) {
	t.Helper()
	require(t, "/dev/fd")
}

func require(t testing.TB, dir string) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "devfd-probe")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !Names(dir, f) {
		t.Skipf("%s does not reopen an open file", dir)
	}
}

// Names reports whether dir/N, for f's descriptor N, opens f.
func Names(dir string, f *os.File) bool {
	want, err := f.Stat()
	if err != nil {
		return false
	}
	probe, err := os.OpenFile(filepath.Join(dir, strconv.FormatUint(uint64(f.Fd()), 10)), os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	defer probe.Close()
	got, err := probe.Stat()
	return err == nil && os.SameFile(want, got)
}
