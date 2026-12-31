package clientrelease

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	return folderOf(t, pub, signedRelease(priv, headlessFilesOf(change)))
}

// folderOf is a service whose releases lie in a folder with exactly files.
func folderOf(t *testing.T, pub ed25519.PublicKey, files map[string][]byte) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{EnvLocalDir: dir, EnvPublicKey: base64.StdEncoding.EncodeToString(pub)}
	return New(Options{DataDir: t.TempDir(), Getenv: func(k string) string { return env[k] }}), dir
}

// packageText is what the release hands out under name, "" for nothing.
func packageText(t *testing.T, release *HeadlessRelease, name string) string {
	t.Helper()
	f, ok := release.Package(name)
	if !ok {
		return ""
	}
	return readAll(t, f)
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
	if got := packageText(t, release, headlessTar); got != "linux" {
		t.Errorf("the package: %q", got)
	}
	for _, name := range []string{"neodesk-headless_1.7.3_amd64.deb", "neodesk-1.7.3-linux-x86_64.deb", SumsFile, "../" + headlessTar, ""} {
		if got := packageText(t, release, name); got != "" {
			t.Errorf("%q is a package: %q", name, got)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, headlessTar), []byte("another program"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := packageText(t, release, headlessTar); got != "" {
		t.Errorf("a file that was exchanged is still handed out: %q", got)
	}
}

// A package is sent from the file that was checked: what takes its place
// later doesn't change what an open one reads, and is not handed out itself,
// neither a link nor other bytes with the size and time of the first.
func TestHeadlessPackageIsTheCheckedFile(t *testing.T) {
	defer func(d time.Duration) { stampSettles = d }(stampSettles)
	stampSettles = 0
	s, dir := headlessFolder(t, nil)
	if err := s.PrepareHeadless(context.Background()); err != nil {
		t.Fatal(err)
	}
	release, path := s.Headless(), filepath.Join(dir, headlessTar)
	open, ok := release.Package(headlessTar)
	if !ok {
		t.Fatal("no package")
	}
	// The served handle reads the signed bytes. Close it before the file is
	// moved below: on Windows an open file can't be renamed.
	if got := readAll(t, open); got != "linux" {
		t.Errorf("the open package reads %q", got)
	}
	open.Close()
	if _, known := s.hashed[path]; !known {
		t.Fatal("the hash is not remembered, so the rest shows nothing")
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	aside := filepath.Join(t.TempDir(), "aside")
	if err := os.Rename(path, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(aside, path); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if got := packageText(t, release, headlessTar); got != "" {
		t.Errorf("a link was followed: %q", got)
	}
	// The same file again, then written over in place
	if err := os.Rename(aside, path); err != nil {
		t.Fatal(err)
	}
	if got := packageText(t, release, headlessTar); got != "linux" {
		t.Fatalf("the signed file is back: %q", got)
	}
	time.Sleep(20 * time.Millisecond) // more than the clock of a file system's step
	if err := os.WriteFile(path, []byte("LINUX"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("the size or the time differs: %v", err)
	}
	if got := packageText(t, release, headlessTar); got != "" {
		t.Errorf("other bytes with the same size and time: %q", got)
	}
}

// tooManyPackages are the files of a release that lists one package more than
// headlessMaxPackages. There are only that many names, so one comes twice.
func tooManyPackages() map[string][]byte {
	files, assets := map[string][]byte{}, []map[string]any{}
	for _, system := range []string{"linux-x86_64", "linux-aarch64", "windows-x86_64", "windows-aarch64"} {
		for _, ext := range []string{".tar.gz", ".zip"} {
			name, data := "neodesk-headless-1.7.3-"+system+ext, []byte(system+ext)
			files[name] = data
			assets = append(assets, map[string]any{"name": name, "sha256": sha256Hex(data), "size": len(data)})
		}
	}
	assets = append(assets, assets[0])
	files[HeadlessManifestFile], _ = json.Marshal(map[string]any{
		"schema_version": 1, "sku": headlessSKU, "version": "1.7.3", "assets": assets})
	return files
}

// A folder serves the packages it has. One that is added later comes with the
// next look, and one that isn't the signed file keeps the release back.
func TestHeadlessFolderWithSomePackages(t *testing.T) {
	const other = "neodesk-headless-1.7.3-windows-x86_64.zip"
	ctx := context.Background()
	s, dir := headlessFolder(t, nil)
	if err := os.Remove(filepath.Join(dir, other)); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareHeadless(ctx); err != nil {
		t.Fatalf("without one package: %v", err)
	}
	if got := packageText(t, s.Headless(), headlessTar); got != "linux" {
		t.Errorf("the package that is there: %q", got)
	}
	if _, ok := s.Headless().Package(other); ok {
		t.Error("the missing package is handed out")
	}
	if err := os.WriteFile(filepath.Join(dir, other), []byte("windows"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareHeadless(ctx); err != nil || packageText(t, s.Headless(), other) != "windows" {
		t.Errorf("the package that was added isn't served: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, other), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareHeadless(ctx); err == nil || s.Headless() != nil {
		t.Errorf("a release with another file is served: %v", err)
	}
	for _, name := range []string{headlessTar, other} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PrepareHeadless(ctx); err == nil || errors.Is(err, ErrNoHeadless) || s.Headless() != nil {
		t.Errorf("a folder without any package: %v", err)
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
		"another product":             func(m map[string]any) { m["sku"] = "neodesk-desktop" },
		"no version":                  func(m map[string]any) { m["version"] = "" },
		"packages of another version": func(m map[string]any) { m["version"] = "1.7.4" },
		"a version that is a path":    func(m map[string]any) { m["version"] = "../1.7.3" },
		"a hash the list hasn't":      func(m map[string]any) { asset(m, "sha256", strings.Repeat("0", 64)) },
		"a package without a size":    func(m map[string]any) { asset(m, "size", 0) },
		"a package that is too big":   func(m map[string]any) { asset(m, "size", int64(maxPackage)+1) },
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
	// Everything else about these releases is right
	pub, priv := newKey(t)
	_, otherKey := newKey(t)
	manifestPlus := signedRelease(priv, headlessFilesOf(nil))
	manifestPlus[HeadlessManifestFile] = append(manifestPlus[HeadlessManifestFile], ' ')
	otherList := signedRelease(priv, headlessFilesOf(nil))
	otherList[SignatureFile] = sign(priv, sumsOf(packages()))
	for name, files := range map[string]map[string][]byte{
		"another key's signature":       signedRelease(otherKey, headlessFilesOf(nil)),
		"another list's signature":      otherList,
		"a manifest with one byte more": manifestPlus,
		"too many packages":             signedRelease(priv, tooManyPackages()),
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := folderOf(t, pub, files)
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

// A package that is gone from the cache is fetched again, and a release whose
// signed files are gone isn't served any more.
func TestHeadlessReleaseLosesFiles(t *testing.T) {
	ctx := context.Background()
	pub, priv := newKey(t)
	const tag = "desktop-v1.7.3"
	gh := newFakeGitHub(t, signedRelease(priv, headlessFilesOf(nil)))
	gh.prereleases, gh.filesTag = []map[string]any{{"tag_name": tag}}, tag
	s := newService(t, gh, pub, nil)
	s.Prime(ctx)
	if err := s.PrepareHeadless(ctx); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.cacheDir(), tag)
	if err := os.Remove(filepath.Join(dir, headlessTar)); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareHeadless(ctx); err != nil {
		t.Fatal(err)
	}
	if got := packageText(t, s.Headless(), headlessTar); got != "linux" || gh.hitsOf("/download/"+headlessTar) != 2 {
		t.Errorf("after the package was gone: %q, downloads %v", got, gh.hits)
	}
	if err := os.Remove(filepath.Join(dir, SignatureFile)); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareHeadless(ctx); err == nil || s.Headless() != nil {
		t.Errorf("without its signature the release is still served: %v", err)
	}
}

// A server that doesn't answer can't hold up the background job.
func TestHeadlessManifestHasATimeLimit(t *testing.T) {
	s, _ := headlessFolder(t, nil)
	src, err := s.headlessFiles()
	if err != nil {
		t.Fatal(err)
	}
	read, limited := src.read, false
	src.read = func(ctx context.Context, name string) ([]byte, error) {
		_, limited = ctx.Deadline()
		return read(ctx, name)
	}
	if _, err := s.readHeadless(context.Background(), src); err != nil || !limited {
		t.Errorf("time limit %v, error %v", limited, err)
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
