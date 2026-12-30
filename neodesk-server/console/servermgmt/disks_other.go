//go:build !linux && !windows

package servermgmt

import "context"

// Disks is not known on other systems.
func Disks(context.Context) ([]Disk, error) { return nil, nil }
