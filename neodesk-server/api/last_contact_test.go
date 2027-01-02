package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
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

// A join alone makes no computer online: a new one is offline, and a known
// one stays what it was. The first heartbeat makes it online and is noted
// once, also from another address, and the old address is kept for a ban.
func TestAJoinAloneMakesNoComputerOnline(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		database := storetest.GoServer(t, sdb)
		srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
		if err := database.SetConfig(db.ConfigAvailabilityHistoryEnabled, "true"); err != nil {
			t.Fatal(err)
		}
		ago := func(d time.Duration) httpx.Time { return httpx.TimeOf(time.Now().Add(-d)) }
		for i, c := range []struct {
			name    string
			known   *db.Peer
			decided bool
			want    string // the status after the join
			noted   int    // what the history has then
		}{
			{"a new computer", nil, false, "OFFLINE", 0},
			{"a new computer an administrator approves", nil, true, "OFFLINE", 0},
			{"a computer that was offline", &db.Peer{Status: "OFFLINE", LastOnline: ago(time.Hour)}, false, "OFFLINE", 0},
			{"an offline computer an administrator approves", &db.Peer{Status: "OFFLINE", LastOnline: ago(time.Hour)}, true, "OFFLINE", 0},
			{"a computer that is connected", &db.Peer{Status: "ONLINE", LastOnline: ago(5 * time.Second)}, false, "ONLINE", 0},
			{"a computer that went away and isn't noted yet", &db.Peer{Status: "ONLINE", LastOnline: ago(2 * time.Minute)}, false, "OFFLINE", 1},
		} {
			t.Run(c.name, func(t *testing.T) {
				id := "JOINED" + strconv.Itoa(i)
				if c.known != nil {
					c.known.ID, c.known.UUID, c.known.IP = id, "uuid-"+id, "203.0.113.121"
					if err := database.UpsertPeer(c.known); err != nil {
						t.Fatal(err)
					}
				}
				check := func(after, status string, events int) {
					t.Helper()
					p, err := database.GetPeer(id)
					if err != nil || p == nil || p.Status != status {
						t.Fatalf("after %s: %+v, %v, want %s", after, p, err, status)
					}
					if online := srv.chatPeerOnline(p); online != (status == "ONLINE") {
						t.Errorf("after %s: shown online %v", after, online)
					}
					noted, err := database.GetPeerAvailabilityEvents(id, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
					if err != nil || len(noted) != events {
						t.Errorf("after %s: %d events, %v, want %d", after, len(noted), err, events)
					}
				}
				if err := srv.createPeerFromEnrollment(&EnrollmentRequest{DeviceID: id, UUID: "uuid-" + id, decided: c.decided}, "198.51.100.7", false, false); err != nil {
					t.Fatal(err)
				}
				check("the join", c.want, c.noted)

				req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(`{"id":"`+id+`","uuid":"uuid-`+id+`"}`))
				req.RemoteAddr = "198.51.100.7:4711"
				srv.handleClientHeartbeat(httptest.NewRecorder(), req)
				if c.want == "OFFLINE" {
					c.noted++
				}
				check("its first heartbeat", "ONLINE", c.noted)

				if c.known == nil {
					return
				}
				var kept string
				if err := sdb.QueryRow(t.Context(), `SELECT ip FROM device_response_addresses WHERE device_id = ?`, id).Scan(&kept); err != nil || kept != "203.0.113.121" {
					t.Errorf("the old address: %q, %v", kept, err)
				}
			})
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
