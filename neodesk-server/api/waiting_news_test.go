package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// A computer that waits for approval asks again every few seconds. The server
// events and the console hear of it when it starts to wait, when its name,
// platform or address changes, and when it asks again after its request was
// gone (#1431).
func TestWaitingComputerIsAnnouncedOnce(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	cfg := config.DefaultConfig()
	cfg.EnrollmentMode = config.EnrollmentModeManaged
	srv := New(cfg, database, peer.NewMap(), nil, "test")
	bus := events.NewBus()
	srv.SetEventBus(bus)
	srv.auditLog = audit.NewLogger("")
	sub := bus.Subscribe(events.EventEnrollmentPending)
	defer bus.Unsubscribe(sub)

	const id = "WAITNEWS1"
	ask := func(change map[string]any, addr string, status int) {
		t.Helper()
		body := map[string]any{"device_id": id, "uuid": "machine-1", "hostname": "office-pc", "platform": "linux", "version": "1.8.0"}
		for k, v := range change {
			body[k] = v
		}
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/devices/register", bytes.NewReader(raw))
		req.RemoteAddr = addr + ":40000"
		rec := httptest.NewRecorder()
		srv.handleDeviceRegister(rec, req)
		if rec.Code != status {
			t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body)
		}
	}
	entries := 0
	news := func(what string, want int) {
		t.Helper()
		n := 0
		for len(sub.Ch) > 0 {
			<-sub.Ch
			n++
		}
		written := 0
		for _, e := range srv.auditLog.Recent(100) {
			if e.Action == "device_pending" {
				written++
			}
		}
		if n != want || written-entries != want {
			t.Errorf("%s: %d events and %d entries, want %d", what, n, written-entries, want)
		}
		entries = written
	}
	stored := func() (info pendingEnrollmentMeta) {
		raw, _ := database.GetConfig(pendingDevicePrefix + id)
		_ = json.Unmarshal([]byte(raw), &info)
		return info
	}

	for range 5 {
		ask(nil, "198.51.100.1", http.StatusAccepted)
	}
	news("five requests of one computer", 1)
	ask(map[string]any{"version": "1.8.1"}, "198.51.100.1", http.StatusAccepted)
	news("nothing shown changed", 0)

	for range 3 {
		ask(nil, "198.51.100.2", http.StatusAccepted)
	}
	news("another address", 1)
	for range 3 {
		ask(map[string]any{"hostname": "front-desk"}, "198.51.100.2", http.StatusAccepted)
	}
	news("another name", 1)
	if got := stored(); got.IP != "198.51.100.2" || got.Hostname != "front-desk" {
		t.Errorf("the request shows %q at %q", got.Hostname, got.IP)
	}

	// Without the uuid of the request nobody changes what is shown
	ask(map[string]any{"uuid": "", "hostname": "stranger"}, "203.0.113.9", http.StatusAccepted)
	ask(map[string]any{"uuid": "machine-2", "hostname": "stranger"}, "203.0.113.9", http.StatusConflict)
	news("a request without its uuid", 0)
	if got := stored(); got.IP != "198.51.100.2" || got.Hostname != "front-desk" {
		t.Errorf("a stranger changed the request to %q at %q", got.Hostname, got.IP)
	}

	if err := database.DeleteConfig(pendingDevicePrefix + id); err != nil {
		t.Fatal(err)
	}
	ask(nil, "198.51.100.1", http.StatusAccepted)
	ask(nil, "198.51.100.1", http.StatusAccepted)
	news("back after its request was gone", 1)
}
