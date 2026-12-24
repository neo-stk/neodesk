package signal

import (
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	cryptopkg "github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"google.golang.org/protobuf/proto"
)

// ask hands srv a packet from addr and returns its answers.
func ask(srv *Server, packet []byte, addr *net.UDPAddr) (handled bool, answers [][]byte) {
	handled = srv.answerPortAsk(packet, addr, func(a []byte) { answers = append(answers, a) })
	return handled, answers
}

func portServer(t *testing.T) *Server {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.cfg.P2PFirst = true
	// What the answer over TCP announces must not get into this one
	srv.cfg.RendezvousServers = "id.example:21116"
	return srv
}

func TestAnAppHearsItsUDPPortAndNothingElse(t *testing.T) {
	question, err := proto.Marshal(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_TestNatRequest{TestNatRequest: &pb.TestNatRequest{}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, port := range []int{1, 1023, 21116, 65535} {
		handled, answers := ask(portServer(t), question, udpAddr("203.0.113.7", port))
		if !handled || len(answers) != 1 {
			t.Fatalf("port %d: handled %v, %d answers, want one", port, handled, len(answers))
		}
		if len(answers[0]) > 7 {
			t.Errorf("port %d: the answer has %d bytes", port, len(answers[0]))
		}
		got, want := &pb.RendezvousMessage{}, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_TestNatResponse{TestNatResponse: &pb.TestNatResponse{Port: int32(port)}}}
		if err := proto.Unmarshal(answers[0], got); err != nil || !proto.Equal(got, want) {
			t.Errorf("port %d: the answer is %v (%v)", port, got, err)
		}
	}
}

func TestOnlyTheAppsOwnQuestionGetsAPort(t *testing.T) {
	srv := portServer(t)
	recv, addr := attachTestUDPPair(t, srv)
	msg := &pb.RendezvousMessage{Union: &pb.RendezvousMessage_TestNatRequest{TestNatRequest: &pb.TestNatRequest{Serial: 1}}}
	withSerial, _ := proto.Marshal(msg)
	for _, packet := range [][]byte{nil, {0xa2, 0x01}, append([]byte{}, append(portQuestion, 0)...), append(portQuestion[:3:3], portQuestion...), withSerial} {
		if handled, answers := ask(srv, packet, addr); handled || len(answers) > 0 {
			t.Errorf("% x: handled %v, %d answers", packet, handled, len(answers))
		}
	}
	srv.handleUDPMessage(msg, addr)
	expectNoUDP(t, recv, "a question with a serial")
}

func TestNoPortWhenEverythingGoesOverTheRelay(t *testing.T) {
	srv := portServer(t)
	srv.cfg.AlwaysUseRelay = true
	if handled, answers := ask(srv, portQuestion, udpAddr("203.0.113.7", 40000)); !handled || len(answers) > 0 {
		t.Errorf("handled %v, %d answers", handled, len(answers))
	}
}

// No answer goes out over the limits, whatever the addresses are, and the
// log hears of it once in a while.
func TestPortAsksAreLimited(t *testing.T) {
	start := time.Now()
	count := func(a *portAsks, n int, host func(i int) string, at func(i int) time.Time) (allowed, lines int) {
		for i := range n {
			ok, refused := a.allow(host(i), at(i))
			if ok {
				allowed++
			}
			if refused > 0 {
				lines++
			}
		}
		return allowed, lines
	}
	slowly := func(i int) time.Time { return start.Add(time.Duration(i) * time.Minute / 6001) }

	one, lines := count(newPortAsks(), 6000, func(int) string { return "203.0.113.7" }, slowly)
	if one != portAsksPerMinute || lines != 1 {
		t.Errorf("one address: %d answers and %d lines in a minute", one, lines)
	}
	net64, _ := count(newPortAsks(), 6000, func(i int) string { return "2001:db8::" + strconv.FormatInt(int64(i+1), 16) }, slowly)
	if net64 != portAsksPerMinute {
		t.Errorf("one IPv6 /64: %d answers in a minute", net64)
	}
	many := func(i int) string { return net.IPv4(100, byte(i>>16), byte(i>>8), byte(i)).String() }
	all, lines := count(newPortAsks(), 100_000, many, func(int) time.Time { return start })
	if all != portAsksPerSecond || lines != 1 {
		t.Errorf("many addresses at once: %d answers and %d lines", all, lines)
	}

	// After the flood it goes on
	a := newPortAsks()
	count(a, 100_000, many, func(int) time.Time { return start })
	if ok, _ := a.allow("203.0.113.7", start.Add(time.Second)); !ok {
		t.Error("refused a second after the flood")
	}
}

// Only a target that answered over UDP listens there.
func TestTheCallerHearsWhetherTheTargetListensOnUDP(t *testing.T) {
	for _, viaUDP := range []bool{true, false} {
		srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
		recv, initiator := attachTestUDPPair(t, srv)
		putPunchTarget(t, srv, "PHSTGT05", udpAddr("203.0.113.94", 40000))
		srv.peers.Put(&peer.Entry{ID: "CALLER01", IP: initiator.String(), UDPAddr: initiator, LastReg: time.Now()})
		srv.storePendingUUID("PHSTGT05", initiator, "", "CALLER01")
		srv.handlePunchHoleSent(&pb.PunchHoleSent{Id: "PHSTGT05", SocketAddr: cryptopkg.EncodeAddr(initiator)}, udpAddr("203.0.113.94", 40001), viaUDP)
		if phr := readUDPRendezvous(t, recv).GetPunchHoleResponse(); phr == nil || phr.IsUdp != viaUDP {
			t.Errorf("over UDP %v: %+v", viaUDP, phr)
		}
	}
}

// A tunnel goes over UDP only between two apps that list the ability; every
// other session does with any app.
func TestTunnelsGoOverUDPOnlyWhereNothingGetsLost(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	for id, lists := range map[string]string{"NEWAPP01": `"chat","tunnel_over_udp_v1"`, "NEWAPP02": `"tunnel_over_udp_v1"`, "OLDAPP01": `"chat"`} {
		if err := srv.db.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: id, Kind: db.VerifiedIdentityKind,
			Payload: `{"product_sku":"desktop","capabilities":[` + lists + `]}`}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, caller, target string
		kind                 pb.ConnType
		direct               bool
	}{
		{"desktop between apps without it", "OLDAPP01", "UNKNOWN1", pb.ConnType_DEFAULT_CONN, true},
		{"files between apps without it", "OLDAPP01", "UNKNOWN1", pb.ConnType_FILE_TRANSFER, true},
		{"tunnel between apps with it", "NEWAPP01", "NEWAPP02", pb.ConnType_PORT_FORWARD, true},
		{"RDP between apps with it", "NEWAPP01", "NEWAPP02", pb.ConnType_RDP, true},
		{"tunnel to an app without it", "NEWAPP01", "OLDAPP01", pb.ConnType_PORT_FORWARD, false},
		{"RDP to an unknown app", "NEWAPP01", "UNKNOWN1", pb.ConnType_RDP, false},
		{"tunnel from an app without it", "OLDAPP01", "NEWAPP01", pb.ConnType_PORT_FORWARD, false},
		{"tunnel from an unknown caller", "", "NEWAPP01", pb.ConnType_PORT_FORWARD, false},
	} {
		msg := &pb.PunchHoleRequest{ConnType: c.kind, UdpPort: 40000, SocketAddrV6: []byte{1}}
		srv.keepTunnelOffUDP(c.caller, c.target, msg)
		if port, v6 := msg.UdpPort == 40000, len(msg.SocketAddrV6) > 0; port != c.direct || v6 != c.direct {
			t.Errorf("%s: with the UDP port %v and the IPv6 address %v, want %v", c.name, port, v6, c.direct)
		}
	}
}
