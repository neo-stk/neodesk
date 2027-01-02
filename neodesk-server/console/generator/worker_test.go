package generator

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/serverinfo"
	"github.com/neo-stk/neodesk/neodesk-server/console/ssrfguard"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
	"github.com/neo-stk/neodesk/neodesk-server/internal/files"
)

// A seed made up for these tests.
var testSeed = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 32))

type fakeServerInfo struct{}

func (fakeServerInfo) ResolvePublicKey(context.Context) serverinfo.NullString { return "PUBKEY" }
func (fakeServerInfo) ResolveClientFacingHost(*serverinfo.RequestHost, string) string {
	return "desk.example.test"
}
func (fakeServerInfo) DefaultServerHost() string { return "desk.example.test" }
func (fakeServerInfo) DefaultUseHTTPS() bool     { return false }
func (fakeServerInfo) DefaultAPIPort() string    { return "21114" }
func (fakeServerInfo) DefaultRelayPort() string  { return "21117" }

// fakeRunner records the tools a test's service starts and answers with
// what its handler says.
type fakeRunner struct {
	mu       sync.Mutex
	commands []Command
	handle   func(c Command) (Result, error)
}

func (f *fakeRunner) Run(_ context.Context, c Command) (Result, error) {
	f.mu.Lock()
	f.commands = append(f.commands, c)
	f.mu.Unlock()
	if f.handle == nil {
		return Result{}, errors.New("no tool expected")
	}
	return f.handle(c)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// newBundle stores a bundle with a finalized profile, as the create route
// does, and returns it.
func newBundle(t *testing.T, s *Service, profile *goapi.Object, commit string) *Bundle {
	t.Helper()
	ctx := context.Background()
	v, err := ValidateBranding(profile, nil)
	if err != nil || !v.Valid {
		t.Fatalf("profile: %v %v", err, v.Errors)
	}
	normalized := s.FinalizeSupportBranding(ctx, v.Normalized)
	id, err := s.NewBundleID()
	must(t, err)
	normalized.Set("bundle_id", id)
	fingerprint := HashBranding(normalized)
	hash := fingerprint
	if commit != "" {
		hash = GenerationKey(fingerprint, commit)
	}
	b, err := s.CreateBundle(ctx, NewBundle{BundleID: id, Slug: "b" + id, Name: "Test", Branding: stringify(normalized),
		BrandingHash: hash, ConfigFingerprint: fingerprint, ClientCommit: commit})
	must(t, err)
	return b
}

func startWorker(s *Service) {
	s.worker.mu.Lock()
	s.worker.startupReady = true
	s.worker.mu.Unlock()
}

func buildsByKey(t *testing.T, s *Service, hash string) map[string]*Build {
	t.Helper()
	list, err := s.ListBuildsForHash(context.Background(), hash)
	must(t, err)
	out := map[string]*Build{}
	for _, b := range list {
		out[b.Key()] = b
	}
	return out
}

func mustRaw(t *testing.T, b *Build) []byte {
	t.Helper()
	if b == nil {
		return []byte("null")
	}
	raw, err := b.MarshalJSON()
	must(t, err)
	return raw
}

// readyBuilder makes the client builder ready with an external provider
// that builds the given targets.
func readyBuilder(t *testing.T, s *Service, commit string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Join(s.SourceDir(), "res", "neodesk"), 0o755))
	must(t, os.WriteFile(filepath.Join(s.SourceDir(), "Cargo.toml"), []byte("[package]\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(s.SourceDir(), "res", "neodesk", "custom-client-signing.pub"), []byte("old\n"), 0o644))
	must(t, os.WriteFile(s.builderStatePath(), []byte(`{"termsAccepted":true,"installedCommit":"`+commit+`","status":"ready"}`), 0o600))
}

// TestEmbeddedBuild runs a build with an external provider: the request
// file carries the signed configuration and the install's public key, the
// command line is the provider and the request in the source folder, the
// provider's progress reaches the row, every target's artifact is copied
// and checked, and the generation becomes the one the bundle hands out.
// A failed remote build marks every catalogue entry failed.
func TestEmbeddedBuild(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		commit := strings.Repeat("ab", 20)
		runner := &fakeRunner{}
		env := []string{
			"NEODESK_CLIENT_BUILD_COMMAND=/opt/provider",
			`NEODESK_CLIENT_PROVIDER_TARGETS_JSON=[{"platform":"linux","arch":"x64"},{"platform":"windows","arch":"x64"}]`,
			"NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + testSeed,
		}
		s := New(Options{DB: db, ServerInfo: fakeServerInfo{}, DataDir: t.TempDir(), Embedded: true, Run: runner, Env: func() []string { return env }, GOOS: "linux", GOARCH: "amd64"})
		readyBuilder(t, s, commit)
		if ready, err := s.GeneratorReady(); err != nil || !ready {
			t.Fatalf("builder not ready: %v", err)
		}
		bundle := newBundle(t, s, goapi.NewObject("company_name", "Acme", "server_host", "desk.example.com"), commit)
		must(t, s.EnqueueBuildsForHash(ctx, bundle.BrandingHash, false, nil, false))
		seed, _ := base64.StdEncoding.DecodeString(testSeed)
		wantKey := base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey))
		wantTxt, _, err := BuildAndSignCompanionCustomTxt(CustomTxtOptions{AppName: "Acme", Host: "desk.example.com", Relay: "desk.example.com",
			API: "https://desk.example.com:21114", Key: "PUBKEY", DisableSettings: true,
			// an embedded build names its profile (updates.go)
			Extras: [][2]string{{ConfigCompanionBundle, bundle.BundleID}}}, testSeed)
		must(t, err)
		fail := false
		runner.handle = func(c Command) (Result, error) {
			if c.Name == "tar" && c.Args[0] == "-tzf" {
				return Result{Stdout: "neodesk-support/\nneodesk-support/neodesk\n"}, nil
			}
			if c.Name != "/opt/provider" || len(c.Args) != 1 || c.Dir != s.SourceDir() {
				return Result{}, errors.New("unexpected command " + c.Name)
			}
			envOf := map[string]string{}
			for _, kv := range c.Env {
				k, v, _ := strings.Cut(kv, "=")
				envOf[k] = v
			}
			if envOf["NEODESK_CLIENT_BUILD_REQUEST"] != c.Args[0] || envOf["NEODESK_CLIENT_SOURCE_DIR"] != s.SourceDir() {
				t.Errorf("provider environment: %v", envOf)
			}
			raw, err := os.ReadFile(c.Args[0])
			must(t, err)
			request, err := parseJSON(string(raw))
			must(t, err)
			if prop(request, "signed_config_b64") != wantTxt.Content || prop(request, "signing_public_key") != wantKey ||
				prop(request, "clientCommit") != commit || prop(request, "generationId") != bundle.BrandingHash[:48] {
				t.Errorf("request: %s", raw)
			}
			if fail {
				return Result{Code: 1, Stderr: "compile error"}, nil
			}
			_, _ = c.Stdout.Write([]byte("NEODESK_BUILD_PROGRESS|40|compiling\n"))
			out := envOf["NEODESK_CLIENT_OUTPUT_DIR"]
			var assets []any
			for _, a := range []struct{ name, platform, content string }{{"s-lin.tar.gz", "linux", "linux bytes"}, {"s-win.zip", "windows", ""}} {
				content := []byte(a.content)
				if a.platform == "windows" {
					var buf bytes.Buffer
					zw := zip.NewWriter(&buf)
					f, _ := zw.Create("neodesk-support/neodesk.exe")
					_, _ = f.Write([]byte("exe"))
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
		startWorker(s)
		s.Tick(ctx)
		builds := buildsByKey(t, s, bundle.BrandingHash)
		for _, key := range []string{"linux/x64/portable", "windows/x64/portable"} {
			b := builds[key]
			if b == nil || b.Status != "ready" || !s.IsArtifactPathSafe(b.ArtifactPath) {
				t.Fatalf("%s: %s", key, mustRaw(t, b))
			}
		}
		row, err := s.GetBundle(ctx, bundle.BundleID)
		must(t, err)
		if row.ActiveGenerationHash.String != bundle.BrandingHash {
			t.Errorf("generation not promoted: %q", row.ActiveGenerationHash.String)
		}
		pub, _ := os.ReadFile(filepath.Join(s.SourceDir(), "res", "neodesk", "custom-client-signing.pub"))
		if strings.TrimSpace(string(pub)) != wantKey {
			t.Errorf("the source has public key %q", pub)
		}

		fail = true
		must(t, s.EnqueueBuildsForHash(ctx, bundle.BrandingHash, true, nil, false))
		s.worker.lastFinished = s.opts.Now().Add(-s.opts.Cooldown * 2)
		s.Tick(ctx)
		failed := 0
		for _, b := range buildsByKey(t, s, bundle.BrandingHash) {
			if b.Status == "failed" && strings.Contains(string(mustRaw(t, b)), `"error_message":"neodesk_client_build_failed:1:compile error"`) {
				failed++
			}
		}
		if failed != len(Platforms) {
			t.Errorf("%d rows failed, the remote provider's error belongs to all %d", failed, len(Platforms))
		}
	})
}

// fakeGitHub answers the requests of a test and records them.
type fakeGitHub struct {
	mu       sync.Mutex
	requests []*http.Request
	answer   func(r *http.Request) *http.Response
}

func (f *fakeGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, r)
	f.mu.Unlock()
	resp := f.answer(r)
	if resp == nil {
		return nil, errors.New("no answer for " + r.URL.String())
	}
	resp.Request = r
	return resp, nil
}

// dispatchedRequestID is the request_id input of a workflow dispatch, ""
// without one.
func dispatchedRequestID(r *http.Request) string {
	raw, _ := io.ReadAll(r.Body)
	body, _ := parseJSON(string(raw))
	return goapi.String(goapi.Or(prop(prop(body, "inputs"), "request_id"), ""))
}

// runListWith is a run list with run 7 at commit abc, named after the
// request ID the build dispatched, as companion-build.yml names its run.
func runListWith(requestID string) []byte {
	return []byte(`{"workflow_runs":[{"id":7,"head_sha":"abc","created_at":"2999-01-01T00:00:00Z","display_title":"NeoDesk Companion embedded build ` + requestID + `"}]}`)
}

func reply(status int, body []byte, headers ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(bytes.NewReader(body))}
}

// TestSyncSource clones the ref's commit with git and keeps the old
// source when a step fails.
func TestSyncSource(t *testing.T) {
	commit := strings.Repeat("c", 40)
	gh := &fakeGitHub{answer: func(r *http.Request) *http.Response {
		if r.URL.Opaque == "//api.github.com/repos/neo-stk/neodesk-client/commits/main" {
			return reply(200, []byte(`{"sha":"`+commit+`"}`))
		}
		return nil
	}}
	failSubmodules := false
	runner := &fakeRunner{handle: func(c Command) (Result, error) {
		if c.Name != "git" {
			return Result{}, errors.New("unexpected " + c.Name)
		}
		switch c.Args[0] {
		case "clone":
			dest := c.Args[len(c.Args)-1]
			must(t, os.MkdirAll(filepath.Join(dest, "libs", "hbb_common"), 0o755))
			must(t, os.WriteFile(filepath.Join(dest, "Cargo.toml"), nil, 0o644))
			must(t, os.WriteFile(filepath.Join(dest, "libs", "hbb_common", "Cargo.toml"), nil, 0o644))
		case "-C":
			if c.Args[2] == "submodule" && failSubmodules {
				return Result{Code: 1, Stderr: "network down"}, nil
			}
		}
		return Result{}, nil
	}}
	s := New(Options{DataDir: t.TempDir(), HTTP: gh, Run: runner, Env: func() []string { return nil }})
	result, err := s.SyncSource(context.Background(), nil, nil, false)
	if err != nil || !result.Changed || result.Remote.SHA != commit || !files.Exists(filepath.Join(s.SourceDir(), "Cargo.toml")) {
		t.Fatalf("sync: %+v %v", result, err)
	}
	want := [][]string{
		{"clone", "--filter=blob:none", "--no-tags", "--no-checkout", "https://github.com/neo-stk/neodesk-client.git"},
		{"-C", "", "checkout", "--detach", commit},
		{"-C", "", "submodule", "update", "--init", "--recursive"},
	}
	if len(runner.commands) != len(want) {
		t.Fatalf("%d git commands", len(runner.commands))
	}
	for i, c := range runner.commands {
		for j, arg := range want[i] {
			if arg != "" && c.Args[j] != arg {
				t.Errorf("command %d: %v", i, c.Args)
			}
		}
	}
	state, _ := s.BuilderState()
	if prop(state, "installed_commit") != commit || prop(state, "status") != "ready" {
		t.Fatalf("state %s", stringify(state))
	}

	if result, err := s.SyncSource(context.Background(), nil, nil, false); err != nil || result.Changed {
		t.Fatalf("second sync: %+v %v", result, err)
	}
	failSubmodules = true
	if _, err := s.SyncSource(context.Background(), nil, nil, true); err == nil || !strings.HasPrefix(err.Error(), "neodesk_client_submodule_failed:network down") {
		t.Fatalf("failed sync: %v", err)
	}
	state, _ = s.BuilderState()
	if prop(state, "status") != "error" || !files.Exists(filepath.Join(s.SourceDir(), "Cargo.toml")) {
		t.Fatalf("after a failed sync: %s", stringify(state))
	}
}

// TestGithubActionsBuildDispatchesMain asks the client fork's workflow
// to build from main when the builder names no ref: the fork has no
// master branch (L290).
func TestGithubActionsBuildDispatchesMain(t *testing.T) {
	var dispatched []byte
	gh := &fakeGitHub{answer: func(r *http.Request) *http.Response {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.String(), "/repos/neo-stk/neodesk-client/actions/workflows/companion-build.yml/dispatches") {
			dispatched, _ = io.ReadAll(r.Body)
			return reply(204, nil)
		}
		return reply(500, nil)
	}}
	s := New(Options{DataDir: t.TempDir(), HTTP: gh, Env: func() []string { return nil },
		Sleep: func(context.Context, time.Duration) error { return nil }})
	_, _ = s.runGithubActionsBuild(context.Background(), goapi.NewObject(), "", t.TempDir())
	if dispatched == nil {
		t.Fatalf("no workflow dispatch among %d requests", len(gh.requests))
	}
	body, err := parseJSON(string(dispatched))
	if err != nil {
		t.Fatal(err)
	}
	if ref := prop(body, "ref"); ref != "main" {
		t.Errorf("dispatched ref %v, want main", ref)
	}
}

// TestGithubActionsBuildOfAnOlderClient dispatches companion-build.yml,
// and support-build.yml when the client has no workflow of the new name
// (a commit from before the rename), and takes the artifact under either
// name.
func TestGithubActionsBuildOfAnOlderClient(t *testing.T) {
	for _, c := range []struct{ workflows, artifact string }{
		{"companion-build.yml", "neodesk-companion-gen1"},
		{"support-build.yml", "neodesk-support-gen1"},
	} {
		var mu sync.Mutex
		var dispatched []string
		requestID := ""
		gh := &fakeGitHub{answer: func(r *http.Request) *http.Response {
			u := r.URL.String()
			mu.Lock()
			defer mu.Unlock()
			for _, wf := range []string{"companion-build.yml", "support-build.yml"} {
				if r.Method == http.MethodPost && strings.HasSuffix(u, "/actions/workflows/"+wf+"/dispatches") {
					dispatched = append(dispatched, wf)
					if strings.Contains(c.workflows, wf) {
						requestID = dispatchedRequestID(r)
						return reply(204, nil)
					}
					return reply(404, []byte(`{"message":"Not Found"}`))
				}
			}
			switch {
			case strings.Contains(u, "/runs?event=workflow_dispatch"):
				return reply(200, runListWith(requestID))
			case strings.HasSuffix(u, "/actions/runs/7"):
				return reply(200, []byte(`{"id":7,"status":"completed","conclusion":"success"}`))
			case strings.Contains(u, "/actions/runs/7/artifacts"):
				return reply(200, []byte(`{"artifacts":[{"name":"neodesk-desktop-gen1","archive_download_url":"https://api.github.com/x"},{"name":"`+c.artifact+`","archive_download_url":"https://api.github.com/artifact.zip"}]}`))
			}
			return reply(500, nil)
		}}
		s := New(Options{DataDir: t.TempDir(), HTTP: gh, Env: func() []string { return nil },
			Sleep: func(context.Context, time.Duration) error { return nil }})
		_, err := s.runGithubActionsBuild(context.Background(), goapi.NewObject("generationId", "gen1", "clientCommit", "abc"), "", t.TempDir())
		want := []string{"companion-build.yml"}
		if c.workflows == "support-build.yml" {
			want = append(want, "support-build.yml")
		}
		if strings.Join(dispatched, " ") != strings.Join(want, " ") {
			t.Errorf("%s: dispatched %v, want %v", c.workflows, dispatched, want)
		}
		// The artifact is found: what fails is its download, which the fake
		// does not serve
		if err == nil || ErrorCode(err) == "neodesk_client_workflow_artifact_missing" || strings.Contains(err.Error(), "artifact_missing") ||
			strings.Contains(err.Error(), "run_not_found") || strings.Contains(err.Error(), "workflow_failed") {
			t.Errorf("%s: %v, want the artifact %s found", c.workflows, err, c.artifact)
		}
	}
}

// TestGithubActionsBuildTakesItsOwnRun has each build wait for the run of
// its own dispatch: two builds at one client commit took each other's run
// and one failed without its artifact (neo-stk/neodesk#847). A
// workflow with the request_id input names its run after it; with one
// from before, a build passes over a run another build of this console
// took.
func TestGithubActionsBuildTakesItsOwnRun(t *testing.T) {
	for _, current := range []bool{true, false} {
		var mu sync.Mutex
		var requestIDs []string // per dispatch, "" without the input
		var polled []string
		gh := &fakeGitHub{answer: func(r *http.Request) *http.Response {
			u := r.URL.String()
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(u, "/dispatches"):
				raw, _ := io.ReadAll(r.Body)
				body, _ := parseJSON(string(raw))
				id := goapi.String(goapi.Or(prop(prop(body, "inputs"), "request_id"), ""))
				if !current && id != "" {
					return reply(422, []byte(`{"message":"Unexpected inputs provided: [\"request_id\"]"}`))
				}
				requestIDs = append(requestIDs, id)
				return reply(204, nil)
			case strings.Contains(u, "/runs?event=workflow_dispatch"):
				// Newest first, as GitHub lists them: each dispatch's run,
				// and before them a run another console started at the
				// same commit
				runs := []string{}
				for i := len(requestIDs) - 1; i >= 0; i-- {
					title := "NeoDesk Companion embedded build"
					if requestIDs[i] != "" {
						title += " " + requestIDs[i]
					}
					runs = append(runs, fmt.Sprintf(`{"id":%d,"head_sha":"abc","created_at":"2999-01-01T00:00:00Z","display_title":%q}`, 10+i, title))
				}
				if current {
					runs = append([]string{`{"id":99,"head_sha":"abc","created_at":"2999-01-01T00:00:00Z","display_title":"NeoDesk Companion embedded build gen9-0011223344556677"}`}, runs...)
				} else {
					runs = append(runs[1:], runs[0])
				}
				return reply(200, []byte(`{"workflow_runs":[`+strings.Join(runs, ",")+`]}`))
			case strings.Contains(u, "/artifacts"):
				return reply(200, []byte(`{"artifacts":[]}`))
			case strings.Contains(u, "/actions/runs/"):
				id := u[strings.LastIndex(u, "/")+1:]
				polled = append(polled, id)
				return reply(200, []byte(`{"id":`+id+`,"status":"completed","conclusion":"success"}`))
			}
			return reply(500, nil)
		}}
		s := New(Options{DataDir: t.TempDir(), HTTP: gh, Env: func() []string { return nil },
			Sleep: func(context.Context, time.Duration) error { return nil }})
		for _, generation := range []string{"gen1", "gen2"} {
			_, err := s.runGithubActionsBuild(context.Background(), goapi.NewObject("generationId", generation, "clientCommit", "abc"), "", t.TempDir())
			if ErrorCode(err) != "neodesk_client_workflow_artifact_missing" && !strings.Contains(fmt.Sprint(err), "artifact_missing") {
				t.Fatalf("current %v, %s: %v", current, generation, err)
			}
		}
		if strings.Join(polled, " ") != "10 11" {
			t.Errorf("current %v: the builds waited for runs %v, want 10 then 11", current, polled)
		}
		if current {
			if len(requestIDs) != 2 || !strings.HasPrefix(requestIDs[0], "gen1-") || !strings.HasPrefix(requestIDs[1], "gen2-") {
				t.Errorf("request IDs %v", requestIDs)
			}
		} else if len(requestIDs) != 2 || requestIDs[0] != "" || requestIDs[1] != "" {
			t.Errorf("an older workflow got the dispatches %v", requestIDs)
		}
	}
}

// TestMissingTool words a tool that is not installed as Node did.
func TestMissingTool(t *testing.T) {
	_, err := ExecRunner{}.Run(context.Background(), Command{Name: "neodesk-no-such-tool"})
	if err == nil || err.Error() != "spawn neodesk-no-such-tool ENOENT" || ErrorCode(err) != "ENOENT" {
		t.Fatalf("got %v", err)
	}
}

// TestArtifactPathSafe accepts only paths strictly below the folder.
func TestArtifactPathSafe(t *testing.T) {
	s := New(Options{DataDir: t.TempDir(), Env: func() []string { return nil }})
	root := s.ArtifactDir()
	for path, want := range map[string]bool{
		filepath.Join(root, "a.zip"): true, filepath.Join(root, "x", "a.zip"): true, root: false, "": false,
		filepath.Join(root, "..", "a.zip"): false, "/etc/passwd": false, root + "x/a.zip": false,
	} {
		if got := s.IsArtifactPathSafe(path); got != want {
			t.Errorf("%q: %v", path, got)
		}
	}
}

// queueCommit is the client commit of the queue tests' builder.
var queueCommit = strings.Repeat("cd", 20)

// queueService is an embedded generator whose provider builds the
// portable Windows and Linux x64 targets, for the tests of the queue.
func queueService(db *store.DB, dataDir string) *Service {
	env := []string{
		"NEODESK_CLIENT_BUILD_COMMAND=/opt/provider",
		`NEODESK_CLIENT_PROVIDER_TARGETS_JSON=[{"platform":"windows","arch":"x64"},{"platform":"windows","arch":"arm64"},{"platform":"linux","arch":"x64"}]`,
		"NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + testSeed,
	}
	return New(Options{DB: db, ServerInfo: fakeServerInfo{}, DataDir: dataDir, Embedded: true, Run: &fakeRunner{},
		Env: func() []string { return env }, GOOS: "linux", GOARCH: "amd64"})
}

// TestTwoWorkersClaimARowOnce lets only one of two workers on one
// database take a queued build that both read as queued; the other gets
// the next one (BUGS GN5: both took it and built it).
func TestTwoWorkersClaimARowOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		dataDir := t.TempDir()
		a := queueService(db, dataDir)
		b := queueService(db, dataDir)
		readyBuilder(t, a, queueCommit)
		bundle := newBundle(t, a, goapi.NewObject("server_host", "h.example"), queueCommit)
		must(t, a.EnqueueBuildsForHash(ctx, bundle.BrandingHash, false, nil, false))
		seenByA, err := a.listPendingBuilds(ctx, 50)
		must(t, err)
		seenByB, err := b.listPendingBuilds(ctx, 50)
		must(t, err)
		if len(seenByA) < 2 || seenByA[0].Key() != seenByB[0].Key() {
			t.Fatalf("pending builds: %d", len(seenByA))
		}
		took, err := b.claimBuild(ctx, seenByB[0])
		must(t, err)
		if !took {
			t.Fatal("the first worker did not take the build")
		}
		took, err = a.claimBuild(ctx, seenByA[0])
		must(t, err)
		if took {
			t.Fatal("the second worker took the build the first one builds")
		}
		if row := buildsByKey(t, a, bundle.BrandingHash)[seenByA[0].Key()]; row.Status != "building" {
			t.Fatalf("claimed row: %s", mustRaw(t, row))
		}
		next, err := a.claimNextBuild(ctx)
		must(t, err)
		if next == nil || next.build.Key() == seenByA[0].Key() {
			t.Fatalf("the second worker's next build: %+v", next)
		}
	})
}

// TestQueuedBuildsInTimeOrder takes the oldest queued build first by its
// time, also where the name of its weekday sorts after the newer one's
// (BUGS GN6: on PostgreSQL a Friday build went before an older Monday
// build).
func TestQueuedBuildsInTimeOrder(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := queueService(db, t.TempDir())
		readyBuilder(t, s, queueCommit)
		bundle := newBundle(t, s, goapi.NewObject("server_host", "h.example"), queueCommit)
		must(t, s.EnqueueBuildsForHash(ctx, bundle.BrandingHash, false, nil, false))
		for key, b := range buildsByKey(t, s, bundle.BrandingHash) {
			if key != "windows/x64/portable" && key != "windows/arm64/portable" {
				must(t, s.UpsertBuild(ctx, BuildUpdate{BrandingHash: b.BrandingHash, Platform: b.Platform, Arch: b.Arch, Format: b.Format, Status: "ready", ArtifactSize: int64(1)}))
			}
		}
		for arch, created := range map[string]string{"arm64": "2026-11-09 08:00:00", "x64": "2026-11-13 08:00:00"} {
			if _, err := db.Exec(ctx, "UPDATE agent_bundle_builds SET created_at = ? WHERE platform = 'windows' AND arch = ?", created, arch); err != nil {
				t.Fatal(err)
			}
		}
		next, err := s.claimNextBuild(ctx)
		must(t, err)
		if next == nil || next.build.Key() != "windows/arm64/portable" {
			t.Fatalf("first build: %+v, want the Monday one (windows/arm64)", next)
		}
	})
}

// TestEnqueueKeepsFinishedBuilds leaves ready and building rows alone
// unless the queue is forced.
func TestEnqueueKeepsFinishedBuilds(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := queueService(db, t.TempDir())
		readyBuilder(t, s, queueCommit)
		bundle := newBundle(t, s, goapi.NewObject("server_host", "h.example"), queueCommit)
		must(t, s.EnqueueBuildsForHash(ctx, bundle.BrandingHash, false, nil, false))
		must(t, s.UpsertBuild(ctx, BuildUpdate{BrandingHash: bundle.BrandingHash, Platform: "linux", Arch: "x64", Format: "portable", Status: "ready", ArtifactPath: "/x", ArtifactSize: int64(5)}))
		must(t, s.EnqueueBuildsForHash(ctx, bundle.BrandingHash, false, nil, false))
		if b := buildsByKey(t, s, bundle.BrandingHash)["linux/x64/portable"]; b.Status != "ready" {
			t.Fatalf("a ready build was queued again: %s", b.Status)
		}
		must(t, s.EnqueueBuildsForHash(ctx, bundle.BrandingHash, true, nil, false))
		if b := buildsByKey(t, s, bundle.BrandingHash)["linux/x64/portable"]; b.Status != "queued" || b.ArtifactPath != "/x" {
			t.Fatalf("forced: %s", mustRaw(t, b))
		}
	})
}

// TestStoreRules: the list leaves revoked bundles out unless asked, and a
// requeue without an artifact keeps the stored path but not the size.
func TestStoreRules(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := queueService(db, t.TempDir())
		readyBuilder(t, s, queueCommit)
		live := newBundle(t, s, goapi.NewObject("server_host", "a.example"), queueCommit)
		gone := newBundle(t, s, goapi.NewObject("server_host", "b.example"), queueCommit)
		if _, err := s.SetRevoked(ctx, gone.BundleID, true); err != nil {
			t.Fatal(err)
		}
		for include, want := range map[bool]int{false: 1, true: 2} {
			list, err := s.ListBundles(ctx, include)
			must(t, err)
			if len(list) != want || list[len(list)-1].BundleID != live.BundleID && !include {
				t.Errorf("includeRevoked %v: %d bundles", include, len(list))
			}
		}
		must(t, s.UpsertBuild(ctx, BuildUpdate{BrandingHash: live.BrandingHash, Platform: "linux", Arch: "x64", Format: "portable", Status: "ready", ArtifactPath: "/x", ArtifactSize: int64(5), ArtifactSHA256: "s"}))
		refused, err := s.RequeuePlatformBuild(ctx, live.BrandingHash, "linux", "x64", "portable")
		if err != nil || refused != "" {
			t.Fatal(refused, err)
		}
		b := buildsByKey(t, s, live.BrandingHash)["linux/x64/portable"]
		if b.Status != "queued" || b.ArtifactPath != "/x" || b.Size() != 0 || b.ArtifactSHA256 != "s" {
			t.Fatalf("requeued row: %s", mustRaw(t, b))
		}
	})
}

// TestBuilderToken sends the token to api.github.com only: an artifact
// download from another host goes without it.
func TestBuilderToken(t *testing.T) {
	var auth []string
	gh := &fakeGitHub{answer: func(r *http.Request) *http.Response {
		auth = append(auth, r.URL.Host+" "+r.Header.Get("Authorization"))
		if r.URL.Host == "api.github.com" {
			return reply(302, nil, "Location", "https://pipelines.example/zip")
		}
		return reply(200, []byte("zip"))
	}}
	s := New(Options{DataDir: t.TempDir(), HTTP: gh, Lookup: testLookup, Env: func() []string { return []string{"GITHUB_TOKEN=made-up-token"} }})
	must(t, s.downloadToFile(context.Background(), "https://api.github.com/repos/x/y/actions/artifacts/1/zip", filepath.Join(t.TempDir(), "a.zip")))
	if len(auth) != 2 || auth[0] != "api.github.com Bearer made-up-token" || auth[1] != "pipelines.example " {
		t.Fatalf("authorization per host: %q", auth)
	}
}

// testLookup resolves the made-up hosts of the download tests: two public
// ones, and one with a private address among its public ones.
func testLookup(_ context.Context, host string) ([]string, error) {
	switch host {
	case "api.github.com":
		return []string{"140.82.121.6"}, nil
	case "pipelines.example":
		return []string{"20.60.40.4", "2603:1030:403::4"}, nil
	case "xn--bcher-kva.example":
		return []string{"20.60.40.4"}, nil
	case "inside.example":
		return []string{"20.60.40.5", "10.1.2.3"}, nil
	}
	return nil, &ssrfguard.LookupError{Code: "ENOTFOUND", Host: host}
}

// TestArtifactRedirectStaysPublic follows an artifact download only to
// https addresses outside loopback, link-local and the private ranges
// (BUGS GN10). A refused address is never requested, and every request
// carries the addresses the guard checked, which are the only ones the
// connection may go to.
func TestArtifactRedirectStaysPublic(t *testing.T) {
	for _, c := range []struct {
		location string
		want     string
	}{
		{"https://pipelines.example/zip", ""},
		{"https://b\u00fccher.example/zip", "xn--bcher-kva.example 20.60.40.4"},
		{"http://pipelines.example/zip", "github_download_requires_https"},
		{"ftp://pipelines.example/zip", "github_download_requires_https"},
		{"https://127.0.0.1/zip", "Blocked IP address: 127.0.0.1"},
		{"https://[::1]:8443/zip", "Blocked IP address: ::1"},
		{"https://169.254.169.254/latest/meta-data", "Blocked IP address: 169.254.169.254"},
		{"https://192.168.1.10/zip", "Blocked IP address: 192.168.1.10"},
		{"https://localhost/zip", "Blocked hostname: localhost"},
		{"https://inside.example/zip", "Hostname inside.example resolves to blocked address 10.1.2.3"},
		{"https://nowhere.example/zip", "DNS lookup failed for nowhere.example: getaddrinfo ENOTFOUND nowhere.example"},
	} {
		t.Run(c.location, func(t *testing.T) {
			var hosts []string
			gh := &fakeGitHub{answer: func(r *http.Request) *http.Response {
				checked, _ := r.Context().Value(checkedHost{}).(ssrfguard.Host)
				hosts = append(hosts, r.URL.Host+" "+strings.Join(checked.Addresses, ","))
				if r.URL.Host == "api.github.com" {
					return reply(302, nil, "Location", c.location)
				}
				return reply(200, []byte("zip"))
			}}
			s := New(Options{DataDir: t.TempDir(), HTTP: gh, Lookup: testLookup, Env: func() []string { return nil }})
			err := s.downloadToFile(context.Background(), "https://api.github.com/repos/x/y/actions/artifacts/1/zip", filepath.Join(t.TempDir(), "a.zip"))
			want := []string{"api.github.com 140.82.121.6"}
			if c.want == "" || strings.HasPrefix(c.want, "xn--") {
				want = append(want, cmp.Or(c.want, "pipelines.example 20.60.40.4,2603:1030:403::4"))
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || err.Error() != c.want {
				t.Fatalf("error %v, want %s", err, c.want)
			}
			if strings.Join(hosts, "|") != strings.Join(want, "|") {
				t.Fatalf("requests %q, want %q", hosts, want)
			}
		})
	}
}

// TestDownloadDialsCheckedAddresses connects a request that carries the
// addresses the guard checked to those addresses only, in their order;
// any other request dials its host as given.
func TestDownloadDialsCheckedAddresses(t *testing.T) {
	var dialed []string
	dial := dialChecked(func(_ context.Context, _, address string) (net.Conn, error) {
		dialed = append(dialed, address)
		return nil, errors.New("refused")
	})
	checked := ssrfguard.Host{Name: "pipelines.example", Addresses: []string{"20.60.40.4", "2603:1030:403::4"}}
	ctx := context.WithValue(context.Background(), checkedHost{}, checked)
	if _, err := dial(ctx, "tcp", "pipelines.example:443"); err == nil {
		t.Fatal("dial did not fail")
	}
	if _, err := dial(ctx, "tcp", "proxy.example:3128"); err == nil {
		t.Fatal("dial did not fail")
	}
	if _, err := dial(context.Background(), "tcp", "api.github.com:443"); err == nil {
		t.Fatal("dial did not fail")
	}
	want := "20.60.40.4:443 [2603:1030:403::4]:443 proxy.example:3128 api.github.com:443"
	if got := strings.Join(dialed, " "); got != want {
		t.Fatalf("dialed %q, want %q", got, want)
	}

	// The service's own transport dials that way: a name that resolves
	// nowhere reaches the address it was checked at.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	ctx = context.WithValue(context.Background(), checkedHost{}, ssrfguard.Host{Name: "artifact.invalid", Addresses: []string{"127.0.0.1"}})
	conn, err := defaultTransport().(*http.Transport).DialContext(ctx, "tcp", "artifact.invalid:"+port)
	must(t, err)
	conn.Close()
}

// TestGithubActionsBuildOutlastsAMomentWithoutGitHub keeps waiting for
// the run when a few polls get no answer or a server error: a build on
// macOS failed after half an hour because one poll of the run's state
// met a dropped connection (EOF). A refusal ends it at once, and so do
// too many failures in a row.
func TestGithubActionsBuildOutlastsAMomentWithoutGitHub(t *testing.T) {
	for _, c := range []struct {
		name     string
		failures []int // per failed poll of the run: 0 is no answer, else the status
		want     string
	}{
		{"no answer, then 502 and 429", []int{0, 502, 429}, "found"},
		{"too many failures in a row", []int{0, 0, 0, 0, 0, 0}, "fail"},
		{"a refusal", []int{404}, "fail"},
	} {
		polls, listed := 0, false
		requestID := ""
		var mu sync.Mutex
		gh := &fakeGitHub{answer: func(r *http.Request) *http.Response {
			u := r.URL.String()
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(u, "/dispatches"):
				requestID = dispatchedRequestID(r)
				return reply(204, nil)
			case strings.Contains(u, "/runs?event=workflow_dispatch"):
				return reply(200, runListWith(requestID))
			case strings.HasSuffix(u, "/actions/runs/7"):
				polls++
				if polls <= len(c.failures) {
					if c.failures[polls-1] == 0 {
						return nil
					}
					return reply(c.failures[polls-1], []byte(`{}`))
				}
				return reply(200, []byte(`{"id":7,"status":"completed","conclusion":"success"}`))
			case strings.Contains(u, "/actions/runs/7/artifacts"):
				listed = true
				return reply(200, []byte(`{"artifacts":[{"name":"neodesk-companion-gen1","archive_download_url":"https://api.github.com/artifact.zip"}]}`))
			}
			return reply(500, nil)
		}}
		s := New(Options{DataDir: t.TempDir(), HTTP: gh, Env: func() []string { return nil },
			Sleep: func(context.Context, time.Duration) error { return nil }})
		_, err := s.runGithubActionsBuild(context.Background(), goapi.NewObject("generationId", "gen1", "clientCommit", "abc"), "", t.TempDir())
		// A build that waited the failures out goes on to the run's
		// artifacts (whose download the fake does not serve)
		if (c.want == "found") != listed {
			t.Errorf("%s: %v after %d polls", c.name, err, polls)
		}
		if c.name == "a refusal" && polls != 1 {
			t.Errorf("a refusal: %d polls, want 1", polls)
		}
	}
}

// A console that starts leaves a build alone that another one confirms,
// and takes it back once that one has stopped. A console of its own takes
// back every build.
func TestStartingLeavesAnotherConsolesBuild(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := queueService(db, t.TempDir())
		readyBuilder(t, s, queueCommit)
		bundle := newBundle(t, s, goapi.NewObject("server_host", "h.example"), queueCommit)
		must(t, s.EnqueueBuildsForHash(ctx, bundle.BrandingHash, false, nil, false))
		for _, c := range []struct {
			shared bool
			later  time.Duration
			want   string
		}{{true, 0, "building"}, {true, buildLost + time.Minute, "queued"}, {false, 0, "queued"}} {
			claimed, err := s.claimNextBuild(ctx)
			must(t, err)
			if claimed == nil {
				t.Fatal("no build to claim")
			}
			s.opts.Shared = c.shared
			s.opts.Now = func() time.Time { return time.Now().Add(c.later) }
			must(t, s.recoverInterruptedBuilds(ctx))
			if row := buildsByKey(t, s, bundle.BrandingHash)[claimed.build.Key()]; row.Status != c.want {
				t.Errorf("shared %v, %v later: %s, want %s", c.shared, c.later, row.Status, c.want)
			}
		}
	})
}
