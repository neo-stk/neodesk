package signal

import (
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/metrics"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// SetMetrics sets the recorder of punch-hole and relay requests (nil:
// none). Call it before Start.
func (s *Server) SetMetrics(m *metrics.RendezvousMetrics) {
	s.rendezvous = m
}

// observeRendezvous counts a punch-hole or relay request that came over
// transport and returns the function to call with the immediate answer
// (nil when the answer comes later): it ends the timing and counts the
// answer when it is a failure.
func (s *Server) observeRendezvous(msg *pb.RendezvousMessage, transport string) func(*pb.RendezvousMessage) {
	if s.rendezvous == nil {
		return func(*pb.RendezvousMessage) {}
	}
	kind := metrics.RendezvousPunchHole
	if msg.GetRequestRelay() != nil {
		kind = metrics.RendezvousRelay
	}
	done := s.rendezvous.Request(kind, transport)
	return func(resp *pb.RendezvousMessage) {
		done()
		s.countRendezvousFailure(resp)
	}
}

// countRendezvousFailure counts resp when it refuses a punch-hole or relay
// request. Answers that go out over UDP pass here from sendUDPLocal.
func (s *Server) countRendezvousFailure(resp *pb.RendezvousMessage) {
	if s.rendezvous == nil || resp == nil {
		return
	}
	if kind, reason, failed := rendezvousFailure(resp); failed {
		s.rendezvous.Failure(kind, reason)
	}
}

// rendezvousFailure says whether resp refuses a request, of which kind and
// why, as a word of a fixed set.
func rendezvousFailure(resp *pb.RendezvousMessage) (kind, reason string, failed bool) {
	if phr := resp.GetPunchHoleResponse(); phr != nil {
		if phr.GetOtherFailure() != "" {
			return metrics.RendezvousPunchHole, "refused", true
		}
		if len(phr.GetSocketAddr()) > 0 || len(phr.GetSocketAddrV6()) > 0 || phr.GetWebrtcSdpAnswer() != "" || phr.Union != nil {
			return "", "", false
		}
		return metrics.RendezvousPunchHole, strings.ToLower(phr.GetFailure().String()), true
	}
	if rr := resp.GetRelayResponse(); rr != nil && rr.GetRefuseReason() != "" {
		return metrics.RendezvousRelay, relayRefusal(rr.GetRefuseReason()), true
	}
	return "", "", false
}

// relayRefusal turns a relay refusal's text into a label value.
func relayRefusal(reason string) string {
	switch reason {
	case refuseTargetOffline:
		return "offline"
	case refuseInitiatorNotAuthorized:
		return "not_authorized"
	case refuseBillingSuspended, refuseBillingBlocked:
		return "billing"
	case refuseRelayTicketRejected:
		return "ticket_rejected"
	case refuseRelayUnavailable:
		return "relay_unavailable"
	}
	return "refused"
}
