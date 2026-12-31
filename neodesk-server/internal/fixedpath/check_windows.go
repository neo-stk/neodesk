//go:build windows

package fixedpath

import (
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/private"
)

const (
	// replaces are the rights to put another file or folder in the place
	// of one, or to take such rights.
	replaces = 0x40 | // FILE_DELETE_CHILD
		windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_ALL
	// changes are the rights to change a file or to add one to a folder too.
	changes = replaces | 0x2 | 0x4 | // FILE_WRITE_DATA, FILE_APPEND_DATA
		windows.GENERIC_WRITE
	// Windows' own installer (NT SERVICE\TrustedInstaller) and the rights
	// of whoever owns a file
	trustedInstaller = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"
	ownerRights      = "S-1-3-4"
)

// reads are the rights to read a file.
const reads = 0x1 | windows.GENERIC_READ // FILE_READ_DATA

// lookReaders is nil when only the accounts of trusted may read the file path.
func lookReaders(path string) error {
	_, err := checkOne(path, reads, trusted())
	return err
}

// makeFolder is private.Folder. Tests replace it.
var makeFolder = private.Folder

// mayMakeIn reports whether this account may make a folder in dir.
func mayMakeIn(dir string) bool {
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return false
	}
	handle, err := windows.CreateFile(name, 0x4, // FILE_ADD_SUBDIRECTORY
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return false
	}
	_ = windows.CloseHandle(handle)
	return true
}

// trusted are the accounts that may change what the server uses.
func trusted() []*windows.SID {
	var list []*windows.SID
	add := func(sid *windows.SID, err error) {
		if err == nil && sid != nil {
			list = append(list, sid)
		}
	}
	add(windows.CreateWellKnownSid(windows.WinLocalSystemSid))
	add(windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid))
	add(windows.StringToSid(trustedInstaller))
	if user, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil {
		add(user.User.Sid, nil)
	}
	// The server's service, for the commands an administrator runs
	sid, _, _, err := windows.LookupSID("", `NT SERVICE\NeoDeskServer`)
	add(sid, err)
	return list
}

// check is nil when only accounts of allowed may change path and nobody
// else may put another in its place, looked at up to the folder top, which
// is not looked at itself.
func check(path, top string, allowed []*windows.SID) error {
	rights := uint32(changes)
	for p := filepath.Clean(path); p != filepath.Clean(top) && p != filepath.Dir(p); p = filepath.Dir(p) {
		folder, err := checkOne(p, rights, allowed)
		if err != nil {
			return err
		}
		// A file's folder counts like the file: another could be added beside it
		if folder {
			rights = replaces
		}
	}
	return nil
}

// checkOne looks at path alone and reports whether it is a folder. Kind and
// rights come from one handle, which is the link's own for a link.
func checkOne(path string, rights uint32, allowed []*windows.SID) (folder bool, err error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	handle, err := windows.CreateFile(name, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false, fmt.Errorf("the rights of %s can't be read: %w", path, err)
	}
	file := os.NewFile(uintptr(handle), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return false, fmt.Errorf("%s is a link", path)
	}
	sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false, fmt.Errorf("the rights of %s can't be read: %w", path, err)
	}
	return info.IsDir(), checkRights(path, sd, rights, allowed)
}

func checkRights(path string, sd *windows.SECURITY_DESCRIPTOR, rights uint32, allowed []*windows.SID) error {
	may := func(sid *windows.SID) bool {
		for _, a := range allowed {
			if sid.Equals(a) {
				return true
			}
		}
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("%s has no owner", path)
	}
	if !may(owner) {
		return fmt.Errorf("%s belongs to %s", path, accountName(owner))
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return fmt.Errorf("%s has no access list", path)
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("the rights of %s can't be read: %w", path, err)
		}
		// An entry that denies, or that only passes on to files made
		// inside, gives nobody a right here
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return fmt.Errorf("%s has an access entry of the unknown kind %d", path, ace.Header.AceType)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if got := uint32(ace.Mask) & rights; got != 0 && !may(sid) && sid.String() != ownerRights {
			if got&changes == 0 {
				return fmt.Errorf("%s may be read by %s", path, accountName(sid))
			}
			return fmt.Errorf("%s may be changed by %s", path, accountName(sid))
		}
	}
	return nil
}

func accountName(sid *windows.SID) string {
	account, domain, _, err := sid.LookupAccount("")
	if err != nil || account == "" {
		return sid.String()
	}
	if domain != "" {
		account = domain + `\` + account
	}
	return account + " (" + sid.String() + ")"
}
