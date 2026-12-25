//go:build !unix

package safefile

import (
	"os"
	"os/exec"
)

func (s *Stage) childPath(*exec.Cmd) string {
	s.close()
	return s.name
}

const existingNoFollow = 0

// Windows does not rename a file that is open.
const closeBeforeRename = true

func refuseSymlink(err error) error { return err }

func singleLink(os.FileInfo) bool { return true }

func ownedByCaller(os.FileInfo) bool { return true }

func createMode(perm os.FileMode, _ os.FileInfo) os.FileMode { return perm }

func publishMode(mode os.FileMode, _, _ os.FileInfo) os.FileMode { return mode }

func (s *Stage) chmod(os.FileMode) error { return nil }
