package signal

import (
	"log"
	"net"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/kxseen"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// refuseAppTooOld answers every request on a secure channel whose key
// exchange version is below the server's minimum (Settings, Joining,
// Oldest key exchange). It goes out as other_failure and refuse_reason,
// which the apps show as they are, so a person with an old app reads
// why. "not allowed" keeps NeoDesk's and RustDesk's apps from trying again
// by themselves. The console's viewer never runs the secure channel and so never
// gets it; its own refusal of an old device is device_too_old.
const refuseAppTooOld = "This server needs a newer app, older ones are not allowed. Update the app and try again."

// refuseNeedsNeoDesk is the answer at minimum 2, which no RustDesk app
// meets: updating it would not help.
const refuseNeedsNeoDesk = "This server needs a current NeoDesk app. RustDesk and older NeoDesk apps are not allowed."

func (s *Server) kxRefusalText() string {
	if s.cfg.MinKxVersion() >= crypto.KxVersion2 {
		return refuseNeedsNeoDesk
	}
	return refuseAppTooOld
}

// SetKxBook sets where the key exchange version each identified device
// ran on its secure channel is noted; nil notes nothing.
func (s *Server) SetKxBook(b *kxseen.Book) {
	s.kxBook = b
}

// kxBelowMinimum reports whether a secure channel runs a key exchange
// version older than the server's minimum.
func (s *Server) kxBelowMinimum(sc *crypto.SecureTCPConn) bool {
	return sc != nil && sc.KxVersion() < s.cfg.MinKxVersion()
}

// noteKx notes the key exchange version of the secure channel from runs,
// for the device id: the one bound to the channel by its RegisterPk, or
// the controller a punch-hole or relay request was authorized for. Plain
// channels (old clients, the console's bridge) run no key exchange and
// note nothing.
func (s *Server) noteKx(from *tcpPunchConn, id string) {
	if from == nil || from.secure == nil && from.ws == nil || from.panel || id == "" || id == sharedNATInitiatorID || id == panelWebRemoteInitiatorID {
		return
	}
	version := crypto.KxVersion2 // the only one on a WebSocket
	if from.secure != nil {
		version = from.secure.KxVersion()
	}
	s.kxBook.Note(id, version, kxseen.SourceSignal)
}

// kxRefusal is the answer to msg on a secure channel below the minimum:
// a punch-hole or relay request gets the refusal text, anything else
// nothing (the channel closes). The version is noted for the device the
// address belongs to, so the setting's list shows who was shut out.
func (s *Server) kxRefusal(msg *pb.RendezvousMessage, sc *crypto.SecureTCPConn, raddr net.Addr) *pb.RendezvousMessage {
	udp, _ := net.ResolveUDPAddr("udp", raddr.String())
	id := s.peerIDForAddr(udp)
	if id == "" && msg.GetPunchHoleRequest() != nil {
		if e := s.authorizeViaUdpPortHint(udp, msg.GetPunchHoleRequest().GetUdpPort()); e != nil {
			id = e.ID
		}
	}
	if id != "" {
		s.kxBook.Note(id, sc.KxVersion(), kxseen.SourceSignal)
	}
	log.Printf("[signal] secure channel from %s (%s) runs key exchange version %d, below the minimum %d: refused",
		raddr, id, sc.KxVersion(), s.cfg.MinKxVersion())
	switch {
	case msg.GetPunchHoleRequest() != nil:
		return &pb.RendezvousMessage{
			Union: &pb.RendezvousMessage_PunchHoleResponse{
				PunchHoleResponse: &pb.PunchHoleResponse{
					Failure:      pb.PunchHoleResponse_OFFLINE,
					OtherFailure: s.kxRefusalText(),
				},
			},
		}
	case msg.GetRequestRelay() != nil:
		refusal := relayRefusedResponse(s.kxRefusalText(), "")
		refusal.GetRelayResponse().Uuid = msg.GetRequestRelay().GetUuid()
		return refusal
	}
	return nil
}
