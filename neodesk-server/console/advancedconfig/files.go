package advancedconfig

import (
	"github.com/neo-stk/neodesk/neodesk-server/internal/uverror"
)

// FileError is a failed file operation with the message Node gives it,
// "EACCES: permission denied, open '/etc/x'": the settings routes answer
// with it. The cause is still there for errors.Is.
type FileError struct {
	msg string
	err error
}

func (e *FileError) Error() string { return e.msg }
func (e *FileError) Unwrap() error { return e.err }

// nodeError words the error of a file operation: call is the system call
// Node names, path what it puts after it.
func nodeError(err error, call, path string) error {
	return &FileError{msg: uverror.Message(err, call, path), err: err}
}

// nodeCopyError words the error of fs.copyFile, which names both files.
func nodeCopyError(err error, from, to string) error {
	return nodeError(err, "copyfile", from+"' -> '"+to)
}
