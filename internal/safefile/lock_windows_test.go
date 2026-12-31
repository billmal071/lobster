package safefile

import (
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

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

func TestLockOutputReportsAFileThatCannotBeSharedAsInUse(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	name, err := windows.UTF16PtrFromString(dest + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	const notShared = 0
	h, err := windows.CreateFile(name, windows.GENERIC_READ, notShared, nil, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	assertInUse(t, dest)
	if err := windows.CloseHandle(h); err != nil {
		t.Fatal(err)
	}
	mustLock(t, dest).Unlock()
	assertNoFile(t, dest+".lock")
}

func leaveDeletePending(t *testing.T, path string) (finish func()) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	remove := byte(1)
	if err := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &remove, uint32(unsafe.Sizeof(remove))); err != nil {
		t.Fatal(err)
	}
	return func() { windows.CloseHandle(h) }
}

func TestLockOutputWaitsOutALockFileWhoseRemovalIsPending(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	time.AfterFunc(20*time.Millisecond, leaveDeletePending(t, dest+".lock"))
	mustLock(t, dest).Unlock()
}

func TestLockOutputReportsALockFileItIsNeverAllowedToOpen(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	defer leaveDeletePending(t, dest+".lock")()
	if _, err := LockOutput(dest); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("lock = %v, want ErrPermission", err)
	}
}
