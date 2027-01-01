package signal

import (
	"log"
	"net"

	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/serverkey"
)

// SetServerKeyCheck sets the check of the licence_key that punch-hole
// requests carry. hbbs checks it on PunchHoleRequest alone: a stock
// client's RequestRelay to the rendezvous server carries no key, and the
// relay checks the key of both sides of a session (relay.Server).
func (s *Server) SetServerKeyCheck(c *serverkey.Check) {
	s.keyCheck = c
}

// punchKeyRefused reports whether a punch-hole request is refused for
// its licence_key, as hbbs refuses it, before anything else is looked
// at. The console's web client on its proven connection (panel) is
// signed in at the console and sends the key anyway; it is not checked.
func (s *Server) punchKeyRefused(msg *pb.PunchHoleRequest, raddr *net.UDPAddr, panel bool) bool {
	if panel || !s.keyCheck.Refuse(msg.GetLicenceKey()) {
		return false
	}
	log.Printf("[signal] PunchHoleRequest from %s for %s refused: it does not carry the server's key (the Key in the client's network settings)", raddr, msg.GetId())
	return true
}

// notePunchKey counts initiator when its accepted punch-hole request
// carries no or another key, while the check is off.
func (s *Server) notePunchKey(msg *pb.PunchHoleRequest, initiatorID string, panel bool) {
	if panel || s.keyCheck.Matches(msg.GetLicenceKey()) {
		return
	}
	s.keyCheck.Note(initiatorID)
}

// licenceMismatchResponse is hbbs's answer to a punch-hole request with
// another key; the RustDesk client shows "Key mismatch".
func licenceMismatchResponse() *pb.RendezvousMessage {
	return punchHoleFailureResponse(pb.PunchHoleResponse_LICENSE_MISMATCH)
}
