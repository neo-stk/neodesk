package signal

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/events"
	pb "github.com/neo-stk/neodesk/neodesk-server/proto"
)

// A pending device's retained transport hears of its approval at once, so
// the client registers its key without waiting for its own retry.
func TestApprovalAsksWaitingPeerForItsKey(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeManaged)
	recv, targetAddr := attachTestUDPPair(t, srv)

	srv.handleRegisterPeer(&pb.RegisterPeer{Id: "WAITING1", Serial: 1}, targetAddr)
	readUDPRendezvous(t, recv)
	if got := registerPkResult(srv.processRegisterPk(newRegisterPk("WAITING1"), targetAddr.String())); got != pb.RegisterPkResponse_NOT_DEPLOYED {
		t.Fatalf("pending RegisterPk = %v, want NOT_DEPLOYED", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	srv.ctx = ctx
	srv.startApprovalListener()
	t.Cleanup(func() { cancel(); srv.wg.Wait() })

	srv.eventBus.Publish(events.Event{
		Type: events.EventDeviceApproved,
		Data: map[string]string{"device_id": "WAITING1"},
	})
	msg := readUDPRendezvous(t, recv).GetRegisterPeerResponse()
	if msg == nil || !msg.RequestPk {
		t.Fatalf("approved peer got %v, want RegisterPeerResponse with request_pk", msg)
	}
}

// A device this pod holds no transport for gets nothing.
func TestApprovalOfUnknownPeerSendsNothing(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeManaged)
	if srv.notifyApproved("NOTHERE1") || srv.notifyApproved("") {
		t.Fatal("notifyApproved sent to a peer this pod does not hold")
	}
}

// A NeoDesk client's first message is RegisterPk, and it sends no
// RegisterPeer while it waits: the server keeps that endpoint too, so the
// approval reaches it.
func TestApprovalReachesAPeerThatOnlySentItsKey(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeManaged)
	recv, targetAddr := attachTestUDPPair(t, srv)

	srv.handleRegisterPk(newRegisterPk("KEYONLY1"), targetAddr)
	if got := readUDPRendezvous(t, recv).GetRegisterPkResponse().GetResult(); got != pb.RegisterPkResponse_NOT_DEPLOYED {
		t.Fatalf("pending RegisterPk = %v, want NOT_DEPLOYED", got)
	}
	if srv.targetAcceptsInboundSession("KEYONLY1") {
		t.Fatal("a pending peer must not accept inbound sessions")
	}
	if !srv.notifyApproved("KEYONLY1") {
		t.Fatal("approval found no transport for a peer that sent only its key")
	}
	if msg := readUDPRendezvous(t, recv).GetRegisterPeerResponse(); msg == nil || !msg.RequestPk {
		t.Fatalf("approved peer got %v, want RegisterPeerResponse with request_pk", msg)
	}
}

// A peer the server never queued is not kept for its key alone.
func TestRegisterPkOfAnUnqueuedPeerKeepsNoTransport(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeLocked)
	recv, targetAddr := attachTestUDPPair(t, srv)
	srv.handleRegisterPk(newRegisterPk("LOCKED1"), targetAddr)
	readUDPRendezvous(t, recv)
	if srv.peers.GetLocal("LOCKED1") != nil {
		t.Fatal("a peer outside the approval queue was kept")
	}
}

// A waiting app that opens a new socket after its first RegisterPk, as a
// Companion does when it restarts its rendezvous mediator, gets the
// approval on the new one; a RegisterPk with another uuid moves nothing
// (#843).
func TestApprovalReachesTheSocketOfTheLatestRegisterPk(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeManaged)
	old, oldAddr := attachTestUDPPair(t, srv)
	srv.handleRegisterPk(newRegisterPk("MOVED1"), oldAddr)
	readUDPRendezvous(t, old)

	current, currentAddr := attachTestUDPPair(t, srv)
	srv.handleRegisterPk(newRegisterPk("MOVED1"), currentAddr)
	readUDPRendezvous(t, current)

	stranger, strangerAddr := attachTestUDPPair(t, srv)
	other := newRegisterPk("MOVED1")
	other.Uuid = []byte("someone-else")
	srv.handleRegisterPk(other, strangerAddr)
	readUDPRendezvous(t, stranger)

	if !srv.notifyApproved("MOVED1") {
		t.Fatal("approval found no transport")
	}
	if msg := readUDPRendezvous(t, current).GetRegisterPeerResponse(); msg == nil || !msg.RequestPk {
		t.Fatalf("the app's current socket got %v, want RegisterPeerResponse with request_pk", msg)
	}
}
