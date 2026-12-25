package safefile

import (
	"os"
	"syscall"
)

func singleLink(f *os.File, _ os.FileInfo) bool {
	var d syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &d); err != nil {
		return false
	}
	return !hardLinked(d.NumberOfLinks)
}
