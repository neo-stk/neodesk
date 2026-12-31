//go:build !linux

package system

// topProcesses is only asked for on Linux.
func topProcesses() ([]process, error) { return nil, nil }
