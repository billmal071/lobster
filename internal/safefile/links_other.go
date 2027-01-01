//go:build !unix && !windows

package safefile

import "os"

func singleLink(*os.File, os.FileInfo) bool { return true }
