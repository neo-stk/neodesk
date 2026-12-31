package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// A computer that enrolls was just seen. One that an administrator approves
// wasn't: it may be off by now.
func TestOnlyAComputerThatAsksWasJustSeen(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		database := storetest.GoServer(t, sdb)
		cfg := config.DefaultConfig()
		cfg.EnrollmentMode = config.EnrollmentModeOpen
		srv := New(cfg, database, peer.NewMap(), nil, "test")
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/devices/register", srv.handleDeviceRegister)
		mux.HandleFunc("POST /api/enrollment/approve/{id}", srv.handleApproveDevice)
		seen := func(id, target, body string) time.Time {
			t.Helper()
			req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			p, err := database.GetPeer(id)
			if rec.Code != http.StatusOK || err != nil || p == nil {
				t.Fatalf("%s: %d %s; %v, %v", target, rec.Code, rec.Body, p, err)
			}
			return p.LastOnline.Time
		}

		at := seen("ASKS1", "/api/devices/register", `{"device_id":"ASKS1","uuid":"uuid-asks-1","hostname":"asks","platform":"linux","device_type":"desktop"}`)
		if age := time.Since(at); age < -2*time.Second || age > time.Minute {
			t.Errorf("a computer that enrolled was seen %q", at)
		}
		seedPendingEnrollment(t, database, "WAITS1")
		if at := seen("WAITS1", "/api/enrollment/approve/WAITS1", `{"sync_mode":"standard"}`); !at.IsZero() {
			t.Errorf("a computer that was approved was seen %q", at)
		}
	})
}

// A known computer that enrolls again from another address is noted once as
// back, and its old address is kept for a ban. A decision of an
// administrator about it changes neither.
func TestAKnownComputerThatEnrollsAgainIsNotedOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		database := storetest.GoServer(t, sdb)
		srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
		if err := database.SetConfig(db.ConfigAvailabilityHistoryEnabled, "true"); err != nil {
			t.Fatal(err)
		}
		if err := database.UpsertPeer(&db.Peer{ID: "AGAIN1", UUID: "uuid-again-1", IP: "203.0.113.121", Status: "OFFLINE"}); err != nil {
			t.Fatal(err)
		}
		enroll := func(decided bool, wantStatus string, wantEvents int) {
			t.Helper()
			if err := srv.createPeerFromEnrollment(&EnrollmentRequest{DeviceID: "AGAIN1", UUID: "uuid-again-1", decided: decided}, "198.51.100.7", false); err != nil {
				t.Fatal(err)
			}
			p, err := database.GetPeer("AGAIN1")
			if err != nil || p == nil || p.Status != wantStatus {
				t.Errorf("decided %v: %+v, %v, want %s", decided, p, err, wantStatus)
			}
			events, err := database.GetPeerAvailabilityEvents("AGAIN1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
			if err != nil || len(events) != wantEvents {
				t.Errorf("decided %v: %d events, %v, want %d", decided, len(events), err, wantEvents)
			}
		}
		enroll(true, "OFFLINE", 0)
		enroll(false, "ONLINE", 1)
		var kept string
		if err := sdb.QueryRow(t.Context(), `SELECT ip FROM device_response_addresses WHERE device_id = ?`, "AGAIN1").Scan(&kept); err != nil || kept != "203.0.113.121" {
			t.Errorf("the old address: %q, %v", kept, err)
		}
	})
}

// Rejecting and banning a waiting computer that isn't connected takes it
// offline, but doesn't make it look as if it was just seen, whether the
// server knew it before or not.
func TestABannedWaitingComputerKeepsItsLastContact(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		database := storetest.GoServer(t, sdb)
		srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/enrollment/reject/{id}", srv.handleRejectDevice)
		seen := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
		if err := database.UpsertPeer(&db.Peer{ID: "KNOWN1", UUID: "uuid-known-1", Status: "ONLINE", LastOnline: httpx.TimeOf(seen)}); err != nil {
			t.Fatal(err)
		}
		for id, want := range map[string]time.Time{"KNOWN1": seen, "UNKNOWN1": {}} {
			seedPendingEnrollment(t, database, id)
			req := httptest.NewRequest(http.MethodPost, "/api/enrollment/reject/"+id, strings.NewReader(`{"ban":true}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			p, err := database.GetPeer(id)
			if rec.Code != http.StatusOK || err != nil || p == nil {
				t.Fatalf("%s: %d %s; %v, %v", id, rec.Code, rec.Body, p, err)
			}
			if !p.Banned || p.Status != "OFFLINE" || !p.LastOnline.Time.Equal(want) {
				t.Errorf("%s: banned %v, %s, seen %q, want %q", id, p.Banned, p.Status, p.LastOnline.Time, want)
			}
		}
	})
}
