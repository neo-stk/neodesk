package serverinfo

import (
	"errors"
	"syscall"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/uverror"
)

// FileError is a failed file operation with a message in the form Node
// uses, such as "ENOENT: no such file or directory, open '/etc/x'". Routes
// put the message of an error into their answer, and clients have seen
// this form. The cause is still there for errors.Is.
type FileError struct {
	// Code is Node's name for the cause, "ENOENT" for example. It is empty
	// when the cause has no such name; the message is then the cause's.
	Code string
	msg  string
	err  error
}

func (e *FileError) Error() string { return e.msg }
func (e *FileError) Unwrap() error { return e.err }

// nodeError wraps the error of a file operation. call is the system call
// Node named, and target what Node put after it: a path, or "from' -> 'to"
// for a rename.
func nodeError(err error, call, target string) error {
	if err == nil {
		return nil
	}
	var already *FileError
	if errors.As(err, &already) {
		return err
	}
	code, _ := uverror.Of(err)
	return &FileError{Code: code, msg: uverror.Message(err, call, target), err: err}
}

// nodeReadError wraps the error of reading a file. Node opens a directory
// without complaint and fails on reading it, with a message that has no
// path.
func nodeReadError(err error, path string) error {
	if err != nil && errors.Is(err, syscall.EISDIR) {
		return &FileError{Code: "EISDIR", msg: "EISDIR: illegal operation on a directory, read", err: err}
	}
	return nodeError(err, "open", path)
}
