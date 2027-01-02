package signal

import (
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// A former ID is held whatever key the device brings. Even the key the last
// holder used waits in open mode (and in managed), and is refused in locked
// mode, exactly as a former ID with no key at all. Handing the ID back is the
// administrator's call.
func TestFormerIDWaitsRegardlessOfKey(t *testing.T) {
	const id = "OLDKEY01"
	ownerKey := []byte("owner-key")

	former := func(t *testing.T, mode string) (*Server, db.Database) {
		srv, database := newTestSignalServer(t, mode)
		if err := database.UpsertPeer(&db.Peer{ID: id, UUID: "u", PK: ownerKey, Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		if err := database.HardDeletePeerReserving(id); err != nil {
			t.Fatal(err)
		}
		return srv, database
	}
	registerWithKey := func(srv *Server) pb.RegisterPkResponse_Result {
		return registerPkResult(srv.processRegisterPk(&pb.RegisterPk{Id: id, Uuid: []byte("u"), Pk: ownerKey}, "203.0.113.50:40000"))
	}

	t.Run("open waits even with the last holder's key", func(t *testing.T) {
		srv, database := former(t, config.EnrollmentModeOpen)
		// A heartbeat (no key) queues it first; the matching key must not admit.
		srv.handleRegisterPeer(&pb.RegisterPeer{Id: id, Serial: 1}, udpAddr("203.0.113.50", 40001))
		if got := registerWithKey(srv); got == pb.RegisterPkResponse_OK {
			t.Fatalf("matching key in open = %v, want a wait, not OK", got)
		}
		if queued, _ := database.GetConfig("pending_device_" + id); queued == "" {
			t.Error("a matching key in open did not wait in the queue")
		}
		if p, _ := database.GetPeer(id); p != nil {
			t.Error("a matching key in open came online without approval")
		}
		if f, _ := database.GetFormerPeerID(id); f == nil {
			t.Error("the former-ID reservation was dropped without an administrator's approval")
		}
	})

	t.Run("managed waits", func(t *testing.T) {
		srv, database := former(t, config.EnrollmentModeManaged)
		if got := registerWithKey(srv); got != pb.RegisterPkResponse_NOT_DEPLOYED {
			t.Fatalf("matching key in managed = %v, want NOT_DEPLOYED (waits)", got)
		}
		if queued, _ := database.GetConfig("pending_device_" + id); queued == "" {
			t.Error("a matching key in managed did not wait in the queue")
		}
		if p, _ := database.GetPeer(id); p != nil {
			t.Error("a matching key in managed came online without approval")
		}
	})

	t.Run("locked refuses, queues nothing", func(t *testing.T) {
		srv, database := former(t, config.EnrollmentModeLocked)
		if got := registerWithKey(srv); got == pb.RegisterPkResponse_OK {
			t.Fatalf("matching key in locked = %v, want a refusal", got)
		}
		if queued, _ := database.GetConfig("pending_device_" + id); queued != "" {
			t.Error("locked mode queued a device that had no token")
		}
		if p, _ := database.GetPeer(id); p != nil {
			t.Error("a matching key in locked came online without a token")
		}
	})
}
