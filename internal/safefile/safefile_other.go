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

func refuseSymlink(err error) error { return err }

func ownedByCaller(os.FileInfo) bool { return true }

func createMode(perm os.FileMode, _ []os.FileInfo) os.FileMode { return perm }

func publishMode(mode os.FileMode, _ os.FileInfo, _ []os.FileInfo) os.FileMode { return mode }

func (s *Stage) chmod(os.FileMode) error { return nil }

func (s *Stage) restoreWorkingMode() {}

func (s *Stage) holdForRollback() error { return nil }

func giveOwnerReadWrite(string) (os.FileMode, bool) { return 0, false }

func (s *Stage) dropRollback() {}

func (s *Stage) beforeRename() os.FileMode { return s.mode }

func (s *Stage) setFinalMode() error { return nil }

// ownSingleLink opens the file to read its link count, which Lstat does not
// give here.
func ownSingleLink(name string, _ os.FileInfo) error {
	f, err := openChecked(name, os.O_RDONLY, true)
	if err != nil {
		return err
	}
	return f.Close()
}
