package generator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// Without embedded mode the generator builds nothing (#279): the download
// mode's templates trusted no console's signing key.

// TestWithoutEmbeddedModeNothingIsQueued: no installer is available, the
// catalogue says why, the generator is never ready, a queue and a requeue
// are refused with embedded_builds_required.
func TestWithoutEmbeddedModeNothingIsQueued(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := New(Options{DB: db, ServerInfo: fakeServerInfo{}, DataDir: t.TempDir(), Run: &fakeRunner{},
			Env: func() []string { return []string{"NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + testSeed} }})
		if got := s.AvailablePlatforms(); len(got) != 0 {
			t.Errorf("available: %v", got)
		}
		for _, p := range s.PlatformCatalog() {
			if p.Available || p.Reason == nil || *p.Reason != EmbeddedBuildsRequired || p.Provider != "none" {
				t.Errorf("catalogue %s/%s/%s: %+v", p.Platform, p.Arch, p.Format, p)
			}
		}
		if ready, err := s.GeneratorReady(); ready || err != nil {
			t.Errorf("ready %v %v", ready, err)
		}
		bundle := newBundle(t, s, goapi.NewObject("server_host", "h.example"), "")
		if err := s.EnqueueBuildsForHash(ctx, bundle.BrandingHash, false, nil, false); ErrorCode(err) != EmbeddedBuildsRequired {
			t.Errorf("enqueue: %v", err)
		}
		if refused, err := s.RequeuePlatformBuild(ctx, bundle.BrandingHash, "linux", "x64", "portable"); refused != EmbeddedBuildsRequired || err != nil {
			t.Errorf("requeue: %q %v", refused, err)
		}
		if builds := buildsByKey(t, s, bundle.BrandingHash); len(builds) != 0 {
			t.Errorf("builds queued: %d", len(builds))
		}
		st := s.BuildWorkerStatus()
		if st.Mode != "none" || st.BuildReady || len(st.Platforms) != 0 {
			t.Errorf("status: %+v", st)
		}
	})
}

// TestWithoutEmbeddedModeQueuedBuildsFail: a build left queued from the
// download mode fails with embedded_builds_required and runs no tool.
func TestWithoutEmbeddedModeQueuedBuildsFail(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		runner := &fakeRunner{}
		s := New(Options{DB: db, ServerInfo: fakeServerInfo{}, DataDir: t.TempDir(), Run: runner,
			Env: func() []string { return []string{"NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + testSeed} }})
		bundle := newBundle(t, s, goapi.NewObject("server_host", "h.example"), "")
		must(t, s.UpsertBuild(ctx, BuildUpdate{BrandingHash: bundle.BrandingHash, Platform: "linux", Arch: "x64", Format: "portable", Status: "queued", ArtifactSize: int64(0)}))
		startWorker(s)
		s.Tick(ctx)
		b := buildsByKey(t, s, bundle.BrandingHash)["linux/x64/portable"]
		if b == nil || b.Status != "failed" || !strings.Contains(string(mustRaw(t, b)), `"error_message":"embedded_builds_required"`) {
			t.Fatalf("row: %s", mustRaw(t, b))
		}
		if len(runner.commands) != 0 {
			t.Errorf("tools run: %v", runner.commands)
		}
	})
}

// TestTheWorkerDeletesTheOldTemplates: at its start the worker deletes the
// templates and the state file the download mode left in the module
// folder and keeps the signing seed there.
func TestTheWorkerDeletesTheOldTemplates(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := New(Options{DB: db, ServerInfo: fakeServerInfo{}, DataDir: t.TempDir(), Env: func() []string { return nil }})
		templates := filepath.Join(s.ModuleDir(), "templates", "linux-x86_64")
		must(t, os.MkdirAll(templates, 0o755))
		must(t, os.WriteFile(filepath.Join(templates, "neodesk"), []byte("binary"), 0o755))
		must(t, os.WriteFile(filepath.Join(s.ModuleDir(), "state.json"), []byte(`{"status":"ready"}`), 0o600))
		must(t, os.WriteFile(s.SigningSeedPath(), []byte(testSeed+"\n"), 0o600))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s.Run(ctx)
		for _, gone := range []string{filepath.Join(s.ModuleDir(), "templates"), filepath.Join(s.ModuleDir(), "state.json")} {
			if _, err := os.Lstat(gone); !os.IsNotExist(err) {
				t.Errorf("%s is still there", gone)
			}
		}
		if seed, err := os.ReadFile(s.SigningSeedPath()); err != nil || string(seed) != testSeed+"\n" {
			t.Errorf("seed: %q %v", seed, err)
		}
		if removed, err := s.RemoveTemplates(); removed || err != nil {
			t.Errorf("second run: %v %v", removed, err)
		}
	})
}
