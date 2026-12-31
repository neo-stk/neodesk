// Package files holds what several packages do with files alike.
package files

import (
	"errors"
	"os"
	"runtime"
	"syscall"
)

// SyncDir makes a new or renamed file's name in dir last a power cut.
// Windows can't sync a folder, and a file system that can't (EINVAL) has
// nothing to do.
func SyncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if errors.Is(err, syscall.EINVAL) {
		return nil
	}
	return err
}
