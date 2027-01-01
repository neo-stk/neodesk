//go:build !windows

package backup

import (
	"os"
	"syscall"
)

// ownedLike gives the file at path the rights of the file at like, and its
// owner when root made it.
func ownedLike(like, path string) error {
	info, err := os.Stat(like)
	if err != nil {
		return err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && os.Geteuid() == 0 {
		if err := os.Lchown(path, int(st.Uid), int(st.Gid)); err != nil {
			return err
		}
	}
	return os.Chmod(path, info.Mode().Perm())
}
