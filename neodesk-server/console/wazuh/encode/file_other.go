//go:build !unix

package encode

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// prepareDir makes the folder when it is missing and checks it is a real
// folder, not a link. Owners and modes are left to the system's access
// lists here.
func prepareDir(dir string, group *int) (bool, error) {
	created := false
	if err := os.Mkdir(dir, FolderMode); err == nil {
		created = true
	} else if !errors.Is(err, os.ErrExist) {
		return false, err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return false, err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%s is not a folder (a link or a file is in its place)", dir)
	}
	return created, nil
}

// openInDir opens name in dir for appending, making it when it is
// missing; a link or anything but a regular file in its place is refused.
func openInDir(dir, name string) (*os.File, bool, error) {
	path := filepath.Join(dir, name)
	made := false
	if fi, err := os.Lstat(path); err == nil {
		if !fi.Mode().IsRegular() {
			return nil, false, fmt.Errorf("%s is not a regular file", path)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		made = true
	} else {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, FileMode)
	return f, made, err
}

// lockFile takes no lock here; the lease of the wiring keeps a second
// process off the file.
func lockFile(*os.File) error { return nil }
