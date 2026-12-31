package signal

import (
	"bytes"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	cryptopkg "github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/relay"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// liveHash claims both sides of uuid and returns its live caller secret
// hash.
func liveHash(t *testing.T, relayUUID string) relay.LivePair {
	t.Helper()
	if !relay.ClaimRelayPair(relayUUID) || !relay.ClaimRelayPair(relayUUID) {
		t.Fatal("both sides claim the ticket")
	}
	pair, ok := relay.New(nil).Live(relayUUID)
	if !ok {
		t.Fatal("the session is not live")
	}
	return pair
}

// TestTheCallerSecretGoesOnlyToTheInitiatorOverASecureChannel: a relay
// ticket that names an account carries the hash of a one-time secret, and
// the initiator gets the secret in its RelayResponse only when it asked on
// a secure TCP connection or through the console's bridge of a browser
// that came over HTTPS; a plain TCP client, a WebSocket and a bridge
// without HTTPS get none, so their sessions can't be vouched for
// (security review). The connection the request came on decides, not the
// one the address finds: a secure connection that holds the address gets
// nothing for a request that came on a plain one (second review).
func TestTheCallerSecretGoesOnlyToTheInitiatorOverASecureChannel(t *testing.T) {
	secure := &tcpPunchConn{secure: &cryptopkg.SecureTCPConn{Cipher: &cryptopkg.Cipher{}}}
	for _, c := range []struct {
		name   string
		from   *tcpPunchConn
		atAddr *tcpPunchConn
		secret bool
	}{
		{"secure TCP", secure, secure, true},
		{"the console's bridge of a browser on HTTPS", &tcpPunchConn{panel: true, panelTLS: true}, nil, true},
		{"the console's bridge of a browser without HTTPS", &tcpPunchConn{panel: true}, nil, false},
		{"plain TCP", &tcpPunchConn{}, nil, false},
		{"WebSocket", nil, nil, false},
		{"plain TCP while a secure connection holds the address", &tcpPunchConn{}, &tcpPunchConn{secure: &cryptopkg.SecureTCPConn{Cipher: &cryptopkg.Cipher{}}}, false},
		{"WebSocket while the bridge holds the address", nil, &tcpPunchConn{panel: true, panelTLS: true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
			srv.cfg.P2PFirst = false
			_, targetAddr := attachTestUDPPair(t, srv)
			putOnlinePeer(srv, "SECRTGT01", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)
			_, token := signedInController(t, database, "secret-"+uuid.NewString()[:8])
			initiator := udpAddr("203.0.113.80", 52000)
			atAddr := c.atAddr
			if atAddr == nil {
				atAddr = c.from
			}
			if atAddr != nil {
				atAddr.createdAt = time.Now()
				srv.tcpPunchConns.Store(normalizeAddrKey(initiator.String()), atAddr)
			}
			if c.from.isPanel() {
				// The bridge's proof names a signed-in viewer
				srv.panelConns.Store(normalizeAddrKey(initiator.String()), &panelConn{userID: 42, session: strings.Repeat("b8", 16)})
			}
			relayUUID := "secret-" + uuid.NewString()
			resp := srv.requestRelayTCP(&pb.RequestRelay{Id: "SECRTGT01", Uuid: relayUUID, Token: token}, initiator, peer.ConnTCP, c.from)
			rr := resp.GetRelayResponse()
			if rr == nil || rr.GetRefuseReason() != "" {
				t.Fatalf("relay answer %v", resp)
			}
			got := callerSecretOf(rr)
			pair := liveHash(t, relayUUID)
			if pair.CallerSecretHash == "" || pair.Account == 0 {
				t.Fatalf("the ticket names account %d with hash %q, want both", pair.Account, pair.CallerSecretHash)
			}
			if c.secret {
				if got == "" || relay.CallerSecretHash(got) != pair.CallerSecretHash {
					t.Fatalf("secret %q does not match the ticket's hash", got)
				}
				// It survives the wire: the field is in the encoded answer
				raw, _ := proto.Marshal(resp)
				var back pb.RendezvousMessage
				if err := proto.Unmarshal(raw, &back); err != nil || callerSecretOf(back.GetRelayResponse()) != got {
					t.Fatalf("the secret did not survive encoding: %v", err)
				}
			} else if got != "" {
				t.Fatalf("a %s got the secret", c.name)
			}
		})
	}
}

// TestAnAnonymousTicketHasNoSecret: a ticket without an account gets no
// secret and no hash; one with an account gets both, matching.
func TestAnAnonymousTicketHasNoSecret(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	anon := "anon-" + uuid.NewString()
	if adm := srv.admitSessionErr(nil, anon, "ANONINIT1", "SECRTGT02", 0, ""); adm.reason != "" || adm.secret != "" {
		t.Fatalf("anonymous admission %+v", adm)
	}
	if pair := liveHash(t, anon); pair.CallerSecretHash != "" {
		t.Fatalf("an anonymous ticket has hash %q", pair.CallerSecretHash)
	}
	named := "named-" + uuid.NewString()
	adm := srv.admitSessionErr(nil, named, "ANONINIT1", "SECRTGT02", 7, "")
	if adm.reason != "" || adm.secret == "" {
		t.Fatalf("admission with an account %+v", adm)
	}
	if pair := liveHash(t, named); pair.CallerSecretHash != relay.CallerSecretHash(adm.secret) {
		t.Fatalf("hash %q does not match the secret", pair.CallerSecretHash)
	}
}

// TestAGuestLinksTicketHasNoSecret: a guest's bridge names the account
// that made the link, but no console session, since nobody of that
// account watches; its ticket gets no secret, so the guest's session is
// never vouched for as that account. The web client of a signed-in
// viewer names its console session and gets one (second review).
func TestAGuestLinksTicketHasNoSecret(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	guest := "guest-" + uuid.NewString()
	if adm := srv.admitSessionErr(nil, guest, panelWebRemoteInitiatorID, "SECRTGT05", 7, ""); adm.reason != "" || adm.secret != "" {
		t.Fatalf("guest admission %+v", adm)
	}
	if pair := liveHash(t, guest); pair.Account != 7 || pair.CallerSecretHash != "" {
		t.Fatalf("the guest's ticket names account %d with hash %q, want 7 and none", pair.Account, pair.CallerSecretHash)
	}
	viewer := "viewer-" + uuid.NewString()
	adm := srv.admitSessionErr(nil, viewer, panelWebRemoteInitiatorID, "SECRTGT05", 7, strings.Repeat("c3", 16))
	if adm.reason != "" || adm.secret == "" {
		t.Fatalf("signed-in viewer's admission %+v", adm)
	}
	if pair := liveHash(t, viewer); pair.CallerSecretHash != relay.CallerSecretHash(adm.secret) {
		t.Fatalf("hash %q does not match the secret", pair.CallerSecretHash)
	}
}

// TestTheDevicesRelayResponseCarriesNoSecretOfItsOwn: the secret in a
// device's RelayResponse never reaches the initiator. Signal clears it and
// puts in the one it minted for the ticket, and only for an initiator on a
// secure channel.
func TestTheDevicesRelayResponseCarriesNoSecretOfItsOwn(t *testing.T) {
	for _, secure := range []bool{true, false} {
		srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
		initiatorAddr := udpAddr("127.0.0.1", 52010)
		targetAddr := udpAddr("198.51.100.120", 58100)
		putOnlinePeer(srv, "SECRTGT03", targetAddr.IP.String(), targetAddr.Port, peer.ConnTCP)
		client, server := net.Pipe()
		t.Cleanup(func() { client.Close(); server.Close() })
		got := make(chan *pb.RendezvousMessage, 1)
		go func() {
			msg, err := codec.ReadRawProto(client, 5*time.Second)
			if err != nil {
				return
			}
			got <- msg
		}()
		pc := &tcpPunchConn{conn: server, panel: true, panelTLS: secure, createdAt: time.Now()}
		srv.tcpPunchConns.Store(normalizeAddrKey(initiatorAddr.String()), pc)
		srv.storePendingRelayFor("SECRTGT03", initiatorAddr, initiatorAddr, "", panelWebRemoteInitiatorID, 42, "console-42", pc)
		relayUUID := "devsecret-" + uuid.NewString()
		rr := &pb.RelayResponse{SocketAddr: cryptopkg.EncodeAddr(initiatorAddr), Uuid: relayUUID, Union: &pb.RelayResponse_Id{Id: "SECRTGT03"}}
		setCallerSecret(rr, "chosen-by-the-device")
		srv.handleRelayResponseForward(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{RelayResponse: rr}}, targetAddr)
		var fwd *pb.RendezvousMessage
		select {
		case fwd = <-got:
		case <-time.After(15 * time.Second):
			t.Fatal("nothing forwarded")
		}
		secret := callerSecretOf(fwd.GetRelayResponse())
		pair := liveHash(t, relayUUID)
		if secret == "chosen-by-the-device" {
			t.Fatal("the device's secret reached the initiator")
		}
		if secure && (secret == "" || relay.CallerSecretHash(secret) != pair.CallerSecretHash) {
			t.Fatalf("secure initiator: secret %q, ticket hash %q", secret, pair.CallerSecretHash)
		}
		if !secure && secret != "" {
			t.Fatal("a plain initiator got the secret")
		}
	}
}

// TestTheSecretNeverGoesOverUDP: a message on its way out over UDP loses
// its secret.
func TestTheSecretNeverGoesOverUDP(t *testing.T) {
	msg := &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{RelayResponse: &pb.RelayResponse{Uuid: "u"}}}
	setCallerSecret(msg.GetRelayResponse(), "s3cret")
	if callerSecretOf(msg.GetRelayResponse()) != "s3cret" {
		t.Fatal("set and read back")
	}
	stripCallerSecret(msg)
	if callerSecretOf(msg.GetRelayResponse()) != "" {
		t.Fatal("strip left the secret")
	}
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	recv, addr := attachTestUDPPair(t, srv)
	setCallerSecret(msg.GetRelayResponse(), "s3cret")
	if !srv.sendUDPLocal(msg, addr) {
		t.Fatal("send")
	}
	if back := readUDPRendezvous(t, recv); callerSecretOf(back.GetRelayResponse()) != "" {
		t.Fatal("the secret went out over UDP")
	}
}

// TestAnAdmittedSessionsForwardCarriesNoDeviceSecret: when the session was
// admitted already (the initiator got its secret at RequestRelay), the
// device's RelayResponse is passed on without any secret, also to an
// initiator on the console's bridge.
func TestAnAdmittedSessionsForwardCarriesNoDeviceSecret(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	initiatorAddr := udpAddr("127.0.0.1", 52020)
	targetAddr := udpAddr("198.51.100.121", 58101)
	putOnlinePeer(srv, "SECRTGT04", targetAddr.IP.String(), targetAddr.Port, peer.ConnTCP)
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close(); server.Close() })
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 64*1024)
		n, err := client.Read(buf)
		if err == nil {
			got <- buf[:n]
		}
	}()
	pc := &tcpPunchConn{conn: server, panel: true, panelTLS: true, createdAt: time.Now()}
	srv.tcpPunchConns.Store(normalizeAddrKey(initiatorAddr.String()), pc)
	relayUUID := "admitted-" + uuid.NewString()
	if adm := srv.admitSessionErr(nil, relayUUID, panelWebRemoteInitiatorID, "SECRTGT04", 42, "console-42"); adm.reason != "" {
		t.Fatalf("admission %+v", adm)
	}
	srv.storePendingRelayFor("SECRTGT04", initiatorAddr, initiatorAddr, relayUUID, panelWebRemoteInitiatorID, 42, "console-42", pc)
	rr := &pb.RelayResponse{SocketAddr: cryptopkg.EncodeAddr(initiatorAddr), Uuid: relayUUID, Union: &pb.RelayResponse_Id{Id: "SECRTGT04"}}
	setCallerSecret(rr, "chosen-by-the-device")
	srv.handleRelayResponseForward(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{RelayResponse: rr}}, targetAddr)
	select {
	case raw := <-got:
		if strings.Contains(string(raw), "chosen-by-the-device") {
			t.Fatal("the device's secret reached the initiator")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("nothing forwarded")
	}
}

// readForwarded reads the first RendezvousMessage written on client.
func readForwarded(client net.Conn) <-chan *pb.RendezvousMessage {
	got := make(chan *pb.RendezvousMessage, 1)
	go func() {
		msg, err := codec.ReadRawProto(client, 3*time.Second)
		if err == nil {
			got <- msg
		}
	}()
	return got
}

// TestTheSecretGoesOnlyToTheConnectionThePunchCameOn: the secret of a
// ticket the target's RelayResponse makes goes to the connection the punch
// request came on, as its pending entry recorded it, never to whatever
// connection holds the address when the answer comes: not to the
// console's bridge that took the address of a UDP punch, nor to a new
// connection on a reused port after the request's own one closed (second
// review).
func TestTheSecretGoesOnlyToTheConnectionThePunchCameOn(t *testing.T) {
	for _, c := range []struct {
		name string
		// own is the request's connection (nil: it came over UDP); closed
		// that it is gone when the answer comes
		own    bool
		closed bool
		secret bool
	}{
		{"the request's own connection", true, false, true},
		{"a bridge at the address of a UDP punch", false, false, false},
		{"a new connection on the address of a closed one", true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
			initiatorAddr := udpAddr("127.0.0.1", 52030)
			targetAddr := udpAddr("198.51.100.122", 58102)
			putOnlinePeer(srv, "SECRTGT06", targetAddr.IP.String(), targetAddr.Port, peer.ConnTCP)
			var from *tcpPunchConn
			var client net.Conn
			if c.own {
				ownClient, ownServer := net.Pipe()
				t.Cleanup(func() { ownClient.Close(); ownServer.Close() })
				from = &tcpPunchConn{conn: ownServer, panel: true, panelTLS: true, createdAt: time.Now()}
				srv.tcpPunchConns.Store(normalizeAddrKey(initiatorAddr.String()), from)
				client = ownClient
			}
			srv.storePendingRelayFor("SECRTGT06", initiatorAddr, initiatorAddr, "", panelWebRemoteInitiatorID, 42, strings.Repeat("d4", 16), from)
			if !c.own || c.closed {
				if c.closed {
					from.conn.Close()
				}
				// Another bridge of a browser on HTTPS holds the address now
				other, otherServer := net.Pipe()
				t.Cleanup(func() { other.Close(); otherServer.Close() })
				srv.tcpPunchConns.Store(normalizeAddrKey(initiatorAddr.String()), &tcpPunchConn{conn: otherServer, panel: true, panelTLS: true, createdAt: time.Now()})
				client = other
			}
			got := readForwarded(client)
			relayUUID := "own-" + uuid.NewString()
			srv.handleRelayResponseForward(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{RelayResponse: &pb.RelayResponse{
				SocketAddr: cryptopkg.EncodeAddr(initiatorAddr), Uuid: relayUUID, Union: &pb.RelayResponse_Id{Id: "SECRTGT06"},
			}}}, targetAddr)
			var fwd *pb.RendezvousMessage
			select {
			case fwd = <-got:
			case <-time.After(15 * time.Second):
				t.Fatal("nothing forwarded")
			}
			secret := callerSecretOf(fwd.GetRelayResponse())
			pair := liveHash(t, relayUUID)
			if c.secret && (secret == "" || relay.CallerSecretHash(secret) != pair.CallerSecretHash) {
				t.Fatalf("secret %q, ticket hash %q", secret, pair.CallerSecretHash)
			}
			if !c.secret && secret != "" {
				t.Fatal("another connection got the secret")
			}
		})
	}
}

// TestAnAnswerWithoutIdComesOnlyFromThePendingTarget: a RelayResponse
// without an id takes the target of the pending session it matches only
// when it comes from that target; another registered device, or a sender
// at another address, gets no ticket that names the session's account and
// nothing reaches the initiator (second review).
func TestAnAnswerWithoutIdComesOnlyFromThePendingTarget(t *testing.T) {
	for _, c := range []struct {
		name   string
		sender *net.UDPAddr
		ok     bool
	}{
		{"the target", udpAddr("198.51.100.123", 58103), true},
		{"another registered device", udpAddr("198.51.100.124", 58104), false},
		{"an unregistered sender elsewhere", udpAddr("203.0.113.125", 58105), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
			initiatorAddr := udpAddr("127.0.0.1", 52040)
			putOnlinePeer(srv, "SECRTGT07", "198.51.100.123", 58103, peer.ConnTCP)
			putOnlinePeer(srv, "OTHERDEV7", "198.51.100.124", 58104, peer.ConnTCP)
			client, server := net.Pipe()
			t.Cleanup(func() { client.Close(); server.Close() })
			from := &tcpPunchConn{conn: server, panel: true, panelTLS: true, createdAt: time.Now()}
			srv.tcpPunchConns.Store(normalizeAddrKey(initiatorAddr.String()), from)
			srv.storePendingRelayFor("SECRTGT07", initiatorAddr, initiatorAddr, "", panelWebRemoteInitiatorID, 42, strings.Repeat("e5", 16), from)
			got := readForwarded(client)
			relayUUID := "noid-" + uuid.NewString()
			srv.handleRelayResponseForward(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{RelayResponse: &pb.RelayResponse{
				SocketAddr: cryptopkg.EncodeAddr(initiatorAddr), Uuid: relayUUID,
			}}}, c.sender)
			admitted := srv.ticketStore().Admitted(relayUUID, panelWebRemoteInitiatorID, "SECRTGT07")
			if admitted != c.ok {
				t.Fatalf("ticket for the pending target admitted = %v, want %v", admitted, c.ok)
			}
			select {
			case fwd := <-got:
				if !c.ok {
					t.Fatalf("the initiator got %v", fwd)
				}
			case <-time.After(500 * time.Millisecond):
				if c.ok {
					t.Fatal("nothing forwarded")
				}
			}
		})
	}
}

// The caller secret is a field of the generated RelayResponse since the Go
// code was regenerated (#804). Before, signal wrote it by hand as an
// unknown field 1001 after the message's known fields. The bytes on the
// wire are the same both ways, and bytes written the old way read back.
func TestTheCallerSecretFieldHasTheBytesTheUnknownFieldHad(t *testing.T) {
	rr := &pb.RelayResponse{Uuid: "8f1c2b8e-6f43-4b8e-9d2b-3d6f2a1c0b7e", RelayServer: "relay.example.com:21117", Version: "1.6.0"}
	plain, err := proto.MarshalOptions{Deterministic: true}.Marshal(rr)
	if err != nil {
		t.Fatal(err)
	}
	old := protowire.AppendTag(append([]byte(nil), plain...), 1001, protowire.BytesType)
	old = protowire.AppendString(old, "the-secret")

	setCallerSecret(rr, "the-secret")
	now, err := proto.MarshalOptions{Deterministic: true}.Marshal(rr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(now, old) {
		t.Fatalf("the secret is written as\n%x\nnot as before\n%x", now, old)
	}
	var back pb.RelayResponse
	if err := proto.Unmarshal(old, &back); err != nil {
		t.Fatal(err)
	}
	if got := callerSecretOf(&back); got != "the-secret" || len(back.ProtoReflect().GetUnknown()) != 0 {
		t.Fatalf("read back %q with unknown bytes %x", got, back.ProtoReflect().GetUnknown())
	}
	// A field 1001 of another wire type stays unknown, and clearing drops it
	odd := protowire.AppendVarint(protowire.AppendTag(append([]byte(nil), plain...), 1001, protowire.VarintType), 7)
	var strange pb.RelayResponse
	if err := proto.Unmarshal(odd, &strange); err != nil {
		t.Fatal(err)
	}
	clearCallerSecret(&strange)
	if len(strange.ProtoReflect().GetUnknown()) != 0 || callerSecretOf(&strange) != "" {
		t.Fatalf("a varint field 1001 survived the clearing: %x", strange.ProtoReflect().GetUnknown())
	}
}
