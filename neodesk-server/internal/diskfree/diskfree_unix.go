//go:build !windows

// Package diskfree says how much room a folder's disk has left.
package diskfree

import "syscall"

// Bytes is the space below dir that an unprivileged user may use (statfs
// bavail times bsize), and the size of the file system. Some mounts don't say
// either and answer 0 for both.
func Bytes(dir string) (free, size int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize), nil
}
