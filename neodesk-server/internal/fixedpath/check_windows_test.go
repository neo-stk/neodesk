//go:build windows

package fixedpath

import (
	"bytes"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// grant is an entry of an access list: rights for a well-known account,
// passed on as inherit says.
type grant struct {
	account windows.WELL_KNOWN_SID_TYPE
	rights  windows.ACCESS_MASK
	inherit uint32
}

const both = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT

// setRights gives path an access list of its own: full rights for this
// account, the system and administrators, and the grants.
func setRights(t *testing.T, path string, grants ...grant) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	entry := func(sid *windows.SID, rights windows.ACCESS_MASK, inherit uint32) windows.EXPLICIT_ACCESS {
		return windows.EXPLICIT_ACCESS{AccessPermissions: rights, AccessMode: windows.GRANT_ACCESS, Inheritance: inherit,
			Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(sid)}}
	}
	entries := []windows.EXPLICIT_ACCESS{entry(user.User.Sid, windows.GENERIC_ALL, both)}
	for _, g := range append([]grant{{windows.WinLocalSystemSid, windows.GENERIC_ALL, both}, {windows.WinBuiltinAdministratorsSid, windows.GENERIC_ALL, both}}, grants...) {
		sid, err := windows.CreateWellKnownSid(g.account)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry(sid, g.rights, g.inherit))
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

// A folder counts when only the server, administrators and the system may
// change it. A file counts with its folder, and a folder above it when
// nobody else can replace what lies in it.
func TestCheckRights(t *testing.T) {
	const (
		modify  = 0x1301BF // what "Modify" gives, as folders below C:\ pass it on
		read    = windows.GENERIC_READ | windows.GENERIC_EXECUTE
		addDirs = 0x4  // create folders, as on C:\ itself
		replace = 0x40 // delete what lies in the folder
	)
	all, users := windows.WELL_KNOWN_SID_TYPE(windows.WinAuthenticatedUserSid), windows.WELL_KNOWN_SID_TYPE(windows.WinBuiltinUsersSid)
	for _, c := range []struct {
		name          string
		folder, above []grant
		file          bool
		want          string
	}{
		{name: "nobody else"},
		{name: "nobody else, a file", file: true},
		{name: "others read", folder: []grant{{users, read, both}}, file: true},
		{name: "others modify", folder: []grant{{all, modify, both}}, want: "may be changed by"},
		{name: "others add a file beside it", folder: []grant{{users, 0x2, 0}}, file: true, want: "may be changed by"},
		{name: "others get rights on new files only", folder: []grant{{all, modify, both | windows.INHERIT_ONLY}}},
		{name: "and have them on this one", folder: []grant{{all, modify, both | windows.INHERIT_ONLY}}, file: true, want: "file may be changed by"},
		{name: "others make folders above", above: []grant{{all, addDirs, 0}}, file: true},
		{name: "others replace folders above", above: []grant{{all, replace, 0}}, want: "above may be changed by"},
	} {
		t.Run(c.name, func(t *testing.T) {
			top := t.TempDir()
			folder := filepath.Join(top, "above", "folder")
			if err := os.MkdirAll(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			setRights(t, filepath.Dir(folder), c.above...)
			setRights(t, folder, c.folder...)
			path := folder
			if c.file {
				path = filepath.Join(folder, "file")
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := check(path, top, trusted())
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

// A folder of another account, one without an access list and a link do
// not count.
func TestCheckOwnerAndKind(t *testing.T) {
	top := t.TempDir()
	folder, link := filepath.Join(top, "folder"), filepath.Join(top, "link")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	setRights(t, folder)
	expect := func(path string, allowed []*windows.SID, want string) {
		t.Helper()
		if err := check(path, top, allowed); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: got %v, want %q", path, err, want)
		}
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	expect(folder, []*windows.SID{system}, "belongs to")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, folder).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
	expect(link, trusted(), "is a link")
	if err := windows.SetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	expect(folder, trusted(), "no access list")
}

// Usable takes Windows' own folder, nothing that is missing or has a Linux
// path, and names in the log, once, what it refuses and the setting.
func TestUsable(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	dir := t.TempDir()
	if !Usable(os.Getenv("SystemRoot"), "X") {
		t.Fatalf("Windows' folder is refused: %s", out.String())
	}
	for _, path := range []string{"", "/", "/Windows", `\Windows`, filepath.Join(dir, "missing")} {
		if Usable(path, "X") {
			t.Errorf("%q is taken", path)
		}
	}
	if out.Len() > 0 {
		t.Fatalf("the log names what is not there: %s", out.String())
	}
	open := filepath.Join(dir, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	setRights(t, open, grant{windows.WinAuthenticatedUserSid, windows.GENERIC_ALL, both})
	if Usable(open, "KEYS_PATH") || Usable(open, "KEYS_PATH") {
		t.Fatal("a folder everybody may change is taken")
	}
	if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, open+" is not used") || !strings.Contains(got, "S-1-5-11") || !strings.Contains(got, "name it in KEYS_PATH") {
		t.Fatalf("the log says: %s", got)
	}
	out.Reset()
	WarnDefault(os.Getenv("SystemRoot"), "CONSOLE_DIR")
	WarnDefault(filepath.Join(dir, "missing"), "CONSOLE_DIR")
	if out.Len() > 0 {
		t.Fatalf("the log names a default folder without need: %s", out.String())
	}
	other := filepath.Join(open, "default")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	WarnDefault(other, "CONSOLE_DIR")
	if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, other+" is used, but") || !strings.Contains(got, "in CONSOLE_DIR") {
		t.Fatalf("the log says of a default folder: %s", got)
	}
	// Named from the drive on, the working folder is a folder like others.
	// A path relative to it passes, unless it leaves it.
	work := filepath.Join(open, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	for path, want := range map[string]bool{work: false, open: false, ".": true, `..\default`: false} {
		if Usable(path, "KEYS_PATH") != want {
			t.Errorf("%s: want %v", path, want)
		}
	}
	// What lies beside the program is as good as the program
	defer func(f func() (string, error)) { executable = f }(executable)
	executable = func() (string, error) { return filepath.Join(open, "neodesk-server.exe"), nil }
	if !Usable(other, "KEYS_PATH") {
		t.Error("the program's folder is refused")
	}
}
