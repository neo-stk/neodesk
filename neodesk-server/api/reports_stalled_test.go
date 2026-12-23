package api

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// An online computer whose sealed heartbeats stopped says why. The clock runs
// ahead of the last one, which has the real time.
func TestReportsOfAnOnlineComputerStall(t *testing.T) {
	captureRejections(t)
	sealedRejections.now = time.Now
	srv, id, uuid, priv, responsePub, _ := newConnectionModeFixture(t)
	online := func() { srv.peers.Put(&peer.Entry{ID: id, LastReg: time.Now()}) }
	beat := func(seq uint64) {
		t.Helper()
		postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, priv, seq, desktopIdentity(id, uuid, "normal"), responsePub))
	}
	reason := func(at time.Time) string {
		t.Helper()
		online()
		if stalled := srv.reportsStalledOf(id, at); stalled != nil {
			if stalled.Since.IsZero() {
				t.Error("no time of the last report")
			}
			return stalled.Reason
		}
		return ""
	}
	later := time.Now().Add(20 * time.Minute)
	if got := reason(later); got != "" {
		t.Errorf("a computer that never sealed a heartbeat: %q", got)
	}
	beat(5)
	if got := reason(time.Now()); got != "" {
		t.Errorf("right after a report: %q", got)
	}

	// Plain heartbeats, first for a moment, then for longer
	srv.unsealed.note(id, later.Add(-time.Minute))
	srv.unsealed.note(id, later)
	if got := reason(later); got != "" {
		t.Errorf("after a minute of plain heartbeats: %q", got)
	}
	for at := time.Duration(0); at <= 6*time.Minute; at += time.Minute {
		srv.unsealed.note(id, later.Add(at))
	}
	if got := reason(later.Add(6 * time.Minute)); got != stalledUnsealed {
		t.Errorf("plain heartbeats: %q", got)
	}
	srv.peers.Remove(id)
	if srv.reportsStalledOf(id, later.Add(6*time.Minute)) != nil {
		t.Error("an offline computer is marked")
	}

	// Heartbeats the server can't open: numbers it has taken before
	for at := time.Duration(0); at <= 6*time.Minute; at += time.Minute {
		sealedRejections.now = func() time.Time { return later.Add(at) }
		beat(1)
	}
	if got := reason(later.Add(6 * time.Minute)); got != stalledRejected {
		t.Errorf("rejected heartbeats: %q", got)
	}
	// One that opens ends both
	beat(6)
	if s := srv.unsealed.of(id); !s.last.IsZero() {
		t.Error("the plain heartbeats are still counted")
	}
	if s := sealedRejections.span("NeoDesk heartbeat", id); !s.last.IsZero() {
		t.Error("the rejections are still counted")
	}

	// Nothing arrives: said only when the history shows that it was online all
	// along
	before := startTime
	startTime = time.Now().Add(-time.Hour)
	t.Cleanup(func() { startTime = before })
	history := func(on string) {
		t.Helper()
		if err := srv.db.SetConfig("availability_history_enabled", on); err != nil {
			t.Fatal(err)
		}
		srv.db.InvalidateAvailabilityHistoryCache()
	}
	history("0")
	if got := reason(later); got != "" {
		t.Errorf("no heartbeats, without the history: %q", got)
	}
	history("1")
	if got := reason(later); got != stalledMissing {
		t.Errorf("no heartbeats: %q", got)
	}
	for _, status := range []string{"OFFLINE", "ONLINE"} {
		if err := srv.db.UpdatePeerStatus(id, status, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	if got := reason(time.Now().Add(reportsStalledAfter + time.Second)); got != stalledMissing {
		t.Errorf("long after it came back: %q", got)
	}
	if got := reason(time.Now().Add(reportsStalledAfter - time.Second)); got != "" {
		t.Errorf("soon after it came back: %q", got)
	}
}
