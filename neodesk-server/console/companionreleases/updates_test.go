package companionreleases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The import keeps the manifest as it was signed and its signature, byte
// for byte: installed Companions check them with the release key.
func TestImportKeepsTheSignedManifest(t *testing.T) {
	f := newRelease(t, zipOf(t, "agent/NeoDesk.exe"))
	s := f.service(t, t.TempDir(), "agent/\n")
	if _, err := s.ImportLatest(context.Background()); err != nil {
		t.Fatal(err)
	}
	signed, ok := s.SignedRelease("support-v2.0.0")
	if !ok {
		t.Fatal("no signed manifest after the import")
	}
	if !bytes.Equal(signed.Manifest, f.files["manifest.json"]) || !bytes.Equal(signed.Signature, f.files["manifest.sig"]) {
		t.Errorf("signed manifest %q, signature %q", signed.Manifest, signed.Signature)
	}
	// manifest.json itself is the rewritten one the console reads
	stored, _ := os.ReadFile(filepath.Join(s.Root(), "support-v2.0.0", ManifestFile))
	if bytes.Equal(stored, f.files["manifest.json"]) || !strings.Contains(string(stored), "release_tag") {
		t.Errorf("stored manifest.json: %s", stored)
	}
	if latest, ok := s.LatestSigned(); !ok || latest.Tag != "support-v2.0.0" {
		t.Errorf("LatestSigned = %+v, %v", latest, ok)
	}
}

// A package may not carry the name of a file the import writes itself,
// or it would replace the signed manifest. (manifest.json and manifest.sig
// are the release's own files, so a package can't have their names.)
func TestImportRefusesReservedNames(t *testing.T) {
	for _, name := range []string{SignedManifestFile} {
		f := newRelease(t, zipOf(t, "agent/NeoDesk.exe"))
		body := []byte("not the manifest")
		sum := sha256.Sum256(body)
		assets := f.manifest["assets"].([]any)
		f.manifest["assets"] = append(assets, map[string]any{"name": name, "sha256": hex.EncodeToString(sum[:]), "size": len(body)})
		f.sign(t)
		f.files[name] = body
		s := f.service(t, t.TempDir(), "agent/\n")
		if _, err := s.ImportLatest(context.Background()); err == nil || err.Error() != "generic_agent_release_asset_invalid" {
			t.Errorf("asset %s: %v", name, err)
		}
	}
}

// A release imported before the import kept the signed manifest offers no
// update; the newest release that has one does.
func TestLatestSignedSkipsOldImports(t *testing.T) {
	data := t.TempDir()
	s := New(Options{DataDir: data})
	writeFile(t, filepath.Join(s.Root(), "companion-v0.0.15", ManifestFile), `{"assets":[]}`)
	writeFile(t, filepath.Join(s.Root(), "companion-v0.0.14", ManifestFile), `{"assets":[]}`)
	writeFile(t, filepath.Join(s.Root(), "companion-v0.0.14", SignedManifestFile), `{"signed":1}`)
	writeFile(t, filepath.Join(s.Root(), "companion-v0.0.14", SignatureFile), "sig\n")
	writeFile(t, filepath.Join(s.Root(), "companion-v0.0.13", ManifestFile), `{"assets":[]}`)
	writeFile(t, filepath.Join(s.Root(), "companion-v0.0.13", SignedManifestFile), `{"signed":0}`)
	writeFile(t, filepath.Join(s.Root(), "companion-v0.0.13", SignatureFile), "old\n")
	latest, ok := s.LatestSigned()
	if !ok || latest.Tag != "companion-v0.0.14" || string(latest.Manifest) != `{"signed":1}` {
		t.Errorf("LatestSigned = %+v, %v", latest, ok)
	}
	if _, ok := s.SignedRelease("companion-v0.0.15"); ok {
		t.Error("a release without its signed manifest is offered")
	}
	if _, ok := s.SignedRelease("../companion-v0.0.14"); ok {
		t.Error("a tag outside the cache is read")
	}
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"0.0.15", "0.0.14", 1},
		{"0.0.9", "0.0.10", -1},
		{"0.1.0", "0.1.0", 0},
		{"1.0.0", "1.0.0-rc.1", 1},
		{"0.0.1", "", 1},
		{"", "0.0.1", -1},
		{"", "", 0},
	} {
		if got := CompareVersions(c.a, c.b); sign(got) != c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	if TagVersion("companion-v0.0.15") != "0.0.15" || TagVersion("desktop-v1.6.0") != "" {
		t.Error("TagVersion")
	}
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// The automatic import imports the newest release, notes when a release
// is there already, and does nothing at all while paused.
func TestImportIfDue(t *testing.T) {
	f := newRelease(t, zipOf(t, "agent/NeoDesk.exe"))
	s := f.service(t, t.TempDir(), "agent/\n")
	ctx := context.Background()

	if _, err := s.SetPaused(true, "admin"); err != nil {
		t.Fatal(err)
	}
	imported, state, err := s.ImportIfDue(ctx)
	if imported != nil || err != nil || !state.Paused || len(f.gh.requests) != 0 {
		t.Fatalf("paused: imported %v, %+v, %v, %d requests", imported, state, err, len(f.gh.requests))
	}
	if got := s.AutoImport(); !got.Paused || got.PausedBy != "admin" || got.PausedAt != "2026-11-10T12:00:00.000Z" || got.LastCheck != "" {
		t.Errorf("state while paused: %+v", got)
	}

	if _, err := s.SetPaused(false, "admin"); err != nil {
		t.Fatal(err)
	}
	imported, state, err = s.ImportIfDue(ctx)
	if err != nil || imported == nil || imported.Tag != "support-v2.0.0" {
		t.Fatalf("first look: %v, %v", imported, err)
	}
	if state.Paused || state.PausedBy != "" || state.LastResult != ResultImported || state.LastImport != "support-v2.0.0" || state.LastError != "" {
		t.Errorf("after the import: %+v", state)
	}

	imported, state, err = s.ImportIfDue(ctx)
	if err != nil || imported != nil || state.LastResult != ResultUpToDate || state.LastImport != "support-v2.0.0" {
		t.Errorf("second look: %v, %+v, %v", imported, state, err)
	}

	// GitHub fails: the error is kept, the last import stays
	delete(f.gh.answers, "https://api.github.com/repos/neo-stk/neodesk-client/releases?per_page=30")
	_, state, err = s.ImportIfDue(ctx)
	if err == nil || state.LastResult != ResultFailed || state.LastError == "" || state.LastImport != "support-v2.0.0" {
		t.Errorf("failed look: %+v, %v", state, err)
	}
	// The state is a file in the cache that ListCached does not take for a
	// release
	if got := s.ListCached(); len(got) != 1 {
		t.Errorf("ListCached with the state file: %+v", got)
	}
	if again := New(Options{DataDir: filepath.Dir(filepath.Dir(s.Root()))}).AutoImport(); again.LastResult != ResultFailed {
		t.Errorf("state read again: %+v", again)
	}
}

// An import by hand shows as the last import, and a failed one as the
// last look's error.
func TestRecordLook(t *testing.T) {
	s := New(Options{DataDir: t.TempDir()})
	s.RecordLook(Imported{Tag: "companion-v0.0.15"}, nil)
	if got := s.AutoImport(); got.LastImport != "companion-v0.0.15" || got.LastImportAt == "" || got.LastResult != ResultImported || got.Paused {
		t.Errorf("state: %+v", got)
	}
	s.RecordLook(Imported{}, errors.New("generic_agent_release_checksum_mismatch:a.zip"))
	if got := s.AutoImport(); got.LastResult != ResultFailed || got.LastError != "generic_agent_release_checksum_mismatch:a.zip" || got.LastImport != "companion-v0.0.15" {
		t.Errorf("after a failed import: %+v", got)
	}
}

// Pausing before any import leaves the release folder alone: its existence
// tells the portal that no release was ever imported.
func TestPausingCreatesNoReleaseFolder(t *testing.T) {
	s := New(Options{DataDir: t.TempDir()})
	if _, err := s.SetPaused(true, "admin"); err != nil {
		t.Fatal(err)
	}
	if s.CacheExists() {
		t.Error("pausing created the release folder")
	}
	if !s.AutoImport().Paused {
		t.Error("the pause is not kept")
	}
}
