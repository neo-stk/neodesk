package httpx

import (
	"errors"
	"syscall"
)

// impossibleName says that Windows can't have a file of that name. These
// errors are not among those the syscall package counts as "not found".
func impossibleName(err error) bool {
	var code syscall.Errno
	if !errors.As(err, &code) {
		return false
	}
	switch code {
	case 123, // ERROR_INVALID_NAME: a character no name may have
		161, // ERROR_BAD_PATHNAME
		206, // ERROR_FILENAME_EXCED_RANGE: too long
		267: // ERROR_DIRECTORY: a file where the path needs a folder
		return true
	}
	return false
}
