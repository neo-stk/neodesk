package storetest

import (
	"fmt"
	"os"
	"regexp"
	"syscall"
	"testing"
)

// FileLocked reports whether this process holds a POSIX lock on the file at
// path, as SQLite does on an open database. They are gone once the process
// closes any handle of its own on the file.
func FileLocked(t *testing.T, path string) bool {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	locks, err := os.ReadFile("/proc/locks")
	if err != nil {
		t.Fatal(err)
	}
	return regexp.MustCompile(fmt.Sprintf(`(?m) POSIX .* %d [0-9a-f]+:[0-9a-f]+:%d `, os.Getpid(), info.Sys().(*syscall.Stat_t).Ino)).Match(locks)
}
