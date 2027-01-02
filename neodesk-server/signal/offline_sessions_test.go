package signal

import (
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// A device that goes offline has no connection left: its open connection
// sessions end, also a direct one no relay close would end (#781).
func TestGoingOfflineEndsTheDevicesConnectionSessions(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	start := func(host string) int64 {
		t.Helper()
		id, err := database.StartPeerConnectionSession(&db.PeerConnectionSession{HostID: host, PeerID: "CALLER1", Transport: "punch_hole"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	gone, stays := start("OFFDEV01"), start("ONDEV001")
	srv.markOffline([]string{"OFFDEV01"})
	active := func(host string, id int64) bool {
		t.Helper()
		list, err := database.ListPeerConnectionSessions(host, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range list {
			if s.ID == id {
				return s.Active
			}
		}
		t.Fatalf("session %d of %s is gone", id, host)
		return false
	}
	if active("OFFDEV01", gone) {
		t.Error("the session of the device that went offline has no end")
	}
	if !active("ONDEV001", stays) {
		t.Error("the session of a device still online ended")
	}
}
