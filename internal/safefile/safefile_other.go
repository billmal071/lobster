//go:build !unix

package safefile

import (
	"os"
	"os/exec"
)

func childPath(cmd *exec.Cmd, f *os.File) string {
	f.Close()
	return f.Name()
}

const appendNoFollow = 0

func linkCount(os.FileInfo) uint64 { return 0 }
