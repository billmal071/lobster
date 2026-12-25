package safefile

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
)

// The declarations in this file are the previous unlink-and-recreate API,
// kept only until every caller writes through a Stage.

var ErrLinked = ErrNotOwned

var BeforeOpen = func(name string) {}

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

func OpenAppend(name string) (*os.File, error) {
	return openChecked(name, os.O_WRONLY|os.O_APPEND)
}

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
	path = legacyChildPath(cmd, f)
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
