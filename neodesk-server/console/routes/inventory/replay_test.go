package inventory_test

import (
	"context"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestNodeAnswers replays what the Node console's two read routes
// answered with its real database adapter, on SQLite and on PostgreSQL
// (testdata/node_sqlite.json, testdata/node_postgres.json): both routes
// for every role, more than 1,200 reports in which every member the list
// reads holds a value of every JSON type, disks with sizes in every unit
// and of every type, the paging parameters in every form, telemetry with
// what each database can hold in a number column, reports the list
// cannot read, and the list without any report.
//
// Two kinds of answers are not compared byte for byte:
//
//   - Where the recording's stand-in for the rest of the console answered
//     (no route for the address, a path that is no UTF-8), only the
//     status is compared: the console has its own answers for those.
//   - An address with two slashes in a row is no address of the Go
//     console's route table. Express took one of them for the end of the
//     mount, so /api/inventory//PC-1 was the device PC-1.
//
// The steps the bug fixes change are listed in readFixes, or checked by
// unreadableListed and listedByType (fixes_test.go).
func TestNodeAnswers(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorld(t, db, nil)
		elsewhere, slashes := 0, 0
		listed, done := unreadableListed(db)
		defer done(t)
		changed := map[string]int{}
		typed := listedByType(changed)
		defer readFixes.Unused(t, db)
		w.Run(replay.Load(t, db, "node"), readFixes.Check(w, func(t *testing.T, step replay.Step, got replay.Answer) bool {
			switch {
			case listed(t, step, got), typed(t, step, got):
				return true
			case strings.Contains(step.Path, "//"):
				slashes++
				if got.Status != 404 {
					t.Errorf("%s: status %d, want 404", step.Name, got.Status)
				}
				return true
			case step.Answer == `{"oracle":"no route"}` || step.Answer == `{"success":false,"error":"Internal Server Error"}`:
				elsewhere++
				if got.Status != step.Status {
					t.Errorf("%s: status %d, want %d", step.Name, got.Status, step.Status)
				}
				return true
			}
			return false
		}))
		if elsewhere != 2 || slashes != 1 {
			t.Errorf("%d answers were compared by status only and %d had two slashes, want 2 and 1", elsewhere, slashes)
		}
		if len(changed) < 5 {
			t.Errorf("only %d list steps had entries the typed reading changes", len(changed))
		}
	})
}

// The console has the group's routes at /api/nd and at /api/inventory. The
// device routes ask for a device token at both mounts, a session does not
// stand for one; the read routes step aside at /api/nd, where nothing else
// of this console answers those addresses.
func TestTheRoutesAtBothMounts(t *testing.T) {
	w := replay.NewWorld(t, storetest.Migrated(t), nil)

	body := replay.Text(`{"device_id":"D1","hardware":{}}`)
	refused := `{"error":"Bearer access token required"}`
	for _, req := range []replay.Request{
		{Role: "admin", Method: "POST", Path: "/api/inventory/inventory", Body: body},
		{Role: "admin", Method: "POST", Path: "/api/inventory/telemetry", Body: body},
		{Role: "admin", Path: "/api/inventory/inventory/D1"},
		{Role: "admin", Method: "POST", Path: "/api/nd/inventory", Body: body},
		{Role: "admin", Method: "POST", Path: "/api/nd/telemetry", Body: body},
		{Role: "admin", Path: "/api/nd/inventory/D1"},
		{Method: "POST", Path: "/api/nd/inventory", Body: body},
		{Path: "/API/ND/Inventory/D1/"},
	} {
		if got := w.Do(req); got.Status != 401 || got.Body != refused {
			t.Errorf("%s %s as %q: %d %s, want 401 %s", req.Method, req.Path, req.Role, got.Status, got.Body, refused)
		}
	}
	for _, path := range []string{"/api/nd", "/api/nd/D1", "/api/nd/inventory"} {
		if got := w.Do(replay.Request{Role: "admin", Path: path}); got.Status != 404 || got.Body != `{"success":false,"error":"Not Found"}` {
			t.Errorf("GET %s as admin: %d %s, want the console's 404", path, got.Status, got.Body)
		}
	}
}

// Both routes ask for a session. The list (Inventory, a monitoring page)
// asks metrics.view, one device's report (the device panel) device.view:
// a role without the permission is refused by its name, also before the
// paging parameters are looked at. Technicians and guest issuers have no
// metrics.view and get the device panel's report only.
func TestPermissions(t *testing.T) {
	w := replay.NewWorldWithRoles(t, storetest.Migrated(t), nil, replay.RoleOverrides{"viewer": {"device.view": false}})
	for path, permission := range map[string]string{"/api/inventory": "metrics.view", "/api/inventory?page=x": "metrics.view", "/api/inventory/D1": "device.view"} {
		for _, role := range []string{"operator", "guest_issuer", "viewer"} {
			if role == "viewer" && permission == "metrics.view" {
				// A viewer without device.view: the devices section's guard, below
				continue
			}
			got := w.Do(replay.Request{Role: role, Path: path})
			if role != "viewer" && permission == "device.view" {
				if got.Status != 404 {
					t.Errorf("GET %s as %s: %d %s, want 404", path, role, got.Status, got.Body)
				}
				continue
			}
			if want := `{"success":false,"error":"Permission denied: ` + permission + `"}`; got.Status != 403 || got.Body != want {
				t.Errorf("GET %s as %s: %d %s, want 403 %s", path, role, got.Status, got.Body, want)
			}
		}
		got := w.Do(replay.Request{Path: path})
		if want := `{"success":false,"error":"Unauthorized. Please log in.","code":"session_required"}`; got.Status != 401 || got.Body != want {
			t.Errorf("GET %s signed out: %d %s, want 401 %s", path, got.Status, got.Body, want)
		}
	}
	// The list is a page of the devices section: without device.view the
	// section's guard refuses it first
	for _, path := range []string{"/api/inventory", "/api/inventory?page=x"} {
		if got := w.Do(replay.Request{Role: "viewer", Path: path}); got.Status != 403 || got.Body != `{"success":false,"error":"Panel access denied: devices","code":"panel_access_denied"}` {
			t.Errorf("GET %s as a viewer without device.view: %d %s, want the devices section's 403", path, got.Status, got.Body)
		}
	}
	for path, status := range map[string]int{"/api/inventory": 200, "/api/inventory?page=x": 400} {
		for _, role := range []string{"global_admin", "server_admin"} {
			if got := w.Do(replay.Request{Role: role, Path: path}); got.Status != status {
				t.Errorf("GET %s as %s: %d %s, want %d", path, role, got.Status, got.Body, status)
			}
		}
	}
}

// A query that fails is a 500 with the group's error, on the list and on
// one report; so is the telemetry of a device without a report.
func TestFailures(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		w := replay.NewWorld(t, db, nil)
		want := `{"error":"Internal server error"}`
		if _, err := db.Exec(ctx, "DROP TABLE device_telemetry"); err != nil {
			t.Fatal(err)
		}
		if got := w.Do(replay.Request{Role: "admin", Path: "/api/inventory"}); got.Status != 200 {
			t.Errorf("the list without the telemetry table: %d %s, want 200: the list reads no telemetry", got.Status, got.Body)
		}
		if got := w.Do(replay.Request{Role: "admin", Path: "/api/inventory/unknown"}); got.Status != 500 || got.Body != want {
			t.Errorf("a report without the telemetry table: %d %s, want 500 %s", got.Status, got.Body, want)
		}
		if _, err := db.Exec(ctx, "DROP TABLE device_inventory"); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/api/inventory", "/api/inventory/D1"} {
			if got := w.Do(replay.Request{Role: "admin", Path: path}); got.Status != 500 || got.Body != want {
				t.Errorf("GET %s without the inventory table: %d %s, want 500 %s", path, got.Status, got.Body, want)
			}
		}
		if got := w.Do(replay.Request{Role: "admin", Path: "/api/inventory?limit=0"}); got.Status != 400 {
			t.Errorf("bad paging without the inventory table: %d %s, want 400: the parameters are checked first", got.Status, got.Body)
		}
	})
}
