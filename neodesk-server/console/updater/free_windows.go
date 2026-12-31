//go:build !unix

package updater

// StatFree is unavailable on non-Unix platforms (appliance builds target Linux).
func StatFree(dir string) (free, total int64, fsID uint64, err error) {
	free, err = freeSpace(dir)
	return free, 0, 0, err
}
