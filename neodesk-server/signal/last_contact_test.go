package signal

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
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
