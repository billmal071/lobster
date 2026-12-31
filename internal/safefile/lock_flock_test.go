//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package safefile

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestFlockError(t *testing.T) {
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
