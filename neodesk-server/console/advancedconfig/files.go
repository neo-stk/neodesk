package advancedconfig

import (
	"github.com/neodeskapp/neodesk/neodesk-server/internal/uverror"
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

// Text is the content of a file in a JSON answer, written the way
// JSON.stringify writes a string: \b and \f as such, other control
// characters as \u00XX, everything else as it is.
type Text string

const hexDigits = "0123456789abcdef"

// MarshalJSON writes the text as JSON.stringify would.
func (t Text) MarshalJSON() ([]byte, error) {
	s := string(t)
	out := make([]byte, 0, len(s)+2)
	out = append(out, '"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			out = append(out, '\\', '"')
		case c == '\\':
			out = append(out, '\\', '\\')
		case c == '\b':
			out = append(out, '\\', 'b')
		case c == '\f':
			out = append(out, '\\', 'f')
		case c == '\n':
			out = append(out, '\\', 'n')
		case c == '\r':
			out = append(out, '\\', 'r')
		case c == '\t':
			out = append(out, '\\', 't')
		case c < 0x20:
			out = append(out, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xF])
		default:
			out = append(out, c)
		}
	}
	return append(out, '"'), nil
}
