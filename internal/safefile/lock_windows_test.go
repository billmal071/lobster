package safefile

import (
	"errors"
	"testing"

	"golang.org/x/sys/windows"
)

func TestLockErrorsOfLockFileEx(t *testing.T) {
	for _, tc := range []struct{ err, want error }{
		{nil, nil},
		{windows.ERROR_LOCK_VIOLATION, ErrInUse},
		{windows.ERROR_IO_PENDING, ErrInUse},
		{windows.ERROR_NOT_SUPPORTED, errLockUnsupported},
		{windows.ERROR_INVALID_FUNCTION, errLockUnsupported},
		{windows.ERROR_ACCESS_DENIED, windows.ERROR_ACCESS_DENIED},
	} {
		if got := lockFileExError(tc.err); !errors.Is(got, tc.want) {
			t.Errorf("lockFileExError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}
