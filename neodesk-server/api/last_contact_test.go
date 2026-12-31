package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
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
