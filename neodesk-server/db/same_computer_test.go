package db

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// TestTwoAppsOnOneComputer: NeoDesk Desktop and the Companion on one
// computer are two devices with IDs of their own and the computer's uuid
// (neo-stk/neodesk#616). The uuid names neither of them: a lookup by it
// finds no device, and a sign-in in one app makes nobody the owner of the
// other.
func TestTwoAppsOnOneComputer(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		for _, p := range []*Peer{
			{ID: "616001", UUID: "u-same-computer", Status: "ONLINE"},
			{ID: "616002", UUID: "u-same-computer", Status: "ONLINE"},
			{ID: "616003", UUID: "u-alone", Status: "ONLINE"},
		} {
			if err := database.UpsertPeer(p); err != nil {
				t.Fatal(err)
			}
		}
		if p, err := database.GetPeerByUUID("u-same-computer"); err != nil || p != nil {
			t.Errorf("uuid of two devices: %+v %v; want none", p, err)
		}
		if p, err := database.GetPeerByUUID("u-alone"); err != nil || p == nil || p.ID != "616003" {
			t.Errorf("uuid of one device: %+v %v", p, err)
		}

		user := &User{Username: "desktopuser", PasswordHash: "hash", Role: "operator"}
		if err := database.CreateUser(user); err != nil {
			t.Fatal(err)
		}
		expires := time.Now().UTC().Add(24 * time.Hour).Format("2006-01-02 15:04:05")
		if err := database.CreateClientSession(&ClientSession{
			TokenHash:  "hash-616",
			UserID:     user.ID,
			ClientID:   "616001",
			ClientUUID: "u-same-computer",
			ExpiresAt:  httpx.StoredTime(expires),
		}); err != nil {
			t.Fatal(err)
		}
		owner := func(id string) string {
			p, err := database.GetPeer(id)
			if err != nil || p == nil {
				t.Fatalf("device %s: %+v %v", id, p, err)
			}
			return p.User
		}
		// The Companion registers: the sign-in is Desktop's
		ApplyActiveSessionOwner(database, "616002", "u-same-computer")
		if got := owner("616002"); got != "" {
			t.Errorf("the other app's device took the owner %q of Desktop's sign-in", got)
		}
		ApplyActiveSessionOwner(database, "616001", "u-same-computer")
		if got := owner("616001"); got != "desktopuser" {
			t.Errorf("Desktop's device: owner %q, want desktopuser", got)
		}
		// A sign-in of an app whose device the server doesn't know yet
		BindPeerOwner(database, "616009", "u-same-computer", "desktopuser")
		BindPeerOwner(database, "616009", "u-alone", "desktopuser")
		if got := owner("616002"); got != "" {
			t.Errorf("a sign-in of an unknown ID made the owner of 616002: %q", got)
		}
		if got := owner("616003"); got != "" {
			t.Errorf("a sign-in of an unknown ID made the owner of 616003: %q", got)
		}
		// Without an ID the uuid still finds the one device that has it
		BindPeerOwner(database, "", "u-alone", "desktopuser")
		if got := owner("616003"); got != "desktopuser" {
			t.Errorf("sign-in by uuid alone: owner %q", got)
		}

		// The key of a strategy assignment: not the shared uuid
		const shared = "AAAAAAAA-BBBB-4CCC-8DDD-616616616616"
		for _, id := range []string{"616011", "616012"} {
			if err := database.UpsertPeer(&Peer{ID: id, UUID: shared, Status: "ONLINE"}); err != nil {
				t.Fatal(err)
			}
		}
		k1, err1 := database.ResolvePeerAssignmentKey("616011")
		k2, err2 := database.ResolvePeerAssignmentKey("616012")
		if err1 != nil || err2 != nil || k1 == k2 || k1 == "aaaaaaaa-bbbb-4ccc-8ddd-616616616616" || k2 == "aaaaaaaa-bbbb-4ccc-8ddd-616616616616" {
			t.Errorf("assignment keys of two apps on one computer: %q %v, %q %v; want two of their own", k1, err1, k2, err2)
		}
		if again, err := database.ResolvePeerAssignmentKey(k1); err != nil || again != k1 {
			t.Errorf("by its key: %q %v, want %q", again, err, k1)
		}
		if got, err := database.ResolvePeerAssignmentKey(shared); err == nil {
			t.Errorf("the shared uuid names a device: %q", got)
		}
	})
}
