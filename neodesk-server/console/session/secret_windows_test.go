//go:build windows

package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// openFolder is a folder like one below C:\: every signed-in account may
// change it and what is made in it.
func openFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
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

// expectPrivate wants no entry for every signed-in account on path.
func expectPrivate(t *testing.T, path string) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if list := sd.String(); !strings.HasPrefix(list, "D:P") || strings.Contains(list, ";AU)") {
		t.Errorf("%s has the rights %s", path, list)
	}
}

// A new secret is the server's and administrators' only, also in an open
// folder, and so is its copy when that was there with open rights.
func TestANewSecretIsPrivate(t *testing.T) {
	dir := openFolder(t)
	if err := os.WriteFile(filepath.Join(dir, lastGoodFile), []byte("an earlier one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadSecret(env(), dir); err != nil {
		t.Fatal(err)
	}
	expectPrivate(t, filepath.Join(dir, secretFile))
	expectPrivate(t, filepath.Join(dir, lastGoodFile))
}
