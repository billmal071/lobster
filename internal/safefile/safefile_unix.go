//go:build unix

package safefile

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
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

func singleLink(fi os.FileInfo) bool { return ownerOf(fi).links == 1 }

func ownedByCaller(fi os.FileInfo) bool { return ownerOf(fi).uid == uint32(os.Geteuid()) }

func createMode(perm os.FileMode, old os.FileInfo) os.FileMode {
	if old == nil {
		return perm
	}
	return perm & old.Mode().Perm()
}

func publishMode(mode os.FileMode, stage, dest os.FileInfo) os.FileMode {
	if dest == nil {
		return mode
	}
	mode &= dest.Mode().Perm()
	if ownerOf(stage).gid != ownerOf(dest).gid {
		mode &^= 0o070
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

// restoreWorkingMode puts a stage back to its working mode through a
// no-follow open of its name, which must give the stage's own file.
func (s *Stage) restoreWorkingMode() {
	f, err := os.OpenFile(s.name, os.O_RDONLY|existingNoFollow, 0)
	if err != nil {
		return
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !os.SameFile(s.id, fi) {
		return
	}
	if f.Chmod(s.working()) == nil {
		s.current = s.working()
	}
}
