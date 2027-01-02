// Package uverror names the error of the system behind a failed file operation
// as libuv does, whose texts the console's answers and logs have carried since
// it ran on Node: "EACCES: permission denied, open '/etc/x'".
package uverror

import (
	"errors"
	"io/fs"
	"syscall"
)

var names = map[syscall.Errno][2]string{
	syscall.E2BIG:        {"E2BIG", "argument list too long"},
	syscall.EACCES:       {"EACCES", "permission denied"},
	syscall.EAGAIN:       {"EAGAIN", "resource temporarily unavailable"},
	syscall.EBADF:        {"EBADF", "bad file descriptor"},
	syscall.EBUSY:        {"EBUSY", "resource busy or locked"},
	syscall.EEXIST:       {"EEXIST", "file already exists"},
	syscall.EFAULT:       {"EFAULT", "bad address in system call argument"},
	syscall.EFBIG:        {"EFBIG", "file too large"},
	syscall.EINTR:        {"EINTR", "interrupted system call"},
	syscall.EINVAL:       {"EINVAL", "invalid argument"},
	syscall.EIO:          {"EIO", "i/o error"},
	syscall.EISDIR:       {"EISDIR", "illegal operation on a directory"},
	syscall.ELOOP:        {"ELOOP", "too many symbolic links encountered"},
	syscall.EMFILE:       {"EMFILE", "too many open files"},
	syscall.EMLINK:       {"EMLINK", "too many links"},
	syscall.ENAMETOOLONG: {"ENAMETOOLONG", "name too long"},
	syscall.ENFILE:       {"ENFILE", "file table overflow"},
	syscall.ENODEV:       {"ENODEV", "no such device"},
	syscall.ENOENT:       {"ENOENT", "no such file or directory"},
	syscall.ENOMEM:       {"ENOMEM", "not enough memory"},
	syscall.ENOSPC:       {"ENOSPC", "no space left on device"},
	syscall.ENOSYS:       {"ENOSYS", "function not implemented"},
	syscall.ENOTDIR:      {"ENOTDIR", "not a directory"},
	syscall.ENOTEMPTY:    {"ENOTEMPTY", "directory not empty"},
	syscall.ENOTSUP:      {"ENOTSUP", "operation not supported on socket"},
	syscall.ENXIO:        {"ENXIO", "no such device or address"},
	syscall.EPERM:        {"EPERM", "operation not permitted"},
	syscall.EPIPE:        {"EPIPE", "broken pipe"},
	syscall.EROFS:        {"EROFS", "read-only file system"},
	syscall.ESPIPE:       {"ESPIPE", "invalid seek"},
	syscall.ETXTBSY:      {"ETXTBSY", "text file is busy"},
	syscall.EXDEV:        {"EXDEV", "cross-device link not permitted"},
}

// Of returns the name and the text of the system error inside err: "ENOENT"
// and "no such file or directory". Both are "" when there is none that libuv
// knows. An error of another kind, and on Windows one of the system's own
// codes, is named by its class.
func Of(err error) (code, text string) {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		if name, known := names[errno]; known {
			return name[0], name[1]
		}
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Of(syscall.ENOENT)
	case errors.Is(err, fs.ErrExist):
		return Of(syscall.EEXIST)
	case errors.Is(err, fs.ErrPermission):
		return Of(syscall.EACCES)
	}
	return "", ""
}

// Message words a failed call on a file: "ENOENT: no such file or directory,
// stat '/opt/x'". It is err's own text when Of knows no name for it. Two paths
// are "from' -> 'to".
func Message(err error, call, path string) string {
	code, text := Of(err)
	if code == "" {
		return err.Error()
	}
	return code + ": " + text + ", " + call + " '" + path + "'"
}
