package companionupdates

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/generator"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// release puts an imported release with its signed manifest into the
// cache; signed false leaves the signed manifest out, as an import from
// before did.
func release(t *testing.T, releases *companionreleases.Service, tag string, signed bool) {
	t.Helper()
	dir := filepath.Join(releases.Root(), tag)
	manifest := `{"schema_version":1,"assets":[{"name":"NeoDesk-Companion-x64.msi"}]}`
	write(t, filepath.Join(dir, companionreleases.ManifestFile), manifest)
	write(t, filepath.Join(dir, "NeoDesk-Companion-x64.msi"), "msi of "+tag)
	write(t, filepath.Join(dir, "NeoDesk-Companion-x64.exe"), "exe the manifest does not list")
	if signed {
		write(t, filepath.Join(dir, companionreleases.SignedManifestFile), manifest)
		write(t, filepath.Join(dir, companionreleases.SignatureFile), "signature of "+tag+"\n")
	}
}

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newService(t *testing.T, gen *generator.Service) (*Service, *clock) {
	t.Helper()
	data := t.TempDir()
	c := &clock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	s := New(Options{Releases: companionreleases.New(companionreleases.Options{DataDir: data}), Generator: gen, DataDir: data, Now: c.Now})
	return s, c
}

// A generic Companion is told of the newest release that has its signed
// manifest, and only when that is higher than the version it runs.
func TestAnswerGeneric(t *testing.T) {
	s, _ := newService(t, nil)
	ctx := context.Background()
	if got := s.Answer(ctx, Query{DeviceID: "1", Kind: KindGeneric, Version: "0.0.14"}); got != nil {
		t.Errorf("without a release: %+v", got)
	}
	release(t, s.Releases(), "companion-v0.0.15", true)
	release(t, s.Releases(), "companion-v0.0.16", false)
	got := s.Answer(ctx, Query{DeviceID: "1", Kind: KindGeneric, Version: "0.0.14"})
	if got == nil || got.Version != "0.0.15" || got.Base != "/api/companion-update/generic/companion-v0.0.15/" || got.Kind != KindGeneric {
		t.Errorf("older Companion: %+v", got)
	}
	for _, running := range []string{"0.0.15", "0.0.16", "1.0.0"} {
		if got := s.Answer(ctx, Query{DeviceID: "1", Kind: KindGeneric, Version: running}); got != nil {
			t.Errorf("Companion at %s is offered %+v", running, got)
		}
	}
	// A Companion that names no version runs something older than any
	if got := s.Answer(ctx, Query{DeviceID: "1", Kind: KindGeneric}); got == nil {
		t.Error("a Companion without a version gets nothing")
	}
	for _, kind := range []string{"", "download", "desktop", "GENERIC"} {
		if got := s.Answer(ctx, Query{DeviceID: "1", Kind: kind, Version: "0.0.1"}); got != nil {
			t.Errorf("kind %q is offered %+v", kind, got)
		}
	}
}

// embeddedProfile stores a bundle whose active generation has an update
// manifest of the version.
func embeddedProfile(t *testing.T, gen *generator.Service, artifacts, id, version string) {
	t.Helper()
	hash := strings.Repeat("e", 64)
	if _, err := gen.CreateBundle(context.Background(), generator.NewBundle{BundleID: id, Slug: "slug-" + id, Name: id, Branding: "{}",
		BrandingHash: hash, ProductType: generator.ProductCompanion}); err != nil {
		t.Fatal(err)
	}
	name := "neodesk-companion-" + hash[:12] + "-windows-x64.zip"
	write(t, filepath.Join(artifacts, name), "zip of "+id)
	write(t, filepath.Join(artifacts, "other.zip"), "another file")
	write(t, filepath.Join(artifacts, "companion-updates", hash[:48], "manifest.json"),
		`{"schema_version":1,"kind":"embedded","version":"`+version+`","bundle":"`+id+`","assets":[{"name":"`+name+`"}]}`)
	write(t, filepath.Join(artifacts, "companion-updates", hash[:48], "manifest.sig"), "sig\n")
}

// An embedded Companion is told of its own profile's newest build, and
// only when it is higher.
func TestAnswerEmbedded(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		artifacts := t.TempDir()
		gen := generator.New(generator.Options{DB: db, DataDir: t.TempDir(), ArtifactDir: artifacts, Embedded: true})
		embeddedProfile(t, gen, artifacts, "prof1", "0.0.15")
		s, _ := newService(t, gen)
		ctx := context.Background()
		got := s.Answer(ctx, Query{DeviceID: "1", Kind: KindEmbedded, Version: "0.0.14", Bundle: "prof1"})
		if got == nil || got.Version != "0.0.15" || got.Base != "/api/companion-update/embedded/prof1/" {
			t.Fatalf("embedded: %+v", got)
		}
		if got := s.Answer(ctx, Query{DeviceID: "1", Kind: KindEmbedded, Version: "0.0.15", Bundle: "prof1"}); got != nil {
			t.Errorf("same version: %+v", got)
		}
		if got := s.Answer(ctx, Query{DeviceID: "1", Kind: KindEmbedded, Version: "0.0.1", Bundle: "prof2"}); got != nil {
			t.Errorf("another profile: %+v", got)
		}
		if got := s.Answer(ctx, Query{DeviceID: "1", Kind: KindEmbedded, Version: "0.0.1"}); got != nil {
			t.Errorf("no profile: %+v", got)
		}

		// The files: the profile's manifest, signature and listed package
		get := func(path string) (int, string) {
			rec := httptest.NewRecorder()
			parts := strings.Split(strings.TrimPrefix(path, EmbeddedPath), "/")
			s.ServeEmbedded(rec, httptest.NewRequest(http.MethodGet, path, nil), parts[0], parts[1])
			body, _ := io.ReadAll(rec.Body)
			return rec.Code, string(body)
		}
		if code, body := get(EmbeddedPath + "prof1/manifest.json"); code != 200 || !strings.Contains(body, `"version":"0.0.15"`) {
			t.Errorf("manifest: %d %s", code, body)
		}
		if code, body := get(EmbeddedPath + "prof1/manifest.sig"); code != 200 || body != "sig\n" {
			t.Errorf("signature: %d %q", code, body)
		}
		if code, body := get(EmbeddedPath + "prof1/neodesk-companion-" + strings.Repeat("e", 12) + "-windows-x64.zip"); code != 200 || body != "zip of prof1" {
			t.Errorf("package: %d %q", code, body)
		}
		for _, path := range []string{EmbeddedPath + "prof1/other.zip", EmbeddedPath + "prof2/manifest.json", EmbeddedPath + "slug-prof1/manifest.json"} {
			if code, _ := get(path); code != http.StatusNotFound {
				t.Errorf("%s: %d", path, code)
			}
		}
		// A link in the package's place is not followed
		name := "neodesk-companion-" + strings.Repeat("e", 12) + "-windows-x64.zip"
		if err := os.Remove(filepath.Join(artifacts, name)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(artifacts, "other.zip"), filepath.Join(artifacts, name)); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
		if code, body := get(EmbeddedPath + "prof1/" + name); code != http.StatusNotFound {
			t.Errorf("through a link: %d %q", code, body)
		}
	})
}

// The generic files: the signed manifest, its signature and the packages
// it lists; nothing else, and nothing of a release without a signed
// manifest.
func TestServeGeneric(t *testing.T) {
	s, _ := newService(t, nil)
	release(t, s.Releases(), "companion-v0.0.15", true)
	release(t, s.Releases(), "companion-v0.0.14", false)
	get := func(tag, name string) (int, string, string) {
		rec := httptest.NewRecorder()
		s.ServeGeneric(rec, httptest.NewRequest(http.MethodGet, GenericPath+tag+"/"+name, nil), tag, name)
		body, _ := io.ReadAll(rec.Body)
		return rec.Code, string(body), rec.Header().Get("Content-Type")
	}
	if code, body, ct := get("companion-v0.0.15", "manifest.json"); code != 200 || !strings.Contains(body, `"schema_version":1`) || ct != "application/json" {
		t.Errorf("manifest: %d %q %s", code, body, ct)
	}
	if code, body, _ := get("companion-v0.0.15", "manifest.sig"); code != 200 || body != "signature of companion-v0.0.15\n" {
		t.Errorf("signature: %d %q", code, body)
	}
	if code, body, _ := get("companion-v0.0.15", "NeoDesk-Companion-x64.msi"); code != 200 || body != "msi of companion-v0.0.15" {
		t.Errorf("package: %d %q", code, body)
	}
	for _, c := range [][2]string{
		{"companion-v0.0.15", "NeoDesk-Companion-x64.exe"},          // not in the signed manifest
		{"companion-v0.0.15", companionreleases.SignedManifestFile}, // only under its served name
		{"companion-v0.0.14", "manifest.json"},                      // imported without its signed manifest
		{"companion-v0.0.14", "NeoDesk-Companion-x64.msi"},
		{"..", "manifest.json"},
		{"companion-v0.0.99", "manifest.json"},
	} {
		if code, _, _ := get(c[0], c[1]); code != http.StatusNotFound {
			t.Errorf("%s/%s: %d", c[0], c[1], code)
		}
	}
	// A link in the package's place is not followed
	path := filepath.Join(s.Releases().Root(), "companion-v0.0.15", "NeoDesk-Companion-x64.msi")
	target := filepath.Join(t.TempDir(), "target.msi")
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if code, body, _ := get("companion-v0.0.15", "NeoDesk-Companion-x64.msi"); code != http.StatusNotFound {
		t.Errorf("through a link: %d %q", code, body)
	}
}

// The tag "latest" serves the newest release that has its signed
// manifest, and nothing without one.
func TestServeGenericLatest(t *testing.T) {
	s, _ := newService(t, nil)
	get := func(name string) (int, string) {
		rec := httptest.NewRecorder()
		s.ServeGeneric(rec, httptest.NewRequest(http.MethodGet, GenericPath+LatestAlias+"/"+name, nil), LatestAlias, name)
		body, _ := io.ReadAll(rec.Body)
		return rec.Code, string(body)
	}
	if code, _ := get("manifest.json"); code != http.StatusNotFound {
		t.Errorf("without releases: %d", code)
	}
	release(t, s.Releases(), "companion-v0.0.15", true)
	release(t, s.Releases(), "companion-v0.0.14", true)
	release(t, s.Releases(), "companion-v0.0.16", false)
	if code, body := get("manifest.sig"); code != 200 || body != "signature of companion-v0.0.15\n" {
		t.Errorf("signature: %d %q", code, body)
	}
	if code, body := get("NeoDesk-Companion-x64.msi"); code != 200 || body != "msi of companion-v0.0.15" {
		t.Errorf("package: %d %q", code, body)
	}
	if code, _ := get("NeoDesk-Companion-x64.exe"); code != http.StatusNotFound {
		t.Errorf("unlisted package: %d", code)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, GenericPath+"latest/manifest.sig", nil))
	if rec.Code != 200 {
		t.Errorf("handler: %d", rec.Code)
	}
}

// Profiles count as used for 90 days after a heartbeat of one of their
// Companions.
func TestRecentBundle(t *testing.T) {
	s, c := newService(t, nil)
	s.Answer(context.Background(), Query{DeviceID: "1", Kind: KindEmbedded, Version: "0.0.14", Bundle: "prof1"})
	s.Answer(context.Background(), Query{DeviceID: "2", Kind: KindGeneric, Version: "0.0.14", Bundle: "prof2"})
	if !s.RecentBundle("prof1") || s.RecentBundle("prof2") || s.RecentBundle("prof3") {
		t.Error("right after the heartbeats")
	}
	c.now = c.now.Add(89 * 24 * time.Hour)
	if !s.RecentBundle("prof1") {
		t.Error("after 89 days")
	}
	c.now = c.now.Add(2 * 24 * time.Hour)
	if s.RecentBundle("prof1") {
		t.Error("after 91 days")
	}
}

// The versions count each Companion once, by its last heartbeat, survive
// a restart, and leave out Companions not seen for 90 days.
func TestVersions(t *testing.T) {
	s, c := newService(t, nil)
	ctx := context.Background()
	s.Answer(ctx, Query{DeviceID: "a", Kind: KindGeneric, Version: "0.0.13"})
	s.Answer(ctx, Query{DeviceID: "a", Kind: KindGeneric, Version: "0.0.14"})
	s.Answer(ctx, Query{DeviceID: "b", Kind: KindGeneric, Version: "0.0.14"})
	s.Answer(ctx, Query{DeviceID: "c", Kind: KindGeneric, Version: "0.0.9"})
	s.Answer(ctx, Query{DeviceID: "d", Kind: KindEmbedded, Version: "0.0.14", Bundle: "p"})
	s.Answer(ctx, Query{DeviceID: "e", Kind: "desktop", Version: "1.6.0"})
	want := "embedded 0.0.14 1, generic 0.0.14 2, generic 0.0.9 1"
	if got := describe(s.Versions()); got != want {
		t.Errorf("versions: %s", got)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	again := New(Options{Releases: s.Releases(), DataDir: s.opts.DataDir, Now: c.Now})
	if got := describe(again.Versions()); got != want {
		t.Errorf("after a restart: %s", got)
	}
	c.now = c.now.Add(91 * 24 * time.Hour)
	if got := again.Versions(); len(got) != 0 {
		t.Errorf("after 91 days: %s", describe(got))
	}
}

func describe(counts []VersionCount) string {
	var parts []string
	for _, c := range counts {
		parts = append(parts, c.Kind+" "+c.Version+" "+strconv.Itoa(c.Count))
	}
	return strings.Join(parts, ", ")
}

// A paused automatic import asks nobody and rebuilds nothing.
func TestLookWhilePaused(t *testing.T) {
	s, _ := newService(t, nil)
	if _, err := s.Releases().SetPaused(true, "admin"); err != nil {
		t.Fatal(err)
	}
	if tag := s.Look(context.Background()); tag != "" {
		t.Errorf("imported %s while paused", tag)
	}
	if state := s.Releases().AutoImport(); state.LastCheck != "" {
		t.Errorf("looked while paused: %+v", state)
	}
}

// LatestTag is the newest release, also one without its signed manifest:
// embedded builds follow the newest tag.
func TestLatestTag(t *testing.T) {
	s, _ := newService(t, nil)
	if s.LatestTag() != "" {
		t.Error("without releases")
	}
	release(t, s.Releases(), "companion-v0.0.15", true)
	release(t, s.Releases(), "companion-v0.0.16", false)
	if got := s.LatestTag(); got != "companion-v0.0.16" {
		t.Errorf("LatestTag = %s", got)
	}
}

// The handler for the API port serves the same files at the same
// addresses, GET only.
func TestHandlerServesTheFiles(t *testing.T) {
	s, _ := newService(t, nil)
	release(t, s.Releases(), "companion-v0.0.15", true)
	h := s.Handler()
	for _, c := range []struct {
		method, target string
		want           int
	}{
		{http.MethodGet, GenericPath + "companion-v0.0.15/manifest.sig", 200},
		{http.MethodGet, GenericPath + "companion-v0.0.15/NeoDesk-Companion-x64.msi", 200},
		{http.MethodPost, GenericPath + "companion-v0.0.15/manifest.sig", http.StatusMethodNotAllowed},
		{http.MethodGet, EmbeddedPath + "prof1/manifest.json", http.StatusNotFound},
		{http.MethodGet, "/api/companion-update/other/x/manifest.json", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, c.target, nil))
		if rec.Code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.target, rec.Code, c.want)
		}
	}
}

// A server with a release key of its own offers generic Companions the
// official releases, which their compiled-in key verifies, and serves
// their files; never its own releases, also when those are newer (#377).
func TestOwnKeyOffersTheOfficialRelease(t *testing.T) {
	data := t.TempDir()
	releases := companionreleases.New(companionreleases.Options{DataDir: data, PublicKey: "b3duIGtleSBvZiB0aGlzIHNlcnZlciwgMzIgYnl0ZXM="})
	s := New(Options{Releases: releases, DataDir: data})
	release(t, releases, "companion-v0.0.20", true)
	release(t, releases.Updates(), "companion-v0.0.15", true)
	got := s.Answer(context.Background(), Query{DeviceID: "1", Kind: KindGeneric, Version: "0.0.14"})
	if got == nil || got.Version != "0.0.15" || got.Base != GenericPath+"companion-v0.0.15/" {
		t.Errorf("answer: %+v", got)
	}
	for _, tag := range []string{"companion-v0.0.15", LatestAlias} {
		rec := httptest.NewRecorder()
		s.ServeGeneric(rec, httptest.NewRequest(http.MethodGet, GenericPath+tag+"/manifest.sig", nil), tag, "manifest.sig")
		if rec.Code != 200 || rec.Body.String() != "signature of companion-v0.0.15\n" {
			t.Errorf("%s/manifest.sig: %d %q", tag, rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	s.ServeGeneric(rec, httptest.NewRequest(http.MethodGet, GenericPath+"companion-v0.0.20/manifest.sig", nil), "companion-v0.0.20", "manifest.sig")
	if rec.Code != http.StatusNotFound {
		t.Errorf("own release served to generic Companions: %d", rec.Code)
	}
	// Embedded builds still follow the server's own releases
	if got := s.LatestTag(); got != "companion-v0.0.20" {
		t.Errorf("LatestTag = %s", got)
	}
}

// logLines keeps the log's lines.
type logLines struct{ lines []string }

func (l *logLines) Info(args ...any) { l.Warn(args...) }
func (l *logLines) Warn(args ...any) { l.lines = append(l.lines, fmt.Sprint(args...)) }

// After an import that ended with the server the first look waits an hour,
// so that an import which ends the server doesn't end it a minute after
// every start (neo-stk/neodesk#1463).
func TestFirstLookAfterAnUnfinishedImport(t *testing.T) {
	s, _ := newService(t, nil)
	log := &logLines{}
	s.opts.Log = log
	if wait := s.firstLook(); wait != companionreleases.AutoImportFirst || len(log.lines) != 0 {
		t.Errorf("a normal start: %v, log %q", wait, log.lines)
	}
	write(t, filepath.Join(s.Releases().Root(), "companion-v1.7.2.tmp-7-1798293585900", "half.exe"), "x")
	if wait := s.firstLook(); wait != time.Hour || len(log.lines) != 1 || !strings.Contains(log.lines[0], "companion-v1.7.2 didn't finish") {
		t.Errorf("after an unfinished import: %v, log %q", wait, log.lines)
	}
}
