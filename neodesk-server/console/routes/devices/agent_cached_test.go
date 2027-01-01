package devices_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestCachedLiveViewAsksForANewOne: a NeoDesk client has no live agent
// connection, so its Live data views come from the last snapshot. A
// snapshot older than a minute is answered and a new collection is queued
// with it, so the view does not stay at what the device sent days ago; a
// fresh one is answered alone. Before, the old snapshot came back and
// nothing was asked for (L480).
func TestCachedLiveViewAsksForANewOne(t *testing.T) {
	for _, tc := range []struct {
		name   string
		age    time.Duration
		queued bool
	}{
		{"old snapshot", 24 * time.Hour, true},
		{"fresh snapshot", 10 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := storetest.Migrated(t)
			api := routetest.NewAPI()
			api.Fallback = func(c routetest.Call) routetest.Reply {
				switch {
				case c.Method == "GET" && c.Target == "/api/peers/A1001":
					return routetest.Reply{Status: 200, Body: `{"id":"A1001","hostname":"a","online":true}`}
				case c.Method == "GET" && strings.HasPrefix(c.Target, "/api/peers/A1001/telemetry"):
					// As old as that when the view asks: the set-up can take a while
					received := time.Now().UTC().Add(-tc.age)
					return routetest.Reply{Status: 200, Body: `{"snapshots":{"services":{"data":{"services":[{"name":"ALG"}]},` +
						`"collected_at":"` + received.Format(time.RFC3339) + `","received_at":"` + received.Format(time.DateTime) + `"}}}`}
				case c.Method == "POST" && c.Target == "/api/peers/A1001/telemetry/command":
					return routetest.Reply{Status: 200, Body: `{"status":"queued","id":7}`}
				}
				return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
			}
			w := routetest.New(t, routetest.Options{DB: db, API: api, Env: raisedLimits, Config: nodeLanguages})
			api.Calls()
			got := w.As("admin").Do("GET", "/api/devices/A1001/services", "")
			if got.Status != http.StatusOK || !strings.Contains(got.Body, `"cached":true`) || !strings.Contains(got.Body, `"name":"ALG"`) {
				t.Fatalf("services: %d %s, want 200 with the cached snapshot", got.Status, got.Body)
			}
			queued := false
			for _, call := range api.Calls() {
				if strings.HasPrefix(call, "POST /api/peers/A1001/telemetry/command") {
					queued = true
				}
			}
			if queued != tc.queued {
				t.Errorf("collection queued: %v, want %v (answer %s)", queued, tc.queued, got.Body)
			}
			if pending := strings.Contains(got.Body, `"pending":true`); pending != tc.queued {
				t.Errorf("answer says pending: %v, want %v (%s)", pending, tc.queued, got.Body)
			}
		})
	}
}

// TestFileReadAsksInBytes: the console's file read reaches a NeoDesk
// client as a files.read command whose offset and length name their unit.
func TestFileReadAsksInBytes(t *testing.T) {
	db := storetest.Migrated(t)
	api := routetest.NewAPI()
	api.Fallback = func(c routetest.Call) routetest.Reply {
		switch {
		case c.Method == "GET" && c.Target == "/api/peers/A1001":
			return routetest.Reply{Status: 200, Body: `{"id":"A1001","hostname":"a","online":true}`}
		case c.Method == "POST" && c.Target == "/api/peers/A1001/telemetry/command":
			return routetest.Reply{Status: 200, Body: `{"status":"queued","id":7}`}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	w := routetest.New(t, routetest.Options{DB: db, API: api, Env: raisedLimits, Config: nodeLanguages})
	api.Calls()
	got := w.As("admin").Do("POST", "/api/devices/A1001/files/read", `{"path":"/etc/hostname","offset":3,"length":10}`)
	if got.Status != http.StatusAccepted {
		t.Fatalf("read: %d %s, want 202", got.Status, got.Body)
	}
	var queued string
	for _, call := range api.Calls() {
		if strings.HasPrefix(call, "POST /api/peers/A1001/telemetry/command") {
			queued = call
		}
	}
	if !strings.Contains(queued, `"offset_bytes":3`) || !strings.Contains(queued, `"length_bytes":10`) ||
		strings.Contains(queued, `"offset":`) || strings.Contains(queued, `"length":`) {
		t.Errorf("queued %q, want args offset_bytes 3 and length_bytes 10", queued)
	}
}
