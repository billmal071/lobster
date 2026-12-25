//go:build !unix

package safefile

import (
	"os"
	"os/exec"
)

func legacyChildPath(cmd *exec.Cmd, f *os.File) string {
	f.Close()
	return f.Name()
}

func keepReaders(*os.File, os.FileInfo, os.FileMode) error { return nil }
