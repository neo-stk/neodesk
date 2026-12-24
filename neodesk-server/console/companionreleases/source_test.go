package companionreleases

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
)

func sourceNow() time.Time { return time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC) }

// versioned adds the manifest version folder and https imports derive the
// tag from, and re-signs. The SHA256SUMS cover the packages, not the
// manifest, so they stay valid.
func versioned(t *testing.T, f *releaseFixture, version string) {
	t.Helper()
	f.manifest["version"] = version
	f.sign(t)
}

// writeReleaseFiles drops every file of the release into dir.
func writeReleaseFiles(t *testing.T, dir string, f *releaseFixture) {
	t.Helper()
	for name, body := range f.files {
		writeFile(t, filepath.Join(dir, name), string(body))
	}
}

func folderService(t *testing.T, data, base, publicKey, tar string) *Service {
	t.Helper()
	return New(Options{
		DataDir: data, PublicKey: publicKey, PID: 4242, FolderDir: base,
		Now:              sourceNow,
		ListTar:          func(context.Context, []byte) (string, error) { return tar, nil },
		ImportSourceFunc: func(context.Context) (ImportSource, error) { return ImportSource{Source: SourceFolder}, nil },
	})
}

// A release dropped into the import folder is imported and checked like one
// from GitHub; its tag comes from the manifest's version.
func TestImportFromFolder(t *testing.T) {
	f := newRelease(t, zipOf(t, "agent/x.exe"))
	versioned(t, f, "2.0.0")
	base := t.TempDir()
	writeReleaseFiles(t, base, f)
	s := folderService(t, t.TempDir(), base, f.public, "agent/x\n")

	available, err := s.Available(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(available) != 1 || available[0].Tag != "companion-v2.0.0" || available[0].Imported {
		t.Fatalf("available before the import: %+v", available)
	}

	imported, err := s.Import(context.Background(), "")
	if err != nil {
		t.Fatalf("folder import: %v", err)
	}
	if imported.Tag != "companion-v2.0.0" {
		t.Errorf("imported %s", imported.Tag)
	}
	for _, name := range []string{"agent-windows.zip", "agent-linux.tar.gz"} {
		if s.ResolveAsset("companion-v2.0.0", name) == "" {
			t.Errorf("%s not stored", name)
		}
	}
	if signed, ok := s.SignedRelease("companion-v2.0.0"); !ok || !s.VerifySigned(signed) {
		t.Error("the folder release has no verifiable signed manifest")
	}
	if available, _ := s.Available(context.Background()); len(available) != 1 || !available[0].Imported {
		t.Errorf("available after the import: %+v", available)
	}
}

// An older release imported by hand lands in the cache but is never the one
// offered by itself: LatestSigned (what the automatic update and, on approval,
// the Production pin follow) stays the newest, and the automatic import refuses
// the older one on its own. neodesk#1239.
func TestOlderHandImportIsNotOffered(t *testing.T) {
	data, base := t.TempDir(), t.TempDir()
	f := newRelease(t, zipOf(t, "agent/x.exe"))
	versioned(t, f, "2.0.0")
	writeReleaseFiles(t, base, f)
	s := folderService(t, data, base, f.public, "agent/x\n")
	if _, err := s.Import(context.Background(), ""); err != nil {
		t.Fatalf("import the newest: %v", err)
	}

	// Hand-import an older release (an explicit tag, allowed).
	versioned(t, f, "1.0.0")
	writeReleaseFiles(t, base, f)
	if _, err := s.Import(context.Background(), "companion-v1.0.0"); err != nil {
		t.Fatalf("hand import the older one: %v", err)
	}

	// Both are cached, but the newest is still the one offered.
	if signed, ok := s.LatestSigned(); !ok || signed.Tag != "companion-v2.0.0" {
		t.Errorf("LatestSigned = %q, want companion-v2.0.0", signed.Tag)
	}
	// The automatic import never takes the older one by itself.
	if _, err := s.Import(context.Background(), ""); !errors.Is(err, ErrAlreadyImported) {
		t.Errorf("automatic import after an older hand import: %v", err)
	}
}

// A folder release with a wrong signature is refused, like one from GitHub.
func TestImportFromFolderBadSignature(t *testing.T) {
	f := newRelease(t, zipOf(t, "agent/x.exe"))
	versioned(t, f, "2.0.0")
	f.files["manifest.sig"] = []byte(strings.Repeat("A", 86) + "==")
	base := t.TempDir()
	writeReleaseFiles(t, base, f)
	s := folderService(t, t.TempDir(), base, f.public, "agent/x\n")
	if _, err := s.Import(context.Background(), ""); err == nil || err.Error() != "generic_agent_release_signature_invalid" {
		t.Errorf("bad folder signature: %v", err)
	}
	if entries, _ := os.ReadDir(s.Root()); len(entries) != 0 {
		t.Errorf("a refused folder release left %d entries", len(entries))
	}
}

// A folder release whose package is a symlink pointing outside the release
// folder is refused: the import never reads a file outside the base.
func TestImportFromFolderRefusesSymlinkEscape(t *testing.T) {
	f := newRelease(t, zipOf(t, "agent/x.exe"))
	versioned(t, f, "2.0.0")
	base := t.TempDir()
	writeReleaseFiles(t, base, f)
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("not a package"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "agent-linux.tar.gz")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	s := folderService(t, t.TempDir(), base, f.public, "agent/x\n")
	if _, err := s.Import(context.Background(), ""); err == nil || err.Error() != "generic_agent_release_asset_invalid" {
		t.Errorf("symlink escape: %v", err)
	}
	if entries, _ := os.ReadDir(s.Root()); len(entries) != 0 {
		t.Errorf("a refused folder release left %d entries", len(entries))
	}
}

// loopbackGuard allows loopback so an httptest mirror can be reached; the
// console's guard refuses it.
func mirrorService(t *testing.T, data, url, publicKey, tar string, client *http.Client) *Service {
	t.Helper()
	return New(Options{
		DataDir: data, PublicKey: publicKey, PID: 4242,
		Now:              sourceNow,
		Guard:            &integrations.Guard{AllowLoopback: true},
		MirrorClient:     client,
		ListTar:          func(context.Context, []byte) (string, error) { return tar, nil },
		ImportSourceFunc: func(context.Context) (ImportSource, error) { return ImportSource{Source: SourceHTTPS, URL: url}, nil },
	})
}

// mirror serves the release's files over HTTPS, with no index.json, so the
// single top-level release is offered.
func mirror(t *testing.T, f *releaseFixture) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if body, ok := f.files[name]; ok {
			_, _ = w.Write(body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A release on an HTTPS mirror is imported and checked; a wrong signature
// is refused.
func TestImportFromHTTPSMirror(t *testing.T) {
	f := newRelease(t, zipOf(t, "agent/x.exe"))
	versioned(t, f, "2.0.0")
	srv := mirror(t, f)
	s := mirrorService(t, t.TempDir(), srv.URL, f.public, "agent/x\n", srv.Client())
	imported, err := s.Import(context.Background(), "")
	if err != nil {
		t.Fatalf("mirror import: %v", err)
	}
	if imported.Tag != "companion-v2.0.0" {
		t.Errorf("imported %s", imported.Tag)
	}
	if signed, ok := s.SignedRelease("companion-v2.0.0"); !ok || !s.VerifySigned(signed) {
		t.Error("the mirror release has no verifiable signed manifest")
	}
}

func TestImportFromHTTPSMirrorBadSignature(t *testing.T) {
	f := newRelease(t, zipOf(t, "agent/x.exe"))
	versioned(t, f, "2.0.0")
	f.files["manifest.sig"] = []byte(strings.Repeat("A", 86) + "==")
	srv := mirror(t, f)
	s := mirrorService(t, t.TempDir(), srv.URL, f.public, "agent/x\n", srv.Client())
	if _, err := s.Import(context.Background(), ""); err == nil || err.Error() != "generic_agent_release_signature_invalid" {
		t.Errorf("bad mirror signature: %v", err)
	}
	if entries, _ := os.ReadDir(s.Root()); len(entries) != 0 {
		t.Errorf("a refused mirror release left %d entries", len(entries))
	}
}

// The console's guard refuses a mirror whose address resolves to loopback,
// so an import never reaches it.
func TestHTTPSMirrorRefusesLoopback(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the import reached a loopback mirror")
	}))
	t.Cleanup(srv.Close)
	s := New(Options{
		DataDir: t.TempDir(),
		Now:     sourceNow,
		ImportSourceFunc: func(context.Context) (ImportSource, error) {
			return ImportSource{Source: SourceHTTPS, URL: srv.URL}, nil
		},
	})
	_, err := s.Import(context.Background(), "")
	if err == nil || !integrations.IsBlocked(err) {
		t.Fatalf("loopback mirror not refused: %v", err)
	}
	// CheckMirrorURL refuses it before it is ever stored.
	if err := CheckMirrorURL(srv.URL); err == nil || !integrations.IsBlocked(err) {
		t.Errorf("CheckMirrorURL allowed loopback: %v", err)
	}
	if err := CheckMirrorURL("http://mirror.example/"); err == nil {
		t.Error("CheckMirrorURL allowed http")
	}
	if err := CheckMirrorURL("https://mirror.example/"); err != nil {
		t.Errorf("CheckMirrorURL refused a normal https mirror: %v", err)
	}
}

// An explicitly named older tag is imported even though the cache holds a
// newer release (the not-newer refusal is for the newest-import only), while
// a tag already in the cache is still refused.
func TestImportExplicitOlderTag(t *testing.T) {
	f := renamedRelease(t, "0.0.13")
	s := f.service(t, t.TempDir(), "companion/x\n")
	writeFile(t, filepath.Join(s.Root(), "companion-v0.0.20", "manifest.json"), `{"sku":"neodesk-companion","assets":[]}`)

	imported, err := s.Import(context.Background(), "companion-v0.0.13")
	if err != nil {
		t.Fatalf("explicit older tag: %v", err)
	}
	if imported.Tag != "companion-v0.0.13" {
		t.Errorf("imported %s", imported.Tag)
	}
	if _, err := s.Import(context.Background(), "companion-v0.0.13"); !errors.Is(err, ErrAlreadyImported) {
		t.Errorf("re-import of the same tag: %v, want already imported", err)
	}
	// An empty tag still refuses a release not newer than the cache's newest.
	older := renamedRelease(t, "0.0.12")
	s2 := older.service(t, t.TempDir(), "companion/x\n")
	writeFile(t, filepath.Join(s2.Root(), "companion-v0.0.20", "manifest.json"), `{"sku":"neodesk-companion","assets":[]}`)
	if _, err := s2.ImportLatest(context.Background()); !errors.Is(err, ErrNotNewer) {
		t.Errorf("newest import of an older release: %v, want not newer", err)
	}
}
