package servermgmt

import (
	"context"
	"fmt"

	"golang.org/x/sys/windows"
)

// Disks lists the local drives. One that gives no size, such as a locked
// one, is left out.
func Disks(context.Context) ([]Disk, error) {
	drives, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, fmt.Errorf("list the drives: %w", err)
	}
	var disks []Disk
	for i := range 26 {
		if drives&(1<<i) == 0 {
			continue
		}
		mount := string(rune('A'+i)) + ":"
		root, err := windows.UTF16PtrFromString(mount + `\`)
		if err != nil || windows.GetDriveType(root) != windows.DRIVE_FIXED {
			continue
		}
		var size, free uint64
		if windows.GetDiskFreeSpaceEx(root, nil, &size, &free) != nil || size == 0 {
			continue
		}
		fsType := "NTFS"
		name := make([]uint16, windows.MAX_PATH+1)
		if windows.GetVolumeInformation(root, nil, 0, nil, nil, nil, &name[0], uint32(len(name))) == nil {
			fsType = windows.UTF16ToString(name)
		}
		disks = append(disks, Disk{Mount: mount, FSType: fsType, Size: Num(size), Used: Num(size - free), Avail: Num(free)})
	}
	return disks, nil
}
