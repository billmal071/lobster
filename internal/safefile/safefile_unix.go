//go:build unix

package safefile

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

var devFD = "/dev/fd"

func (s *Stage) childPath(cmd *exec.Cmd) string {
	if !devFDNames(s.f) {
		return s.name
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, s.f)
	return devFD + "/" + strconv.Itoa(2+len(cmd.ExtraFiles))
}

func devFDNames(f *os.File) bool {
	want, err := f.Stat()
	if err != nil {
		return false
	}
	probe, err := os.OpenFile(devFD+"/"+strconv.FormatUint(uint64(f.Fd()), 10), os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	defer probe.Close()
	got, err := probe.Stat()
	return err == nil && os.SameFile(want, got)
}

const existingNoFollow = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func refuseSymlink(err error) error {
	if errors.Is(err, syscall.ELOOP) {
		return fmt.Errorf("%w: %w", ErrNotRegular, err)
	}
	return err
}

type owner struct {
	uid, gid uint32
	links    uint64
}

var ownerOf = func(fi os.FileInfo) owner {
	st := fi.Sys().(*syscall.Stat_t)
	return owner{uid: st.Uid, gid: st.Gid, links: uint64(st.Nlink)}
}

func singleLink(_ *os.File, fi os.FileInfo) bool { return ownerOf(fi).links == 1 }

func ownedByCaller(fi os.FileInfo) bool { return ownerOf(fi).uid == uint32(os.Geteuid()) }

func createMode(perm os.FileMode, readers []os.FileInfo) os.FileMode {
	for _, r := range readers {
		if r != nil {
			perm &= r.Mode().Perm()
		}
	}
	return perm
}

// publishMode returns mode without the bits any of readers lacks, and
// without group bits when stage is in another group than one of them.
func publishMode(mode os.FileMode, stage os.FileInfo, readers []os.FileInfo) os.FileMode {
	for _, r := range readers {
		if r == nil {
			continue
		}
		mode &= r.Mode().Perm()
		if ownerOf(stage).gid != ownerOf(r).gid {
			mode &^= 0o070
		}
	}
	return mode
}

var chmodStage = (*os.File).Chmod

func (s *Stage) chmod(mode os.FileMode) error {
	if mode == s.current {
		return nil
	}
	if err := chmodStage(s.f, mode); err != nil {
		return err
	}
	s.current = mode
	return nil
}

// holdForRollback keeps a second descriptor of a kept stage across the
// close that precedes the rename, so the working mode can be put back
// whatever mode the stage was narrowed to.
func (s *Stage) holdForRollback() error {
	if !s.kept {
		return nil
	}
	fd, err := dupFD(s.f.Fd())
	if err != nil {
		return err
	}
	s.rollback = os.NewFile(uintptr(fd), s.name)
	return nil
}

// restoreWorkingMode puts the working mode back after a failed rename, only
// while the stage's name still names its file: one another holder has
// published keeps the mode it was published with.
func (s *Stage) restoreWorkingMode() {
	if s.rollback != nil && s.Verify() == nil && s.rollback.Chmod(s.working()) == nil {
		s.current = s.working()
	}
}

// beforeRename is the mode a stage has across the rename: its final mode,
// and for a kept stage also owner read, so that a run killed there leaves a
// part that can be opened and resumed.
func (s *Stage) beforeRename() os.FileMode {
	if s.kept {
		return s.mode | 0o400
	}
	return s.mode
}

// setFinalMode gives a kept stage, now at its destination, its exact mode
// through the descriptor held across the rename. It returns ErrModeNotFinal
// when the mode stays as it was for the rename.
func (s *Stage) setFinalMode() error {
	if s.rollback == nil || s.mode == s.current {
		return nil
	}
	if err := chmodStage(s.rollback, s.mode); err != nil {
		return fmt.Errorf("%s: %w: %v", s.dest, ErrModeNotFinal, err)
	}
	return nil
}

func (s *Stage) dropRollback() {
	if s.rollback != nil {
		s.rollback.Close()
		s.rollback = nil
	}
}

var dupFD = func(fd uintptr) (int, error) {
	return unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 0)
}

// giveOwnerReadWrite adds owner read and write bits to the file at name
// and reports the mode it had before and whether it did. It opens the file without following a
// symlink, read-only or else write-only, and changes the mode of that open
// file only if it is regular, has one link and belongs to the caller. A file it cannot open either
// way is left alone: the mode of a name is never changed.
func giveOwnerReadWrite(name string) (os.FileMode, bool) {
	for _, flag := range []int{os.O_RDONLY, os.O_WRONLY} {
		f, err := os.OpenFile(name, flag|existingNoFollow, 0)
		if err != nil {
			continue
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil || !regularSingle(fi) || !ownedByCaller(fi) {
			return 0, false
		}
		before := fi.Mode().Perm()
		return before, f.Chmod(before|0o600) == nil
	}
	return 0, false
}

func regularSingle(fi os.FileInfo) bool {
	return fi.Mode().IsRegular() && ownerOf(fi).links == 1
}

func ownSingleLink(name string, fi os.FileInfo) error {
	if !ownedByCaller(fi) || ownerOf(fi).links != 1 {
		return &os.PathError{Op: "discard", Path: name, Err: ErrNotOwned}
	}
	return nil
}
