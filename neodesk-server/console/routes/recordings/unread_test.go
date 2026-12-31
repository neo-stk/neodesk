package recordings_test

import (
	"context"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestTheViewerWaitsWhenTheServerCantTell: while the server can't read the
// device, its organizations, its groups or its policy, an account and a guest link get 503
// for the rule and for a new recording, never 404 or the weaker rule that is
// left without them: the viewer would start the session unrecorded.
func TestTheViewerWaitsWhenTheServerCantTell(t *testing.T) {
	storetest.EachMigrated(t, viewerWaits)
}

func viewerWaits(t *testing.T, db *store.DB) {
	api := routetest.NewAPI()
	broken := ""
	api.Fallback = func(c routetest.Call) routetest.Reply {
		switch {
		case broken != "" && c.Target == broken:
			return routetest.Reply{Status: 500, Body: `{"error":"internal"}`}
		case strings.HasPrefix(c.Target, "/api/guest/access-links/validate"):
			return routetest.Reply{Status: 200, Body: `{"id":"link-1","valid":true,"peer_ids":["PC1"],"created_by":"e2e_operator","created_by_id":5}`}
		case c.Target == "/api/peers/PC1/policy":
			return routetest.Reply{Status: 200, Body: `{}`}
		case strings.HasPrefix(c.Target, "/api/peers/PC1"):
			return routetest.Reply{Status: 200, Body: `{"id":"PC1","hostname":"pc-one"}`}
		case strings.HasPrefix(c.Target, "/api/peers?"):
			return routetest.Reply{Status: 200, Body: `{"peers":[]}`}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	w := routetest.New(t, routetest.Options{
		DB:     db,
		API:    api,
		Config: func(cfg *config.Config) { cfg.LangDir = langDir },
	})
	if got := w.As("super_admin").Do("PUT", "/api/recordings/rules", `{"scope":"server","mode":"always"}`); got.Status != 200 {
		t.Fatalf("rule: %d %s", got.Status, got.Body)
	}
	exec := func(query string) {
		t.Helper()
		if query == "" {
			return
		}
		if _, err := w.DB.Exec(context.Background(), query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE IF NOT EXISTS org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`)
	admin, guest := w.As("super_admin"), w.SignedOut()
	ask := func() map[string]routetest.Answer {
		body := `{"device_id":"PC1","kind":"screen"}`
		return map[string]routetest.Answer{
			"the rule":              admin.Do("GET", "/api/recordings/rule?device_id=PC1", ""),
			"a new recording":       admin.Do("POST", "/api/recordings", body),
			"a guest's rule":        guest.Do("GET", "/api/recordings/guest/rule?device_id=PC1&guest=tok", ""),
			"a guest's new session": guest.Do("POST", "/api/recordings/guest?guest=tok", body),
		}
	}
	for _, c := range []struct{ name, api, stop, restart string }{
		{"the device", "/api/peers/PC1", "", ""},
		{"its policy", "/api/peers/PC1/policy", "", ""},
		{"its organizations", "", `ALTER TABLE org_devices RENAME COLUMN org_id TO away`, `ALTER TABLE org_devices RENAME COLUMN away TO org_id`},
		{"its groups", "", `ALTER TABLE device_group_members RENAME COLUMN peer_id TO away`, `ALTER TABLE device_group_members RENAME COLUMN away TO peer_id`},
	} {
		t.Run(c.name, func(t *testing.T) {
			broken = c.api
			exec(c.stop)
			for what, got := range ask() {
				if got.Status != 503 || !strings.Contains(got.Body, `"recording_rule_unread"`) || strings.Contains(got.Body, `"mode"`) || got.Header.Get("Retry-After") == "" {
					t.Errorf("%s: %d %s", what, got.Status, got.Body)
				}
			}
			broken = ""
			exec(c.restart)
			for what, got := range ask() {
				if got.Status != 200 {
					t.Errorf("%s after that: %d %s", what, got.Status, got.Body)
				}
			}
		})
	}
	// A device nobody has is no failure
	if got := admin.Do("GET", "/api/recordings/rule?device_id=PC9", ""); got.Status != 404 || !strings.Contains(got.Body, "recording_device_not_found") {
		t.Errorf("a device that doesn't exist: %d %s", got.Status, got.Body)
	}
}
