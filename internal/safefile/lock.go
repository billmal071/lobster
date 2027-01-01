package safefile

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
	"sync"
	"time"
)

// ErrInUse is returned by LockOutput while another holder has the lock.
var ErrInUse = errors.New("another lobster download is writing this file")

// ErrNotLockFile is returned by LockOutput when the file at the lock's name
// is not empty, so not one LockOutput made.
var ErrNotLockFile = errors.New("has content, so it is not a lobster lock file; move it away to download")

var errLockUnsupported = errors.New("the filesystem does not support file locks")

const maxLockTries = 100

var (
	heldMu sync.Mutex
	held   = map[*OutputLock]bool{}
)

// OutputLock is the right to write one destination and its working files.
type OutputLock struct {
	f    *os.File
	name string
	id   os.FileInfo
}

// LockOutput takes the lock on dest without waiting and returns ErrInUse
// when this or another process holds it. The lock is an operating system
// lock on the empty file WorkName(dest, ".lock"), so it ends with the
// process that holds it: a file a killed run left there is locked and used.
// A symlink or other non-regular file there is refused and left alone, as is
// a file with content. On a filesystem without file locks only this process
// is kept out.
func LockOutput(dest string) (*OutputLock, error) {
	name := WorkName(dest, ".lock")
	var removing error
	for range maxLockTries {
		f, err := openLockFile(name)
		if beingRemoved(err) {
			removing = err
			time.Sleep(time.Millisecond)
			continue
		}
		if errors.Is(err, ErrChanged) {
			continue
		}
		if err != nil {
			return nil, err
		}
		l, err := lockOpened(f, name)
		if err == nil {
			return l, nil
		}
		f.Close()
		if errors.Is(err, ErrNotLockFile) {
			return nil, &os.PathError{Op: "lock", Path: name, Err: err}
		}
		if !errors.Is(err, ErrChanged) {
			return nil, &os.PathError{Op: "lock", Path: dest, Err: err}
		}
	}
	if errors.Is(removing, fs.ErrPermission) {
		return nil, removing
	}
	return nil, &os.PathError{Op: "lock", Path: dest, Err: ErrInUse}
}

// openLockFile opens the lock file at name, creating it when there is none.
// It returns ErrChanged when a file appeared or went away meanwhile.
func openLockFile(name string) (*os.File, error) {
	there, err := regularOrAbsent(name)
	if err != nil {
		return nil, err
	}
	if there == nil {
		return createExclusive(name, 0o666)
	}
	f, err := os.OpenFile(name, os.O_RDWR|existingNoFollow, 0)
	if errors.Is(err, fs.ErrPermission) {
		f, err = os.OpenFile(name, os.O_RDONLY|existingNoFollow, 0)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &os.PathError{Op: "open", Path: name, Err: ErrChanged}
	}
	return f, refuseSymlink(err)
}

// lockOpened locks f and returns ErrChanged when name does not name f once
// it is locked, as after its last holder removed it.
func lockOpened(f *os.File, name string) (*OutputLock, error) {
	id, err := f.Stat()
	if err != nil {
		return nil, err
	}
	heldMu.Lock()
	defer heldMu.Unlock()
	for other := range held {
		if os.SameFile(other.id, id) {
			return nil, ErrInUse
		}
	}
	if err := lockFile(f); err != nil && !errors.Is(err, errLockUnsupported) {
		return nil, err
	}
	l := &OutputLock{f: f, name: name, id: id}
	if !l.named() {
		return nil, ErrChanged
	}
	if id.Size() > 0 {
		return nil, ErrNotLockFile
	}
	held[l] = true
	return l, nil
}

func (l *OutputLock) named() bool {
	cur, err := os.Lstat(l.name)
	return err == nil && os.SameFile(l.id, cur)
}

// Covers reports whether dest is the locked output, however its path is
// spelled: whether dest's lock file is the one held. It returns ErrChanged
// when the lock file no longer has its name, as nothing can be judged then.
func (l *OutputLock) Covers(dest string) (bool, error) {
	if !l.named() {
		return false, &os.PathError{Op: "compare", Path: l.name, Err: ErrChanged}
	}
	cur, err := os.Lstat(WorkName(dest, ".lock"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(l.id, cur), nil
}

// Unlock removes the lock file, while its name still names it and it is
// empty, and releases the lock. Call it once.
func (l *OutputLock) Unlock() {
	heldMu.Lock()
	defer heldMu.Unlock()
	delete(held, l)
	cur, err := os.Lstat(l.name)
	ours := err == nil && os.SameFile(l.id, cur) && cur.Size() == 0
	// Windows cannot remove an open file; elsewhere removing it after the unlock could take a file another process has locked.
	if runtime.GOOS == "windows" {
		l.f.Close()
	}
	if ours {
		os.Remove(l.name)
	}
	unlockFile(l.f)
	l.f.Close()
}
