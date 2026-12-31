package safepath

import (
	"fmt"
	"os"
	"path/filepath"
)

// OpenRegular opens the regular file at path for reading. Anything else
// there is an error, a symbolic link too, and so is a file that took the
// place of the one that was looked at. What the caller reads and says about
// the file comes from the open one, not from its path again. Links in the
// folders above it are followed.
func OpenRegular(path string) (*os.File, error) {
	at, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !at.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	f, err := os.OpenFile(path, os.O_RDONLY|openFlags, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && (!info.Mode().IsRegular() || !os.SameFile(at, info)) {
		err = fmt.Errorf("%s changed while it was opened", filepath.Base(path))
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
