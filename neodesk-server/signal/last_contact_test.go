package signal

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// A new computer registers its key; after a restart of the server it sends a
// heartbeat and its key again. After each its row says that it was just
// seen, and from where: the console sets a computer offline that wasn't seen
// for a while, and the next heartbeat is written only a minute later.
func TestARegisteredKeyIsAContact(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		database := storetest.GoServer(t, sdb)
		cfg := config.DefaultConfig()
		cfg.EnrollmentMode = config.EnrollmentModeOpen
		check := func(after string) {
			t.Helper()
			p, err := database.GetPeer("CONTACT1")
			if err != nil || p == nil {
				t.Fatalf("after %s: %v, %v", after, p, err)
			}
			if age := time.Since(p.LastOnline.Time); p.Status != "ONLINE" || age < -2*time.Second || age > time.Minute {
				t.Errorf("after %s: %s, seen %q", after, p.Status, p.LastOnline.Time)
			}
			if p.IP != "203.0.113.121" {
				t.Errorf("after %s: address %q", after, p.IP)
			}
		}
		register := func(srv *Server, what string) {
			t.Helper()
			if got := registerPkResult(srv.processRegisterPk(newRegisterPk("CONTACT1"), "203.0.113.121:49121")); got != pb.RegisterPkResponse_OK {
				t.Fatalf("%s: %v", what, got)
			}
			check(what)
		}
		register(New(cfg, nil, database), "the first key")
		restarted := New(cfg, nil, database)
		restarted.handleRegisterPeer(&pb.RegisterPeer{Id: "CONTACT1", Serial: 1}, udpAddr("203.0.113.121", 49121))
		check("the heartbeat after a restart")
		register(restarted, "the key after a restart")
	})
}

// An offline computer that comes back from another address with its key is
// noted once as back, and its old address is kept for a ban
// (device_response_addresses).
func TestAComputerThatComesBackIsNotedOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		database := storetest.GoServer(t, sdb)
		cfg := config.DefaultConfig()
		cfg.EnrollmentMode = config.EnrollmentModeOpen
		if err := database.SetConfig(db.ConfigAvailabilityHistoryEnabled, "true"); err != nil {
			t.Fatal(err)
		}
		register := func(srv *Server, address string) {
			t.Helper()
			if got := registerPkResult(srv.processRegisterPk(newRegisterPk("COMEBACK1"), address)); got != pb.RegisterPkResponse_OK {
				t.Fatalf("the key from %s: %v", address, got)
			}
		}
		register(New(cfg, nil, database), "203.0.113.121:49121")
		if err := database.MarkPeersOffline([]string{"COMEBACK1"}, time.Minute, "signal"); err != nil {
			t.Fatal(err)
		}
		srv := New(cfg, nil, database)
		register(srv, "198.51.100.7:50000")
		srv.handleRegisterPeer(&pb.RegisterPeer{Id: "COMEBACK1", Serial: 2}, udpAddr("198.51.100.7", 50000))

		events, err := database.GetPeerAvailabilityEvents("COMEBACK1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range events {
			got = append(got, e.FromStatus+" to "+e.ToStatus)
		}
		slices.Sort(got)
		if want := []string{"OFFLINE to ONLINE", "ONLINE to OFFLINE"}; !slices.Equal(got, want) {
			t.Errorf("noted %q, want %q", got, want)
		}
		var kept string
		if err := sdb.QueryRow(context.Background(), `SELECT ip FROM device_response_addresses WHERE device_id = ?`, "COMEBACK1").Scan(&kept); err != nil || kept != "203.0.113.121" {
			t.Errorf("the old address: %q, %v", kept, err)
		}
	})
}
