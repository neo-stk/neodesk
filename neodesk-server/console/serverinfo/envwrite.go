package serverinfo

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// WriteEnvFile replaces an env file's content in place, which keeps its
// owner, mode and access rules; a file that is not there is created with
// mode 0600. A synced copy of the old content lies beside the file
// (path.old-*) until the new one is on the disk: without room for the copy
// the file is not touched, and when the write fails the old content goes
// back. A copy that could not be put back stays, and the error names it.
// In a folder the server may not write there is no copy.
func WriteEnvFile(path string, content []byte) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return os.WriteFile(path, content, 0o600)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	old, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	backup, err := copyBeside(path, old)
	if err != nil && !errors.Is(err, fs.ErrPermission) && !errors.Is(err, syscall.EROFS) {
		return fmt.Errorf("keep a copy of the old file: %w", err)
	}
	if err := setContent(f, content); err != nil {
		if setContent(f, old) != nil {
			if backup == "" {
				return err
			}
			// Not wrapped: callers replace the text of errors they know
			return fmt.Errorf("%v (the old content is in %s)", err, backup)
		}
		_ = os.Remove(backup)
		return err
	}
	if backup == "" {
		return nil
	}
	return os.Remove(backup)
}

// copyBeside writes content to a new file beside path, readable by its
// owner only, and returns its name.
func copyBeside(path string, content []byte) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".old-*")
	if err != nil {
		return "", err
	}
	err = setContent(f, content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// setContent makes content all that is in f and brings it to the disk; a
// variable for tests.
var setContent = func(f *os.File, content []byte) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.WriteAt(content, 0); err != nil {
		return err
	}
	return f.Sync()
}
