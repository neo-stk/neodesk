//go:build !linux

package system

// residentBytes is not known here; the caller falls back to what the Go
// runtime has taken from the system.
func residentBytes() uint64 { return 0 }
