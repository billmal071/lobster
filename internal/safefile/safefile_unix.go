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

func childPath(cmd *exec.Cmd, f *os.File) string {
	if !devFDNames(f) {
		return f.Name()
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, f)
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

func linkCount(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 0
}

func refuseSymlink(err error) error {
	if errors.Is(err, syscall.ELOOP) {
		return fmt.Errorf("%w: %w", ErrNotRegular, err)
	}
	return err
}
