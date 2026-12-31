package servermgmt

import (
	"reflect"
	"testing"
)

// What BusyBox's df prints in a container, and lines of GNU's df: a source
// and a mount point with spaces, a file system without numbers.
func TestParseDF(t *testing.T) {
	got := realDisks(parseDF(`Filesystem           Type       1024-blocks    Used Available Capacity Mounted on
overlay              overlay    1075586784 852440428 223129972  79% /
tmpfs                tmpfs          65536         0     65536   0% /dev
/dev/sda1            ext4       1000000 600000 350000  64% /etc/hosts
/dev/sda1            ext4       1000000 600000 350000  64% /opt/neodesk
/dev/sda1            ext4       1000000 600000 350000  64% /opt/neodesk/backups
//nas/my share cifs  2000000 1 1999999  1% /mnt/nas share
/dev/sdb1 vfat 512 0 512 0% /boot/efi
fuse fuse.portal - - - - /run/user/1000/doc
`))
	want := []Disk{
		{Mount: "/opt/neodesk", FSType: "ext4", Size: 1000000 * 1024, Used: 600000 * 1024, Avail: 350000 * 1024},
		{Mount: "/mnt/nas share", FSType: "cifs", Size: 2000000 * 1024, Used: 1024, Avail: 1999999 * 1024},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}
