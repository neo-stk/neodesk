package servermgmt

import (
	"errors"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/uverror"
)

// fileError is a failed file operation worded as Node worded it:
// "ENOENT: no such file or directory, stat '/opt/x'", with a second path
// for a rename ("rename '/a' -> '/b'") and none for a read or write of an
// open file.
func fileError(err error, call, path string, dest ...string) error {
	code, text := uverror.Of(err)
	if code == "" {
		return err
	}
	msg := code + ": " + text + ", " + call
	if path != "" {
		msg += " '" + path + "'"
	}
	if len(dest) > 0 {
		msg += " -> '" + dest[0] + "'"
	}
	return errors.New(msg)
}
