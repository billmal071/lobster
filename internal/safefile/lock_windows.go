package safefile

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

var lockFile = func(f *os.File) error {
	return lockFileExError(windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped)))
}

func unlockFile(*os.File) {}

func lockFileExError(err error) error {
	switch {
	case errors.Is(err, windows.ERROR_LOCK_VIOLATION), errors.Is(err, windows.ERROR_IO_PENDING):
		return ErrInUse
	case errors.Is(err, errors.ErrUnsupported), errors.Is(err, windows.ERROR_INVALID_FUNCTION):
		return errLockUnsupported
	}
	return err
}

// beingRemoved reports the errors Windows gives for opening a file that
// another process is deleting: a sharing violation, then access denied until
// the last handle is closed. Both can also be permanent.
func beingRemoved(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}
