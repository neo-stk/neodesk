//go:build !windows

package private

import "os"

// Create makes the file at path. One that is there is an error.
func Create(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// Replace writes data into the file at path.
func Replace(path string, data []byte) error { return os.WriteFile(path, data, 0o600) }
