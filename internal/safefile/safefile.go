// Package safefile writes download files by staged replace: the data goes to
// a new file beside the destination, which is renamed over the destination
// once it is complete. A symlink or hard link at the destination is never
// written through, and a failed write leaves the destination as it was.
package safefile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"unicode/utf8"
)

var (
	ErrNotRegular = errors.New("not a regular file")
	ErrChanged    = errors.New("file changed while it was in use")
	ErrNotOwned   = errors.New("file is hard-linked or belongs to another user")
)

// Refused reports whether err is one of this package's refusals.
func Refused(err error) bool {
	return errors.Is(err, ErrNotRegular) || errors.Is(err, ErrChanged) || errors.Is(err, ErrNotOwned)
}

// BeforeCommit runs at the start of Commit; tests replace it.
var BeforeCommit = func(stage, dest string) {}

var beforeOpen = func(name string) {}

var randSuffix = func() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

const maxNameBytes = 255

// Stage is a file being written beside the destination it will replace.
type Stage struct {
	f       *os.File
	name    string
	dest    string
	id      os.FileInfo
	mode    os.FileMode
	current os.FileMode
	kept    bool
	closed  bool
	done    bool
}

// Begin creates an empty stage for dest under a random name in dest's
// directory. Its mode is perm under the umask, no wider than a file already
// at dest, and without group bits when that file is in another group. A
// symlink or other non-regular file at dest is refused and left alone.
func Begin(dest string, perm os.FileMode) (*Stage, error) {
	name, err := stageName(dest)
	if err != nil {
		return nil, err
	}
	return beginNamed(dest, name, perm, false)
}

// BeginAt is Begin with the fixed stage name dest+suffix. Whatever is at
// that name is unlinked first, never opened, so a stage a killed run left
// there is replaced.
func BeginAt(dest, suffix string, perm os.FileMode) (*Stage, error) {
	return beginNamed(dest, dest+suffix, perm, true)
}

func beginNamed(dest, name string, perm os.FileMode, replace bool) (*Stage, error) {
	old, err := regularOrAbsent(dest)
	if err != nil {
		return nil, err
	}
	if replace {
		os.Remove(name)
	}
	f, err := createNarrow(name, perm, old)
	if err != nil {
		return nil, err
	}
	return newStage(f, name, dest, perm, old, false)
}

// Resume is ResumeAs with the suffix ".part".
func Resume(dest string, perm os.FileMode) (*Stage, int64, error) {
	return ResumeAs(dest, ".part", perm)
}

// ResumeAs opens the stage kept at dest+suffix and returns it with its size,
// positioned at its end. A file there that is a symlink, not a regular file,
// hard-linked, not the caller's, or not writable is unlinked by name and
// replaced with an empty one. Its mode is narrowed as Begin's is, except
// that it stays readable and writable by its owner until Commit, so a kept
// one can be resumed. A failed Commit keeps the file unless its name no
// longer names it.
func ResumeAs(dest, suffix string, perm os.FileMode) (*Stage, int64, error) {
	old, err := regularOrAbsent(dest)
	if err != nil {
		return nil, 0, err
	}
	name := dest + suffix
	f, err := openOwnOrDiscard(name)
	if err != nil {
		return nil, 0, err
	}
	if f == nil {
		if f, err = createNarrow(name, perm, old); err != nil {
			return nil, 0, err
		}
	}
	s, err := newStage(f, name, dest, perm, old, true)
	if err != nil {
		return nil, 0, err
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		s.Abort()
		return nil, 0, err
	}
	return s, size, nil
}

// NoWiderThan returns perm without the permission bits the file at name
// lacks. On Windows it returns perm.
func NoWiderThan(perm os.FileMode, name string) (os.FileMode, error) {
	fi, err := os.Lstat(name)
	if err != nil {
		return 0, err
	}
	return createMode(perm, fi), nil
}

func regularOrAbsent(dest string) (os.FileInfo, error) {
	fi, err := os.Lstat(dest)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	case !fi.Mode().IsRegular():
		return nil, &os.PathError{Op: "replace", Path: dest, Err: ErrNotRegular}
	}
	return fi, nil
}

func stageName(dest string) (string, error) {
	suffix, err := randSuffix()
	if err != nil {
		return "", err
	}
	tail := "." + suffix + ".stage"
	base := filepath.Base(dest)
	if limit := maxNameBytes - 1 - len(tail); len(base) > limit {
		for limit > 0 && !utf8.RuneStart(base[limit]) {
			limit--
		}
		base = base[:limit]
	}
	return filepath.Join(filepath.Dir(dest), "."+base+tail), nil
}

var openNew = func(name string, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, mode)
}

func createExclusive(name string, mode os.FileMode) (*os.File, error) {
	f, err := openNew(name, mode)
	if errors.Is(err, fs.ErrExist) {
		return nil, &os.PathError{Op: "create", Path: name, Err: ErrChanged}
	}
	return f, err
}

// createNarrow creates name no wider than old. A file that came out in
// another group than old's is unlinked and created again without group bits,
// so no file that will hold data was ever open to that group.
func createNarrow(name string, perm os.FileMode, old os.FileInfo) (*os.File, error) {
	f, err := createExclusive(name, createMode(perm, old))
	if err != nil {
		return nil, err
	}
	id, err := f.Stat()
	if err != nil {
		f.Close()
		os.Remove(name)
		return nil, err
	}
	created := id.Mode().Perm()
	narrowed := publishMode(created, id, old)
	if narrowed == created {
		return f, nil
	}
	f.Close()
	if err := os.Remove(name); err != nil {
		return nil, err
	}
	return createExclusive(name, narrowed)
}

func newStage(f *os.File, name, dest string, perm os.FileMode, old os.FileInfo, kept bool) (*Stage, error) {
	id, err := f.Stat()
	if err != nil {
		f.Close()
		os.Remove(name)
		return nil, err
	}
	s := &Stage{f: f, name: name, dest: dest, id: id, current: id.Mode().Perm(), kept: kept}
	s.mode = publishMode(s.current&createMode(perm, old), id, old)
	if err := s.chmod(s.working()); err != nil {
		s.Abort()
		return nil, err
	}
	return s, nil
}

func (s *Stage) working() os.FileMode {
	if s.kept {
		return s.mode | 0o600
	}
	return s.mode
}

func openOwnOrDiscard(name string) (*os.File, error) {
	f, err := openChecked(name, os.O_RDWR, true)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if !Refused(err) && !errors.Is(err, fs.ErrPermission) {
		return nil, err
	}
	if rmErr := os.Remove(name); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return nil, fmt.Errorf("discarding %s: %w", name, errors.Join(err, rmErr))
	}
	return nil, nil
}

func openChecked(name string, flag int, mustOwn bool) (*os.File, error) {
	before, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, &os.PathError{Op: "open", Path: name, Err: ErrNotRegular}
	}
	// On Windows an Lstat result reads its file ID by path on first SameFile; load it now.
	os.SameFile(before, before)
	beforeOpen(name)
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
	if !singleLink(after) || mustOwn && !ownedByCaller(after) {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: name, Err: ErrNotOwned}
	}
	return f, nil
}

// Open opens the regular file at name for reading. It refuses a symlink or
// non-regular file, a file replaced between its check and its open, and, on
// Unix, a file that is hard-linked.
func Open(name string) (*os.File, error) {
	return openChecked(name, os.O_RDONLY, false)
}

// File returns the stage's open file. ChildPath may close it.
func (s *Stage) File() *os.File { return s.f }

// Truncate empties the stage and moves its write position to the start.
func (s *Stage) Truncate() error {
	if err := s.f.Truncate(0); err != nil {
		return err
	}
	_, err := s.f.Seek(0, io.SeekStart)
	return err
}

// ChildPath returns the path cmd's process should open to write the stage:
// /dev/fd/N where that reopens the stage's file, else the stage's name. The
// stage is owner-writable from this call until Commit or Keep.
func (s *Stage) ChildPath(cmd *exec.Cmd) (string, error) {
	if err := s.chmod(s.working() | 0o200); err != nil {
		return "", err
	}
	return s.childPath(cmd), nil
}

// Commit renames the stage over its destination. On failure the destination
// is left as it was and the stage is removed, except a stage from ResumeAs
// whose name still names it, which is kept. It returns ErrChanged when the
// stage's name no longer names the stage, and ErrNotRegular when a directory
// or other non-regular file is at the destination; a symlink there is
// replaced, not followed. The mode is narrowed again to a regular file now at
// the destination.
func (s *Stage) Commit() error {
	if s.done {
		return errors.New("safefile: stage already finished")
	}
	BeforeCommit(s.name, s.dest)
	if err := s.publish(); err != nil {
		if s.kept && !errors.Is(err, ErrChanged) {
			s.Keep()
		} else {
			s.Abort()
		}
		return err
	}
	s.done = true
	return nil
}

func (s *Stage) publish() error {
	cur, err := os.Lstat(s.name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err != nil || !os.SameFile(s.id, cur) {
		return &os.PathError{Op: "commit", Path: s.name, Err: ErrChanged}
	}
	dest, err := os.Lstat(s.dest)
	switch {
	case errors.Is(err, fs.ErrNotExist) || err == nil && dest.Mode()&fs.ModeSymlink != 0:
		dest = nil
	case err != nil:
		return err
	case !dest.Mode().IsRegular():
		return &os.PathError{Op: "commit", Path: s.dest, Err: ErrNotRegular}
	}
	if err := s.chmod(publishMode(s.mode, s.id, dest)); err != nil {
		return err
	}
	if closeBeforeRename {
		if err := s.close(); err != nil {
			return err
		}
	}
	if err := os.Rename(s.name, s.dest); err != nil {
		return err
	}
	return s.close()
}

// Abort removes the stage. It does nothing after Commit, Keep or Abort.
func (s *Stage) Abort() {
	if s.done {
		return
	}
	s.done = true
	s.close()
	os.Remove(s.name)
}

// Keep closes the stage and leaves its file at its name, for a later Resume.
// It does nothing after Commit, Keep or Abort.
func (s *Stage) Keep() error {
	if s.done {
		return nil
	}
	s.done = true
	err := s.chmod(s.working())
	if closeErr := s.close(); err == nil {
		err = closeErr
	}
	return err
}

func (s *Stage) close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.f.Close()
}

// WriteFile replaces name with a file holding data, through a stage created
// with perm.
func WriteFile(name string, data []byte, perm os.FileMode) error {
	s, err := Begin(name, perm)
	if err != nil {
		return err
	}
	defer s.Abort()
	if _, err := s.f.Write(data); err != nil {
		return err
	}
	return s.Commit()
}
