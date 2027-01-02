package signal

import (
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	pb "github.com/neo-stk/neodesk/neodesk-server/proto"
)

// A heartbeat carries no key, so it can never be the same computer taking its
// own former ID back. In open mode — where a new device is normally admitted at
// once — a heartbeat under a former ID must not bring the device online, must
// leave it waiting for approval, and must not let it take a session. This holds
// over UDP and over WebSocket, and before and after a RegisterPk queued the ID.
func TestFormerIDHeartbeatWaitsInOpenMode(t *testing.T) {
	check := func(t *testing.T, beat func(srv *Server)) {
		srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
		// A device is registered, then deleted for good by an administrator:
		// OLDHB1 becomes a former ID that no longer appears in the rename
		// history, so a heartbeat reaches checkEnrollmentPermission.
		if err := database.UpsertPeer(&db.Peer{ID: "OLDHB1", UUID: "u-old", PK: []byte("old-key"), Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		if err := database.HardDeletePeerReserving("OLDHB1"); err != nil {
			t.Fatal(err)
		}
		if st, err := database.GetPeerIDState("OLDHB1"); err != nil || st != db.PeerIDFormer {
			t.Fatalf("OLDHB1 state %q, %v; want former", st, err)
		}

		beat(srv)

		// The waiting transport may be held in memory so the approval can reach
		// it and ask it for its key, but the device is not online: it has no
		// key, no device row, stays queued and takes no session until approval.
		if entry := srv.peers.Get("OLDHB1"); entry != nil && len(entry.PK) != 0 {
			t.Errorf("a former ID came online with a key from a heartbeat: %+v", entry)
		}
		if p, err := database.GetPeer("OLDHB1"); err != nil || p != nil {
			t.Errorf("a heartbeat made a peer row for a former ID: %+v, %v", p, err)
		}
		if queued, err := database.GetConfig("pending_device_OLDHB1"); err != nil || queued == "" {
			t.Errorf("a former ID did not go to the approval queue: %q, %v", queued, err)
		}
		if srv.targetAcceptsInboundSession("OLDHB1") {
			t.Error("a former ID took an inbound session")
		}
	}

	t.Run("udp", func(t *testing.T) {
		check(t, func(srv *Server) {
			srv.handleRegisterPeer(&pb.RegisterPeer{Id: "OLDHB1", Serial: 1}, udpAddr("203.0.113.40", 41000))
		})
	})
	t.Run("ws", func(t *testing.T) {
		check(t, func(srv *Server) {
			srv.handleRegisterPeerWS(&pb.RegisterPeer{Id: "OLDHB1", Serial: 1}, "203.0.113.41:41000")
		})
	})
	t.Run("after a RegisterPk queued it", func(t *testing.T) {
		check(t, func(srv *Server) {
			// A different computer registers a key under the former ID: it is
			// queued (NOT_DEPLOYED), not admitted.
			if got := registerPkResult(srv.processRegisterPk(&pb.RegisterPk{Id: "OLDHB1", Uuid: []byte("u-other"), Pk: []byte("other-key")}, "203.0.113.42:41000")); got != pb.RegisterPkResponse_NOT_DEPLOYED {
				t.Fatalf("RegisterPk under a former ID = %v, want NOT_DEPLOYED", got)
			}
			srv.handleRegisterPeer(&pb.RegisterPeer{Id: "OLDHB1", Serial: 2}, udpAddr("203.0.113.42", 41001))
		})
	})
}
