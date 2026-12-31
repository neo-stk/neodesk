package generator_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestRebuildPlatformQueuesTheCurrentGeneration queues the build of the
// generation the bundle's profile and client commit belong to, and
// leaves the ready build of the generation it hands out, while a newer
// generation is not promoted (BUGS RV52: the build of the handed-out
// generation was queued, no worker took it, and its download answered
// build_pending for good).
func TestRebuildPlatformQueuesTheCurrentGeneration(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := embeddedWorld(t, db)
		w.Exec(`INSERT INTO agent_bundles (bundle_id, slug, name, branding, branding_hash, active_generation_hash)
			VALUES ('twogen00001', 'twogen', 'Two', '{"server_host":"h.example"}', 'newgen', 'oldgen')`, nil)
		w.Exec(`INSERT INTO agent_bundle_builds (branding_hash, platform, arch, format, status, artifact_path, artifact_size)
			VALUES ('oldgen', 'linux', 'x64', 'portable', 'ready', '/made/up/old.tar.gz', 10),
			       ('newgen', 'linux', 'x64', 'portable', 'failed', NULL, 0)`, nil)
		got := w.Do(replay.Request{Role: "admin", Method: "POST", Path: "/api/generator/bundles/twogen00001/rebuild/linux/x64/portable", Body: replay.Text("{}")})
		if got.Status != 200 || !strings.Contains(got.Body, `"branding_hash":"newgen"`) || strings.Contains(got.Body, `"branding_hash":"oldgen"`) {
			t.Errorf("rebuild: %d %s", got.Status, got.Body)
		}
		rows := w.Rows(`SELECT branding_hash, status, artifact_path FROM agent_bundle_builds
			WHERE platform = 'linux' AND arch = 'x64' AND format = 'portable' ORDER BY branding_hash`, nil)
		if want := `[{"branding_hash":"newgen","status":"queued","artifact_path":null},{"branding_hash":"oldgen","status":"ready","artifact_path":"/made/up/old.tar.gz"}]`; rows != want {
			t.Errorf("builds:\n %s\nwant\n %s", rows, want)
		}
	})
}

// TestPreviewTakesOnlyAnObject answers a preview whose profile is a long
// text as one with an empty profile, without building an object of one
// key per character (BUGS RV53: 15 MB of text took 2.6 GB of memory).
func TestPreviewTakesOnlyAnObject(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorld(t, db, nil)
		preview := func(body string) replay.Answer {
			return w.Do(replay.Request{Role: "admin", Method: "POST", Path: "/api/generator/preview", Body: replay.Text(body)})
		}
		empty := preview(`{"branding":{}}`)
		if empty.Status != 200 {
			t.Fatalf("empty profile: %d %s", empty.Status, empty.Body)
		}
		for _, body := range []string{`{"branding":"abc"}`, `{"branding":["x","y"]}`, `{"branding":5}`} {
			if got := preview(body); got.Status != empty.Status || got.Body != empty.Body {
				t.Errorf("%s: %d %s, want the empty profile's answer", body, got.Status, got.Body)
			}
		}
		long := `{"branding":"` + strings.Repeat("a", 2<<20) + `"}`
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		got := preview(long)
		runtime.ReadMemStats(&after)
		if got.Status != empty.Status || got.Body != empty.Body {
			t.Errorf("long text: %d %.200s", got.Status, got.Body)
		}
		if used := after.TotalAlloc - before.TotalAlloc; used > 100<<20 {
			t.Errorf("a preview with 2 MB of text allocated %d MB", used>>20)
		}
	})
}

// TestWithoutEmbeddedModeNothingIsBuiltOrHandedOut: without embedded mode
// every build request answers 409 embedded_builds_required, and the
// download portal offers no installer and hands out none, also not one a
// template build of the old download mode left ready (#279: its
// custom.txt is signed with a key no client trusts).
func TestWithoutEmbeddedModeNothingIsBuiltOrHandedOut(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		var artifacts string
		w := replay.NewWorld(t, db, func(cfg *config.Config) {
			cfg.CompanionArtifactDir = filepath.Join(cfg.DataDir, "agent-builds")
			artifacts = cfg.CompanionArtifactDir
		})
		if err := os.MkdirAll(artifacts, 0o755); err != nil {
			t.Fatal(err)
		}
		artifact := filepath.Join(artifacts, "neodesk-companion-oldtemplate-linux-x64.tar.gz")
		if err := os.WriteFile(artifact, []byte("template build"), 0o644); err != nil {
			t.Fatal(err)
		}
		w.Exec(`INSERT INTO agent_bundles (bundle_id, slug, name, branding, branding_hash, active_generation_hash)
			VALUES ('oldmode0001', 'oldmode', 'Old', '{"server_host":"h.example"}', 'tmplhash', 'tmplhash')`, nil)
		w.Exec(`INSERT INTO agent_bundle_builds (branding_hash, platform, arch, format, status, artifact_path, artifact_size)
			VALUES ('tmplhash', 'linux', 'x64', 'portable', 'ready', ?, 14)`, []any{artifact})

		for _, c := range []struct{ method, path, body string }{
			{"POST", "/api/generator/bundles", `{"name":"Acme","branding":{"server_host":"h.example"}}`},
			{"PUT", "/api/generator/bundles/oldmode0001", `{"name":"Acme"}`},
			{"POST", "/api/generator/bundles/oldmode0001/rebuild", `{}`},
			{"POST", "/api/generator/bundles/oldmode0001/rebuild/linux/x64/portable", `{}`},
		} {
			got := w.Do(replay.Request{Role: "admin", Method: c.method, Path: c.path, Body: replay.Text(c.body)})
			if got.Status != 409 || !strings.Contains(got.Body, `"code":"embedded_builds_required"`) {
				t.Errorf("%s %s: %d %s", c.method, c.path, got.Status, got.Body)
			}
		}
		if got := w.Do(replay.Request{Method: "GET", Path: "/api/d/oldmode/download/linux/x64/portable"}); got.Status != 404 || got.Body != `{"success":false}` {
			t.Errorf("download: %d %.200s", got.Status, got.Body)
		}
		for _, path := range []string{"/api/d/oldmode/manifest", "/api/d/oldmode/page"} {
			if got := w.Do(replay.Request{Method: "GET", Path: path}); got.Status != 200 || !strings.Contains(got.Body, `"platforms":[]`) {
				t.Errorf("%s: %d %.300s", path, got.Status, got.Body)
			}
		}
		if rows := w.Rows("SELECT download_count FROM agent_bundles WHERE bundle_id = 'oldmode0001'", nil); rows != `[{"download_count":0}]` {
			t.Errorf("downloads counted: %s", rows)
		}
	})
}

// TestDownloadFromBelowAHiddenFolder: the artifact folder may lie below a
// folder whose name starts with a dot; only a hidden part inside it is
// refused, and a refused download is not counted.
func TestDownloadFromBelowAHiddenFolder(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		root := filepath.Join(t.TempDir(), ".local", "agent-builds")
		w := embeddedWorld(t, db, func(cfg *config.Config) { cfg.CompanionArtifactDir = root })
		for hash, file := range map[string]string{"open": "companion.tar.gz", "hidden": ".tmp/companion.tar.gz"} {
			path := filepath.Join(root, file)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("installer"), 0o644); err != nil {
				t.Fatal(err)
			}
			w.Exec(`INSERT INTO agent_bundles (bundle_id, slug, name, branding, branding_hash, active_generation_hash)
				VALUES (?, ?, 'Acme', '{"server_host":"h.example"}', ?, ?)`, []any{hash, hash, hash, hash})
			w.Exec(`INSERT INTO agent_bundle_builds (branding_hash, platform, arch, format, status, artifact_path, artifact_size)
				VALUES (?, 'linux', 'x64', 'portable', 'ready', ?, 9)`, []any{hash, path})
		}
		if got := w.Do(replay.Request{Method: "GET", Path: "/api/d/open/download/linux/x64/portable"}); got.Status != 200 || got.Body != "installer" {
			t.Errorf("download: %d %.200s", got.Status, got.Body)
		}
		if got := w.Do(replay.Request{Method: "GET", Path: "/api/d/hidden/download/linux/x64/portable"}); got.Status != 404 {
			t.Errorf("a file in a hidden folder: %d %.200s", got.Status, got.Body)
		}
		if rows := w.Rows("SELECT bundle_id, download_count FROM agent_bundles ORDER BY bundle_id", nil); rows != `[{"bundle_id":"hidden","download_count":0},{"bundle_id":"open","download_count":1}]` {
			t.Errorf("counted: %s", rows)
		}
	})
}
