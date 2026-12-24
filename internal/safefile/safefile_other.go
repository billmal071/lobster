//go:build !unix

package safefile

import (
	"os"
	"os/exec"
)

// ChildPath closes f and returns its name: without /dev/fd the child opens
// the file lobster created by name.
func ChildPath(cmd *exec.Cmd, f *os.File) string {
	f.Close()
	return f.Name()
}

const appendNoFollow = 0

func linkCount(os.FileInfo) uint64 { return 0 }
