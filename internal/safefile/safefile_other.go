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

const existingNoFollow = 0

func linkCount(os.FileInfo) uint64 { return 0 }

func refuseSymlink(err error) error { return err }

func keepReaders(*os.File, os.FileInfo, os.FileMode) error { return nil }
