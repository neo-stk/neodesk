package signal

import (
	"fmt"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	cryptopkg "github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/ratelimit"
)

// allowedConns is how many of n new connections from host the server takes.
func allowedConns(srv *Server, host string, n int) int {
	taken := 0
	for range n {
		if srv.allowSignalConnection(host) {
			taken++
		}
	}
	return taken
}

func limitedServer(t *testing.T, limit int) *Server {
	t.Helper()
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	limiter := ratelimit.NewIPLimiter(limit, time.Minute, time.Minute)
	t.Cleanup(limiter.Stop)
	srv.SetRateLimiter(limiter)
	return srv
}

// Both ends of a session get the higher limit once it was admitted over
// TCP; an address that only sends requests keeps the limit itself.
func TestSessionsRaiseTheConnectionLimitOfBothAddresses(t *testing.T) {
	srv := limitedServer(t, 2)
	putOnlinePeer(srv, "KNOWNTGT1", "203.0.113.80", 52000, peer.ConnTCP)
	putOnlinePeer(srv, "KNOWNINI1", "198.51.100.90", 51000, peer.ConnTCP)
	caller, stranger := udpAddr("198.51.100.90", 51000), udpAddr("192.0.2.7", 51000)

	for _, addr := range []string{"198.51.100.90", "203.0.113.80"} {
		if srv.known.has(addr, time.Now()) {
			t.Fatalf("%s is known by its registration alone", addr)
		}
	}
	ask := func(from string, port int) {
		srv.handleRequestRelayTCP(&pb.RequestRelay{Id: "KNOWNTGT1", Uuid: "known-" + from}, udpAddr(from, port), peer.ConnTCP)
	}
	ask("198.51.100.90", 51000)
	ask("192.0.2.7", 51000)
	answer := func(from string) {
		srv.handleRelayResponseForward(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{RelayResponse: &pb.RelayResponse{
			SocketAddr: cryptopkg.EncodeAddr(caller),
			Uuid:       "known-198.51.100.90",
			Union:      &pb.RelayResponse_Id{Id: "KNOWNTGT1"},
		}}}, udpAddr(from, 52001))
	}
	answer(stranger.IP.String())
	answer("203.0.113.80")

	for host, want := range map[string]int{
		"198.51.100.90": 2 * knownConnsPerLimit,
		"203.0.113.80":  2 * knownConnsPerLimit,
		"192.0.2.7":     2,
	} {
		if got := allowedConns(srv, host, 2*knownConnsPerLimit+5); got != want {
			t.Errorf("%s: %d connections in a minute, want %d", host, got, want)
		}
	}
}

// A device's answer over UDP can come from a forged sender.
func TestAnswerOverUDPDoesNotMakeAnAddressKnown(t *testing.T) {
	srv := limitedServer(t, 2)
	putPunchTarget(t, srv, "KNOWNTGT2", udpAddr("203.0.113.92", 40000))
	initiator := udpAddr("198.51.100.12", 41000)
	srv.storePendingUUID("KNOWNTGT2", initiator, "", "KNOWNINI2")
	sent := &pb.PunchHoleSent{Id: "KNOWNTGT2", SocketAddr: cryptopkg.EncodeAddr(initiator)}

	srv.handlePunchHoleSent(sent, udpAddr("203.0.113.92", 40000), true)
	if srv.known.has("203.0.113.92", time.Now()) {
		t.Fatal("known after an answer over UDP")
	}
	srv.handlePunchHoleSent(sent, udpAddr("203.0.113.92", 40001), false)
	if !srv.known.has("203.0.113.92", time.Now()) {
		t.Fatal("not known after an answer over TCP")
	}
}

// ALLOW_LEGACY_OUTBOUND admits a controller without an identity.
func TestControllerWithoutIdentityKeepsTheLowLimit(t *testing.T) {
	srv := limitedServer(t, 2)
	srv.cfg.AllowLegacyOutbound = true
	putOnlinePeer(srv, "KNOWNTGT3", "203.0.113.81", 52000, peer.ConnTCP)
	resp := srv.handleRequestRelayTCP(&pb.RequestRelay{Id: "KNOWNTGT3", Uuid: "known-legacy"}, udpAddr("192.0.2.8", 51000), peer.ConnTCP)
	if rr := resp.GetRelayResponse(); rr == nil || rr.RefuseReason != "" {
		t.Fatalf("legacy controller refused: %+v", resp)
	}
	if srv.known.has("192.0.2.8", time.Now()) {
		t.Fatal("a controller without an identity made its address known")
	}
}

func TestKnownAddressesExpireAndStayBounded(t *testing.T) {
	k := newKnownAddresses(time.Hour, 3)
	start := time.Now()
	for i := range 50 {
		k.note(fmt.Sprintf("192.0.2.%d", i), start.Add(time.Duration(i)*time.Second))
	}
	now := start.Add(50 * time.Second)
	if len(k.seen) != 3 || !k.has("192.0.2.49", now) || !k.has("192.0.2.48", now) || !k.has("192.0.2.47", now) {
		t.Fatalf("a full list kept %v, want the last three", k.seen)
	}
	if k.has("192.0.2.49", start.Add(2*time.Hour)) {
		t.Fatal("an address is known two hours after its last session")
	}
}

// One computer commonly has a whole IPv6 /64.
func TestIPv6ConnectionsCountByNetwork(t *testing.T) {
	srv := limitedServer(t, 2)
	taken := 0
	for i := range 10 {
		taken += allowedConns(srv, fmt.Sprintf("2001:db8:1:2::%x", i+1), 1)
	}
	if taken != 2 {
		t.Fatalf("%d connections from one /64, want 2", taken)
	}
	if allowedConns(srv, "2001:db8:1:3::1", 1) != 1 {
		t.Fatal("another /64 was limited too")
	}
}
