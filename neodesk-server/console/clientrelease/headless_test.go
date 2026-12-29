package clientrelease

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const headlessTar = "neodesk-headless-1.7.3-linux-x86_64.tar.gz"

// headlessFilesOf are the files of a release with NeoDesk Headless in it;
// change edits its manifest before it is written.
func headlessFilesOf(change func(manifest map[string]any)) map[string][]byte {
	files := map[string][]byte{
		headlessTar: []byte("linux"),
		"neodesk-headless-1.7.3-windows-x86_64.zip": []byte("windows"),
		"neodesk-headless_1.7.3_amd64.deb":          []byte("deb"),
		"neodesk-1.7.3-linux-x86_64.deb":            []byte("desktop"),
	}
	assets := []map[string]any{}
	for name, data := range files {
		if strings.HasPrefix(name, "neodesk-headless") {
			assets = append(assets, map[string]any{"name": name, "sha256": sha256Hex(data), "size": len(data)})
		}
	}
	manifest := map[string]any{"schema_version": 1, "sku": "neodesk-headless", "version": "1.7.3", "assets": assets}
	if change != nil {
		change(manifest)
	}
	files[HeadlessManifestFile], _ = json.Marshal(manifest)
	return files
}

// headlessFolder is a service whose releases lie in a folder with files,
// signed after change.
func headlessFolder(t *testing.T, change func(manifest map[string]any)) (*Service, string) {
	t.Helper()
	pub, priv := newKey(t)
	dir := t.TempDir()
	for name, data := range signedRelease(priv, headlessFilesOf(change)) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{EnvLocalDir: dir, EnvPublicKey: base64.StdEncoding.EncodeToString(pub)}
	return New(Options{DataDir: t.TempDir(), Getenv: func(k string) string { return env[k] }}), dir
}

// Only what the signed list and the manifest both name is a package, and
// only while its file is the signed one.
func TestHeadlessReleaseHoldsCheckedPackagesOnly(t *testing.T) {
	s, dir := headlessFolder(t, nil)
	if s.Headless() != nil {
		t.Fatal("a release before it was made ready")
	}
	if err := s.PrepareHeadless(context.Background()); err != nil {
		t.Fatal(err)
	}
	release := s.Headless()
	if release.Tag != "desktop-v1.7.3" || len(release.packages) != 2 {
		t.Fatalf("release %s with %v", release.Tag, release.packages)
	}
	if path, ok := release.Package(headlessTar); !ok || path != filepath.Join(dir, headlessTar) {
		t.Errorf("the package: %q %v", path, ok)
	}
	for _, name := range []string{"neodesk-headless_1.7.3_amd64.deb", "neodesk-1.7.3-linux-x86_64.deb", SumsFile, "../" + headlessTar, ""} {
		if path, ok := release.Package(name); ok {
			t.Errorf("%q is a package: %s", name, path)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, headlessTar), []byte("another program"), 0o644); err != nil {
		t.Fatal(err)
	}
	if path, ok := release.Package(headlessTar); ok {
		t.Errorf("a file that was exchanged is still handed out: %s", path)
	}
}

func TestHeadlessReleaseIsRefused(t *testing.T) {
	asset := func(m map[string]any, key string, value any) {
		for _, a := range m["assets"].([]map[string]any) {
			if a["name"] == headlessTar {
				a[key] = value
			}
		}
	}
	for name, change := range map[string]func(map[string]any){
		"another product":           func(m map[string]any) { m["sku"] = "neodesk-desktop" },
		"no version":                func(m map[string]any) { m["version"] = "" },
		"a version that is a path":  func(m map[string]any) { m["version"] = "../1.7.3" },
		"a hash the list hasn't":    func(m map[string]any) { asset(m, "sha256", strings.Repeat("0", 64)) },
		"a package without a size":  func(m map[string]any) { asset(m, "size", 0) },
		"a package that is too big": func(m map[string]any) { asset(m, "size", int64(maxPackage)+1) },
		"a package not in the list": func(m map[string]any) {
			asset(m, "name", "neodesk-headless-1.7.3-linux-aarch64.tar.gz")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := headlessFolder(t, change)
			if err := s.PrepareHeadless(context.Background()); err == nil || s.Headless() != nil {
				t.Errorf("taken: %v", err)
			}
		})
	}
	for name, spoil := range map[string]func(dir string) error{
		"no signature": func(dir string) error { return os.Remove(filepath.Join(dir, SignatureFile)) },
		"another manifest": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, HeadlessManifestFile), []byte(`{}`), 0o644)
		},
		"another list": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, SumsFile), []byte(sha256Hex(nil)+"  a\n"), 0o644)
		},
		"another package": func(dir string) error { return os.WriteFile(filepath.Join(dir, headlessTar), []byte("x"), 0o644) },
		"a list without an end": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, SumsFile), make([]byte, maxMetadata+1), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := headlessFolder(t, nil)
			if err := spoil(dir); err != nil {
				t.Fatal(err)
			}
			if err := s.PrepareHeadless(context.Background()); err == nil || s.Headless() != nil {
				t.Errorf("taken: %v", err)
			}
		})
	}
}

// From GitHub: the packages come once, before anybody asks, and signed files
// that GitHub shows under another release's tag are not taken.
func TestHeadlessReleaseFromGitHub(t *testing.T) {
	ctx := context.Background()
	pub, priv := newKey(t)
	for _, c := range []struct {
		tag   string
		taken bool
	}{{"desktop-v1.7.3", true}, {"desktop-v1.8.0", false}} {
		gh := newFakeGitHub(t, signedRelease(priv, headlessFilesOf(nil)))
		gh.prereleases, gh.filesTag = []map[string]any{{"tag_name": c.tag}}, c.tag
		s := newService(t, gh, pub, nil)
		if err := s.PrepareHeadless(ctx); !errors.Is(err, ErrUnavailable) || gh.hitsOf("/repos/"+DefaultRepo+"/releases/latest") != 0 {
			t.Fatalf("without a known release: %v", err)
		}
		s.Prime(ctx)
		for range 2 {
			if err := s.PrepareHeadless(ctx); (err == nil) != c.taken {
				t.Fatalf("%s: %v", c.tag, err)
			}
		}
		if (s.Headless() != nil) != c.taken {
			t.Errorf("%s: %v", c.tag, s.Headless())
		}
		if c.taken && gh.hitsOf("/download/"+headlessTar) != 1 || gh.hitsOf("/download/neodesk-headless_1.7.3_amd64.deb") != 0 {
			t.Errorf("%s: downloads %v", c.tag, gh.hits)
		}
	}
}

func TestReleaseWithoutHeadless(t *testing.T) {
	pub, priv := newKey(t)
	dir := t.TempDir()
	for name, data := range signedRelease(priv, packages()) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{EnvLocalDir: dir, EnvPublicKey: base64.StdEncoding.EncodeToString(pub)}
	s := New(Options{DataDir: t.TempDir(), Getenv: func(k string) string { return env[k] }})
	if err := s.PrepareHeadless(context.Background()); !errors.Is(err, ErrNoHeadless) {
		t.Error(err)
	}
}
