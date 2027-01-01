package engine

import (
	"errors"
	"syscall"
)

// Windows reports a file name longer than 255 characters as ERROR_INVALID_NAME.
const errorInvalidName = syscall.Errno(123)

func isNameTooLong(err error) bool {
	return errors.Is(err, errorInvalidName)
}
