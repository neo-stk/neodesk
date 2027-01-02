//go:build unix

package updater

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// openFolder opens dir without following symlinks on the final component.
func openFolder(dir string) (int, error) {
	return unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

// openRegular opens name inside dir without following symlinks and without
// blocking on FIFOs, verifying the target is a regular file.
func openRegular(dir, name string) (*os.File, error) {
	fd, err := openFolder(dir)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	ffd, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(ffd), filepath.Join(dir, name))
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("%s must be a regular file", name)
	}
	return file, nil
}

// takeRegularJSON atomically opens and unlinks name in dir without following
// symlinks, then decodes JSON (capped at limit bytes) into v.
func takeRegularJSON(dir, name string, limit int64, v any) error {
	fd, err := openFolder(dir)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ffd, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(ffd), filepath.Join(dir, name))
	defer file.Close()
	_ = unix.Unlinkat(fd, name, 0)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%s must be a regular file", name)
	}
	return decodeLimitedJSON(file, limit, v)
}
