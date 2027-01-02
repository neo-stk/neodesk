package signal

import (
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// formerOnUpsert is a database whose UpsertPeer refuses the ID as a former one,
// standing in for an ID that became one between the enrollment check and the
// write (another server gave it up, or an ID change landed on it).
type formerOnUpsert struct{ db.Database }

func (f formerOnUpsert) UpsertPeer(*db.Peer) error { return db.ErrPeerIDFormer }

// A RegisterPk that passes the enrollment check but whose write then hits a
// former ID (the race) must not answer OK with the device live: it has to take
// the device back out of memory and let it wait for approval, the request in
// the list.
func TestRegisterPkFormerDuringWriteWaits(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.db = formerOnUpsert{Database: database}

	const id = "RACEPK01"
	got := registerPkResult(srv.processRegisterPk(&pb.RegisterPk{Id: id, Uuid: []byte("u"), Pk: []byte("k")}, "203.0.113.60:40000"))
	if got != pb.RegisterPkResponse_NOT_DEPLOYED {
		t.Fatalf("RegisterPk that raced a former ID = %v, want NOT_DEPLOYED (waits)", got)
	}
	if srv.peers.Get(id) != nil {
		t.Error("the device stayed live in memory after the write refused it")
	}
	if queued, _ := database.GetConfig("pending_device_" + id); queued == "" {
		t.Error("the refused device did not wait in the queue")
	}
}
