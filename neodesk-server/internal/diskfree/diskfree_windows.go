//go:build windows

package diskfree

import (
	"syscall"
	"unsafe"
)

var getDiskFreeSpaceEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

// Bytes is the space below dir that the user may use, and the size of the
// disk.
func Bytes(dir string) (free, size int64, err error) {
	path, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, err
	}
	var available, total, unused uint64
	r, _, callErr := getDiskFreeSpaceEx.Call(uintptr(unsafe.Pointer(path)),
		uintptr(unsafe.Pointer(&available)), uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&unused)))
	if r == 0 {
		return 0, 0, callErr
	}
	return int64(available), int64(total), nil
}
