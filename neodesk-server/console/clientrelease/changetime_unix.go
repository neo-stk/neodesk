//go:build !windows

package clientrelease

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// changeTime is when the file's content or its attributes changed last.
// Unlike the modification time no program can set it.
func changeTime(f *os.File) (time.Time, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return time.Time{}, err
	}
	return time.Unix(st.Ctim.Unix()), nil
}
