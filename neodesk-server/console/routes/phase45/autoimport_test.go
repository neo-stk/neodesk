package phase45

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The Companion releases page reads the automatic import's state and
// pauses or resumes it; each switch is in the audit log.
func TestAutoImportPauseAndResume(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		data := t.TempDir()
		h := &handlers{
			d:        &kit.Deps{Audit: auditlog.New(db), Store: db},
			releases: companionreleases.New(companionreleases.Options{DataDir: data}),
		}
		read := func() map[string]any {
			rec := httptest.NewRecorder()
			h.autoImport(rec, httptest.NewRequest(http.MethodGet, "/api/companion-releases/auto-import", nil))
			var answer map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != 200 {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
			return answer
		}
		put := func(body string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPut, "/api/companion-releases/auto-import", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			middleware.RouteJSON(middleware.BodyOptions{Limit: 4096})(http.HandlerFunc(h.setAutoImport)).ServeHTTP(rec, req)
			return rec
		}
		first := read()
		if first["paused"] != false || first["interval_hours"] != float64(6) || first["offered"] != nil {
			t.Fatalf("first state: %v", first)
		}
		if rec := put(`{"paused":"yes"}`); rec.Code != http.StatusBadRequest {
			t.Errorf("paused as text: %d %s", rec.Code, rec.Body.String())
		}
		if rec := put(`{"paused":true}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"paused":true`) {
			t.Fatalf("pause: %d %s", rec.Code, rec.Body.String())
		}
		if got := read(); got["paused"] != true {
			t.Errorf("after the pause: %v", got)
		}
		if !h.releases.AutoImport().Paused {
			t.Error("the pause is not stored")
		}
		if rec := put(`{"paused":false}`); rec.Code != 200 || read()["paused"] != false {
			t.Errorf("resume: %d %s", rec.Code, rec.Body.String())
		}
		rows, err := db.Query(context.Background(), "SELECT action FROM audit_log ORDER BY id")
		if err != nil {
			t.Fatal(err)
		}
		var actions []string
		for rows.Next() {
			var a string
			_ = rows.Scan(&a)
			actions = append(actions, a)
		}
		rows.Close()
		if strings.Join(actions, ",") != "companion_auto_import_paused,companion_auto_import_resumed" {
			t.Errorf("audit: %v", actions)
		}

		// How many releases stay is chosen on its own or with the pause
		if first["keep_releases"] != float64(3) {
			t.Errorf("releases that stay by default: %v", first["keep_releases"])
		}
		for _, body := range []string{`{}`, `{"keep_releases":-1}`, `{"keep_releases":1.5}`, `{"keep_releases":"3"}`, `{"keep_releases":1001}`, `{"paused":"no","keep_releases":2}`} {
			if rec := put(body); rec.Code != http.StatusBadRequest {
				t.Errorf("%s: %d %s", body, rec.Code, rec.Body.String())
			}
		}
		if got := read(); got["keep_releases"] != float64(3) || got["paused"] != false {
			t.Errorf("after the refused ones: %v", got)
		}
		if rec := put(`{"keep_releases":0}`); rec.Code != 200 || read()["keep_releases"] != float64(0) {
			t.Errorf("all: %d %s", rec.Code, rec.Body.String())
		}
		if rec := put(`{"paused":true,"keep_releases":5}`); rec.Code != 200 || read()["keep_releases"] != float64(5) || read()["paused"] != true {
			t.Errorf("both: %d %s", rec.Code, rec.Body.String())
		}

		// The release Companions get is the newest one with its signed manifest
		dir := filepath.Join(h.releases.Root(), "companion-v0.0.15")
		for name, body := range map[string]string{"manifest.json": "{}", "signed-manifest.json": "{}", "manifest.sig": "s"} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got := read(); got["offered"] != "companion-v0.0.15" {
			t.Errorf("offered: %v", got["offered"])
		}
	})
}

// With NEODESK_COMPANION_AUTO_IMPORT=off the answer says the automatic
// import doesn't run here, so the page doesn't promise a look every few
// hours.
func TestAutoImportOffByEnvironment(t *testing.T) {
	for value, on := range map[string]bool{"": true, "on": true, "off": false, "0": false} {
		getenv := func(name string) string {
			if name == "NEODESK_COMPANION_AUTO_IMPORT" {
				return value
			}
			return ""
		}
		h := &handlers{
			d:        &kit.Deps{Config: &config.Config{Getenv: getenv}},
			releases: companionreleases.New(companionreleases.Options{DataDir: t.TempDir()}),
		}
		rec := httptest.NewRecorder()
		h.autoImport(rec, httptest.NewRequest(http.MethodGet, "/api/companion-releases/auto-import", nil))
		var answer map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
		if answer["off"] != !on {
			t.Errorf("NEODESK_COMPANION_AUTO_IMPORT=%q: off=%v", value, answer["off"])
		}
	}
}
