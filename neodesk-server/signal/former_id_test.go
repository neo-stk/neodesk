package signal

import (
	"bytes"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// A former ID answers a change the same as an ID in use (ID_EXISTS), and a new
// device under one waits for approval, as any managed-pending device does,
// whatever the enrollment mode. Even the computer that had the ID can't change
// back into it on its own: it gets ID_EXISTS too and the reservation stays,
// until an administrator hands the ID back.
func TestAFormerIDLooksLikeAnIDInUse(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	const addr = "198.51.100.5:40000"
	keyA := bytes.Repeat([]byte{0x11}, 32)
	keyC := bytes.Repeat([]byte{0x22}, 32)
	reg := func(id string, uuid, pk []byte) pb.RegisterPkResponse_Result {
		return registerPkResult(srv.processRegisterPk(&pb.RegisterPk{Id: id, Uuid: uuid, Pk: pk}, addr))
	}
	change := func(oldID, newID string, uuid, pk []byte) pb.RegisterPkResponse_Result {
		return registerPkResult(srv.processRegisterPk(&pb.RegisterPk{OldId: oldID, Id: newID, Uuid: uuid, Pk: pk}, addr))
	}

	// A registers and then changes its ID to B. A is now a former ID.
	if r := reg("100100100", []byte("uuid-A"), keyA); r != pb.RegisterPkResponse_OK {
		t.Fatalf("A registers: %v", r)
	}
	if former, _ := database.GetFormerPeerID("100100100"); former != nil {
		t.Fatalf("an active ID should have no former row")
	}
	if r := change("100100100", "200200200", []byte("uuid-A"), keyA); r != pb.RegisterPkResponse_OK {
		t.Fatalf("A changes 100100100 -> 200200200: %v", r)
	}
	former, err := database.GetFormerPeerID("100100100")
	if err != nil || former == nil {
		t.Fatalf("the former ID was not recorded: %v %v", former, err)
	}

	// Change to the former ID and to the in-use ID give the same answer.
	if r := reg("300300300", []byte("uuid-C"), keyC); r != pb.RegisterPkResponse_OK {
		t.Fatalf("C registers: %v", r)
	}
	toFormer := change("300300300", "100100100", []byte("uuid-C"), keyC)
	if r := reg("400400400", []byte("uuid-D"), bytes.Repeat([]byte{0x33}, 32)); r != pb.RegisterPkResponse_OK {
		t.Fatalf("D registers: %v", r)
	}
	toInUse := change("400400400", "200200200", []byte("uuid-D"), bytes.Repeat([]byte{0x33}, 32))
	if toFormer != pb.RegisterPkResponse_ID_EXISTS || toInUse != pb.RegisterPkResponse_ID_EXISTS {
		t.Fatalf("a former ID must answer a change like an ID in use: former=%v in use=%v", toFormer, toInUse)
	}

	// A new computer that registers under the former ID waits for approval,
	// the same code a managed-pending new device gets.
	managed, _ := newTestSignalServer(t, config.EnrollmentModeManaged)
	pending := registerPkResult(managed.processRegisterPk(&pb.RegisterPk{Id: "900900900", Uuid: []byte("uuid-X"), Pk: keyC}, addr))
	underFormer := reg("100100100", []byte("uuid-C"), keyC)
	if underFormer != pending || underFormer != pb.RegisterPkResponse_NOT_DEPLOYED {
		t.Fatalf("a new device under a former ID: %v, a managed-pending device: %v (want NOT_DEPLOYED)", underFormer, pending)
	}

	// Even the computer that had the ID can't change back into it: the change
	// answers ID_EXISTS and the reservation stays until an administrator acts.
	if r := change("200200200", "100100100", []byte("uuid-A"), keyA); r != pb.RegisterPkResponse_ID_EXISTS {
		t.Fatalf("the last holder changing back into its own former ID: %v, want ID_EXISTS", r)
	}
	if former, _ := database.GetFormerPeerID("100100100"); former == nil {
		t.Fatalf("the reservation was dropped without an administrator handing the ID back")
	}
	if state, _ := database.GetPeerIDState("100100100"); state != db.PeerIDFormer {
		t.Fatalf("the ID should still be a former one, is %v", state)
	}
}
