//go:build !windows

package engine

import (
	"errors"
	"syscall"
)

func isNameTooLong(err error) bool {
	return errors.Is(err, syscall.ENAMETOOLONG)
}
