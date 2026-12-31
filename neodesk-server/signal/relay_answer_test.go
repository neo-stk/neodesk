package signal

import (
	"testing"

	"github.com/google/uuid"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	cryptopkg "github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/relay"
)

// TestARelayAnswerBelongsToItsRequest: a device's relay answer opens the session
// of the request the server passed on to it: with the app's ID and a uuid of
// its own after a punch, with neither after a relay request. An answer without
// a request is left out.
func TestARelayAnswerBelongsToItsRequest(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	caller, callerAddr := attachTestUDPPair(t, srv)
	device := udpAddr("203.0.113.57", 59000)
	putOnlinePeer(srv, "CALLER357", callerAddr.IP.String(), callerAddr.Port, peer.ConnUDP)
	putOnlinePeer(srv, "DEVICE357", device.IP.String(), device.Port, peer.ConnUDP)
	answer := func(id, session string) {
		rr := &pb.RelayResponse{SocketAddr: cryptopkg.EncodeAddr(callerAddr), Uuid: session}
		if id != "" {
			rr.Union = &pb.RelayResponse_Id{Id: id}
		}
		// The app answers on a new connection of its address
		srv.handleRelayResponseForward(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{RelayResponse: rr}}, udpAddr(device.IP.String(), 60123))
	}

	noRequest, afterPunch, afterRequest := uuid.NewString(), uuid.NewString(), uuid.NewString()
	answer("DEVICE357", noRequest)
	if relay.ClaimRelayPair(noRequest) {
		t.Fatal("an answer without a request has a relay ticket")
	}
	srv.storePendingUUID("DEVICE357", callerAddr, "", "CALLER357") // a punch request
	answer("DEVICE357", afterPunch)
	srv.storePendingUUID("DEVICE357", callerAddr, afterRequest, "CALLER357")
	answer("", "")
	for _, session := range []string{afterPunch, afterRequest} {
		// The first the caller gets is the answer to its own request
		if rr := readUDPRendezvous(t, caller).GetRelayResponse(); rr == nil || rr.Uuid != session {
			t.Errorf("the caller got %v, want the answer %s", rr, session)
		}
		if !relay.ClaimRelayPair(session) {
			t.Errorf("%s has no relay ticket", session)
		}
	}
}
