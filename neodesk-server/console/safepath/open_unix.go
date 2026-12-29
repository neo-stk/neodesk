//go:build !windows

package safepath

import "syscall"

// openFlags open the file itself, never the target of a link, and don't
// wait for a writer at a pipe.
const openFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
