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

var ownerOf = func(fi os.FileInfo) (owner, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return owner{}, false
	}
	return owner{uid: st.Uid, gid: st.Gid, links: uint64(st.Nlink)}, true
}

func ownedSingle(fi os.FileInfo) bool {
	o, ok := ownerOf(fi)
	return ok && o.uid == uint32(os.Geteuid()) && o.links == 1
}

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
	mine, ok := ownerOf(stage)
	theirs, okDest := ownerOf(dest)
	if !ok || !okDest || mine.gid != theirs.gid {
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
