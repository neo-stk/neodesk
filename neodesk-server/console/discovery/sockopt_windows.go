package discovery

import "syscall"

// socket is what the system's calls take for a socket.
type socket = syscall.Handle
