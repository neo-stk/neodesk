package settings_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	serverdb "github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/rolegrant"
)

// limitedLog is an API server with the devices SEEN and HIDDEN whose audit
// events go through the view the console passes along. down makes the list
// of devices fail.
type limitedLog struct {
	events *audit.Logger
	down   bool
	// reports is the view the apps' reports were last asked with
	reports *serverdb.AuditView
}

func (l *limitedLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	view, _ := serverdb.AuditViewFrom(r.Context())
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/api/peers" && l.down:
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, `{"error":"down"}`)
	case r.URL.Path == "/api/peers":
		fmt.Fprint(w, `{"peers":[{"id":"SEEN","hostname":"seen"},{"id":"HIDDEN","hostname":"hidden"}]}`)
	case r.URL.Path == "/api/audit/events":
		events, total, _ := l.events.PageFor(view, audit.Action(r.URL.Query().Get("action")), 50, 0)
		_ = json.NewEncoder(w).Encode(map[string]any{"events": events, "total": total, "limited": view != nil})
	case strings.HasPrefix(r.URL.Path, "/api/audit/"):
		l.reports = view
		fmt.Fprint(w, `{"data":[],"total":0}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":"not found"}`)
	}
}

// TestLimitedAccountReadsItsEntries: an account limited to some devices
// reads the entries about its devices and about itself on every way to the
// log, and nothing tells it how many others there are. One that sees every
// device reads all of them.
func TestLimitedAccountReadsItsEntries(t *testing.T) {
	rolegrant.Grant(t, "operator", "audit.view")
	rolegrant.Grant(t, "operator", "user.view")
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := &limitedLog{events: audit.NewLogger("")}
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		// HIDDEN and the deleted GONE are for the viewer alone
		exec(t, db, `INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-viewer', 'Viewer only', '', '', 'manual', '')`)
		exec(t, db, `INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 6 FROM device_groups WHERE guid = 'g-viewer'`)
		exec(t, db, `INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'HIDDEN' FROM device_groups WHERE guid = 'g-viewer'`)
		exec(t, db, `DELETE FROM audit_log`)
		log := w.Server.Deps().Audit
		about := func(device string) func(user, target int64, details string) {
			return func(user, target int64, details string) {
				t.Helper()
				ctx := auditlog.ForDevice(t.Context(), device)
				write := func() error { return log.Write(ctx, user, "test_action", details, "10.0.0.1") }
				if target != 0 {
					write = func() error { return log.WriteAbout(ctx, user, target, "test_action", details, "10.0.0.1") }
				}
				if err := write(); err != nil {
					t.Fatal(err)
				}
			}
		}
		about("SEEN")(1, 0, "yes: a device it sees")
		about("HIDDEN")(1, 0, "no: another device")
		about("GONE")(1, 0, "no: a deleted device")
		about("HIDDEN")(5, 0, "yes: its own action")
		about("")(1, 5, "yes: its own account")
		about("")(1, 6, "no: another account")
		about("")(1, 0, "no: device SEEN in the text only")
		api.events.Log(audit.ActionPeerBanned, "e2e_admin", "SEEN", map[string]string{"reason": "yes: a device it sees"})
		api.events.Log(audit.ActionPeerBanned, "e2e_admin", "HIDDEN", map[string]string{"reason": "no: another device"})
		api.events.Log(audit.ActionConfigChanged, "e2e_admin", "SEEN", map[string]string{"reason": "no: a setting"})
		api.events.Log(audit.ActionAuthLoginFailed, "10.0.0.1", "e2e_operator", map[string]string{"reason": "yes: its own sign-in"})
		api.events.Log(audit.ActionAuthLoginFailed, "10.0.0.1", "e2e_viewer", map[string]string{"reason": "no: another account"})

		operator, admin := w.As("operator"), w.As("admin")
		// Signing in writes to the log too
		exec(t, db, `DELETE FROM audit_log WHERE action <> 'test_action'`)

		ways := []struct {
			name, method, path, body string
			shown, all               int
		}{
			{"the log", "GET", "/api/settings/audit", "", 3, 7},
			{"search", "GET", "/api/settings/audit/search", "", 3, 7},
			{"search by text", "GET", "/api/settings/audit/search?q=device", "", 1, 4},
			{"search by account", "GET", "/api/settings/audit/search?q=e2e_admin", "", 2, 6},
			{"export", "GET", "/api/settings/audit/export", "", 3, 7},
			{"an account's activity", "GET", "/api/users/1/activity", "", 2, 6},
			{"security report", "POST", "/api/reports/generate", `{"type":"security"}`, 3, 7},
			{"security report as CSV", "POST", "/api/reports/generate/csv", `{"type":"security","section":"recent_audit"}`, 3, 7},
			{"server events", "GET", "/api/panel/security-audit/events", "", 2, 5},
			{"dashboard", "GET", "/api/dashboard/activity", "", 2, 5},
		}
		for _, way := range ways {
			got := operator.Do(way.method, way.path, way.body)
			if yes := strings.Count(got.Body, "yes: "); got.Status != http.StatusOK || yes != way.shown || strings.Contains(got.Body, "no: ") {
				t.Errorf("%s, limited: %d, want the %d entries of the account: %s", way.name, got.Status, way.shown, got.Body)
			}
			got = admin.Do(way.method, way.path, way.body)
			if n := strings.Count(got.Body, "yes: ") + strings.Count(got.Body, "no: "); got.Status != http.StatusOK || n != way.all {
				t.Errorf("%s, unlimited: %d with %d entries, want %d: %s", way.name, got.Status, n, way.all, got.Body)
			}
		}

		// Counts and numbers are those of its own entries. What was read
		// above is in the log too
		exec(t, db, `DELETE FROM audit_log WHERE action <> 'test_action'`)
		var page struct {
			Data struct {
				Entries []struct{ ID json.Number }
				Total   int
				All     int
				Limited bool
			}
		}
		if err := json.Unmarshal([]byte(operator.Do("GET", "/api/settings/audit/search?limit=2&offset=1", "").Body), &page); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, e := range page.Data.Entries {
			ids = append(ids, e.ID.String())
		}
		if d := page.Data; d.Total != 3 || d.All != 3 || !d.Limited || !slices.Equal(ids, []string{"2", "1"}) {
			t.Errorf("the second page: %+v, want 3 of 3 with the numbers 2 and 1", d)
		}
		if got := operator.Do("GET", "/api/panel/security-audit/events", "").Body; !strings.Contains(got, `"total":2`) {
			t.Errorf("server events: %s, want a total of 2", got)
		}
		if got := operator.Do("GET", "/api/panel/security-audit/overview", "").Body; !strings.Contains(got, `"failed_logins":1`) || !strings.Contains(got, `"config_changes":0`) {
			t.Errorf("security checks: %s, want what the account may read counted", got)
		}
		operator.Do("GET", "/api/audit/conn", "")
		if v := api.reports; v == nil || !slices.Equal(v.Devices, []string{"SEEN"}) || v.Account != "e2e_operator" {
			t.Errorf("the apps' reports were read with %+v", v)
		}
		admin.Do("GET", "/api/audit/conn", "")
		if api.reports != nil {
			t.Errorf("the apps' reports were read for an administrator with %+v", api.reports)
		}

		// When the devices can't be read there are no entries, and it says so
		api.down = true
		for _, way := range ways {
			if got := operator.Do(way.method, way.path, way.body); got.Status != http.StatusInternalServerError || strings.Contains(got.Body, "yes: ") {
				t.Errorf("%s without the devices: %d %s, want 500", way.name, got.Status, got.Body)
			}
		}
	})
}
