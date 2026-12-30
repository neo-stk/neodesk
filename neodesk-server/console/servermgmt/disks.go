package servermgmt

import (
	"regexp"
	"strconv"
	"strings"
)

// dfLine is a line of df -PTk, which GNU's and BusyBox's df print alike:
// source, type, blocks of 1 KiB, used, available, capacity, mount point.
// The source and the mount point may hold spaces.
var dfLine = regexp.MustCompile(`^(\S.*?)\s+(\S+)\s+([0-9]+)\s+([0-9]+|-)\s+(-?[0-9]+|-)\s+(?:[0-9]+%|-)\s+(/.*)$`)

// containerFiles are the files Docker mounts into every container.
var containerFiles = map[string]bool{"/etc/hosts": true, "/etc/hostname": true, "/etc/resolv.conf": true}

// parseDF reads the output of df -PTk. A device that is mounted more than
// once, which BusyBox lists each time, is listed once: at its shortest
// mount point, and at one of containerFiles only when it has no other.
func parseDF(raw string) []Disk {
	var disks []Disk
	at := map[string]int{}
	for _, line := range strings.Split(raw, "\n") {
		m := dfLine.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		bytes := func(blocks string) Num {
			n, _ := strconv.ParseFloat(blocks, 64) // "-" is 0
			return Num(n * 1024)
		}
		disk := Disk{Mount: m[6], FSType: m[2], Size: bytes(m[3]), Used: bytes(m[4]), Avail: bytes(m[5])}
		if strings.HasPrefix(m[1], "/") {
			if i, listed := at[m[1]]; listed {
				have, file := containerFiles[disks[i].Mount], containerFiles[disk.Mount]
				if have && !file || have == file && len(disk.Mount) < len(disks[i].Mount) {
					disks[i] = disk
				}
				continue
			}
			at[m[1]] = len(disks)
		}
		disks = append(disks, disk)
	}
	return disks
}

// pseudoFileSystems are left out of the disks.
var pseudoFileSystems = map[string]bool{
	"tmpfs": true, "devtmpfs": true, "squashfs": true, "overlay": true, "proc": true, "sysfs": true,
	"cgroup": true, "cgroup2": true, "devpts": true, "debugfs": true, "tracefs": true, "pstore": true,
	"autofs": true, "fusectl": true,
}

// realDisks are the file systems of at least 1 MiB that are not pseudo
// file systems.
func realDisks(all []Disk) []Disk {
	var disks []Disk
	for _, d := range all {
		if !pseudoFileSystems[d.FSType] && d.Size >= 1024*1024 {
			disks = append(disks, d)
		}
	}
	return disks
}
