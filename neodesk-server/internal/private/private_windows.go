//go:build windows

package private

import (
	"errors"
	"io/fs"
	"math/rand/v2"
	"os"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

// attributes are what a new file or folder is made with: full rights for
// SYSTEM, Administrators, the account of this process and the server's service,
// and none from the folder above. A folder passes them on to what is made in it.
func attributes(folder bool) (*windows.SecurityAttributes, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	accounts := []string{"SY", "BA", user.User.Sid.String()}
	if service, _, _, err := windows.LookupSID("", `NT SERVICE\NeoDeskServer`); err == nil {
		accounts = append(accounts, service.String())
	}
	inherit := ""
	if folder {
		inherit = "OICI"
	}
	list := "D:P"
	for _, account := range accounts {
		list += "(A;" + inherit + ";FA;;;" + account + ")"
	}
	sd, err := windows.SecurityDescriptorFromString(list)
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

// Folder makes the folder path. One that is there is an error.
func Folder(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	with, err := attributes(true)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(name, with); err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

// Create makes the file at path. One that is there is an error.
func Create(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	with, err := attributes(false)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, with,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

// Replace writes data into a new private file that takes the name path.
func Replace(path string, data []byte) error {
	var f *os.File
	var err error
	for range 10 {
		f, err = Create(path + ".new-" + strconv.FormatUint(rand.Uint64(), 36))
		if !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
