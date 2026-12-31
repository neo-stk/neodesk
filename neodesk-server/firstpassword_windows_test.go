//go:build windows

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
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

// The file with the first password is the server's and administrators' only,
// also in an open folder, whichever part of the server makes it.
func TestTheFirstPasswordsFileIsPrivate(t *testing.T) {
	path, wrote, err := writeBootstrapAdminCredentials(openFolder(t), "admin", "a made-up password")
	if err != nil || !wrote {
		t.Fatalf("wrote %v, %v", wrote, err)
	}
	expectPrivate(t, path)

	path = filepath.Join(openFolder(t), ".admin_credentials")
	if err := authn.OSFS.WritePrivate(path, []byte("Admin Password: x\n")); err != nil {
		t.Fatal(err)
	}
	expectPrivate(t, path)
}

// A new key pair and a new API key are the server's and administrators' only,
// also in an open folder.
func TestNewKeysArePrivate(t *testing.T) {
	t.Setenv("API_KEY", "")
	cfg := config.DefaultConfig()
	cfg.KeyFile = filepath.Join(openFolder(t), "id_ed25519")
	cfg.DBPath = filepath.Join(filepath.Dir(cfg.KeyFile), "db.sqlite3")
	if _, err := crypto.LoadOrGenerateKeyPair(cfg.KeyFile); err != nil {
		t.Fatal(err)
	}
	expectPrivate(t, cfg.KeyFile)

	loadAPIKey(cfg, openMainTestDB(t))
	expectPrivate(t, filepath.Join(filepath.Dir(cfg.KeyFile), ".api_key"))
}
