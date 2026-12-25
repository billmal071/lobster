// Package safefile creates and opens download files without following a
// symlink at the final path component. Create never writes into an existing
// file; Open and OpenAppend refuse a file with more than one link only where
// the platform reports link counts, which excludes Windows.
package safefile

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
)

var (
	ErrNotRegular = errors.New("not a regular file")
	ErrChanged    = errors.New("file changed while it was opened")
	ErrLinked     = errors.New("file has more than one link")
)

// BeforeOpen runs between the check on name and its open; tests replace it.
var BeforeOpen = func(name string) {}

// Create returns a new, empty file at name, open for reading and writing.
// An existing regular file is unlinked first and the new one is created with
// O_EXCL and perm, before the umask and no wider than the file it replaces, so
// a symlink or hard link at name is never written through. Where the
// replacement's group differs from the old file's, Create restores the old
// group, or drops the group permission bits if it cannot. A replacement is
// created without group bits and gets them back only once its group is the
// old file's, so no member of a stray group can open it first. A symlink,
// directory or other non-regular file at name is refused.
func Create(name string, perm os.FileMode) (*os.File, error) {
	fi, err := os.Lstat(name)
	var replaced os.FileInfo
	createPerm := perm
	switch {
	case err == nil && !fi.Mode().IsRegular():
		return nil, &os.PathError{Op: "create", Path: name, Err: ErrNotRegular}
	case err == nil:
		perm &= fi.Mode().Perm()
		createPerm = perm &^ 0o070
		replaced = fi
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	BeforeOpen(name)
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, createPerm)
	if errors.Is(err, fs.ErrExist) {
		return nil, &os.PathError{Op: "create", Path: name, Err: ErrChanged}
	}
	if err == nil && replaced != nil {
		if err := keepReaders(f, replaced, perm); err != nil {
			f.Close()
			os.Remove(name)
			return nil, err
		}
	}
	return f, err
}

// OpenAppend opens the existing regular file at name for appending. It refuses
// a symlink or non-regular file, a file replaced between its check and its
// open, and, where the platform reports link counts, a file with more than one
// link.
func OpenAppend(name string) (*os.File, error) {
	return openExisting(name, os.O_WRONLY|os.O_APPEND)
}

// Open opens the existing regular file at name for reading, with the same
// refusals as OpenAppend.
func Open(name string) (*os.File, error) {
	return openExisting(name, os.O_RDONLY)
}

func openExisting(name string, flag int) (*os.File, error) {
	before, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, &os.PathError{Op: "open", Path: name, Err: ErrNotRegular}
	}
	// On Windows an Lstat result reads its file ID by path on first SameFile; load it now.
	os.SameFile(before, before)
	BeforeOpen(name)
	f, err := os.OpenFile(name, flag|existingNoFollow, 0)
	if err != nil {
		return nil, refuseSymlink(err)
	}
	after, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !os.SameFile(before, after) {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: name, Err: ErrChanged}
	}
	if linkCount(after) > 1 {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: name, Err: ErrLinked}
	}
	return f, nil
}

// Refused reports whether err is one of this package's refusals.
func Refused(err error) bool {
	return errors.Is(err, ErrNotRegular) || errors.Is(err, ErrChanged) || errors.Is(err, ErrLinked)
}

// ChildPath returns the path cmd's process should open to write f: /dev/fd/N
// where that reopens f, else f's name. It makes f owner-writable until finish
// runs. Call finish once the process has exited successfully and before f is
// published: it restores f's mode and returns ErrChanged if f's name no longer
// names f. On a failure path finish is not called, f stays owner-writable, and
// the caller removes it.
func ChildPath(cmd *exec.Cmd, f *os.File) (path string, finish func() error, err error) {
	created, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	mode := created.Mode().Perm()
	writable := mode | 0o200
	if writable != mode {
		if err := f.Chmod(writable); err != nil {
			return "", nil, err
		}
	}
	name := f.Name()
	path = childPath(cmd, f)
	finish = func() error {
		if writable != mode {
			if err := f.Chmod(mode); err != nil {
				return err
			}
		}
		return Check(name, created)
	}
	return path, finish, nil
}

// Check returns ErrChanged unless name names the file described by want.
func Check(name string, want os.FileInfo) error {
	current, err := os.Lstat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err != nil || !os.SameFile(want, current) {
		return &os.PathError{Op: "check", Path: name, Err: ErrChanged}
	}
	return nil
}

// WriteFile writes data to a new file at name, created as Create does with perm.
func WriteFile(name string, data []byte, perm os.FileMode) error {
	f, err := Create(name, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
