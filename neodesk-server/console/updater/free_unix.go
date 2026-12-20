//go:build unix

package updater

import "golang.org/x/sys/unix"

// StatFree returns the bytes available to an unprivileged account, total bytes,
// and filesystem device ID for the filesystem holding dir.
func StatFree(dir string) (free, total int64, fsID uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, 0, err
	}
	var s unix.Stat_t
	if err := unix.Stat(dir, &s); err != nil {
		return 0, 0, 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize), uint64(s.Dev), nil
}
