package clientrelease

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
)

// fakeGitHub serves one release of the client fork.
type fakeGitHub struct {
	srv   *httptest.Server
	mu    sync.Mutex
	files map[string][]byte
	hits  map[string]int
	// redirect sends asset downloads to another address.
	redirect string
	// prereleases, when set, are the fork's releases, newest first, and
	// /releases/latest answers 404 as GitHub does while a repository has
	// no stable release. The one tagged filesTag carries the files.
	prereleases []map[string]any
	filesTag    string
	// latestTag, when set with prereleases, is the tag /releases/latest
	// answers with, without files: a release of another app.
	latestTag string
}

func newFakeGitHub(t *testing.T, files map[string][]byte) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{files: files, hits: map[string]int{}}
	assets := func() []map[string]any {
		out := []map[string]any{}
		for name, data := range f.files {
			out = append(out, map[string]any{"name": name, "size": len(data), "browser_download_url": f.srv.URL + "/download/" + name})
		}
		return out
	}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.hits[r.URL.Path]++
		f.mu.Unlock()
		if r.URL.Path == "/repos/neo-stk/neodesk-client/releases/latest" {
			if f.latestTag != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": f.latestTag, "assets": []map[string]any{}})
				return
			}
			if f.prereleases != nil {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "1.4.6-dev.3", "assets": assets()})
			return
		}
		if r.URL.Path == "/repos/neo-stk/neodesk-client/releases" && f.prereleases != nil {
			list := []map[string]any{}
			for _, p := range f.prereleases {
				entry := map[string]any{"assets": []map[string]any{}}
				for k, v := range p {
					entry[k] = v
				}
				if entry["tag_name"] == f.filesTag {
					entry["assets"] = assets()
				}
				list = append(list, entry)
			}
			_ = json.NewEncoder(w).Encode(list)
			return
		}
		if name, ok := strings.CutPrefix(r.URL.Path, "/download/"); ok {
			if f.redirect != "" {
				http.Redirect(w, r, f.redirect, http.StatusFound)
				return
			}
			if data, ok := f.files[name]; ok {
				_, _ = w.Write(data)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitHub) hitsOf(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[path]
}

func sumsOf(files map[string][]byte) []byte {
	var b strings.Builder
	for name, data := range files {
		sum := sha256.Sum256(data)
		b.WriteString(hex.EncodeToString(sum[:]) + "  " + name + "\n")
	}
	return []byte(b.String())
}

func sign(key ed25519.PrivateKey, data []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, data)) + "\n")
}

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

// packages are a release's package files.
func packages() map[string][]byte {
	return map[string][]byte{
		"neodesk-1.4.6-dev.3-windows-x86_64.exe":             []byte("windows exe"),
		"neodesk-1.4.6-dev.3-linux-x86_64.deb":               []byte("debian package"),
		"neodesk-1.4.6-dev.3-linux-x86_64-portable.tar.gz":   []byte("portable tar"),
		"neodesk-1.4.6-dev.3-macos-aarch64.dmg":              []byte("disk image"),
		"neodesk-1.4.6-dev.3-windows-x86_64.msi":             []byte("not handed out"),
		"neodesk-1.4.6-dev.3-linux-x86_64-suse.rpm":          []byte("suse rpm"),
		"generator-templates-1.4.6-dev.3.tar.gz":             []byte("templates"),
		"neodesk-1.4.6-dev.3-macos-aarch64-portable.zip":     []byte("app zip"),
		"neodesk-1.4.6-dev.3-linux-aarch64.rpm":              []byte("arm rpm"),
		"neodesk-1.4.6-dev.3-windows-aarch64.tar.gz":         []byte("build folder"),
		"neodesk-1.4.6-dev.3-linux-x86_64-portable.tar.gz.x": []byte("junk"),
	}
}

// signedRelease builds a signed release of the files.
func signedRelease(key ed25519.PrivateKey, files map[string][]byte) map[string][]byte {
	out := map[string][]byte{}
	for k, v := range files {
		out[k] = v
	}
	sums := sumsOf(files)
	out[SumsFile] = sums
	out[SignatureFile] = sign(key, sums)
	return out
}

func newService(t *testing.T, gh *fakeGitHub, pub ed25519.PublicKey, env map[string]string) *Service {
	t.Helper()
	u, _ := url.Parse(gh.srv.URL)
	if env == nil {
		env = map[string]string{}
	}
	env[EnvPublicKey] = base64.StdEncoding.EncodeToString(pub)
	return New(Options{
		DataDir:      t.TempDir(),
		Getenv:       func(k string) string { return env[k] },
		HTTP:         gh.srv.Client(),
		APIBase:      gh.srv.URL,
		AllowedHosts: map[string]bool{u.Hostname(): true},
	})
}

func readAll(t *testing.T, f *os.File) string {
	t.Helper()
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSignedReleaseIsOfferedAndEachPackageDownloadedOnce(t *testing.T) {
	pub, priv := newKey(t)
	gh := newFakeGitHub(t, signedRelease(priv, packages()))
	s := newService(t, gh, pub, nil)
	ctx := context.Background()

	join, err := s.OffersForApp(ctx, KindJoin, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range join {
		got = append(got, o.OS+"/"+o.Arch+"/"+o.Format+"@"+o.Version)
	}
	want := "windows/x64/exe@1.4.6-dev.3 macos/arm64/dmg@1.4.6-dev.3 linux/x64/deb@1.4.6-dev.3 linux/x64/suse.rpm@1.4.6-dev.3 linux/x64/tar.gz@1.4.6-dev.3 linux/arm64/rpm@1.4.6-dev.3"
	if strings.Join(got, " ") != want {
		t.Fatalf("join offers %v, want %s", got, want)
	}
	support, _ := s.OffersForApp(ctx, KindSupport, "")
	if len(support) != 3 || support[2].Format != "tar.gz" {
		t.Fatalf("support offers %+v", support)
	}

	for i := 0; i < 3; i++ {
		f, offer, err := s.OpenForApp(ctx, KindJoin, "", "windows", "x64", "exe")
		if err != nil {
			t.Fatal(err)
		}
		if text := readAll(t, f); text != "windows exe" || offer.Version != "1.4.6-dev.3" {
			t.Fatalf("package %q %+v", text, offer)
		}
	}
	if n := gh.hitsOf("/download/neodesk-1.4.6-dev.3-windows-x86_64.exe"); n != 1 {
		t.Fatalf("the package was downloaded %d times", n)
	}
	f, tarOffer, err := s.OpenForApp(ctx, KindJoin, "", "linux", "x64", "tar.gz")
	if err != nil {
		t.Fatalf("linux tar.gz for a join code: %v", err)
	}
	if text := readAll(t, f); text != "portable tar" || tarOffer.Version != "1.4.6-dev.3" {
		t.Fatalf("join tar.gz package %q %+v", text, tarOffer)
	}
	if st := s.Status(ctx); !st.Verified || st.Tag != "1.4.6-dev.3" || st.Source != "github" || st.Error != "" {
		t.Fatalf("status %+v", st)
	}
}

// While the fork has published only pre-releases, the newest one that is
// no draft and whose tag can name a folder is used, as the installers do.
func TestNewestPrereleaseServesWhileThereIsNoStableRelease(t *testing.T) {
	pub, priv := newKey(t)
	gh := newFakeGitHub(t, signedRelease(priv, packages()))
	gh.filesTag = "desktop-v1.5.0-rc.1"
	gh.prereleases = []map[string]any{
		{"tag_name": "desktop-v1.6.0-rc.1", "draft": true, "prerelease": true},
		{"tag_name": "desktop/v1.5.1-rc.1", "draft": false, "prerelease": true},
		{"tag_name": "desktop-v1.5.0-rc.1", "draft": false, "prerelease": true},
		{"tag_name": "desktop-v1.4.0-rc.2", "draft": false, "prerelease": true},
	}
	s := newService(t, gh, pub, nil)
	ctx := context.Background()

	f, offer, err := s.OpenForApp(ctx, KindSupport, "", "linux", "x64", "tar.gz")
	if err != nil {
		t.Fatalf("no package from the newest pre-release: %v (status %+v)", err, s.Status(ctx))
	}
	if text := readAll(t, f); text != "portable tar" || offer.Version != "1.4.6-dev.3" {
		t.Fatalf("package %q %+v", text, offer)
	}
	if st := s.Status(ctx); st.Tag != "desktop-v1.5.0-rc.1" || !st.Verified || st.Error != "" {
		t.Fatalf("status %+v", st)
	}

	// No release of any kind
	empty := newFakeGitHub(t, signedRelease(priv, packages()))
	empty.prereleases = []map[string]any{}
	s = newService(t, empty, pub, nil)
	if _, err := s.OffersForApp(ctx, KindJoin, ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("offers without any release: %v", err)
	}
	if st := s.Status(ctx); !strings.Contains(st.Error, "no published release") {
		t.Fatalf("status without any release %+v", st)
	}
}

// The fork publishes the support agent's releases (support-v*, later
// companion-v*) as stable ones, so GitHub's latest release is often one
// of those, which has no desktop packages and no SHA256SUMS.sig. The
// desktop release is taken from the list then: the newest stable one,
// else the newest pre-release.
func TestCompanionReleaseAsLatestIsPassedOver(t *testing.T) {
	ctx := context.Background()
	pub, priv := newKey(t)
	for _, tc := range []struct {
		latest, want string
		list         []map[string]any
	}{
		{"support-v0.0.11", "desktop-v1.5.0-rc.10", []map[string]any{
			{"tag_name": "support-v0.0.11", "draft": false, "prerelease": false},
			{"tag_name": "desktop-v1.5.0-rc.10", "draft": false, "prerelease": true},
			{"tag_name": "desktop-v1.5.0-rc.9", "draft": false, "prerelease": true},
		}},
		{"companion-v0.0.12", "desktop-v1.4.9", []map[string]any{
			{"tag_name": "companion-v0.0.12", "draft": false, "prerelease": false},
			{"tag_name": "desktop-v1.5.0-rc.1", "draft": false, "prerelease": true},
			{"tag_name": "support-v0.0.11", "draft": false, "prerelease": false},
			{"tag_name": "desktop-v1.4.9", "draft": false, "prerelease": false},
		}},
	} {
		gh := newFakeGitHub(t, signedRelease(priv, packages()))
		gh.latestTag, gh.filesTag, gh.prereleases = tc.latest, tc.want, tc.list
		s := newService(t, gh, pub, nil)
		f, _, err := s.OpenForApp(ctx, KindJoin, "", "windows", "x64", "exe")
		if err != nil {
			t.Fatalf("latest %s: no package: %v (status %+v)", tc.latest, err, s.Status(ctx))
		}
		if text := readAll(t, f); text != "windows exe" {
			t.Fatalf("latest %s: package %q", tc.latest, text)
		}
		if st := s.Status(ctx); st.Tag != tc.want || !st.Verified {
			t.Fatalf("latest %s: status %+v, want tag %s", tc.latest, st, tc.want)
		}
	}
}

func TestReleaseSignedByAnotherKeyIsNotUsed(t *testing.T) {
	pub, _ := newKey(t)
	_, other := newKey(t)
	gh := newFakeGitHub(t, signedRelease(other, packages()))
	s := newService(t, gh, pub, nil)
	if _, err := s.OffersForApp(context.Background(), KindJoin, ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("offers of a release signed by another key: %v", err)
	}
	if st := s.Status(context.Background()); !strings.Contains(st.Error, "signature") {
		t.Fatalf("status %+v", st)
	}
	if n := gh.hitsOf("/download/neodesk-1.4.6-dev.3-windows-x86_64.exe"); n != 0 {
		t.Fatal("a package of an unsigned release was downloaded")
	}
}

func TestReleaseWithoutSignatureIsNotUsed(t *testing.T) {
	pub, priv := newKey(t)
	files := signedRelease(priv, packages())
	delete(files, SignatureFile)
	gh := newFakeGitHub(t, files)
	s := newService(t, gh, pub, nil)
	if _, err := s.OffersForApp(context.Background(), KindJoin, ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("offers without a signature: %v", err)
	}
}

func TestPackageThatDoesNotMatchItsChecksumIsRefused(t *testing.T) {
	pub, priv := newKey(t)
	files := signedRelease(priv, packages())
	files["neodesk-1.4.6-dev.3-windows-x86_64.exe"] = []byte("tampered exe")
	gh := newFakeGitHub(t, files)
	s := newService(t, gh, pub, nil)
	if _, _, err := s.OpenForApp(context.Background(), KindJoin, "", "windows", "x64", "exe"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a tampered package: %v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(s.cacheDir(), "*", "*.exe"))
	if len(matches) != 0 {
		t.Fatalf("the tampered package was kept: %v", matches)
	}
}

func TestDownloadsStayOnAllowedHosts(t *testing.T) {
	pub, priv := newKey(t)
	gh := newFakeGitHub(t, signedRelease(priv, packages()))
	gh.redirect = "https://evil.example/x.exe"
	s := newService(t, gh, pub, nil)
	if _, _, err := s.OpenForApp(context.Background(), KindJoin, "", "windows", "x64", "exe"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a redirect to another host: %v", err)
	}
}

func TestStoredReleaseServesWithoutGitHub(t *testing.T) {
	pub, priv := newKey(t)
	gh := newFakeGitHub(t, signedRelease(priv, packages()))
	s := newService(t, gh, pub, nil)
	ctx := context.Background()
	f, _, err := s.OpenForApp(ctx, KindJoin, "", "windows", "x64", "exe")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()

	// A restart while GitHub is gone
	again := New(Options{DataDir: s.opts.DataDir, Getenv: s.opts.Getenv, HTTP: gh.srv.Client(), APIBase: "https://127.0.0.1:1", AllowedHosts: s.opts.AllowedHosts})
	f, offer, err := again.OpenForApp(ctx, KindJoin, "", "windows", "x64", "exe")
	if err != nil {
		t.Fatalf("after a restart: %v", err)
	}
	if text := readAll(t, f); text != "windows exe" || offer.Version != "1.4.6-dev.3" {
		t.Fatalf("package %q", text)
	}
}

func TestFolderSource(t *testing.T) {
	ctx := context.Background()
	write := func(dir string, files map[string][]byte) {
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	open := func(dir string, pub ed25519.PublicKey) *Service {
		env := map[string]string{EnvLocalDir: dir, EnvPublicKey: base64.StdEncoding.EncodeToString(pub)}
		return New(Options{DataDir: t.TempDir(), Getenv: func(k string) string { return env[k] }})
	}
	pub, priv := newKey(t)

	t.Run("plain files", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, packages())
		f, offer, err := open(dir, pub).OpenForApp(ctx, KindSupport, "", "linux", "x64", "tar.gz")
		if err != nil {
			t.Fatal(err)
		}
		if text := readAll(t, f); text != "portable tar" || offer.Version != "1.4.6-dev.3" {
			t.Fatalf("package %q", text)
		}
	})
	t.Run("checksums are checked", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, signedRelease(priv, packages()))
		s := open(dir, pub)
		if st := s.Status(ctx); st.Source != "folder" || !st.Verified {
			t.Fatalf("status %+v", st)
		}
		write(dir, map[string][]byte{"neodesk-1.4.6-dev.3-linux-x86_64.deb": []byte("changed")})
		if _, _, err := s.OpenForApp(ctx, KindJoin, "", "linux", "x64", "deb"); err == nil {
			t.Fatal("a changed file was served")
		}
	})
	t.Run("a bad signature", func(t *testing.T) {
		dir := t.TempDir()
		_, other := newKey(t)
		write(dir, signedRelease(other, packages()))
		if _, err := open(dir, pub).OffersForApp(ctx, KindJoin, ""); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("offers: %v", err)
		}
	})
}

// The client packages trust the keys the server's own updates trust, so
// the release key is named in one place.
func TestCompiledKeysAreTheServersReleaseKeys(t *testing.T) {
	keys, want := Keys(""), updater.CompiledKeys()
	if len(keys) == 0 || len(keys) != len(want) {
		t.Fatalf("%d compiled keys, the updater has %d", len(keys), len(want))
	}
	for i := range keys {
		if !keys[i].Equal(want[i]) {
			t.Fatalf("key %d is not the updater's", i)
		}
	}
	if got := base64.StdEncoding.EncodeToString(keys[0]); got != "iwissiXvSjeFFsG8SdKEZq11uAtRLWCrD7Ky1vfY2n4=" {
		t.Fatalf("compiled key %s", got)
	}
}

func TestVersionFromTag(t *testing.T) {
	for _, c := range []struct{ tag, want string }{
		{"desktop-v1.7.0", "1.7.0"},
		{"desktop-v27.1.0", "27.1.0"},
		{"v1.6.1", "1.6.1"},
		{"1.6.1", "1.6.1"},
		{"", ""},
	} {
		if got := versionFromTag(c.tag); got != c.want {
			t.Errorf("versionFromTag(%q) = %q, want %q", c.tag, got, c.want)
		}
	}
}

// Prime loads the newest version once so the device list can read it
// without touching the folder again; the version is the packages', not the
// "local" tag.
func TestNewestVersionPrimedFromFolder(t *testing.T) {
	ctx := context.Background()
	pub, priv := newKey(t)
	dir := t.TempDir()
	for name, data := range signedRelease(priv, packages()) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{EnvLocalDir: dir, EnvPublicKey: base64.StdEncoding.EncodeToString(pub)}
	s := New(Options{DataDir: t.TempDir(), Getenv: func(k string) string { return env[k] }})

	if v := s.NewestVersion(); v != "" {
		t.Fatalf("before Prime NewestVersion = %q, want empty", v)
	}
	s.Prime(ctx)
	if v := s.NewestVersion(); v != "1.4.6-dev.3" {
		t.Fatalf("after Prime NewestVersion = %q, want 1.4.6-dev.3", v)
	}

	// The folder is now unreadable: NewestVersion still answers from the
	// cache, so a device list does not re-read and re-hash it.
	for name := range signedRelease(priv, packages()) {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if v := s.NewestVersion(); v != "1.4.6-dev.3" {
		t.Fatalf("NewestVersion re-read the folder: %q", v)
	}
}
