package clientrelease

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// companionGitHub serves the client fork with a Desktop release as the
// latest one and a Companion release in the list, as the fork publishes
// them.
type companionGitHub struct {
	srv   *httptest.Server
	files map[string][]byte
	hits  map[string]int
}

func newCompanionGitHub(t *testing.T, desktop map[string][]byte, companionTag string, companion map[string][]byte) *companionGitHub {
	t.Helper()
	g := &companionGitHub{files: map[string][]byte{}, hits: map[string]int{}}
	for k, v := range desktop {
		g.files[k] = v
	}
	for k, v := range companion {
		g.files[k] = v
	}
	assets := func(files map[string][]byte) []map[string]any {
		out := []map[string]any{}
		for name, data := range files {
			out = append(out, map[string]any{"name": name, "size": len(data), "browser_download_url": g.srv.URL + "/download/" + name})
		}
		return out
	}
	g.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.hits[r.URL.Path]++
		switch {
		case r.URL.Path == "/repos/neo-stk/neodesk-client/releases/latest", r.URL.Path == "/repos/neo-stk/neodesk-client/releases/tags/desktop-v1.5.0":
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "desktop-v1.5.0", "assets": assets(desktop)})
		case r.URL.Path == "/repos/neo-stk/neodesk-client/releases":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"tag_name": "companion-v0.0.99", "draft": true, "prerelease": false, "assets": []any{}},
				{"tag_name": "companion-v0.0.98", "draft": false, "prerelease": true, "assets": []any{}},
				{"tag_name": companionTag, "draft": false, "prerelease": false, "assets": assets(companion)},
				{"tag_name": "desktop-v1.5.0", "draft": false, "prerelease": false, "assets": assets(desktop)},
			})
		case strings.HasPrefix(r.URL.Path, "/download/"):
			if data, ok := g.files[strings.TrimPrefix(r.URL.Path, "/download/")]; ok {
				_, _ = w.Write(data)
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

// companionRelease is a signed Companion release of the files: the
// manifest lists each with its SHA-256 and manifest.sig signs it.
func companionRelease(key ed25519.PrivateKey, sku string, files map[string][]byte) map[string][]byte {
	out := map[string][]byte{}
	var assets []map[string]any
	for name, data := range files {
		out[name] = data
		sum := sha256.Sum256(data)
		assets = append(assets, map[string]any{"name": name, "sha256": hex.EncodeToString(sum[:]), "size": len(data)})
	}
	manifest, _ := json.Marshal(map[string]any{"schema_version": 1, "sku": sku, "generic": true, "external_config": false, "assets": assets})
	out["manifest.json"] = manifest
	out["manifest.sig"] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, manifest)) + "\n")
	return out
}

func companionService(t *testing.T, g *companionGitHub, desktopKey, companionKey ed25519.PublicKey, env map[string]string) *Service {
	t.Helper()
	u, _ := url.Parse(g.srv.URL)
	if env == nil {
		env = map[string]string{}
	}
	env[EnvPublicKey] = base64.StdEncoding.EncodeToString(desktopKey)
	env["NEODESK_COMPANION_RELEASE_PUBLIC_KEY"] = base64.StdEncoding.EncodeToString(companionKey)
	return New(Options{
		DataDir:      t.TempDir(),
		Getenv:       func(k string) string { return env[k] },
		HTTP:         g.srv.Client(),
		APIBase:      g.srv.URL,
		AllowedHosts: map[string]bool{u.Hostname(): true},
	})
}

func desktopFiles(key ed25519.PrivateKey) map[string][]byte {
	return signedRelease(key, map[string][]byte{
		"neodesk-1.5.0-windows-x86_64.exe":           []byte("desktop exe"),
		"neodesk-1.5.0-macos-aarch64.dmg":            []byte("desktop dmg"),
		"neodesk-1.5.0-linux-x86_64-portable.tar.gz": []byte("desktop tar"),
		"neodesk-1.5.0-linux-x86_64.deb":             []byte("desktop deb"),
	})
}

func offerList(offers []Offer) string {
	var out []string
	for _, o := range offers {
		out = append(out, o.OS+"/"+o.Arch+"/"+o.Format+"@"+o.Version)
	}
	return strings.Join(out, " ")
}

func openText(t *testing.T, s *Service, kind, osName, arch, format string) string {
	t.Helper()
	f, _, err := s.OpenForApp(context.Background(), kind, "", osName, arch, format)
	if err != nil {
		t.Fatalf("open %s %s/%s/%s: %v", kind, osName, arch, format, err)
	}
	return readAll(t, f)
}

// Both quick support and invites hand out NeoDesk Companion where its
// release has the package, under the names since the rename and the ones
// before, and Desktop's package for a system it has none for. Callers
// passing AppDesktop get NeoDesk Desktop directly.
func TestQuickSupportHandsOutTheCompanion(t *testing.T) {
	for _, c := range []struct{ tag, sku, prefix string }{
		{"companion-v0.0.13", "neodesk-companion", "neodesk-companion-generic-"},
		{"support-v0.0.12", "neodesk-support", "neodesk-support-generic-"},
	} {
		t.Run(c.tag, func(t *testing.T) {
			dPub, dKey := newKey(t)
			cPub, cKey := newKey(t)
			companion := companionRelease(cKey, c.sku, map[string][]byte{
				c.prefix + "windows-x86_64.exe":   []byte("companion exe"),
				c.prefix + "windows-x86_64.msi":   []byte("companion msi"),
				c.prefix + "linux-x86_64.tar.gz":  []byte("companion tar"),
				c.prefix + "macos-aarch64.tar.gz": []byte("companion app tar"),
				c.prefix + "windows-aarch64.zip":  []byte("companion zip"),
				"neodesk-desktop-generic-x.exe":   []byte("not ours"),
				c.prefix + "windows-x86_64.exe.x": []byte("junk"),
			})
			g := newCompanionGitHub(t, desktopFiles(dKey), c.tag, companion)
			s := companionService(t, g, dPub, cPub, nil)
			version := strings.TrimPrefix(strings.TrimPrefix(c.tag, "companion-v"), "support-v")
			support, err := s.OffersForApp(context.Background(), KindSupport, "")
			if err != nil {
				t.Fatal(err)
			}
			want := "windows/x64/exe@" + version + " macos/arm64/dmg@1.5.0 linux/x64/tar.gz@" + version
			if got := offerList(support); got != want {
				t.Fatalf("support offers %s, want %s", got, want)
			}
			if got := openText(t, s, KindSupport, "windows", "x64", "exe"); got != "companion exe" {
				t.Errorf("quick support package for Windows: %q, want the Companion's", got)
			}
			if got := openText(t, s, KindSupport, "linux", "x64", "tar.gz"); got != "companion tar" {
				t.Errorf("quick support package for Linux: %q, want the Companion's", got)
			}
			if got := openText(t, s, KindSupport, "macos", "arm64", "dmg"); got != "desktop dmg" {
				t.Errorf("quick support package for macOS: %q, want Desktop's while the Companion has no dmg", got)
			}
			if got := openText(t, s, KindJoin, "windows", "x64", "exe"); got != "companion exe" {
				t.Errorf("invite package for Windows: %q, want the Companion's", got)
			}
			if got := openText(t, s, KindJoin, "linux", "x64", "tar.gz"); got != "desktop tar" {
				t.Errorf("invite package for Linux tar.gz: %q, want Desktop's", got)
			}
			if got := openText(t, s, KindJoin, "macos", "arm64", "dmg"); got != "desktop dmg" {
				t.Errorf("invite package for macOS: %q, want Desktop's while the Companion has no dmg", got)
			}
			if got := openText(t, s, KindJoin, "linux", "x64", "deb"); got != "desktop deb" {
				t.Errorf("invite package for Linux deb: %q, want Desktop's", got)
			}
			join, _ := s.OffersForApp(context.Background(), KindJoin, "")
			wantJoin := "windows/x64/exe@" + version + " macos/arm64/dmg@1.5.0 linux/x64/deb@1.5.0 linux/x64/tar.gz@1.5.0"
			if got := offerList(join); got != wantJoin {
				t.Errorf("join offers %s, want %s", got, wantJoin)
			}
			// Each offer names the app its file installs
			for _, o := range join {
				want := AppDesktop
				if o.Version == version {
					want = AppCompanion
				}
				if o.App != want {
					t.Errorf("join offer %s names %q, want %q", o.key(), o.App, want)
				}
			}
			desktopJoin, err := s.OffersForApp(context.Background(), KindJoin, AppDesktop)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := offerList(desktopJoin), "windows/x64/exe@1.5.0 macos/arm64/dmg@1.5.0 linux/x64/deb@1.5.0 linux/x64/tar.gz@1.5.0"; got != want {
				t.Errorf("desktop join offers %s, want %s", got, want)
			}
			f, _, err := s.OpenForApp(context.Background(), KindJoin, AppDesktop, "windows", "x64", "exe")
			if err != nil {
				t.Fatal(err)
			}
			if got := readAll(t, f); got != "desktop exe" {
				t.Errorf("desktop invite package for Windows: %q, want Desktop's", got)
			}
		})
	}
}

// A Companion release whose manifest is not signed with the Companion's
// key is not used: quick support hands out Desktop's packages, as it did
// before.
func TestQuickSupportWithoutAUsableCompanionRelease(t *testing.T) {
	dPub, dKey := newKey(t)
	cPub, _ := newKey(t)
	_, otherKey := newKey(t)
	companion := companionRelease(otherKey, "neodesk-companion", map[string][]byte{
		"neodesk-companion-generic-windows-x86_64.exe": []byte("companion exe"),
	})
	g := newCompanionGitHub(t, desktopFiles(dKey), "companion-v0.0.13", companion)
	s := companionService(t, g, dPub, cPub, nil)
	support, err := s.OffersForApp(context.Background(), KindSupport, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := offerList(support); got != "windows/x64/exe@1.5.0 macos/arm64/dmg@1.5.0 linux/x64/tar.gz@1.5.0" {
		t.Fatalf("support offers %s, want Desktop's", got)
	}
	if got := openText(t, s, KindSupport, "windows", "x64", "exe"); got != "desktop exe" {
		t.Errorf("quick support package: %q, want Desktop's", got)
	}
	if got := openText(t, s, KindJoin, "windows", "x64", "exe"); got != "desktop exe" {
		t.Errorf("invite package: %q, want Desktop's", got)
	}
	if g.hits["/download/neodesk-companion-generic-windows-x86_64.exe"] != 0 {
		t.Error("a package of a release that does not verify was downloaded")
	}

	// A sku of another app is refused as well
	_, cKey := newKey(t)
	cPub2 := cKey.Public().(ed25519.PublicKey)
	other := companionRelease(cKey, "neodesk-desktop", map[string][]byte{"neodesk-companion-generic-windows-x86_64.exe": []byte("companion exe")})
	g2 := newCompanionGitHub(t, desktopFiles(dKey), "companion-v0.0.13", other)
	s2 := companionService(t, g2, dPub, cPub2, nil)
	if got := openText(t, s2, KindSupport, "windows", "x64", "exe"); got != "desktop exe" {
		t.Errorf("Companion release with sku neodesk-desktop: %q, want Desktop's", got)
	}
}

// A server whose Desktop release is pinned hands out the pinned Desktop
// packages for quick support and asks GitHub for no Companion release,
// unless NEODESK_COMPANION_RELEASE_TAG pins that one too.
func TestPinnedReleasesForQuickSupport(t *testing.T) {
	dPub, dKey := newKey(t)
	cPub, cKey := newKey(t)
	companion := companionRelease(cKey, "neodesk-companion", map[string][]byte{"neodesk-companion-generic-windows-x86_64.exe": []byte("companion exe")})
	g := newCompanionGitHub(t, desktopFiles(dKey), "companion-v0.0.13", companion)
	s := companionService(t, g, dPub, cPub, map[string]string{EnvTag: "desktop-v1.5.0"})
	if got := openText(t, s, KindSupport, "windows", "x64", "exe"); got != "desktop exe" {
		t.Errorf("Desktop pinned: %q, want Desktop's", got)
	}
	if got := openText(t, s, KindJoin, "windows", "x64", "exe"); got != "desktop exe" {
		t.Errorf("Desktop pinned join: %q, want Desktop's", got)
	}
	if n := g.hits["/repos/neo-stk/neodesk-client/releases"]; n != 0 {
		t.Errorf("the release list was asked %d times with Desktop pinned", n)
	}
}

// The published support-v0.0.12 (its manifest and signature as released)
// names its files NeoDesk-Support-<version>-<arch>.exe and so on, and its
// manifest says each file's platform, arch and format. Quick support
// offers its Windows exe and Linux tar.gz; macOS gets Desktop's dmg, since
// that release has none.
func TestQuickSupportFromThePublishedSupportRelease(t *testing.T) {
	manifest, err := os.ReadFile("testdata/support-v0.0.12.manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	sig, err := os.ReadFile("testdata/support-v0.0.12.manifest.sig")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Assets []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"manifest.json": manifest, "manifest.sig": sig}
	for _, a := range m.Assets {
		files[a.Name] = []byte(a.Name)
	}
	dPub, dKey := newKey(t)
	g := newCompanionGitHub(t, desktopFiles(dKey), "support-v0.0.12", files)
	// no key set: the console's built-in Companion key checks the release
	s := companionService(t, g, dPub, nil, nil)
	support, err := s.OffersForApp(context.Background(), KindSupport, "")
	if err != nil {
		t.Fatal(err)
	}
	want := "windows/x64/exe@0.0.12 windows/arm64/exe@0.0.12 macos/arm64/dmg@1.5.0 linux/x64/tar.gz@0.0.12 linux/arm64/tar.gz@0.0.12"
	if got := offerList(support); got != want {
		t.Fatalf("support offers %s, want %s (status %+v)", got, want, s.companion.Status(context.Background()))
	}
}

// A companion-v release in the shape the client's release workflow
// writes since the rename: NeoDesk-Companion-<version>-... with a macOS
// dmg, the manifest naming platform, arch and format. macOS quick support
// gets the Companion's dmg. A file the manifest says nothing about is
// taken by its name.
func TestQuickSupportFromACompanionRelease(t *testing.T) {
	dPub, dKey := newKey(t)
	cPub, cKey := newKey(t)
	files := map[string][]byte{
		"NeoDesk-Companion-0.0.13-x64.exe":            []byte("companion exe"),
		"NeoDesk-Companion-0.0.13-x64.msi":            []byte("companion msi"),
		"NeoDesk-Companion-0.0.13-x64.zip":            []byte("companion zip"),
		"NeoDesk-Companion-0.0.13-macOS-arm64.dmg":    []byte("companion dmg"),
		"NeoDesk-Companion-0.0.13-macOS-arm64.tar.gz": []byte("companion app tar"),
		"NeoDesk-Companion-0.0.13-Linux-x64.tar.gz":   []byte("companion tar"),
		"NeoDesk-Companion-0.0.13-arm64.exe":          []byte("companion arm exe"),
	}
	fields := map[string][3]string{
		"NeoDesk-Companion-0.0.13-x64.exe":            {"windows", "x86_64", "exe"},
		"NeoDesk-Companion-0.0.13-x64.msi":            {"windows", "x86_64", "msi"},
		"NeoDesk-Companion-0.0.13-x64.zip":            {"windows", "x86_64", "portable"},
		"NeoDesk-Companion-0.0.13-macOS-arm64.dmg":    {"macos", "aarch64", "dmg"},
		"NeoDesk-Companion-0.0.13-macOS-arm64.tar.gz": {"macos", "aarch64", "portable"},
		"NeoDesk-Companion-0.0.13-Linux-x64.tar.gz":   {"linux", "x86_64", "portable"},
	}
	var assets []map[string]any
	release := map[string][]byte{}
	for name, data := range files {
		release[name] = data
		sum := sha256.Sum256(data)
		a := map[string]any{"name": name, "sha256": hex.EncodeToString(sum[:]), "size": len(data)}
		if f, ok := fields[name]; ok {
			a["platform"], a["arch"], a["format"] = f[0], f[1], f[2]
		}
		assets = append(assets, a)
	}
	manifest, _ := json.Marshal(map[string]any{"schema_version": 1, "sku": "neodesk-companion", "generic": true, "external_config": false, "assets": assets})
	release["manifest.json"] = manifest
	release["manifest.sig"] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(cKey, manifest)))
	g := newCompanionGitHub(t, desktopFiles(dKey), "companion-v0.0.13", release)
	s := companionService(t, g, dPub, cPub, nil)
	support, err := s.OffersForApp(context.Background(), KindSupport, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := offerList(support), "windows/x64/exe@0.0.13 windows/arm64/exe@0.0.13 macos/arm64/dmg@0.0.13 linux/x64/tar.gz@0.0.13"; got != want {
		t.Fatalf("support offers %s, want %s", got, want)
	}
	for _, c := range [][4]string{
		{"windows", "x64", "exe", "companion exe"}, {"windows", "arm64", "exe", "companion arm exe"},
		{"macos", "arm64", "dmg", "companion dmg"}, {"linux", "x64", "tar.gz", "companion tar"},
	} {
		if got := openText(t, s, KindSupport, c[0], c[1], c[2]); got != c[3] {
			t.Errorf("%s/%s/%s: %q, want %q", c[0], c[1], c[2], got, c[3])
		}
		// An invite installs Desktop on Linux
		want := c[3]
		if c[0] == "linux" {
			want = "desktop tar"
		}
		if got := openText(t, s, KindJoin, c[0], c[1], c[2]); got != want {
			t.Errorf("join %s/%s/%s: %q, want %q", c[0], c[1], c[2], got, want)
		}
	}
	join, err := s.OffersForApp(context.Background(), KindJoin, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := offerList(join), "windows/x64/exe@0.0.13 windows/arm64/exe@0.0.13 macos/arm64/dmg@0.0.13 linux/x64/deb@1.5.0 linux/x64/tar.gz@1.5.0"; got != want {
		t.Fatalf("join offers %s, want %s", got, want)
	}
	f, _, err := s.OpenForApp(context.Background(), KindJoin, AppDesktop, "macos", "arm64", "dmg")
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, f); got != "desktop dmg" {
		t.Errorf("join desktop macos dmg: %q, want desktop dmg", got)
	}
}

// A local NEODESK_CLIENT_RELEASE_DIR holding only Desktop files falls back
// cleanly for KindJoin when Companion is requested by default.
func TestJoinFallsBackToDesktopInLocalFolder(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		"neodesk-1.5.0-windows-x86_64.exe":           "desktop exe",
		"neodesk-1.5.0-linux-x86_64.deb":             "desktop deb",
		"neodesk-1.5.0-linux-x86_64-portable.tar.gz": "desktop tar",
	} {
		if err := os.WriteFile(dir+"/"+name, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{EnvLocalDir: dir}
	s := New(Options{DataDir: t.TempDir(), Getenv: func(k string) string { return env[k] }})
	offers, err := s.OffersForApp(context.Background(), KindJoin, AppCompanion)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := offerList(offers), "windows/x64/exe@1.5.0 linux/x64/deb@1.5.0 linux/x64/tar.gz@1.5.0"; got != want {
		t.Fatalf("local join offers %s, want %s", got, want)
	}
	if got := openText(t, s, KindJoin, "windows", "x64", "exe"); got != "desktop exe" {
		t.Errorf("local join exe: %q, want desktop exe", got)
	}
}

// A link where a package of Desktop or the Companion should be is not
// followed: the cache fetches its own copy again and leaves the link's target
// alone, and a folder doesn't offer it.
func TestPackagesAreNotReadThroughLinks(t *testing.T) {
	ctx := context.Background()
	desktopPub, desktopKey := newKey(t)
	companionPub, companionKey := newKey(t)
	g := newCompanionGitHub(t, desktopFiles(desktopKey), "companion-v0.0.15", companionRelease(companionKey, "neodesk-companion", map[string][]byte{
		"neodesk-companion-generic-windows-x86_64.exe": []byte("companion exe"),
	}))
	s := companionService(t, g, desktopPub, companionPub, nil)
	for app, want := range map[string]string{AppDesktop: "desktop exe", AppCompanion: "companion exe"} {
		open := func() (string, string) {
			f, offer, err := s.OpenForApp(ctx, KindJoin, app, "windows", "x64", "exe")
			if err != nil || offer.App != app {
				t.Fatalf("%s: %+v %v", app, offer, err)
			}
			return readAll(t, f), f.Name()
		}
		_, path := open()
		target := filepath.Join(t.TempDir(), "target")
		if err := os.Rename(path, target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
		if got, _ := open(); got != want {
			t.Errorf("%s: %q", app, got)
		}
		if at, err := os.Lstat(path); err != nil || !at.Mode().IsRegular() {
			t.Errorf("%s: the link was followed: %v", app, err)
		}
		if _, err := os.Stat(target); err != nil {
			t.Errorf("%s: the link's target: %v", app, err)
		}
	}

	dir, name := t.TempDir(), "neodesk-1.5.0-linux-x86_64.deb"
	target := filepath.Join(t.TempDir(), name)
	for path, text := range map[string]string{target: "elsewhere", filepath.Join(dir, "neodesk-1.5.0-windows-x86_64.exe"): "desktop exe"} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	folder := New(Options{DataDir: t.TempDir(), Getenv: func(k string) string { return map[string]string{EnvLocalDir: dir}[k] }})
	if f, _, err := folder.OpenForApp(ctx, KindJoin, AppDesktop, "linux", "x64", "deb"); err == nil {
		t.Errorf("the folder's link was followed: %q", readAll(t, f))
	}
}

// The file names the Companion's releases have had map to the quick
// support packages; the others are none.
func TestCompanionFileNames(t *testing.T) {
	for name, want := range map[string]string{
		"neodesk-support-generic-windows-x86_64.exe":   "windows/x64/exe",
		"neodesk-companion-generic-macos-aarch64.dmg":  "macos/arm64/dmg",
		"neodesk-support-generic-linux-aarch64.tar.gz": "linux/arm64/tar.gz",
		"NeoDesk-Support-0.0.12-x64.exe":               "windows/x64/exe",
		"NeoDesk-Companion-0.0.13-rc.1-arm64.exe":      "windows/arm64/exe",
		"NeoDesk-Companion-0.0.13-macOS-x64.dmg":       "macos/x64/dmg",
		"NeoDesk-Companion-0.0.13-Linux-arm64.tar.gz":  "linux/arm64/tar.gz",
		"NeoDesk-Companion-0.0.13-macOS-x64.tar.gz":    "",
		"NeoDesk-Companion-0.0.13-x64.msi":             "",
		"NeoDesk-Companion-0.0.13-x64.zip":             "",
		"neodesk-support-generic-windows-x86_64.msi":   "",
		"neodesk-1.5.0-windows-x86_64.exe":             "",
	} {
		p, _, ok := matchCompanionAsset(name, "companion-v0.0.13", nil)
		got := ""
		if ok {
			got = p.OS + "/" + p.Arch + "/" + p.Format
		}
		if got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// A folder with several versions gives each package's newest one, compared
// as versions, and the Companion's files the version in their names.
func TestFolderOffersTheNewestVersion(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"neodesk-1.9.0-linux-x86_64.deb",
		"neodesk-1.10.0-linux-x86_64.deb",
		"NeoDesk-Companion-1.9.0-x64.exe",
		"NeoDesk-Companion-1.10.0-x64.exe",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{EnvLocalDir: dir}
	s := New(Options{DataDir: t.TempDir(), Getenv: func(k string) string { return env[k] }})
	offers, err := s.OffersForApp(context.Background(), KindJoin, AppCompanion)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := offerList(offers), "windows/x64/exe@1.10.0 linux/x64/deb@1.10.0"; got != want {
		t.Fatalf("offers %s, want %s", got, want)
	}
	if got := openText(t, s, KindJoin, "windows", "x64", "exe"); got != "NeoDesk-Companion-1.10.0-x64.exe" {
		t.Errorf("the exe is %s", got)
	}
	if tag := s.Status(context.Background()).Tag; tag != "1.10.0" {
		t.Errorf("release %s, want 1.10.0", tag)
	}
}

// The key without its last "=" works here as in the import.
func TestCompanionKeyWithoutPadding(t *testing.T) {
	pub, priv := newKey(t)
	files := companionRelease(priv, "neodesk-companion", map[string][]byte{"NeoDesk-Companion-1.0.0-x64.exe": []byte("exe")})
	env := map[string]string{"NEODESK_COMPANION_RELEASE_PUBLIC_KEY": base64.RawStdEncoding.EncodeToString(pub)}
	s := New(Options{DataDir: t.TempDir(), Getenv: func(k string) string { return env[k] }})
	if _, err := s.checkedCompanionRelease("companion-v1.0.0", files["manifest.json"], files["manifest.sig"]); err != nil {
		t.Fatal(err)
	}
}
