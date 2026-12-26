package automation_test

import (
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// knownDevices stands in for the API server: it knows the devices D1 to
// D9 and no other, and takes every fleet task, whose run waits for its
// device. The fleet itself is tested with the real API server in package
// console (commands_fleet_test.go).
var knownDevices = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	id, ok := strings.CutPrefix(r.URL.Path, "/api/peers/")
	if ok && r.Method == http.MethodGet && len(id) == 2 && id[0] == 'D' && id[1] >= '1' && id[1] <= '9' {
		_, _ = w.Write([]byte(`{"id":"` + id + `","hostname":"pc-` + id + `"}`))
		return
	}
	if r.URL.Path == "/api/fleet/tasks" && r.Method == http.MethodPost {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"success":true,"id":` + strconv.FormatInt(fleetTasks.Add(1), 10) + `}`))
		return
	}
	if task, ok := strings.CutPrefix(r.URL.Path, "/api/fleet/tasks/"); ok && r.Method == http.MethodGet {
		_, _ = w.Write([]byte(`{"success":true,"runs":[{"id":` + task + `,"batch":1,"status":"pending"}]}`))
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"Peer not found"}`))
})

// fleetTasks counts the fleet tasks knownDevices took.
var fleetTasks atomic.Int64

// newWorld is the console of the tests, with the devices of knownDevices.
func newWorld(t *testing.T, db *store.DB) *replay.World {
	t.Helper()
	return replay.NewWorldWithAPI(t, db, nil, nil, knownDevices)
}

// asAdmin sends requests as admin; a body of "" is none.
func asAdmin(w *replay.World) func(method, path, body string) replay.Answer {
	return func(method, path, body string) replay.Answer {
		req := replay.Request{Role: "admin", Method: method, Path: path}
		if body != "" {
			req.Body = replay.Text(body)
		}
		return w.Do(req)
	}
}

// A command goes to a device the API server knows, named by its id as
// text (BUGS AU8). Anything else is 400 and stores nothing, where the old
// route stored any value that is not empty: the number 7 waited for the
// device "7.0" on SQLite, which no agent asks for.
func TestACommandNeedsAKnownDevice(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		for device, want := range map[string]string{
			`7`: "Invalid device_id", `1.5`: "Invalid device_id", `true`: "Invalid device_id", `["D1"]`: "Invalid device_id", `[7]`: "Invalid device_id",
			`{"id":"D1"}`: "Invalid device_id", `{"toString":1}`: "Invalid device_id", `[["x"],{"toString":null}]`: "Invalid device_id",
			`"unknown"`: "Unknown device", `" D1 "`: "Unknown device", `"d1"`: "Unknown device", `"D10"`: "Unknown device", `"D1/../D2"`: "Unknown device",
			`""`: "device_id is required", `0`: "device_id is required", `null`: "device_id is required", `false`: "device_id is required",
		} {
			got := w.Do(replay.Request{Role: "admin", Method: "POST", Path: "/api/automation/commands", Body: replay.Text(`{"device_id":` + device + `,"payload":"whoami"}`)})
			if got.Status != 400 || got.Body != `{"error":"`+want+`"}` {
				t.Errorf("a command for %s: %d %s, want 400 %s", device, got.Status, got.Body, want)
			}
		}
		if got := w.Rows("SELECT id FROM remote_commands", nil) + w.Rows("SELECT action FROM audit_log", nil); got != "[][]" {
			t.Errorf("the refused commands left %s", got)
		}
		got := w.Do(replay.Request{Role: "admin", Method: "POST", Path: "/api/automation/commands", Body: replay.Text(`{"device_id":"D1","payload":"whoami"}`)})
		if got.Status != 201 {
			t.Fatalf("a command for D1: %d %s", got.Status, got.Body)
		}
		// The API server audits the command as the fleet task it is
		// (fleet_task_created); the console writes no entry of its own
		if got := w.Rows("SELECT device_id, fleet_task_id IS NOT NULL AS sent FROM remote_commands", nil) + w.Rows("SELECT action, details FROM audit_log", nil); got != `[{"device_id":"D1","sent":`+db.Pick("1", "true")+`}][]` {
			t.Errorf("after the command for D1: %s", got)
		}
	})
}

// When the API server fails, a command and a mute say so instead of
// "Unknown device" (400), which is only for a device it doesn't know.
func TestAFailingAPIServerIsNoUnknownDevice(t *testing.T) {
	db := storetest.Migrated(t)
	w := replay.NewWorldWithAPI(t, db, nil, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	w.Exec("INSERT INTO alert_rules (id, name, condition_type, condition_op, condition_value, created_by) VALUES (1, 'Disk', 'disk_usage', 'gt', 90, 'e2e_admin')", nil)
	for path, body := range map[string]string{
		"/api/automation/commands":     `{"device_id":"D1","payload":"whoami"}`,
		"/api/automation/rules/1/mute": `{"device_id":"D1"}`,
	} {
		got := w.Do(replay.Request{Role: "admin", Method: "POST", Path: path, Body: replay.Text(body)})
		if got.Status != http.StatusServiceUnavailable || got.Body != `{"error":"Go server unreachable"}` {
			t.Errorf("%s: %d %s, want 503", path, got.Status, got.Body)
		}
	}
}
