//go:build windows

package clientrelease

import (
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// changeTime is when the file's content or its attributes changed last.
func changeTime(f *os.File) (time.Time, error) {
	// FILE_BASIC_INFO
	var info struct {
		creation, lastAccess, lastWrite, change windows.Filetime
		attributes                              uint32
		_                                       uint32
	}
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, info.change.Nanoseconds()), nil
}
