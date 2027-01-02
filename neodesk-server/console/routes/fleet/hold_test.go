package fleet_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/fleet"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// fleetAPI creates every task as task 42 for D1 and D2 and remembers the
// body it got; any targets resolve to D1 and D2. A task with hold_alerts
// that runs at once has its devices held, as the API server has the
// console do through fleet.OpenHold.
type fleetAPI struct {
	got  map[string]any
	hold func(name string)
}

func (a *fleetAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodPost && r.URL.Path == "/api/fleet/tasks" {
		raw, _ := io.ReadAll(r.Body)
		a.got = map[string]any{}
		_ = json.Unmarshal(raw, &a.got)
		switch a.got["type"] {
		case "update", "install", "restart", "script":
		default:
			// the API server keeps no hold for the other types
			delete(a.got, "hold_alerts")
		}
		if a.got["hold_alerts"] == true && a.hold != nil {
			name, _ := a.got["name"].(string)
			a.hold(name)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"success":true,"id":42,"devices":["D1","D2"],"queued":2,"skipped":[],"task":{"id":42}}`))
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/api/fleet/targets/resolve" {
		_, _ = w.Write([]byte(`{"success":true,"devices":["D1","D2"]}`))
		return
	}
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/fleet/tasks/") {
		// every task still waits for D1
		_, _ = w.Write([]byte(`{"success":true,"task":{"id":42},"runs":[{"device_id":"D1","status":"pending"},{"device_id":"D2","status":"success"}]}`))
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"not found"}`))
}

// A fleet task with "Hold alerts for these devices while the task runs"
// hands the option to the API server, which keeps it with the task (#618);
// a task that runs at once answers with the window that holds its
// devices until it ends. Other task types, and tasks without the option,
// open none.
func TestAFleetTaskCanHoldTheAlertsOfItsDevices(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := &fleetAPI{}
		w := replay.NewWorldWithAPI(t, db, nil, nil, api)
		api.hold = func(name string) {
			fleet.OpenHold(context.Background(), w.Server.Deps(), "42", name, "admin", []string{"D1", "D2"}, -1)
		}
		create := func(body string) replay.Answer {
			return w.Do(replay.Request{Role: "admin", Method: "POST", Path: "/api/panel/fleet/tasks", Body: replay.Text(body)})
		}
		got := create(`{"name":"Patch","type":"update","targets":"D1, D2","schedule_type":"immediate","hold_alerts":true}`)
		if got.Status != 201 || !strings.Contains(got.Body, `"maintenance_window":{`) {
			t.Fatalf("with the option: %d %s", got.Status, got.Body)
		}
		if api.got["hold_alerts"] != true {
			t.Errorf("the API server didn't get hold_alerts: %v", api.got)
		}
		rows := w.Rows("SELECT name, scope, source, fleet_task_id, end_ms, grace_min FROM maintenance_windows", nil)
		if !strings.Contains(rows, `"name":"Fleet task Patch"`) || !strings.Contains(rows, `"source":"fleet_task","fleet_task_id":"42","end_ms":0,"grace_min":15`) {
			t.Errorf("windows %s", rows)
		}
		for _, body := range []string{
			`{"name":"Copy","type":"file_deploy","targets":"D1","hold_alerts":true}`,
			`{"name":"Script","type":"script","targets":"D1"}`,
		} {
			if got := create(body); got.Status != 201 || strings.Contains(got.Body, "maintenance_window") {
				t.Errorf("%s: %d %s", body, got.Status, got.Body)
			}
		}
		if n := w.Rows("SELECT COUNT(*) AS n FROM maintenance_windows", nil); !strings.Contains(n, `"n":1`) {
			t.Errorf("windows after the others: %s", n)
		}

		// A task name near the limit of 120 characters still makes a window
		// name within it, so the window can be changed later. The task's
		// window has ended: its next run opens a new one.
		w.Exec("UPDATE maintenance_windows SET end_ms = start_ms + 1", nil)
		long := strings.Repeat("N", 115)
		got = create(`{"name":"` + long + `","type":"restart","targets":"D1","hold_alerts":true}`)
		if got.Status != 201 {
			t.Fatalf("a long name: %d %s", got.Status, got.Body)
		}
		var out struct {
			Window struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"maintenance_window"`
		}
		if err := json.Unmarshal([]byte(got.Body), &out); err != nil {
			t.Fatal(err)
		}
		if name := out.Window.Name; len([]rune(name)) > 120 || !strings.HasPrefix(name, "Fleet task NNN") || !strings.HasSuffix(name, "…") {
			t.Errorf("window name %q (%d characters), want at most 120 ending in …", name, len([]rune(name)))
		}
		if got := w.Do(replay.Request{Role: "admin", Method: "PATCH", Path: "/api/maintenance/windows/" + out.Window.ID, Body: replay.Text(`{"note":"checked"}`)}); got.Status != 200 {
			t.Errorf("a note on the window of the long name: %d %s", got.Status, got.Body)
		}
	})
}

// OpenHold opens one window per run of a task: a run while the task's
// window is still open adds its devices to that window, and a run after
// it ended opens a new one with the task's grace time (#618).
func TestEachRunOfAFleetTaskHoldsItsDevices(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorldWithAPI(t, db, nil, nil, &fleetAPI{})
		d := w.Server.Deps()
		ctx := context.Background()
		first := fleet.OpenHold(ctx, d, "7", "Nightly restart", "schedule:admin", []string{"D1", "D2"}, 30)
		if first == nil || first.GraceMin != 30 || first.Scope != "D1\nD2" || first.FleetTaskID != "7" {
			t.Fatalf("first run: %+v", first)
		}
		again := fleet.OpenHold(ctx, d, "7", "Nightly restart", "schedule:admin", []string{"D2", "D3"}, 30)
		if again == nil || again.ID != first.ID {
			t.Fatalf("a run while the window is open: %+v, want window %s", again, first.ID)
		}
		rows := w.Rows("SELECT scope, grace_min FROM maintenance_windows", nil)
		if !strings.Contains(rows, `"scope":"D1\nD2\nD3","grace_min":30`) || strings.Count(rows, "scope") != 1 {
			t.Errorf("windows after two runs: %s", rows)
		}
		w.Exec("UPDATE maintenance_windows SET end_ms = start_ms + 1", nil)
		next := fleet.OpenHold(ctx, d, "7", "Nightly restart", "schedule:admin", []string{"D1"}, -1)
		if next == nil || next.ID == first.ID || next.GraceMin != 15 {
			t.Fatalf("the next run after the window ended: %+v", next)
		}
		if n := w.Rows("SELECT COUNT(*) AS n FROM maintenance_windows WHERE fleet_task_id = '7'", nil); !strings.Contains(n, `"n":2`) {
			t.Errorf("windows of the task: %s", n)
		}
		if got := fleet.OpenHold(ctx, d, "8", "Nothing", "admin", nil, -1); got != nil {
			t.Errorf("a run without devices opened %+v", got)
		}
	})
}
