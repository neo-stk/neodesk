//go:build windows

package private

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// openFolder is a folder like one below C:\: every signed-in account may
// change it and what is made in it.
func openFolder(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;0x1301bf;;;AU)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	return dir
}

// others are the accounts in path's access list besides SYSTEM,
// Administrators, this account and the server's service.
func others(t *testing.T, path string) (list []string) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{"S-1-5-18": true, "S-1-5-32-544": true, user.User.Sid.String(): true}
	if service, _, _, err := windows.LookupSID("", `NT SERVICE\NeoDeskServer`); err == nil {
		known[service.String()] = true
	}
	found := map[string]bool{}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		if found[sid] = true; !known[sid] {
			list = append(list, sid)
		}
	}
	for _, sid := range []string{"S-1-5-18", "S-1-5-32-544", user.User.Sid.String()} {
		if !found[sid] {
			t.Errorf("%s has no entry for %s", path, sid)
		}
	}
	return list
}

// A private folder takes no rights from the one above and passes its own on.
func TestFolder(t *testing.T) {
	dir := filepath.Join(openFolder(t), "private")
	if err := Folder(dir); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "data", "file")
	if err := os.MkdirAll(filepath.Dir(file), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, filepath.Dir(file), file} {
		if got := others(t, path); len(got) > 0 {
			t.Errorf("%s is open to %v", path, got)
		}
	}
	if err := Folder(dir); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a folder that is there: %v", err)
	}
}

// A new file is private in an open folder too. Write leaves the rights of a
// file that is there, Replace doesn't.
func TestFiles(t *testing.T) {
	dir := openFolder(t)
	created, written, replaced := filepath.Join(dir, "created"), filepath.Join(dir, "written"), filepath.Join(dir, "replaced")
	f, err := Create(created)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(created); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a file that is there: %v", err)
	}
	if err := Write(written, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replaced, []byte("a longer text from before"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(replaced, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if got := others(t, replaced); len(got) != 1 {
		t.Errorf("Write changed the rights of a file that was there: %v", got)
	}
	if err := Replace(replaced, []byte("new")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{created, written, replaced} {
		if got := others(t, path); len(got) > 0 {
			t.Errorf("%s is open to %v", path, got)
		}
	}
	for _, path := range []string{written, replaced} {
		if text, err := os.ReadFile(path); err != nil || string(text) != "new" {
			t.Errorf("%s holds %q, %v", path, text, err)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 3 {
		t.Errorf("the folder holds %d files, %v", len(entries), err)
	}
}
