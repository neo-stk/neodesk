//go:build windows

package fixedpath

import (
	"bytes"
	"errors"
	"io/fs"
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
	// Without a setting that could name it, the log advises none
	out.Reset()
	file := filepath.Join(open, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if Usable(file, "") || !strings.Contains(out.String(), "If it is yours, let only administrators") {
		t.Fatalf("the log says of a file without a setting: %s", out.String())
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

// replaceDefaults makes dirs the default folders for the test.
func replaceDefaults(t *testing.T, dirs ...string) {
	t.Helper()
	before := defaults
	defaults = dirs
	t.Cleanup(func() { defaults = before })
}

// A default folder that isn't there is made for administrators and the server
// only, below a folder everybody may change too. One that is there keeps its
// rights, and other folders are made as always.
func TestMkdirAllMakesDefaultFolders(t *testing.T) {
	const modify = 0x1301BF
	top := filepath.Join(t.TempDir(), "drive")
	if err := os.Mkdir(top, 0o700); err != nil {
		t.Fatal(err)
	}
	setRights(t, top, grant{windows.WinAuthenticatedUserSid, modify, both})
	missing, there, other := filepath.Join(top, "missing"), filepath.Join(top, "there"), filepath.Join(top, "other")
	replaceDefaults(t, missing, there)
	if err := os.Mkdir(there, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{missing, there, other} {
		if err := MkdirAll(filepath.Join(dir, "data", "uploads"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := check(filepath.Join(missing, "data", "uploads"), top, trusted()); err != nil {
		t.Errorf("a new default folder: %v", err)
	}
	for _, dir := range []string{there, other} {
		if err := check(dir, top, trusted()); err == nil || !strings.Contains(err.Error(), "S-1-5-11") {
			t.Errorf("%s: got %v, want the rights of the folder above", dir, err)
		}
	}
}

// Where this account may make no folder, the default one isn't made and the
// error says so; an os.MkdirAll after it doesn't make it either. The same error
// for a folder it could make is another one.
func TestMakeDefaultWithoutTheRight(t *testing.T) {
	top := filepath.Join(t.TempDir(), "drive")
	if err := os.Mkdir(top, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(top, "default")
	replaceDefaults(t, dir)

	before := makeFolder
	makeFolder = func(string) error { return windows.ERROR_ACCESS_DENIED }
	err := MakeDefault(dir)
	makeFolder = before
	if err == nil || errors.Is(err, fs.ErrPermission) {
		t.Errorf("refused although the account has the right: %v", err)
	}

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(D;;DCLC;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(top, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setRights(t, top) })
	if err := MakeDefault(filepath.Join(dir, "data")); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("got %v, want %v", err, fs.ErrPermission)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data", "uploads"), 0o755); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("os.MkdirAll: got %v, want %v", err, fs.ErrPermission)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("the folder is there: %v", err)
	}
}

// A secret others may read or change is named in the log with what to do, in
// a default folder only.
func TestWarnSecret(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	dir := t.TempDir()
	folder := func(name string, grants ...grant) string {
		path := filepath.Join(dir, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		setRights(t, path, grants...)
		if err := os.WriteFile(filepath.Join(path, "secret"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	readers := grant{windows.WinBuiltinUsersSid, windows.GENERIC_READ, both}
	own, read, named := folder("own"), folder("read", readers), folder("named", readers)
	open := folder("open", grant{windows.WinAuthenticatedUserSid, windows.GENERIC_ALL, both})
	replaceDefaults(t, own, read, open)
	for _, c := range []struct{ folder, want string }{
		{own, ""}, {filepath.Join(own, "missing"), ""}, {named, ""},
		{read, "may be read by"}, {open, "may be changed by"},
	} {
		out.Reset()
		WarnSecret(filepath.Join(c.folder, "secret"))
		if got := out.String(); c.want == "" && got != "" ||
			c.want != "" && (!strings.Contains(got, c.want) || !strings.Contains(got, "delete the file and restart the server")) {
			t.Errorf("%s: the log says %q, want %q", c.folder, got, c.want)
		}
	}
}

// A key others may read or change is named in the log in any folder, and the
// log doesn't say to delete it.
func TestWarnKey(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	dir := t.TempDir()
	for name, c := range map[string]struct {
		grants []grant
		want   string
	}{
		"own":  {nil, ""},
		"read": {[]grant{{windows.WinBuiltinUsersSid, windows.GENERIC_READ, both}}, "may be read by"},
		"open": {[]grant{{windows.WinAuthenticatedUserSid, windows.GENERIC_ALL, both}}, "may be changed by"},
	} {
		folder := filepath.Join(dir, name)
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		setRights(t, folder, c.grants...)
		key := filepath.Join(folder, "id_ed25519")
		if err := os.WriteFile(key, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		WarnKey(key)
		if got := out.String(); c.want == "" && got != "" || !strings.Contains(got, c.want) || strings.Contains(got, "delete") {
			t.Errorf("%s: the log says %q, want %q", name, got, c.want)
		}
	}
}
