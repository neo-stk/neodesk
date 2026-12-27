package db

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// Missed heartbeats and going offline are no sign of life: last_online stays
// or moves up to the time the computer has been silent for, never to now,
// and never back behind a later sign (#1476).
func TestGoingOfflineIsNoSignOfLife(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		const silent = 30 * time.Second
		now := time.Now()
		for id, seen := range map[string]time.Time{
			"STORED60": now.Add(-time.Minute),
			"HEARD10":  now.Add(-10 * time.Second),
			"NEVER":    {},
		} {
			if err := store.UpsertPeer(&Peer{ID: id, Status: "ONLINE", LastOnline: httpx.TimeOf(seen)}); err != nil {
				t.Fatal(err)
			}
		}
		check := func(id, status string, ago time.Duration) {
			t.Helper()
			p, err := store.GetPeer(id)
			if err != nil || p == nil {
				t.Fatalf("%s: %v %v", id, p, err)
			}
			if got := time.Since(p.LastOnline.Time); p.Status != status || got < ago || got > ago+5*time.Second {
				t.Errorf("%s: %s, last online %s ago, want %s, %s ago", id, p.Status, got, status, ago)
			}
		}
		ids := []string{"STORED60", "HEARD10"}
		if err := store.BatchUpdatePeerStatus(ids, "CRITICAL", "signal"); err != nil {
			t.Fatal(err)
		}
		check("STORED60", "CRITICAL", time.Minute)
		check("HEARD10", "CRITICAL", 10*time.Second)
		if err := store.MarkPeersOffline(append(ids, "NEVER"), silent, "signal"); err != nil {
			t.Fatal(err)
		}
		check("STORED60", "OFFLINE", silent)
		check("HEARD10", "OFFLINE", 10*time.Second)
		check("NEVER", "OFFLINE", silent)
	})
}
