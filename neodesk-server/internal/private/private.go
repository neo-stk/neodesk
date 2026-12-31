// Package private makes files and folders that only the server's account and
// administrators may open.
//
// On Windows that is an access list of their own, given in the same step that
// makes them, not the one the folder above passes on: SYSTEM, Administrators,
// the account of this process, and the service NeoDeskServer where it is
// installed. On other systems it is the mode 0600.
package private

import (
	"errors"
	"io/fs"
	"os"
)

// Write puts data into the file at path. A file that is there keeps its
// rights, a new one is private.
func Write(path string, data []byte) error {
	f, err := Create(path)
	if errors.Is(err, fs.ErrExist) {
		return os.WriteFile(path, data, 0o600)
	}
	if err != nil {
		return err
	}
	return fill(f, data)
}

// New puts data into a new private file at path. One that is there is an
// error, and one that can't be written whole is removed.
func New(path string, data []byte) error {
	f, err := Create(path)
	if err != nil {
		return err
	}
	if err := fill(f, data); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

// fill writes data into the new file f and closes it.
func fill(f *os.File, data []byte) error {
	_, err := f.Write(data)
	return errors.Join(err, f.Close())
}
