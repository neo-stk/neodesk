// Package files holds what several packages do with files alike: whether one
// is there, its SHA-256, replacing, copying and removing one, and making a new
// name last.
package files

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
)

// Exists reports whether there is something at path, following symbolic
// links: false for a missing path, for a link that points nowhere and for
// a path that cannot be looked at.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// SHA256 returns the SHA-256 of a file in lower-case hex, and its size.
func SHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Remove removes a file and reports whether it is gone. A missing file is
// fine; a folder in its place stays.
func Remove(path string) bool {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || info.IsDir() {
		return false
	}
	return os.Remove(path) == nil
}
