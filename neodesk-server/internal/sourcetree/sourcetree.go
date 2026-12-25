// Package sourcetree finds the server's source folder for test helpers
// that read files of the repository. runtime.Caller can't do that in a
// build with -trimpath, where it names the import path of a file instead
// of its folder.
//
// The package is for tests only.
package sourcetree

import (
	"fmt"
	"os"
	"path/filepath"
)

// go test starts a test in the folder of its package. Kept from the start,
// because some tests change the folder later.
var startDir, startErr = os.Getwd()

// Server is the neodesk-server folder: the first one with a go.mod from
// the test's folder upwards.
func Server() (string, error) {
	if startErr != nil {
		return "", fmt.Errorf("find the neodesk-server folder: %w", startErr)
	}
	for dir := startDir; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		if dir == filepath.Dir(dir) {
			return "", fmt.Errorf("find the neodesk-server folder: no go.mod in %s or above it; run the test with go test, or from its package's folder", startDir)
		}
	}
}
