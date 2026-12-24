package signal

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"log"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/ratelimit"
	"google.golang.org/protobuf/proto"
)

// Before a connection an app asks over UDP which port its packets come from
// as the server sees them. It gives that port to the other computer, and the
// two can then reach each other directly over UDP.
//
// The sender's address of a UDP packet can be forged, so the server must be
// of no use to someone who wants to send traffic to others. It answers only
// the one question the apps ask, with the port and nothing else, one packet
// of at most 7 bytes for one of 3, and only so many to one address and in
// all. An app without an answer connects over TCP or the relay as before.

const (
	// portAsksPerMinute is how many questions of an address get an answer. An
	// app asks two to four times for a connection, and an office shares one
	// address.
	portAsksPerMinute = 240
	// portAsksPerSecond is how many get one from the whole server.
	portAsksPerSecond = 200
	// portAskCounters is how many counters all addresses share.
	portAskCounters = 1 << 16
	// portAskLogEvery is how often refused questions are logged at most.
	portAskLogEvery = 10 * time.Minute
)

// portQuestion is a RendezvousMessage with an empty TestNatRequest, the
// question as every app sends it.
var portQuestion = []byte{0xa2, 0x01, 0x00}

// portAsks counts the questions. It has a fixed size, so forged addresses
// can't make it grow: addresses that fall on the same counter share its
// limit, and a flood of them leaves apps without an answer instead of
// without a limit.
type portAsks struct {
	mu     sync.Mutex
	seed   maphash.Seed
	minute time.Time
	counts [portAskCounters]uint16
	second time.Time
	inAll  int
	// refused counts since the last line in the log
	refused int64
	logged  time.Time
}

func newPortAsks() *portAsks { return &portAsks{seed: maphash.MakeSeed()} }

// allow counts a question from host at now. log is how many were refused
// since the last line, when one is due, else 0.
func (a *portAsks) allow(host string, now time.Time) (ok bool, log int64) {
	// An IPv6 address counts as its /64
	i := maphash.String(a.seed, ratelimit.AddressKey(host)) % portAskCounters
	a.mu.Lock()
	defer a.mu.Unlock()
	if now.Sub(a.minute) >= time.Minute {
		a.minute, a.counts = now, [portAskCounters]uint16{}
	}
	if now.Sub(a.second) >= time.Second {
		a.second, a.inAll = now, 0
	}
	if a.counts[i] < portAsksPerMinute && a.inAll < portAsksPerSecond {
		a.counts[i]++
		a.inAll++
		return true, 0
	}
	a.refused++
	if now.Sub(a.logged) >= portAskLogEvery {
		log, a.refused, a.logged = a.refused, 0, now
	}
	return false, log
}

// answerPortAsk handles packet when it is an app's question for its UDP
// port, and reports whether it was. send takes the answer; it isn't called
// when a limit is reached, when the address is blocked and when the server
// lets every connection go over the relay.
func (s *Server) answerPortAsk(packet []byte, raddr *net.UDPAddr, send func(answer []byte)) bool {
	if !bytes.Equal(packet, portQuestion) {
		return false
	}
	host := raddr.IP.String()
	ok, refused := s.portAsks.allow(host, time.Now())
	if refused > 0 {
		log.Printf("[signal] Questions of apps for their UDP port got no answer: %d since the last line, over the limit of %d a minute for an address or %d a second in all. Those connections go over TCP or the relay",
			refused, portAsksPerMinute, portAsksPerSecond)
	}
	if !ok {
		return true
	}
	if c := s.cfg.ConnectionSettings(); c.AlwaysUseRelay || !c.P2PFirst {
		return true
	}
	if s.blocklist != nil && s.blocklist.IsIPBlocked(host) {
		return true
	}
	answer, err := proto.Marshal(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_TestNatResponse{
		TestNatResponse: &pb.TestNatResponse{Port: int32(raddr.Port)},
	}})
	if err == nil {
		send(answer)
	}
	return true
}

// capTunnelOverUDP is what an app lists when a tunnel over UDP loses nothing
// at its end (neodesk-client, kcp_stream.rs). Apps from before dropped what
// was still on its way when the other end closed, so a web page through a
// tunnel came back empty or cut off.
const capTunnelOverUDP = "tunnel_over_udp_v1"

// keepTunnelOffUDP has a tunnel go over TCP or the relay unless both apps
// list capTunnelOverUDP, by taking the caller's UDP port and its IPv6 address,
// which apps only use for UDP, out of the request.
func (s *Server) keepTunnelOffUDP(callerID, targetID string, msg *pb.PunchHoleRequest) {
	if msg.UdpPort == 0 && len(msg.SocketAddrV6) == 0 {
		return
	}
	switch msg.ConnType {
	case pb.ConnType_PORT_FORWARD, pb.ConnType_RDP:
		if !s.deviceLists(callerID, capTunnelOverUDP) || !s.deviceLists(targetID, capTunnelOverUDP) {
			msg.UdpPort, msg.SocketAddrV6 = 0, nil
		}
	}
}

// deviceLists reports whether the device's last sealed heartbeat lists the
// capability.
func (s *Server) deviceLists(id, capability string) bool {
	if s.db == nil || id == "" {
		return false
	}
	snap, err := s.db.GetTelemetrySnapshot(id, db.VerifiedIdentityKind)
	if err != nil || snap == nil || snap.Payload == "" {
		return false
	}
	var identity struct {
		Capabilities []string `json:"capabilities"`
	}
	return json.Unmarshal([]byte(snap.Payload), &identity) == nil && slices.Contains(identity.Capabilities, capability)
}
