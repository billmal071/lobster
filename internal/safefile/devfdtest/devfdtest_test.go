//go:build unix

package devfdtest

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func openTemp(t *testing.T) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "probe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestNamesIsFalseForAMissingDirectory(t *testing.T) {
	if Names(filepath.Join(t.TempDir(), "missing"), openTemp(t)) {
		t.Fatal("a missing directory was taken to reopen the file")
	}
}

func TestNamesIsTrueWhenTheEntryReopensTheFile(t *testing.T) {
	f := openTemp(t)
	dir := t.TempDir()
	if err := os.Symlink(f.Name(), filepath.Join(dir, strconv.FormatUint(uint64(f.Fd()), 10))); err != nil {
		t.Fatal(err)
	}
	if !Names(dir, f) {
		t.Fatal("an entry that reopens the file was rejected")
	}
}

func TestNamesIsFalseWhenTheEntryIsAnotherFile(t *testing.T) {
	f := openTemp(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, strconv.FormatUint(uint64(f.Fd()), 10)), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if Names(dir, f) {
		t.Fatal("an entry naming another file was taken to reopen the file")
	}
}

func TestRequireSkipsWhenTheDirectoryDoesNotReopenFiles(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	var skipped bool
	t.Run("probe", func(t *testing.T) {
		defer func() { skipped = t.Skipped() }()
		require(t, missing)
	})
	if !skipped {
		t.Fatal("require ran a descriptor test although the probe failed")
	}
}
