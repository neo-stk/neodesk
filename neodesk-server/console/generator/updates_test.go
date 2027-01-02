package generator

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// embeddedService is an embedded-mode service whose provider builds a
// Linux and a Windows target and records the signed config it was given.
func embeddedService(t *testing.T, db *store.DB, commit string, configs *[]map[string]any) *Service {
	t.Helper()
	runner := &fakeRunner{}
	env := []string{
		"NEODESK_CLIENT_BUILD_COMMAND=/opt/provider",
		`NEODESK_CLIENT_PROVIDER_TARGETS_JSON=[{"platform":"linux","arch":"x64"},{"platform":"windows","arch":"x64"}]`,
		"NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + testSeed,
	}
	s := New(Options{DB: db, ServerInfo: fakeServerInfo{}, DataDir: t.TempDir(), Embedded: true, Run: runner, Env: func() []string { return env }, GOOS: "linux", GOARCH: "amd64"})
	readyBuilder(t, s, commit)
	runner.handle = func(c Command) (Result, error) {
		if c.Name == "tar" && c.Args[0] == "-tzf" {
			return Result{Stdout: "neodesk-support/\nneodesk-support/neodesk\n"}, nil
		}
		if c.Name != "/opt/provider" {
			return Result{}, errors.New("unexpected command " + c.Name)
		}
		raw, err := os.ReadFile(c.Args[0])
		must(t, err)
		request, err := parseJSON(string(raw))
		must(t, err)
		*configs = append(*configs, signedConfig(t, goapi.String(prop(request, "signed_config_b64"))))
		out := ""
		for _, kv := range c.Env {
			if v, ok := strings.CutPrefix(kv, "NEODESK_CLIENT_OUTPUT_DIR="); ok {
				out = v
			}
		}
		var assets []any
		for _, a := range []struct{ name, platform string }{{"s-lin.tar.gz", "linux"}, {"s-win.zip", "windows"}} {
			content := []byte("linux bytes")
			if a.platform == "windows" {
				var buf bytes.Buffer
				zw := zip.NewWriter(&buf)
				f, _ := zw.Create("neodesk-support/neodesk.exe")
				_, _ = f.Write([]byte("exe " + commit))
				must(t, zw.Close())
				content = buf.Bytes()
			}
			must(t, os.WriteFile(filepath.Join(out, a.name), content, 0o644))
			sum := sha256.Sum256(content)
			assets = append(assets, goapi.NewObject("name", a.name, "sha256", hex.EncodeToString(sum[:]), "size", float64(len(content)),
				"platform", a.platform, "arch", "x86_64", "format", "portable"))
		}
		manifest := goapi.NewObject("schema_version", float64(1), "sku", ProductCompanion, "external_config", false, "client_commit", commit, "assets", assets)
		return Result{}, os.WriteFile(filepath.Join(out, "manifest.json"), []byte(stringify(manifest)), 0o644)
	}
	return s
}

// signedConfig opens a signed custom.txt with the test seed's key.
func signedConfig(t *testing.T, content string) map[string]any {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(content)
	if err != nil || len(raw) < ed25519.SignatureSize {
		t.Fatalf("signed config %q: %v", content, err)
	}
	if !ed25519.Verify(testPublicKey(), raw[ed25519.SignatureSize:], raw[:ed25519.SignatureSize]) {
		t.Fatal("the signed config does not verify")
	}
	var config map[string]any
	must(t, json.Unmarshal(raw[ed25519.SignatureSize:], &config))
	return config
}

func testPublicKey() ed25519.PublicKey {
	seed, _ := base64.StdEncoding.DecodeString(testSeed)
	return ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
}

// A build of a release's tag carries the release version and the profile
// in its signed config, and gets an update manifest that the console's key
// signs, listing every file with its hash.
func TestEmbeddedBuildOfAReleaseHasASignedManifest(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		commit := strings.Repeat("ab", 20)
		var configs []map[string]any
		s := embeddedService(t, db, commit, &configs)
		must(t, s.rememberCompanionVersion(commit, "0.0.15"))
		bundle := newBundle(t, s, goapi.NewObject("company_name", "Acme", "server_host", "desk.example.com"), commit)
		must(t, s.EnqueueBuildsForHash(ctx, bundle.BrandingHash, false, nil, false))
		startWorker(s)
		s.Tick(ctx)

		if len(configs) != 1 || configs[0][ConfigCompanionVersion] != "0.0.15" || configs[0][ConfigCompanionBundle] != bundle.BundleID {
			t.Fatalf("signed configs: %v", configs)
		}
		release, ok, err := s.EmbeddedUpdate(ctx, bundle.BundleID)
		if err != nil || !ok {
			t.Fatalf("EmbeddedUpdate: %v %v", ok, err)
		}
		signature, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(release.Signature)))
		if err != nil || !ed25519.Verify(testPublicKey(), release.Manifest, signature) {
			t.Fatalf("the manifest does not verify with the console's key: %v", err)
		}
		var manifest EmbeddedManifest
		must(t, json.Unmarshal(release.Manifest, &manifest))
		if manifest.Version != "0.0.15" || manifest.Bundle != bundle.BundleID || manifest.Kind != "embedded" ||
			manifest.SKU != EmbeddedManifestSKU || manifest.Generation != bundle.BrandingHash[:48] || len(manifest.Assets) != 2 {
			t.Fatalf("manifest: %s", release.Manifest)
		}
		for _, a := range manifest.Assets {
			path := release.Files[a.Name]
			body, err := os.ReadFile(path)
			sum := sha256.Sum256(body)
			if err != nil || hex.EncodeToString(sum[:]) != a.SHA256 || int64(len(body)) != a.Size {
				t.Errorf("asset %+v at %q: %v", a, path, err)
			}
		}
		if _, ok, _ := s.EmbeddedUpdate(ctx, "someone-else"); ok {
			t.Error("an unknown profile gets an update")
		}
		if _, ok, _ := s.EmbeddedUpdate(ctx, bundle.Slug.String); ok {
			t.Error("the slug, which can change, finds the update")
		}
		_, err = s.SetRevoked(ctx, bundle.BundleID, true)
		must(t, err)
		if _, ok, _ := s.EmbeddedUpdate(ctx, bundle.BundleID); ok {
			t.Error("a revoked profile still hands out its update")
		}
	})
}

// A build of no release's tag names its profile but no version, and gets
// no update manifest: no app could tell whether it is newer.
func TestEmbeddedBuildOfMainHasNoManifest(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		commit := strings.Repeat("cd", 20)
		var configs []map[string]any
		s := embeddedService(t, db, commit, &configs)
		bundle := newBundle(t, s, goapi.NewObject("company_name", "Acme", "server_host", "desk.example.com"), commit)
		must(t, s.EnqueueBuildsForHash(ctx, bundle.BrandingHash, false, nil, false))
		startWorker(s)
		s.Tick(ctx)
		if len(configs) != 1 || configs[0][ConfigCompanionBundle] != bundle.BundleID {
			t.Fatalf("signed configs: %v", configs)
		}
		if _, has := configs[0][ConfigCompanionVersion]; has {
			t.Errorf("a build of main names a version: %v", configs[0])
		}
		if _, ok, _ := s.EmbeddedUpdate(ctx, bundle.BundleID); ok {
			t.Error("a build without a version offers an update")
		}
		if _, err := os.Stat(filepath.Join(s.opts.ArtifactDir, updatesDirName, bundle.BrandingHash[:48], UpdateManifestFile)); !os.IsNotExist(err) {
			t.Errorf("a build without a version got a manifest: %v", err)
		}
	})
}

// releaseSync answers the commit of a ref and lets git clone succeed.
func releaseSync(t *testing.T, commits map[string]string) (*fakeGitHub, *fakeRunner) {
	gh := &fakeGitHub{answer: func(r *http.Request) *http.Response {
		for ref, sha := range commits {
			if r.URL.Opaque == "//api.github.com/repos/neo-stk/neodesk-client/commits/"+ref {
				return reply(200, []byte(`{"sha":"`+sha+`"}`))
			}
		}
		return nil
	}}
	runner := &fakeRunner{handle: func(c Command) (Result, error) {
		if c.Name == "git" && c.Args[0] == "clone" {
			dest := c.Args[len(c.Args)-1]
			must(t, os.MkdirAll(filepath.Join(dest, "libs", "hbb_common"), 0o755))
			must(t, os.WriteFile(filepath.Join(dest, "Cargo.toml"), nil, 0o644))
			must(t, os.WriteFile(filepath.Join(dest, "libs", "hbb_common", "Cargo.toml"), nil, 0o644))
		}
		return Result{}, nil
	}}
	return gh, runner
}

// A new release rebuilds, at its tag, only the profiles installed
// Companions used recently, and remembers the tag's version.
func TestRebuildForRelease(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		old, tagCommit := strings.Repeat("1", 40), strings.Repeat("2", 40)
		gh, runner := releaseSync(t, map[string]string{"companion-v0.0.15": tagCommit})
		env := []string{"NEODESK_CLIENT_BUILD_COMMAND=/opt/provider", "NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + testSeed,
			`NEODESK_CLIENT_PROVIDER_TARGETS_JSON=[{"platform":"windows","arch":"x64"}]`}
		s := New(Options{DB: db, ServerInfo: fakeServerInfo{}, DataDir: t.TempDir(), Embedded: true, HTTP: gh, Run: runner,
			Env: func() []string { return env }, GOOS: "linux", GOARCH: "amd64"})
		readyBuilder(t, s, old)
		used := newBundle(t, s, goapi.NewObject("company_name", "Used", "server_host", "desk.example.com"), old)
		dead := newBundle(t, s, goapi.NewObject("company_name", "Dead", "server_host", "desk.example.com"), old)

		queued, err := s.RebuildForRelease(ctx, "companion-v0.0.15", func(id string) bool { return id == used.BundleID })
		if err != nil || len(queued) != 1 || queued[0] != used.BundleID {
			t.Fatalf("queued %v, %v", queued, err)
		}
		if got := s.CompanionVersionFor(tagCommit); got != "0.0.15" {
			t.Errorf("version of the tag's commit: %q", got)
		}
		row, _ := s.GetBundle(ctx, used.BundleID)
		if row.ClientCommit.String != tagCommit || row.BrandingHash != GenerationKey(used.ConfigFingerprint, tagCommit) {
			t.Errorf("used profile: commit %q, hash %q", row.ClientCommit.String, row.BrandingHash)
		}
		if builds := buildsByKey(t, s, row.BrandingHash); len(builds) == 0 {
			t.Error("no builds queued for the used profile")
		}
		row, _ = s.GetBundle(ctx, dead.BundleID)
		if row.ClientCommit.String != old || row.BrandingHash != dead.BrandingHash {
			t.Errorf("a profile no Companion used was rebuilt: %q", row.ClientCommit.String)
		}

		if _, err := s.RebuildForRelease(ctx, "desktop-v1.6.0", nil); err == nil {
			t.Error("a tag of another release is taken")
		}
		// A pinned source stays where the admin put it
		env = append(env, "NEODESK_CLIENT_REF=my-branch")
		before := len(gh.requests)
		if queued, err := s.RebuildForRelease(ctx, "companion-v0.0.15", func(string) bool { return true }); err != nil || queued != nil || len(gh.requests) != before {
			t.Errorf("with NEODESK_CLIENT_REF: %v %v", queued, err)
		}
	})
}

// A build on this host labels its files with the profile's commit, so it
// starts only while the source on disk is that commit. A rebuild prepares
// the profile for the source on disk first.
func TestBuildsTheCommitOfTheProfile(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		old, installed := strings.Repeat("1", 40), strings.Repeat("2", 40)
		runner := &fakeRunner{}
		started := 0
		runner.handle = func(c Command) (Result, error) {
			started++
			return Result{Code: 1, Stderr: "stopped here"}, nil
		}
		env := []string{"NEODESK_CLIENT_BUILD_COMMAND=/opt/provider", "NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + testSeed,
			`NEODESK_CLIENT_PROVIDER_TARGETS_JSON=[{"platform":"windows","arch":"x64"}]`}
		s := New(Options{DB: db, ServerInfo: fakeServerInfo{}, DataDir: t.TempDir(), Embedded: true, Run: runner,
			Env: func() []string { return env }, GOOS: "linux", GOARCH: "amd64"})
		readyBuilder(t, s, installed)
		request := func(commit string) error {
			_, err := s.RunBuild(ctx, goapi.NewObject("generationId", strings.Repeat("a", 48), "clientCommit", commit), nil)
			return err
		}
		if err := request(old); err == nil || err.Error() != "neodesk_client_source_commit_mismatch" || started != 0 {
			t.Errorf("another commit: %v after %d starts", err, started)
		}
		if err := request(strings.ToUpper(installed)); err == nil || !strings.HasPrefix(err.Error(), "neodesk_client_build_failed:1") || started != 1 {
			t.Errorf("the commit on disk: %v after %d starts", err, started)
		}

		b := newBundle(t, s, goapi.NewObject("company_name", "Acme", "server_host", "desk.example.com"), old)
		result, err := s.RebuildBundleByID(ctx, b.BundleID, nil, false)
		if err != nil || !result.Success || result.BrandingHash != GenerationKey(b.ConfigFingerprint, installed) {
			t.Fatalf("rebuild: %+v %v", result, err)
		}
		row, err := s.GetBundle(ctx, b.BundleID)
		if err != nil || row.ClientCommit.String != installed || len(buildsByKey(t, s, row.BrandingHash)) == 0 {
			t.Errorf("after the rebuild: commit %q, %v", row.ClientCommit.String, err)
		}
	})
}

// Outside embedded mode a release rebuilds nothing and asks nobody.
func TestRebuildForReleaseInDownloadMode(t *testing.T) {
	gh, runner := releaseSync(t, map[string]string{"companion-v0.0.15": strings.Repeat("2", 40)})
	s := New(Options{DataDir: t.TempDir(), HTTP: gh, Run: runner, Env: func() []string { return nil }})
	if queued, err := s.RebuildForRelease(context.Background(), "companion-v0.0.15", func(string) bool { return true }); err != nil || queued != nil || len(gh.requests) != 0 {
		t.Errorf("download mode: %v %v, %d requests", queued, err, len(gh.requests))
	}
}

// The start-up sync of embedded mode builds from the newest imported
// release's tag and notes its version.
func TestStartUpSyncUsesTheReleaseTag(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		tagCommit, mainCommit := strings.Repeat("3", 40), strings.Repeat("4", 40)
		gh, runner := releaseSync(t, map[string]string{"companion-v0.0.16": tagCommit, "main": mainCommit})
		s := New(Options{DB: db, ServerInfo: fakeServerInfo{}, DataDir: t.TempDir(), Embedded: true, HTTP: gh, Run: runner,
			Env: func() []string { return nil }, GOOS: "linux", GOARCH: "amd64"})
		s.SetReleaseTag(func() string { return "companion-v0.0.16" })
		result, err := s.SyncAndQueueRebuilds(context.Background(), false)
		if err != nil || result.Str("sha") != tagCommit || result.Str("ref") != "companion-v0.0.16" {
			t.Fatalf("sync: %s %v", stringify(result), err)
		}
		if s.CompanionVersionFor(tagCommit) != "0.0.16" {
			t.Error("the tag's version is not noted")
		}
	})
}

// The start-up sync builds from the newest release's tag, unless the
// admin set NEODESK_CLIENT_REF or nothing was imported.
func TestStartUpSyncFollowsTheNewestRelease(t *testing.T) {
	var env []string
	s := New(Options{DataDir: t.TempDir(), Env: func() []string { return env }})
	if ref := s.defaultSyncRef(); ref != nil {
		t.Errorf("without a release source: %v", ref)
	}
	tag := ""
	s.SetReleaseTag(func() string { return tag })
	if ref := s.defaultSyncRef(); ref != nil {
		t.Errorf("without an imported release: %v", ref)
	}
	tag = "companion-v0.0.15"
	if ref := s.defaultSyncRef(); ref != "companion-v0.0.15" {
		t.Errorf("with a release: %v", ref)
	}
	env = []string{"NEODESK_CLIENT_REF=my-branch"}
	s2 := New(Options{DataDir: t.TempDir(), Env: func() []string { return env }})
	s2.SetReleaseTag(func() string { return tag })
	if ref := s2.defaultSyncRef(); ref != nil {
		t.Errorf("with NEODESK_CLIENT_REF: %v", ref)
	}
}

// A build on GitHub Actions gets the console's public key, which checks
// the signed config; a client workflow from before the input refuses it
// (422) and gets the dispatch without it.
func TestGithubActionsBuildSendsTheSigningKey(t *testing.T) {
	for _, old := range []bool{false, true} {
		var bodies []string
		gh := &fakeGitHub{answer: func(r *http.Request) *http.Response {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.String(), "/actions/workflows/companion-build.yml/dispatches") {
				raw, _ := io.ReadAll(r.Body)
				bodies = append(bodies, string(raw))
				if old && (strings.Contains(string(raw), "signing_public_key") || strings.Contains(string(raw), "request_id")) {
					return reply(422, []byte(`{"message":"Unexpected inputs provided: [\"signing_public_key\"]"}`))
				}
				return reply(204, nil)
			}
			return reply(500, nil)
		}}
		s := New(Options{DataDir: t.TempDir(), HTTP: gh, Env: func() []string { return nil },
			Sleep: func(context.Context, time.Duration) error { return nil }})
		request := goapi.NewObject("generationId", "gen1", "signed_config_b64", "cfg", "signing_public_key", "KEY=")
		_, _ = s.runGithubActionsBuild(context.Background(), request, "", t.TempDir())
		if len(bodies) == 0 || !strings.Contains(bodies[0], `"signing_public_key":"KEY="`) {
			t.Fatalf("old %v: first dispatch %v", old, bodies)
		}
		last := bodies[len(bodies)-1]
		if old && (len(bodies) != 3 || strings.Contains(last, "signing_public_key") || strings.Contains(last, "request_id") || !strings.Contains(last, `"config_b64":"cfg"`)) {
			t.Errorf("an older workflow: dispatches %v", bodies)
		}
		if !old && len(bodies) != 1 {
			t.Errorf("a current workflow: %d dispatches", len(bodies))
		}
	}
}

// The oldest versions go when more than 50 are noted, and a commit noted
// again costs none.
func TestTheNewestVersionsStayNoted(t *testing.T) {
	s := New(Options{DataDir: t.TempDir(), Env: func() []string { return nil }})
	for i := range 51 {
		must(t, s.rememberCompanionVersion(fmt.Sprintf("c%d", i), fmt.Sprintf("1.%d.0", i)))
	}
	must(t, s.rememberCompanionVersion("c50", "1.50.0"))
	if s.CompanionVersionFor("c0") != "" || s.CompanionVersionFor("c1") != "1.1.0" || s.CompanionVersionFor("c50") != "1.50.0" {
		t.Errorf("noted: %v", s.companionVersions())
	}
}
