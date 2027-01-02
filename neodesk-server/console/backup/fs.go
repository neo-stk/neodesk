package backup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/neodeskapp/neodesk/neodesk-server/console/safepath"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/uverror"
)

// uploadNameAllowed checks a name below a folder of an archive
// (console/uploads/, console/chat-files/, console/attachments/) before it
// is written into dir: not absolute, no "." part, and the path must stay
// in dir after the links that exist on the way are followed (safepath
// also refuses a NUL). The old console only refused names with "..".
func uploadNameAllowed(dir, rel string) bool {
	if strings.HasPrefix(rel, "/") || filepath.IsAbs(rel) {
		return false
	}
	for _, part := range strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == filepath.Separator }) {
		if part == "." {
			return false
		}
	}
	_, err := safepath.ResolveWithinRoot(filepath.Join(dir, rel), dir)
	return err == nil
}

// NodeFSError gives a file system error the text Node gave it:
// "ENOENT: no such file or directory, open '/app/data/x'". A write that
// fails after the file opened names no path ("ENOSPC: no space left on
// device, write").
func NodeFSError(err error, syscallName, path string) error {
	var pe *fs.PathError
	op := syscallName
	if errors.As(err, &pe) && pe.Op == "write" {
		op, path = "write", ""
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return err
	}
	if syscallName == "mkdir" && errno == syscall.ENOTDIR {
		// MkdirAll reports a file where the folder should be as ENOTDIR;
		// Node's recursive mkdir called it EEXIST.
		if info, statErr := os.Stat(path); statErr == nil && !info.IsDir() {
			errno = syscall.EEXIST
		}
	}
	code, text := uverror.Of(errno)
	if code == "" {
		return err
	}
	msg := code + ": " + text + ", " + op
	if path != "" {
		msg += " '" + path + "'"
	}
	return errors.New(msg)
}
