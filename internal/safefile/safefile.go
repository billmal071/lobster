// Package safefile writes download files by staged replace: the data goes to
// a new file beside the destination, which is renamed over the destination
// once it is complete. A symlink or hard link at the destination is never
// written through, and a failed write leaves the destination as it was.
package safefile

import (
	"crypto/rand"
	"crypto/sha256"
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

// ErrModeNotFinal is returned by Commit and Publish when the file is at its
// destination, complete, but still has the owner read bit a stage from
// ResumeAs carries across the rename. Nothing is left to retry or remove.
var ErrModeNotFinal = errors.New("published, but its final mode could not be set")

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

var renameFile = os.Rename

const maxNameBytes = 255

// Stage is a file being written beside the destination it will replace.
type Stage struct {
	f        *os.File
	name     string
	dest     string
	id       os.FileInfo
	mode     os.FileMode
	current  os.FileMode
	limits   []string
	rollback *os.File
	kept     bool
	existed  bool
	closed   bool
	done     bool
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
	return beginNamed(dest, name, perm, false, false, nil)
}

// BeginAt is Begin with the fixed stage name WorkName(dest, suffix).
// Whatever is at that name is unlinked first, never opened, so a stage a
// killed run left there is replaced. The stage is also kept no wider than
// each regular file named in noWiderThan, in mode and in group as for dest,
// when it is created and again at Commit.
func BeginAt(dest, suffix string, perm os.FileMode, noWiderThan ...string) (*Stage, error) {
	return beginNamed(dest, WorkName(dest, suffix), perm, true, false, noWiderThan)
}

// beginNamed creates the stage name for dest. With exact its final mode is
// perm without the umask, still no wider than the file at dest and each of
// limits.
func beginNamed(dest, name string, perm os.FileMode, replace, exact bool, limits []string) (*Stage, error) {
	readers, err := readersOf(dest, limits)
	if err != nil {
		return nil, err
	}
	if replace {
		os.Remove(name)
	}
	f, err := createNarrow(name, perm, readers)
	if err != nil {
		return nil, err
	}
	s, err := newStage(f, name, dest, perm, readers, false, false)
	if err != nil {
		return nil, err
	}
	if exact {
		s.mode = publishMode(createMode(perm, readers), s.id, readers)
	}
	s.limits = limits
	return s, nil
}

// readersOf returns the file at dest, nil when there is none, and the files
// at limits. It refuses a dest or limit that is not a regular file.
func readersOf(dest string, limits []string) ([]os.FileInfo, error) {
	old, err := regularOrAbsent(dest)
	if err != nil {
		return nil, err
	}
	readers := []os.FileInfo{old}
	for _, limit := range limits {
		fi, err := os.Lstat(limit)
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			return nil, &os.PathError{Op: "replace", Path: limit, Err: ErrNotRegular}
		}
		readers = append(readers, fi)
	}
	return readers, nil
}

// WorkName returns dest+suffix, the name of a working file beside dest.
// When that is longer than a file name may be, dest's base is cut short and
// a hash of the whole base is put before the suffix, so the name is the
// same on every run.
func WorkName(dest, suffix string) string {
	base := filepath.Base(dest)
	if len(base)+len(suffix) <= maxNameBytes {
		return dest + suffix
	}
	sum := sha256.Sum256([]byte(base))
	tail := "~" + hex.EncodeToString(sum[:4]) + suffix
	return filepath.Join(filepath.Dir(dest), cutToBytes(base, maxNameBytes-len(tail))+tail)
}

func cutToBytes(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	for limit > 0 && !utf8.RuneStart(name[limit]) {
		limit--
	}
	return name[:limit]
}

// Resume is ResumeAs with the suffix ".part".
func Resume(dest string, perm os.FileMode) (*Stage, int64, error) {
	return ResumeAs(dest, ".part", perm)
}

// ResumeAs opens the stage kept at WorkName(dest, suffix) and returns it with its size,
// positioned at its end. A file there that is a symlink, not a regular file,
// hard-linked or not the caller's is unlinked by name and replaced with an
// empty one. The caller's own file that lacks owner read or write bits is
// given them and resumed, and is published without the bits it lacked. Its
// mode is narrowed as BeginAt's is, to dest and
// to the files named in noWiderThan, except
// that it stays readable and writable by its owner until Commit, so a kept
// one can be resumed. A failed Commit keeps the file unless its name no
// longer names it.
func ResumeAs(dest, suffix string, perm os.FileMode, noWiderThan ...string) (*Stage, int64, error) {
	readers, err := readersOf(dest, noWiderThan)
	if err != nil {
		return nil, 0, err
	}
	name := WorkName(dest, suffix)
	f, within, err := openOwnOrDiscard(name)
	if err != nil {
		return nil, 0, err
	}
	existed := f != nil
	if !existed {
		if f, err = createNarrow(name, perm, readers); err != nil {
			return nil, 0, err
		}
	}
	s, size, err := keptStage(f, name, dest, perm, readers, noWiderThan, existed)
	if err != nil {
		return nil, 0, err
	}
	s.mode &= within
	return s, size, nil
}

// Steps of setting up a stage on its open file, variables so that tests can
// make one fail.
var (
	statStage = (*os.File).Stat
	seekEnd   = func(f *os.File) (int64, error) { return f.Seek(0, io.SeekEnd) }
)

func keptStage(f *os.File, name, dest string, perm os.FileMode, readers []os.FileInfo, limits []string, existed bool) (*Stage, int64, error) {
	s, err := newStage(f, name, dest, perm, readers, true, existed)
	if err != nil {
		return nil, 0, err
	}
	s.limits = limits
	size, err := seekEnd(f)
	if err != nil {
		s.giveUp()
		return nil, 0, err
	}
	return s, size, nil
}

// Mode is the mode Commit gives the file, as far as it is known: a Commit
// narrows it again to the files then at the destination and the limits.
func (s *Stage) Mode() os.FileMode { return s.mode }

// Info describes the stage's file as it was when the stage was opened.
func (s *Stage) Info() os.FileInfo { return s.id }

// Publish commits the file kept at WorkName(dest, suffix) as ResumeAs would
// open it, and fails without creating anything when there is none. It is
// for a finished file whose Commit failed: kept is that stage's Info and
// perm its Mode, so the retry cannot publish it wider than that Commit would
// have.
func Publish(dest, suffix string, perm os.FileMode, kept os.FileInfo, noWiderThan ...string) error {
	readers, err := readersOf(dest, noWiderThan)
	if err != nil {
		return err
	}
	name := WorkName(dest, suffix)
	f, err := openChecked(name, os.O_RDWR, true)
	if err != nil {
		return err
	}
	if fi, err := f.Stat(); err != nil || !os.SameFile(kept, fi) {
		f.Close()
		return &os.PathError{Op: "publish", Path: name, Err: ErrChanged}
	}
	s, _, err := keptStage(f, name, dest, perm, readers, noWiderThan, true)
	if err != nil {
		return err
	}
	return s.Commit()
}

// Discard removes the files at WorkName(dest, suffix) for each suffix,
// working files an earlier run left. It refuses, removing none of them, when
// one is a symlink or other non-regular file, is hard-linked or is not the
// caller's.
func Discard(dest string, suffixes ...string) error {
	var names []string
	for _, suffix := range suffixes {
		name := WorkName(dest, suffix)
		fi, err := os.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return &os.PathError{Op: "discard", Path: name, Err: ErrNotRegular}
		}
		if err := ownSingleLink(name, fi); err != nil {
			return err
		}
		names = append(names, name)
	}
	for _, name := range names {
		if err := os.Remove(name); err != nil {
			return err
		}
	}
	return nil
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
	base := cutToBytes(filepath.Base(dest), maxNameBytes-1-len(tail))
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

// createNarrow creates name no wider than each of readers. A file that came
// out in another group than one of theirs is unlinked and created again
// without group bits, so no file that will hold data was ever open to that
// group.
func createNarrow(name string, perm os.FileMode, readers []os.FileInfo) (*os.File, error) {
	f, err := createExclusive(name, createMode(perm, readers))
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
	narrowed := publishMode(created, id, readers)
	if narrowed == created {
		return f, nil
	}
	f.Close()
	if err := os.Remove(name); err != nil {
		return nil, err
	}
	return createExclusive(name, narrowed)
}

// newStage wraps f, open at name. existed says the file was there before
// this call and not created by it: such a file is left in place when the
// stage cannot be set up, and a file this call created is removed.
func newStage(f *os.File, name, dest string, perm os.FileMode, readers []os.FileInfo, kept, existed bool) (*Stage, error) {
	id, err := statStage(f)
	if err != nil {
		f.Close()
		if !existed {
			os.Remove(name)
		}
		return nil, err
	}
	s := &Stage{f: f, name: name, dest: dest, id: id, current: id.Mode().Perm(), kept: kept, existed: existed}
	s.mode = publishMode(s.current&createMode(perm, readers), id, readers)
	if err := s.chmod(s.working()); err != nil {
		s.giveUp()
		return nil, err
	}
	return s, nil
}

// giveUp ends a stage that could not be set up. A file that was there before
// the stage is left, as it may hold an earlier run's work; one the stage
// created is removed.
func (s *Stage) giveUp() {
	if s.existed {
		s.Keep()
		return
	}
	s.Abort()
}

func (s *Stage) working() os.FileMode {
	if s.kept {
		return s.mode | 0o600
	}
	return s.mode
}

// hardLinked reports whether a link count read from a Windows handle shows
// another name for the file. Zero is what a filesystem that does not count
// links reports, and is not a second name.
func hardLinked(count uint32) bool { return count > 1 }

// openOwnOrDiscard opens the caller's own file at name, nil when there is
// none or what was there had to be removed. within is the widest mode the
// file may be published with: the mode it had before owner read and write
// were added to open it, or every bit when nothing was added.
func openOwnOrDiscard(name string) (f *os.File, within os.FileMode, err error) {
	within = os.ModePerm
	f, err = openChecked(name, os.O_RDWR, true)
	if errors.Is(err, fs.ErrPermission) {
		if before, ok := giveOwnerReadWrite(name); ok {
			within = before
			f, err = openChecked(name, os.O_RDWR, true)
		}
	}
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return f, within, nil
	}
	if !Refused(err) && !errors.Is(err, fs.ErrPermission) {
		return nil, 0, err
	}
	if rmErr := os.Remove(name); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return nil, 0, fmt.Errorf("discarding %s: %w", name, errors.Join(err, rmErr))
	}
	return nil, os.ModePerm, nil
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
	if !singleLink(f, after) || mustOwn && !ownedByCaller(after) {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: name, Err: ErrNotOwned}
	}
	return f, nil
}

// Open opens the regular file at name for reading. It refuses a symlink or
// non-regular file, a file replaced between its check and its open, and a
// file that is hard-linked.
func Open(name string) (*os.File, error) {
	return openChecked(name, os.O_RDONLY, false)
}

// File returns the stage's open file. ChildPath may close it.
func (s *Stage) File() *os.File { return s.f }

// Truncate empties the stage and moves its write position to the start. It
// returns ErrChanged, changing nothing, when the stage's name no longer
// names its file: another holder of the same file may have published it.
func (s *Stage) Truncate() error {
	if err := s.Verify(); err != nil {
		return err
	}
	if err := s.f.Truncate(0); err != nil {
		return err
	}
	_, err := s.f.Seek(0, io.SeekStart)
	return err
}

// ChildPath returns the path cmd's process should open to write the stage:
// /dev/fd/N where that reopens the stage's file, else the stage's name. The
// stage is owner-readable and owner-writable from this call until Commit or
// Keep, so a later process can also read it by name.
func (s *Stage) ChildPath(cmd *exec.Cmd) (string, error) {
	if err := s.chmod(s.working() | 0o600); err != nil {
		return "", err
	}
	return s.childPath(cmd), nil
}

// Commit renames the stage over its destination. On failure the destination
// is left as it was and the stage is removed, except a stage from ResumeAs
// whose name still names it, which is kept with its working mode. It returns
// ErrChanged when the stage's name no longer names the stage, and
// ErrNotRegular when a directory or other non-regular file is at the
// destination; a symlink there is replaced, not followed. The mode is
// narrowed again to the regular file now at the destination and to the files
// now at the names given to BeginAt or ResumeAs; one of those that is gone is
// skipped, and one that cannot be read fails the Commit. A stage from
// ResumeAs keeps owner read until the rename has happened and gets its exact
// mode after it; when that last step fails Commit returns ErrModeNotFinal
// and the file is published.
func (s *Stage) Commit() error {
	if s.done {
		return errors.New("safefile: stage already finished")
	}
	BeforeCommit(s.name, s.dest)
	err := s.publish()
	if err == nil {
		s.done = true
		err = s.setFinalMode()
	} else if s.kept && !errors.Is(err, ErrChanged) {
		s.restoreWorkingMode()
		s.Keep()
	} else {
		s.Abort()
	}
	s.dropRollback()
	return err
}

// Verify returns ErrChanged unless the stage's name still names its file.
func (s *Stage) Verify() error {
	cur, err := os.Lstat(s.name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err != nil || !os.SameFile(s.id, cur) {
		return &os.PathError{Op: "verify", Path: s.name, Err: ErrChanged}
	}
	return nil
}

func (s *Stage) publish() error {
	if err := s.Verify(); err != nil {
		return err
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
	readers := []os.FileInfo{dest}
	for _, limit := range s.limits {
		fi, err := os.Lstat(limit)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		readers = append(readers, fi)
	}
	s.mode = publishMode(s.mode, s.id, readers)
	if err := s.chmod(s.beforeRename()); err != nil {
		return err
	}
	if err := s.holdForRollback(); err != nil {
		return err
	}
	if err := s.close(); err != nil {
		return err
	}
	return renameFile(s.name, s.dest)
}

// Abort removes the stage, unless its name now names another file. It does
// nothing after Commit, Keep or Abort.
func (s *Stage) Abort() {
	if s.done {
		return
	}
	s.done = true
	s.close()
	if s.Verify() == nil {
		os.Remove(s.name)
	}
}

// Keep closes the stage and leaves its file at its name, for a later Resume.
// It gives the file its working mode only while the stage's name still names
// it: a file that has been renamed away, as one another holder published, is
// closed and not changed. It does nothing after Commit, Keep or Abort.
func (s *Stage) Keep() error {
	if s.done {
		return nil
	}
	s.done = true
	var err error
	if s.Verify() == nil {
		err = s.chmod(s.working())
	}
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
	return writeStaged(name, data, perm, false)
}

// WritePrivate is WriteFile for a file only this user's processes read: its
// mode is 0600 whatever the umask, and no wider than a file at name when
// the write starts or when it is committed.
func WritePrivate(name string, data []byte) error {
	return writeStaged(name, data, 0o600, true)
}

func writeStaged(name string, data []byte, perm os.FileMode, exact bool) error {
	stage, err := stageName(name)
	if err != nil {
		return err
	}
	s, err := beginNamed(name, stage, perm, false, exact, nil)
	if err != nil {
		return err
	}
	defer s.Abort()
	if _, err := s.f.Write(data); err != nil {
		return err
	}
	return s.Commit()
}
