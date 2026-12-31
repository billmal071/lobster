//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package safefile

import "os"

var lockFile = func(*os.File) error { return errLockUnsupported }

func unlockFile(*os.File) {}

func beingRemoved(error) bool { return false }
