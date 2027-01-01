package files

import "os"

// Readable reports whether this process may read the file at path. Windows
// has no POSIX locks: closing one handle leaves the locks of the others.
func Readable(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
