package generator_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/gate"
)

// The made-up keys of the recording (testdata/README.md).
var (
	testSeed      = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	testPublicKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
)

type recording struct {
	Dialect string        `json:"dialect"`
	Steps   []replay.Step `json:"steps"`
}

// renamed is Node's answer as the rename of the app changes it: the
// default name NeoDesk Support Agent is NeoDesk Companion.
func renamed(node string) string {
	return oldNames.Replace(strings.ReplaceAll(node, "NeoDesk Support Agent", "NeoDesk Companion"))
}

// oldNames are the members of the old toml generator's requests and
// answers as Node named them, under their names now
// (docs/api-renames-4.0.0.md).
var oldNames = strings.NewReplacer(
	`"serverHost":`, `"server_host":`, `"serverPort":`, `"server_port":`, `"relayHost":`, `"relay_host":`,
	`"relayPort":`, `"relay_port":`, `"clientName":`, `"client_name":`, `"publicKey":`, `"public_key":`,
	`"serverUrl":`, `"server_url":`, `"rendezvousServer":`, `"rendezvous_server":`, `"apiServer":`, `"api_server":`,
	`"fileName":`, `"file_name":`,
)

// replayed are the recorded steps that still apply: the previews, the
// defaults, the old address and the old toml generator. The rest of the
// recording is of the download mode (a template module, bundles built
// from it and its download portal), which is gone; the contract cases
// and the tests below cover those routes now.
var replayed = regexp.MustCompile(`^/api/generator/(preview|generate-config|config|defaults)$|^/generator$`)

// TestNodeAnswers replays what the Node console's generator routes
// answered (testdata/node_sqlite.json) for the steps of replayed. Every
// answer must match byte for byte. A step of fixes must give the fix's
// answer instead.
func TestNodeAnswers(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		raw, err := os.ReadFile(filepath.Join("testdata", "node_"+db.Dialect().String()+".json"))
		if err != nil {
			t.Skipf("no recording for %s", db.Dialect())
		}
		var rec recording
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		keyFile := filepath.Join(t.TempDir(), "id_ed25519.pub")
		if err := os.WriteFile(keyFile, []byte(testPublicKey+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		// The old toml generator was for every signed-in account in Node; it
		// is Manual setup's now, for enrollment.approve or
		// enrollment.manage. The recording's viewer is given
		// enrollment.approve, so that its steps still reach the generator
		w := replay.NewWorldWithRoles(t, db, func(cfg *config.Config) {
			cfg.APIURL = "http://desk.example.test:21114/api"
			cfg.PubKeyPath = keyFile
		}, replay.RoleOverrides{"viewer": {"enrollment.approve": true}})
		deps := w.Server.Deps()
		for _, row := range [][2]string{{"agent_bg_type", "color"}, {"agent_bg_color", "#102030"}, {"agent_show_powered_by", "false"}, {"app_name", "Panel Name"}} {
			if _, err := db.Exec(context.Background(), "INSERT INTO branding_config (key, value) VALUES (?, ?)", row[0], row[1]); err != nil {
				t.Fatal(err)
			}
		}
		// The recording is of a console that applied these rows and let the
		// download page's "powered by" line be switched off: custom mode on a
		// server that may hide the badge
		gate.OpenHidePoweredBy(t)
		deps.Branding.LoadBranding(context.Background())
		deps.Branding.DeriveMode(context.Background())

		steps, failed := 0, 0
		for i, step := range rec.Steps {
			if step.SQL != "" || !replayed.MatchString(step.Path) {
				continue
			}
			steps++
			body := step.Body
			if body != nil && strings.HasSuffix(step.Path, "/generate-config") {
				body = replay.Text(oldNames.Replace(*body))
			}
			// The one preview that sends an alias (serverHost), which the
			// console refuses since 4.0.0: Node's answer shows the server's
			// own host, so the alias had no effect and the replay leaves it
			// out
			if body != nil && strings.HasSuffix(step.Path, "/preview") {
				body = replay.Text(strings.Replace(*body, `"serverHost":"h.example",`, ``, 1))
			}
			got := w.Do(replay.Request{Role: step.Role, Method: step.Method, Path: step.Path, Body: body, Headers: step.Headers})
			status, want, have := step.Status, replay.Normalize(step.Answer), replay.Normalize(got.Body)
			if f, fixed := fixes[step.Name]; fixed {
				status, want = f.status, f.answer
			}
			want = renamed(want)
			if got.Status != status || want != have {
				failed++
				if failed <= 25 {
					t.Errorf("step %d %q as %q\n want %d %s\n   go %d %s", i, step.Name, step.Role, status, want, got.Status, have)
				}
			}
		}
		if steps < 40 {
			t.Errorf("only %d steps replayed", steps)
		}
		// Without one of the two, the generator answers nothing
		for _, r := range []replay.Request{{Role: "operator", Method: "GET", Path: "/api/generator/config"}, {Role: "operator", Method: "POST", Path: "/api/generator/generate-config", Body: replay.Text(`{}`)}} {
			if got := w.Do(r); got.Status != 403 {
				t.Errorf("%s %s as a technician: %d %s, want 403", r.Method, r.Path, got.Status, got.Body)
			}
		}
		if failed > 25 {
			t.Errorf("%d more steps differ", failed-25)
		}
	})
}

// TestGuards answers signed-out visitors and accounts without the admin
// role before anything else, on every route that needs them.
func TestGuards(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorld(t, db, nil)
		for _, c := range []struct{ role, method, path string }{
			{"", "GET", "/api/generator/config"},
			{"", "POST", "/api/generator/generate-config"},
			{"", "GET", "/api/generator/bundles"},
			{"viewer", "GET", "/api/generator/bundles"},
			{"operator", "POST", "/api/generator/module/install-local"},
			{"viewer", "GET", "/api/generator/module/status"},
		} {
			got := w.Do(replay.Request{Role: c.role, Method: c.method, Path: c.path, Body: replay.Text(`{"serverHost":"h"}`)})
			want := 401
			if c.role != "" {
				want = 403
			}
			if got.Status != want {
				t.Errorf("%s %s as %q: %d %s", c.method, c.path, c.role, got.Status, got.Body)
			}
		}
	})
}

// TestSlugFromTheName gives a new bundle without a usable slug a free one
// made from its name, else from its id, with -2, -3 and so on while
// taken (BUGS GN1: the old route never answered).
func TestSlugFromTheName(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := embeddedWorld(t, db)
		for _, c := range []struct{ body, slug string }{
			{`{"name":"Acme","branding":{"server_host":"h.example"}}`, "acme"},
			{`{"name":"Acme","slug":"!!","branding":{"server_host":"h.example"}}`, "acme-2"},
			{`{"name":"Acme","slug":null,"branding":{"server_host":"h.example"}}`, "acme-3"},
			{`{"name":"!","branding":{"server_host":"h.example"}}`, "<bundle id>"},
		} {
			got := w.Do(replay.Request{Role: "admin", Method: "POST", Path: "/api/generator/bundles", Body: replay.Text(c.body)})
			slug, id := bundleSlug(t, got)
			if c.slug == "<bundle id>" && slug == id || slug == c.slug {
				continue
			}
			t.Errorf("%s: %d %s, want the slug %s", c.body, got.Status, got.Body, c.slug)
		}
		if rows := w.Rows("SELECT COUNT(*) AS n FROM agent_bundles", nil); rows != `[{"n":4}]` {
			t.Errorf("bundles written: %s", rows)
		}
	})
}

// bundleSlug is the slug and the id of the bundle an answer names.
func bundleSlug(t *testing.T, got replay.Answer) (slug, id string) {
	t.Helper()
	var answer struct {
		Data struct {
			Bundle struct {
				Slug     string `json:"slug"`
				BundleID string `json:"bundle_id"`
			} `json:"bundle"`
		} `json:"data"`
	}
	if got.Status != http.StatusOK || json.Unmarshal([]byte(got.Body), &answer) != nil {
		return "", ""
	}
	return answer.Data.Bundle.Slug, answer.Data.Bundle.BundleID
}

// embeddedWorld is a console in embedded mode whose builder is ready,
// with a provider for the portable Linux and Windows x64 targets.
func embeddedWorld(t *testing.T, db *store.DB, change ...func(*config.Config)) *replay.World {
	t.Helper()
	t.Setenv("NEODESK_CLIENT_BUILD_COMMAND", "/opt/provider")
	t.Setenv("NEODESK_CLIENT_PROVIDER_TARGETS_JSON", `[{"platform":"linux","arch":"x64"},{"platform":"windows","arch":"x64"}]`)
	t.Setenv("NEODESK_CUSTOM_CLIENT_SIGNING_SEED", testSeed)
	var dataDir string
	w := replay.NewWorld(t, db, func(cfg *config.Config) {
		cfg.GeneratorEmbedded = true
		dataDir = cfg.DataDir
		for _, f := range change {
			f(cfg)
		}
	})
	builder := filepath.Join(dataDir, "modules", "neodesk-client-builder")
	if err := os.MkdirAll(filepath.Join(builder, "source"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(builder, "source", "Cargo.toml"), []byte("[package]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	state := `{"termsAccepted":true,"installedCommit":"` + strings.Repeat("ab", 20) + `","status":"ready"}`
	if err := os.WriteFile(filepath.Join(builder, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	return w
}

// TestChangedBundleWithoutSlugGetsOne gives a bundle that has no slug a
// free one made from its name when a change names none, and when the
// name is taken one with -2 (BUGS GN1: the old route never answered). A
// bundle's own slug counts as free for it.
func TestChangedBundleWithoutSlugGetsOne(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := embeddedWorld(t, db)
		w.Exec(`INSERT INTO agent_bundles (bundle_id, slug, name, branding, branding_hash) VALUES ('noslug00001', NULL, 'Old', '{"server_host":"h.example"}', 'h')`, nil)
		w.Exec(`INSERT INTO agent_bundles (bundle_id, slug, name, branding, branding_hash) VALUES ('noslug00002', NULL, 'Old', '{"server_host":"h.example"}', 'h')`, nil)
		for _, c := range []struct{ id, body, slug string }{
			{"noslug00001", `{"name":"New"}`, "new"},
			{"noslug00002", `{"name":"New","slug":""}`, "new-2"},
			{"noslug00001", `{"slug":"!!"}`, "new"},
		} {
			got := w.Do(replay.Request{Role: "admin", Method: "PUT", Path: "/api/generator/bundles/" + c.id, Body: replay.Text(c.body)})
			if slug, _ := bundleSlug(t, got); slug != c.slug {
				t.Errorf("%s %s: %d %s, want the slug %s", c.id, c.body, got.Status, got.Body, c.slug)
			}
		}
		if rows := w.Rows("SELECT bundle_id, name, slug FROM agent_bundles ORDER BY bundle_id", nil); rows != `[{"bundle_id":"noslug00001","name":"New","slug":"new"},{"bundle_id":"noslug00002","name":"New","slug":"new-2"}]` {
			t.Errorf("bundles: %s", rows)
		}
	})
}

// TestUpdateBundleWithNullProfile starts a change that brings no profile
// from the default profile when the stored one is JSON but no object, as
// for stored text that is no JSON, so the server's host is asked for
// (BUGS GN3: a stored null answered 500). With a profile the change goes
// through.
func TestUpdateBundleWithNullProfile(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := embeddedWorld(t, db)
		const hostRequired = `{"success":false,"error":"Validation failed","errors":["server_host_required"],"details":["server_host_required"]}`
		for i, stored := range []string{"null", "[]", "5", `"text"`, "no json"} {
			id := "nullbr0000" + strconv.Itoa(i)
			w.Exec(`INSERT INTO agent_bundles (bundle_id, slug, name, branding, branding_hash) VALUES (?, ?, 'Null', ?, '')`, []any{id, "null-" + strconv.Itoa(i), stored})
			if got := w.Do(replay.Request{Role: "admin", Method: "PUT", Path: "/api/generator/bundles/" + id, Body: replay.Text(`{"name":"Null changed"}`)}); got.Status != 400 || got.Body != hostRequired {
				t.Errorf("stored %s: %d %s", stored, got.Status, got.Body)
			}
		}
		got := w.Do(replay.Request{Role: "admin", Method: "PUT", Path: "/api/generator/bundles/nullbr00000",
			Body: replay.Text(`{"name":"Null changed","branding":{"server_host":"h.example"}}`)})
		if slug, _ := bundleSlug(t, got); slug != "null-0" {
			t.Errorf("with a profile: %d %s", got.Status, got.Body)
		}
	})
}

// TestUpdateAnswersAQueueFailure answers a changed profile whose builds
// cannot be queued with the queue's error, as a new bundle is answered;
// the change itself is saved (BUGS GN4: the answer said success).
func TestUpdateAnswersAQueueFailure(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := embeddedWorld(t, db)
		created := w.Do(replay.Request{Role: "admin", Method: "POST", Path: "/api/generator/bundles",
			Body: replay.Text(`{"name":"Acme","slug":"acme","branding":{"server_host":"h.example"}}`)})
		slug, id := bundleSlug(t, created)
		if slug != "acme" {
			t.Fatalf("create: %d %s", created.Status, created.Body)
		}
		w.Exec("DROP TABLE agent_bundle_builds", nil)
		got := w.Do(replay.Request{Role: "admin", Method: "PUT", Path: "/api/generator/bundles/" + id,
			Body: replay.Text(`{"name":"Acme two","branding":{"server_host":"other.example"}}`)})
		if got.Status != http.StatusServiceUnavailable || !strings.HasPrefix(got.Body, `{"success":false,"error":`) {
			t.Errorf("queue failed: %d %s", got.Status, got.Body)
		}
		if rows := w.Rows("SELECT name FROM agent_bundles WHERE slug = 'acme'", nil); rows != `[{"name":"Acme two"}]` {
			t.Errorf("change not saved: %s", rows)
		}
	})
}
