//go:build unix

package safefile

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

var devFD = "/dev/fd"

func childPath(cmd *exec.Cmd, f *os.File) string {
	if _, err := os.Stat(devFD); err != nil {
		return f.Name()
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	return "/dev/fd/" + strconv.Itoa(2+len(cmd.ExtraFiles))
}

const existingNoFollow = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func linkCount(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 0
}
