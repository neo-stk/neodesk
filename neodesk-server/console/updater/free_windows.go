//go:build !unix

package updater

import "errors"

// StatFree is unavailable on non-Unix platforms (appliance builds target Linux).
func StatFree(dir string) (free, total int64, fsID uint64, err error) {
	free, err = freeSpace(dir)
	if err != nil {
		return 0, 0, 0, err
	}
	if free < 0 {
		return 0, 0, 0, errors.New("free space unavailable")
	}
	return free, 0, 0, nil
}
