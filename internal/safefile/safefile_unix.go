//go:build unix

package safefile

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// ChildPath adds f to cmd's inherited files and returns the /dev/fd path the
// child opens to reach that same file, so the child never resolves the name
// f was created under.
func ChildPath(cmd *exec.Cmd, f *os.File) string {
	cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	return "/dev/fd/" + strconv.Itoa(2+len(cmd.ExtraFiles))
}

const appendNoFollow = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func linkCount(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 0
}
