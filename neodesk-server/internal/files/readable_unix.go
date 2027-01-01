//go:build !windows

package files

import "syscall"

// Readable reports whether this process may read the file at path. It asks
// the system (access) and doesn't open the file: a process that closes a file
// loses every POSIX lock it has on it, also the ones SQLite holds on the open
// database. Another program that closes the database then takes itself for the
// last one and removes the -wal and -shm files the server still writes to.
func Readable(path string) bool {
	const rOK = 4
	return syscall.Access(path, rOK) == nil
}
