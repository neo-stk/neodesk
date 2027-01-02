package storetest

import (
	"bytes"
	"os"
	"testing"
)

// FileLocked reports whether this process holds a POSIX lock on the file at
// path, as SQLite does on an open database. They are gone once the process
// closes any handle of its own on the file.
//
// It asks each of the process's open files for its locks. /proc/locks has
// them too, but it is read in pieces: while other programs lock and unlock,
// a line can be missing from it.
func FileLocked(t *testing.T, path string) bool {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	open, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range open {
		// The file the handle is open on, whatever its name is now. One
		// that was closed since isn't there any more
		file, err := os.Stat("/proc/self/fd/" + fd.Name())
		if err != nil || !os.SameFile(file, info) {
			continue
		}
		if locks, err := os.ReadFile("/proc/self/fdinfo/" + fd.Name()); err == nil && bytes.Contains(locks, []byte(" POSIX ")) {
			return true
		}
	}
	return false
}
