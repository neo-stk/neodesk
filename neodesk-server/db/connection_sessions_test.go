package db

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

func TestPeerConnectionSessionDebounceAndEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conn_sess.db")
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	id1, err := db.StartPeerConnectionSession(&PeerConnectionSession{
		HostID:    "HOST1",
		PeerID:    "PEER1",
		PeerName:  "Caller",
		PeerIP:    "1.2.3.4",
		Username:  "admin",
		Transport: "punch_hole",
		Source:    "signal",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if id1 <= 0 {
		t.Fatalf("expected id > 0, got %d", id1)
	}

	id2, err := db.StartPeerConnectionSession(&PeerConnectionSession{
		HostID:    "HOST1",
		PeerID:    "PEER1",
		Transport: "request_relay",
		RelayUUID: "uuid-abc",
		Source:    "signal",
	})
	if err != nil {
		t.Fatalf("Start debounce: %v", err)
	}
	if id2 != id1 {
		t.Fatalf("debounce should reuse id %d, got %d", id1, id2)
	}

	list, err := db.ListPeerConnectionSessions("HOST1", 10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("list len = %d, want 1", len(list))
	}
	if list[0].RelayUUID != "uuid-abc" {
		t.Fatalf("relay uuid = %q, want uuid-abc", list[0].RelayUUID)
	}
	if !list[0].Active {
		t.Fatal("expected active session")
	}

	if err := db.EndPeerConnectionSessionByRelay("uuid-abc"); err != nil {
		t.Fatalf("End: %v", err)
	}
	list, err = db.ListPeerConnectionSessions("HOST1", 10)
	if err != nil {
		t.Fatalf("List after end: %v", err)
	}
	if len(list) != 1 || list[0].Active || list[0].EndedAt == nil {
		t.Fatalf("expected ended session, got %+v", list[0])
	}
	if list[0].DurationSeconds == nil {
		t.Fatal("expected duration_seconds")
	}

	// After end, a new start should create a new row.
	time.Sleep(10 * time.Millisecond)
	id3, err := db.StartPeerConnectionSession(&PeerConnectionSession{
		HostID:    "HOST1",
		PeerID:    "PEER1",
		Transport: "punch_hole",
	})
	if err != nil {
		t.Fatalf("Start after end: %v", err)
	}
	if id3 == id1 {
		t.Fatalf("expected new session id, got same %d", id3)
	}
}

// A direct connection has no relay whose close ends its session (#781):
// the device's close record ends it, and a device that goes offline ends
// all of its own.
func TestDirectConnectionSessionsEnd(t *testing.T) {
	db, err := OpenSQLite(filepath.Join(t.TempDir(), "direct.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	start := func(host, peer string) int64 {
		t.Helper()
		id, err := db.StartPeerConnectionSession(&PeerConnectionSession{HostID: host, PeerID: peer, Transport: "punch_hole", Source: "signal",
			StartedAt: httpx.TimeOf(time.Now().UTC().Add(-time.Minute))})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		return id
	}
	open := func(host string) map[int64]bool {
		t.Helper()
		list, err := db.ListPeerConnectionSessions(host, 10)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int64]bool{}
		for _, s := range list {
			if s.Active {
				out[s.ID] = true
			}
		}
		return out
	}
	direct, other := start("HOST2", "PEER1"), start("HOST2", "PEER2")
	for _, rec := range []*AuditConnection{
		{HostID: "HOST2", Action: "new", SessionID: "77"},
		{HostID: "HOST2", PeerID: "PEER1", Action: "connect", SessionID: "77"},
		{HostID: "HOST2", Action: "close", SessionID: "77"},
	} {
		if _, err := db.InsertAuditConnection(rec); err != nil {
			t.Fatalf("InsertAuditConnection %+v: %v", rec, err)
		}
	}
	if got := open("HOST2"); got[direct] || !got[other] {
		t.Fatalf("after the close record: open sessions %v, want only %d", got, other)
	}

	third := start("HOST3", "PEER1")
	if n, err := db.EndPeerConnectionSessionsOfHosts([]string{"HOST2"}); err != nil || n != 1 {
		t.Fatalf("EndPeerConnectionSessionsOfHosts: %d, %v; want 1 ended", n, err)
	}
	if got := open("HOST2"); len(got) != 0 {
		t.Fatalf("a device that went offline keeps open sessions %v", got)
	}
	if got := open("HOST3"); !got[third] {
		t.Fatal("another device's session ended")
	}
}
