//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLockErrorsOfFlock(t *testing.T) {
	for _, tc := range []struct{ err, want error }{
		{nil, nil},
		{unix.EWOULDBLOCK, ErrInUse},
		{unix.ENOTSUP, errLockUnsupported},
		{unix.EOPNOTSUPP, errLockUnsupported},
		{unix.ENOSYS, errLockUnsupported},
		{unix.ENOLCK, errLockUnsupported},
		{unix.EIO, unix.EIO},
	} {
		if got := flockError(tc.err); !errors.Is(got, tc.want) {
			t.Errorf("flockError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestLockOutputWorksAgainAfterAnUnlockThatCouldNotRemoveItsFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes files from a read-only directory")
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.mkv")
	first := mustLock(t, dest)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	first.Unlock()
	if _, err := os.Lstat(dest + ".lock"); err != nil {
		t.Fatal(err)
	}
	second := mustLock(t, dest)
	defer second.Unlock()
	assertInUse(t, dest)
}
