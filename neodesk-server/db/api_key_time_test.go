package db

import (
	"fmt"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

// TestAPIKeyAndUserTimesInUTC: the times of an API key and of an account
// come back as UTC text on both databases, also when the server process
// runs in another zone. An expiry written as UTC text reads back as
// written (BUGS RV70).
func TestAPIKeyAndUserTimesInUTC(t *testing.T) {
	saved := time.Local
	time.Local = time.FixedZone("plus2", 2*3600)
	t.Cleanup(func() { time.Local = saved })

	panelGroupStores(t, func(t *testing.T, database Database) {
		// The PostgreSQL test database is shared: names of this run only,
		// removed afterwards
		run := fmt.Sprintf("%d", time.Now().UnixNano())
		near := func(what string, at httpx.Time) {
			t.Helper()
			if at.IsZero() {
				t.Fatalf("%s is unset", what)
			}
			if d := time.Since(at.Time); d < -time.Minute || d > time.Minute {
				t.Errorf("%s %s is %s away from now", what, at, d.Round(time.Second))
			}
		}

		key := &APIKey{KeyHash: "rv70" + run, KeyPrefix: "rv70", Name: "rv70", Role: "viewer", ExpiresAt: httpx.StoredTime("2030-01-01 12:00:00")}
		if err := database.CreateAPIKey(key); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.DeleteAPIKey(key.ID) })
		if err := database.TouchAPIKey(key.ID); err != nil {
			t.Fatal(err)
		}
		got, err := database.GetAPIKeyByHash(key.KeyHash)
		if err != nil || got == nil {
			t.Fatalf("GetAPIKeyByHash: %v %v", got, err)
		}
		if got.ExpiresAt.String() != "2030-01-01T12:00:00.000Z" {
			t.Errorf("key expires %q, written 2030-01-01 12:00:00", got.ExpiresAt)
		}
		near("key created_at", got.CreatedAt)
		near("key last_used", got.LastUsed)

		user := &User{Username: "rv70" + run, PasswordHash: "x", Role: "viewer"}
		if err := database.CreateUser(user); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.DeleteUser(user.ID) })
		if err := database.UpdateUserLogin(user.ID); err != nil {
			t.Fatal(err)
		}
		account, err := database.GetUserByID(user.ID)
		if err != nil || account == nil {
			t.Fatalf("GetUserByID: %v %v", account, err)
		}
		near("account created_at", account.CreatedAt)
		near("account last_login", account.LastLogin)
	})
}

// TestPeerLastOnlineInUTC: a device's last_online reads back as the
// moment written on both databases, also when the server process runs in
// another zone. SQLite stored it as local text and read it as UTC, so a
// device that went away ten minutes ago looked online on a server east
// of UTC (BUGS L606).
func TestPeerLastOnlineInUTC(t *testing.T) {
	saved := time.Local
	time.Local = time.FixedZone("plus2", 2*3600)
	t.Cleanup(func() { time.Local = saved })

	panelGroupStores(t, func(t *testing.T, database Database) {
		id := fmt.Sprintf("L606%d", time.Now().UnixNano()%1e9)
		written := time.Now().Add(-10 * time.Minute)
		if err := database.UpsertPeer(&Peer{ID: id, Hostname: "l606", Status: "ONLINE", LastOnline: httpx.TimeOf(written)}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.HardDeletePeer(id) })
		got, err := database.GetPeer(id)
		if err != nil || got == nil {
			t.Fatalf("GetPeer: %v %v", got, err)
		}
		if d := got.LastOnline.Sub(written); d < -time.Second || d > time.Second {
			t.Errorf("last_online %s reads back %s away from the %s written", got.LastOnline, d.Round(time.Second), written)
		}
	})
}
