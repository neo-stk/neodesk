package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	"github.com/neodeskapp/neodesk/neodesk-server/ratelimit"
)

// TestMetricsCountWhatHappened: the registration, expiry, throttle and
// audit counters and the banned devices on /metrics follow what happened
// on the server (BUGS L224). The relay counts its bytes itself
// (relay/tickets_test.go).
func TestMetricsCountWhatHappened(t *testing.T) {
	srv, database := newInternalServer(t, nil)

	srv.peers.Put(&peer.Entry{ID: "REGOLD1", LastReg: time.Now().Add(-time.Hour)})
	srv.peers.Put(&peer.Entry{ID: "REGNEW2", LastReg: time.Now()})
	srv.peers.CleanExpired(time.Minute)

	// A global budget of ten bytes a second: the rest of the write waits
	bw := ratelimit.NewBandwidthLimiter(10, 1<<20)
	srv.SetBandwidthLimiter(bw)
	if _, err := bw.WrapWriter(io.Discard).Write([]byte("relayed bytes")); err != nil {
		t.Fatal(err)
	}
	throttled := bw.Stats().ThrottleHits
	if throttled == 0 {
		t.Fatal("the write was not throttled")
	}

	srv.auditLog.Log(audit.ActionPeerBanned, "admin", "PEERAAA1", nil)
	srv.auditLog.Log(audit.ActionPeerUnbanned, "admin", "PEERAAA1", nil)
	srv.auditLog.Log(audit.ActionPeerBanned, "admin", "PEERAAA1", nil)
	if err := database.BanPeer("PEERAAA1", "test"); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	srv.handleMetrics(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		"\nneodesk_registrations_total 2\n",
		"\nneodesk_expired_total 1\n",
		fmt.Sprintf("\nneodesk_bandwidth_throttle_hits_total %d\n", throttled),
		"\nneodesk_audit_events_total 3\n",
		"\nneodesk_peers_banned 1\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q", strings.TrimSpace(want))
		}
	}
}
