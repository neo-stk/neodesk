package db

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// Writing a device again without a time of contact keeps the stored one: it
// doesn't make the device look as if it was never seen, nor as just seen.
func TestUpsertPeerKeepsTheLastContact(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		seen := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
		last := func(p Peer) time.Time {
			t.Helper()
			if err := store.UpsertPeer(&p); err != nil {
				t.Fatal(err)
			}
			stored, err := store.GetPeer(p.ID)
			if err != nil || stored == nil {
				t.Fatalf("read %s: %v, %v", p.ID, stored, err)
			}
			return stored.LastOnline.Time
		}
		if got := last(Peer{ID: "CONTACT1", Status: "ONLINE"}); !got.IsZero() {
			t.Errorf("a new device without a contact was seen %s", got)
		}
		if got := last(Peer{ID: "CONTACT1", Status: "ONLINE", LastOnline: httpx.TimeOf(seen)}); !got.Equal(seen) {
			t.Errorf("seen %s, want %s", got, seen)
		}
		if got := last(Peer{ID: "CONTACT1", Status: "ONLINE"}); !got.Equal(seen) {
			t.Errorf("written again without a contact: seen %s, want %s", got, seen)
		}
	})
}
