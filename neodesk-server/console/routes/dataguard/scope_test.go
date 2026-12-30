package dataguard_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestDataGuardKeepsToTheDeviceScope: an account with a device scope gets
// the events, counts and policies of its devices, at both mounts. One that
// sees every device gets them all.
func TestDataGuardKeepsToTheDeviceScope(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI()
		api.On("GET /api/peers?include_deleted=true", 200, `[{"id":"D1"},{"id":"D2"}]`)
		api.On("GET /api/peers", 200, `[{"id":"D1"},{"id":"D2"}]`)
		api.On("GET /api/dlp-reports", 200, `{"devices":[{"device_id":"D1","types":[]},{"device_id":"D2","types":[]}]}`)
		w := routetest.New(t, routetest.Options{DB: db, API: api, Config: func(cfg *config.Config) { cfg.DeviceScopeDefault = "restricted" }})
		for _, q := range []string{
			`INSERT INTO dlp_policies (id, name, scope) VALUES (3, 'both', 'D1, D2'), (4, 'theirs', 'D2'), (5, 'all', '')`,
			`INSERT INTO dlp_events (device_id, event_source, action, policy_id) VALUES ('D1', 'usb', 'block', 3), ('D2', 'usb', 'log', 3), ('D2', 'file', 'log', 4)`,
			`INSERT INTO user_peer_grants (user_id, peer_id) SELECT id, 'D1' FROM users WHERE username = 'e2e_viewer'`,
		} {
			if _, err := db.Exec(context.Background(), q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		for role, theirs := range map[string]bool{"viewer": false, "admin": true} {
			got := w.As(role).Do(http.MethodGet, "/api/dataguard/reports", "")
			if got.Status != 200 || !strings.Contains(got.Body, `"D1"`) || strings.Contains(got.Body, `"D2"`) != theirs {
				t.Errorf("the reports as %s: %d %s", role, got.Status, got.Body)
			}
		}
		for _, mount := range []string{"/api/dataguard", "/api/nd"} {
			for _, c := range []struct {
				role, path string
				status     int
				has, not   string
			}{
				{"viewer", "/events", 200, `"D1"`, `"D2"`},
				{"viewer", "/events?device_id=D2", 200, `[]`, `"D2"`},
				{"viewer", "/stats", 200, `{"total":1,"blocked":1,"logged":0,"usb_events":1,"file_events":0,"by_policy":{"3":1}}`, `"4"`},
				{"viewer", "/policies", 200, `"scope":"D1"`, `D2`},
				{"viewer", "/policies/3", 200, `"scope":"D1"`, `D2`},
				{"viewer", "/policies/4", 404, "", "theirs"},
				{"admin", "/events", 200, `"D2"`, "\x00"},
				{"admin", "/stats", 200, `"total":3`, "\x00"},
				{"admin", "/policies", 200, `"scope":"D1, D2"`, "\x00"},
			} {
				got := w.As(c.role).Do(http.MethodGet, mount+c.path, "")
				if got.Status != c.status || !strings.Contains(got.Body, c.has) || strings.Contains(got.Body, c.not) {
					t.Errorf("%s%s as %s: %d %s", mount, c.path, c.role, got.Status, got.Body)
				}
			}
			if got := w.As("viewer").Do(http.MethodGet, mount+"/policies", ""); strings.Contains(got.Body, "theirs") || !strings.Contains(got.Body, `"all"`) {
				t.Errorf("the viewer's policies: %s", got.Body)
			}
		}
	})
}
