package companionreleases

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// A folder named like a newer tag does not change the release's tag: the
// signed manifest's version wins, so old signed files can't be presented as a
// newer release by renaming the folder. neodesk#1239.
func TestFolderNameDoesNotOverrideVersion(t *testing.T) {
	f := newRelease(t, zipOf(t, "agent/x.exe"))
	versioned(t, f, "2.0.0")
	base := t.TempDir()
	writeReleaseFiles(t, filepath.Join(base, "companion-v9.9.9"), f)
	s := folderService(t, t.TempDir(), base, f.public, "agent/x\n")

	available, err := s.Available(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(available) != 1 || available[0].Tag != "companion-v2.0.0" {
		t.Fatalf("available: %+v, want only companion-v2.0.0", available)
	}
	imported, err := s.Import(context.Background(), "")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if imported.Tag != "companion-v2.0.0" {
		t.Errorf("imported %s, want companion-v2.0.0", imported.Tag)
	}
}

// A folder import whose manifest names no version is refused: a folder must
// carry the version, so the tag can't be invented from the folder's name.
func TestFolderMissingVersionRefused(t *testing.T) {
	f := newRelease(t, zipOf(t, "agent/x.exe")) // no version set
	base := t.TempDir()
	writeReleaseFiles(t, filepath.Join(base, "companion-v9.9.9"), f)
	s := folderService(t, t.TempDir(), base, f.public, "agent/x\n")

	if _, err := s.Import(context.Background(), ""); err == nil || err.Error() != "generic_agent_release_version_missing" {
		t.Errorf("missing version: %v, want generic_agent_release_version_missing", err)
	}
}

// subMirror serves the release's files under a sub-path named by tag and an
// index.json that offers that tag, so the manifest's own version can differ
// from the tag it is served under.
func subMirror(t *testing.T, tag string, f *releaseFixture) *httptest.Server {
	t.Helper()
	index := []byte(`[{"tag":"` + tag + `"}]`)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == indexFile {
			_, _ = w.Write(index)
			return
		}
		if sub, ok := strings.CutPrefix(name, tag+"/"); ok {
			if body, ok := f.files[sub]; ok {
				_, _ = w.Write(body)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A mirror that offers a newer tag but serves an older release's signed files
// under it is refused: the signed manifest's version must be the tag's, so no
// mirror can make an old release look like a never-released newer one.
func TestMirrorTagVersionMismatchRefused(t *testing.T) {
	f := newRelease(t, zipOf(t, "agent/x.exe"))
	versioned(t, f, "2.0.0")
	srv := subMirror(t, "companion-v9.9.9", f)
	s := mirrorService(t, t.TempDir(), srv.URL, f.public, "agent/x\n", srv.Client())
	if _, err := s.Import(context.Background(), ""); err == nil || err.Error() != "generic_agent_release_version_mismatch" {
		t.Errorf("tag/version mismatch: %v, want generic_agent_release_version_mismatch", err)
	}
}

// A mirror whose manifest names no version, offered under a tag by its index,
// is refused: a mirror must carry the version.
func TestMirrorMissingVersionRefused(t *testing.T) {
	f := newRelease(t, zipOf(t, "agent/x.exe")) // no version set
	srv := subMirror(t, "companion-v9.9.9", f)
	s := mirrorService(t, t.TempDir(), srv.URL, f.public, "agent/x\n", srv.Client())
	if _, err := s.Import(context.Background(), ""); err == nil || err.Error() != "generic_agent_release_version_missing" {
		t.Errorf("missing version: %v, want generic_agent_release_version_missing", err)
	}
}

// The index and manifest are read with a small cap, not the package cap, so a
// mirror can't make the console read a huge body by serving a giant one where
// a kilobyte file belongs. neodesk#1239.
func TestMirrorMetaFileCapped(t *testing.T) {
	oversized := []byte(`{"version":"2.0.0","pad":"` + strings.Repeat("x", maxMetaBytes+1024) + `"}`)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case indexFile:
			http.NotFound(w, r)
		case ManifestFile:
			_, _ = w.Write(oversized)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	s := mirrorService(t, t.TempDir(), srv.URL, "", "agent/x\n", srv.Client())
	if _, err := s.Available(context.Background()); err == nil || err.Error() != "generic_agent_release_mirror_unreachable" {
		t.Errorf("oversized manifest: %v, want generic_agent_release_mirror_unreachable", err)
	}
}
