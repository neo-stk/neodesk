package console

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
)

// The update files of an imported Companion release are on the client API
// port, and under /client-api on the console's port, in proxy mode, where
// the port hands everything else to the server's API.
func TestUpdateFilesOnTheClientAPIPort(t *testing.T) {
	w := newWorld(t, setup{
		listener: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { rw.WriteHeader(599) }),
		configure: func(cfg *config.Config) {
			cfg.APIEnabled, cfg.ClientAPIProxy, cfg.APIHost = true, true, "127.0.0.1:1"
		},
	})
	dir := filepath.Join(w.s.Deps().CompanionUpdates.Releases().Root(), "companion-v0.0.15")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"manifest.json": "{}", "signed-manifest.json": `{"assets":[]}`, "manifest.sig": "sig"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		handler http.Handler
		path    string
	}{
		{w.s.net.clientAPI.Handler(), "/api/companion-update/generic/companion-v0.0.15/manifest.sig"},
		{w.s, ClientAPIPath + "/api/companion-update/generic/companion-v0.0.15/manifest.sig"},
	} {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		req.RemoteAddr = "203.0.113.7:40000"
		rec := httptest.NewRecorder()
		c.handler.ServeHTTP(rec, req)
		body, _ := io.ReadAll(rec.Body)
		if rec.Code != 200 || string(body) != "sig" {
			t.Errorf("%s: %d %q", c.path, rec.Code, body)
		}
	}
}

// The automatic import of Companion releases is a job of the console
// unless NEODESK_COMPANION_AUTO_IMPORT turns it off, as the test instances
// do: they must not import a real release from GitHub while the suites run.
func TestAutomaticImportCanBeTurnedOff(t *testing.T) {
	for _, value := range []string{"", "on", "1"} {
		w := newWorld(t, setup{env: map[string]string{"NEODESK_COMPANION_AUTO_IMPORT": value}})
		if !slices.Contains(w.s.Jobs().Names(), "companion release import") {
			t.Errorf("NEODESK_COMPANION_AUTO_IMPORT=%q: no automatic import, jobs = %q", value, w.s.Jobs().Names())
		}
	}
	for _, value := range []string{"off", "0", "no", "FALSE"} {
		w := newWorld(t, setup{env: map[string]string{"NEODESK_COMPANION_AUTO_IMPORT": value}})
		names := w.s.Jobs().Names()
		if slices.Contains(names, "companion release import") {
			t.Errorf("NEODESK_COMPANION_AUTO_IMPORT=%q: the automatic import runs, jobs = %q", value, names)
		}
		// The versions installed Companions report are still kept
		if !slices.Contains(names, "companion versions") {
			t.Errorf("NEODESK_COMPANION_AUTO_IMPORT=%q: jobs = %q", value, names)
		}
	}
}

func TestCompanionRolloutRequiresAnAdmin(t *testing.T) {
	w := newWorld(t, setup{})
	const path = "/api/companion-releases/rollout"
	const body = `{"action":"rollback","group":"production","tag":"companion-v0.0.14","expected_tag":"companion-v0.0.15"}`
	for _, tc := range []struct {
		role     string
		get, put int
	}{
		{"", 401, 401},
		{"operator", 403, 403},
		{"admin", 200, 409},
	} {
		a := w.agent()
		if tc.role != "" {
			a.signIn(tc.role)
		}
		if res := a.get(path); res.status != tc.get {
			t.Errorf("%q GET: %d %s", tc.role, res.status, res.body)
		}
		res := a.do(http.MethodPut, path, body, "Content-Type", "application/json", "X-CSRF-Token", a.csrf())
		if res.status != tc.put {
			t.Errorf("%q PUT: %d %s", tc.role, res.status, res.body)
		}
	}
}
