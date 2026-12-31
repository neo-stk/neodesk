package db

import (
	"testing"
	"time"
)

// TestConnectionSessionWho: a reference finds its session, a device's own
// number only one that was open at the time, and neither another device's.
func TestConnectionSessionWho(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		start := func(peer, account, conn string) string {
			t.Helper()
			s := &PeerConnectionSession{HostID: "host", PeerID: peer, Username: account, Transport: "punch_hole", Source: "signal"}
			if _, err := store.StartPeerConnectionSession(s); err != nil {
				t.Fatal(err)
			}
			if _, err := store.InsertAuditConnection(&AuditConnection{HostID: "host", PeerID: peer, Action: "new", ConnID: conn, AuditRef: s.ConnRef}); err != nil {
				t.Fatal(err)
			}
			return s.ConnRef
		}
		ref := start("111", "anna", "5")
		start("222", "", "6")
		now := time.Now()
		for _, c := range []struct {
			name, host, ref, conn string
			at                    time.Time
			account, peer         string
		}{
			{"by the reference", "host", ref, "", now, "anna", "111"},
			{"the reference before the number", "host", ref, "6", now, "anna", "111"},
			{"by the number", "host", "", "5", now, "anna", "111"},
			{"without an account", "host", "", "6", now, "", "222"},
			{"the number before the session", "host", "", "5", now.Add(-time.Hour), "", ""},
			{"another device", "other", ref, "", now, "", ""},
			{"no session", "host", "nds:x", "0", now, "", ""},
		} {
			account, peer, err := store.ConnectionSessionWho(c.host, c.ref, c.conn, c.at)
			if err != nil || account != c.account || peer != c.peer {
				t.Errorf("%s: %q %q %v, want %q %q", c.name, account, peer, err, c.account, c.peer)
			}
		}
	})
}
