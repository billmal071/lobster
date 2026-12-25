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

func (s *Stage) chmod(mode os.FileMode) error {
	if mode == s.current {
		return nil
	}
	if err := s.f.Chmod(mode); err != nil {
		return err
	}
	s.current = mode
	return nil
}

// holdForRollback keeps a second descriptor of the stage across the close
// that precedes the rename, so the working mode can be put back whatever
// mode the stage was narrowed to.
func (s *Stage) holdForRollback() {
	fd, err := unix.FcntlInt(s.f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return
	}
	s.rollback = os.NewFile(uintptr(fd), s.name)
}

func (s *Stage) restoreWorkingMode() {
	if s.rollback != nil && s.rollback.Chmod(s.working()) == nil {
		s.current = s.working()
	}
}

func (s *Stage) dropRollback() {
	if s.rollback != nil {
		s.rollback.Close()
		s.rollback = nil
	}
}
