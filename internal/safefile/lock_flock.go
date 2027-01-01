//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package safefile

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

var lockFile = func(f *os.File) error { return flockError(flock(f, unix.LOCK_EX|unix.LOCK_NB)) }

// unlockFile releases the lock itself: a child process being started can
// still have a copy of the descriptor when f is closed.
func unlockFile(f *os.File) { flock(f, unix.LOCK_UN) }

func flock(f *os.File, how int) error {
	for {
		if err := unix.Flock(int(f.Fd()), how); !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func flockError(err error) error {
	switch {
	case errors.Is(err, unix.EWOULDBLOCK):
		return ErrInUse
	case errors.Is(err, errors.ErrUnsupported), errors.Is(err, unix.ENOLCK):
		return errLockUnsupported
	}
	return err
}

func beingRemoved(error) bool { return false }
