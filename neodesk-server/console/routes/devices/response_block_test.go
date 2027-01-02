package devices_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// The console's own agent tools and the telemetry tools that read files
// refuse a device whose new sessions are blocked; viewing services and
// ending a process stay open. On SQLite and PostgreSQL.
func TestBlockedDeviceRefusesTheConsolesTools(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w, gdb := signinWorld(t, sdb, nil)
		admin := w.As("admin")
		if err := gdb.Response().SaveResponseState(&db.ResponseState{DeviceID: "SIGNC1", Revision: 1, Blocked: true}, 0); err != nil {
			t.Fatal(err)
		}
		for _, call := range []struct{ path, body string }{
			{"/api/devices/SIGNC1/screenshot", "{}"},
			{"/api/devices/SIGNC1/telemetry/command", `{"command":"files.browse","args":{"path":"/"}}`},
		} {
			if got := admin.Do(http.MethodPost, call.path, call.body); got.Status != http.StatusConflict || !strings.Contains(got.Body, "sessions_blocked") {
				t.Fatalf("%s to a blocked device: %d %s", call.path, got.Status, got.Body)
			}
		}
		if got := admin.Do(http.MethodPost, "/api/devices/SIGNC1/telemetry/command", `{"command":"process.terminate","args":{"pid":4}}`); got.Status != http.StatusAccepted {
			t.Fatalf("ending a process, a repair, on a blocked device: %d %s", got.Status, got.Body)
		}
	})
}

// When the block can't be read, the console's tool check refuses with a
// server error instead of letting the tool through.
func TestConsoleToolCheckFailsClosed(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w, _ := signinWorld(t, sdb, nil)
		admin := w.As("admin")
		if _, err := sdb.Exec(context.Background(), `DROP TABLE device_response_state`); err != nil {
			t.Fatal(err)
		}
		for _, call := range []struct{ path, body string }{
			{"/api/devices/SIGNC1/screenshot", "{}"},
			{"/api/devices/SIGNC1/telemetry/command", `{"command":"files.read","args":{"path":"/etc/hosts"}}`},
		} {
			if got := admin.Do(http.MethodPost, call.path, call.body); got.Status != http.StatusInternalServerError || !strings.Contains(got.Body, "response_state_unavailable") {
				t.Fatalf("%s with an unreadable block: %d %s", call.path, got.Status, got.Body)
			}
		}
	})
}
