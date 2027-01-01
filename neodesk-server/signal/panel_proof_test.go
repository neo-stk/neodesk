package signal

import (
	"bytes"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/relay"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// serveTCPOnLoopback runs srv's TCP connection handling on a loopback
// listener and returns its address.
func serveTCPOnLoopback(t *testing.T, srv *Server) string {
	t.Helper()
	kp, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	srv.kp = kp
	if srv.ctx == nil {
		srv.ctx = t.Context()
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.handleTCPConn(conn)
		}
	}()
	return ln.Addr().String()
}

// relayRequestOverTCP connects to addr from loopback as a plain client:
// it reads the server's KeyExchange, writes first as it is (nothing when
// nil), sends a RequestRelay for target and returns the answer, or the
// read's error when the server closed the connection.
func relayRequestOverTCP(t *testing.T, addr string, first []byte, target string) (*pb.RelayResponse, error) {
	t.Helper()
	return relayRequestOverTCPWithUUID(t, addr, first, target, "panel-proof-"+target)
}

// relayRequestOverTCPWithUUID is relayRequestOverTCP with the request's
// relay uuid: a ticket is bound to the account that asked for it first,
// so another account's session needs a uuid of its own, as the browser
// makes one per session.
func relayRequestOverTCPWithUUID(t *testing.T, addr string, first []byte, target, uuid string) (*pb.RelayResponse, error) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if ke, err := codec.ReadRawProto(conn, 5*time.Second); err != nil || ke.GetKeyExchange() == nil {
		t.Fatalf("server KeyExchange: %v %v", ke, err)
	}
	if first != nil {
		if _, err := conn.Write(first); err != nil {
			t.Fatalf("write first frame: %v", err)
		}
	}
	if err := codec.WriteRawProto(conn, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{
		RequestRelay: &pb.RequestRelay{Id: target, Uuid: uuid},
	}}); err != nil {
		t.Fatalf("write RequestRelay: %v", err)
	}
	resp, err := codec.ReadRawProto(conn, 5*time.Second)
	if err != nil {
		return nil, err
	}
	if resp.GetRelayResponse() == nil {
		t.Fatalf("answer = %v, want a RelayResponse", resp)
	}
	return resp.GetRelayResponse(), nil
}

// A client on a loopback address is any client unless its connection
// starts with the panel proof: enrollment, the login-only rule and bans
// apply to it. With the proof the same request is the panel's web client.
func TestLoopbackClientNeedsThePanelProof(t *testing.T) {
	cases := []struct {
		name  string
		mode  string
		setup func(srv *Server)
	}{
		{"managed enrollment", config.EnrollmentModeManaged, func(*Server) {}},
		{"logged-in-only initiator", config.EnrollmentModeOpen, func(srv *Server) { srv.cfg.LoggedInOnlyInitiator = true }},
		{"operator-only outbound", config.EnrollmentModeOpen, func(srv *Server) { srv.cfg.OperatorOnlyOutbound = true }},
		{"banned peer on the address", config.EnrollmentModeOpen, func(srv *Server) {
			putOnlinePeer(srv, "BANNEDLOOP1", "127.0.0.1", 40001, peer.ConnTCP)
			srv.peers.SetBanned("BANNEDLOOP1", true)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newTestSignalServer(t, tc.mode)
			putOnlinePeer(srv, "TGTPROOF1", "203.0.113.70", 52000, peer.ConnTCP)
			tc.setup(srv)
			addr := serveTCPOnLoopback(t, srv)

			rr, err := relayRequestOverTCP(t, addr, nil, "TGTPROOF1")
			if err != nil {
				t.Fatalf("without the proof: %v", err)
			}
			if rr.RefuseReason != refuseInitiatorNotAuthorized {
				t.Fatalf("without the proof: refuse reason %q, want %q", rr.RefuseReason, refuseInitiatorNotAuthorized)
			}

			rr, err = relayRequestOverTCP(t, addr, srv.PanelProofForBrowser(0, "", false, ""), "TGTPROOF1")
			if err != nil {
				t.Fatalf("with the proof: %v", err)
			}
			if rr.RefuseReason != "" {
				t.Fatalf("with the proof: refused with %q", rr.RefuseReason)
			}
		})
	}
}

// A proof with another secret is a message with an unknown field: the
// server ends the connection. A proof from an address outside
// PANEL_SIGNAL_PROXY_CIDRS makes the connection any client.
func TestPanelProofMustMatchAndComeFromTheAllowedAddresses(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeManaged)
	putOnlinePeer(srv, "TGTPROOF2", "203.0.113.71", 52000, peer.ConnTCP)
	addr := serveTCPOnLoopback(t, srv)

	forged := srv.PanelProofForBrowser(0, "", false, "")
	forged[len(forged)-1] ^= 0xff
	if rr, err := relayRequestOverTCP(t, addr, forged, "TGTPROOF2"); err == nil {
		t.Fatalf("a wrong secret got an answer: %+v", rr)
	}

	other := New(config.DefaultConfig(), nil, nil)
	if bytes.Equal(other.PanelProofForBrowser(0, "", false, ""), srv.PanelProofForBrowser(0, "", false, "")) {
		t.Fatal("two servers made the same secret")
	}

	_, nets, err := net.ParseCIDR("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.PanelSignalProxyCIDRs = []*net.IPNet{nets}
	rr, err := relayRequestOverTCP(t, addr, srv.PanelProofForBrowser(0, "", false, ""), "TGTPROOF2")
	if err != nil {
		t.Fatalf("proof outside the addresses: %v", err)
	}
	if rr.RefuseReason != refuseInitiatorNotAuthorized {
		t.Fatalf("proof outside the addresses: refuse reason %q, want %q", rr.RefuseReason, refuseInitiatorNotAuthorized)
	}
}

// TestTheRelayTicketNamesTheConsoleSession: the web client's proof may
// name the console session of its account (A239: an account may be signed
// in on several browsers); the relay ticket of its request names it too,
// so a retry from another browser's session of the same account is not
// the same ticket, and saved sign-in hands its one use to the browser
// whose viewer opened the session. The proof with the session is longer
// than a one-byte frame header carries.
func TestTheRelayTicketNamesTheConsoleSession(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeManaged)
	_, targetAddr := attachTestUDPPair(t, srv)
	putOnlinePeer(srv, "WEBSESS01", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)
	addr := serveTCPOnLoopback(t, srv)
	first, second := strings.Repeat("a1", 16), strings.Repeat("b2", 16)
	uuid := "panel-proof-console-session-WEBSESS01"
	if rr, err := relayRequestOverTCPWithUUID(t, addr, srv.PanelProofForBrowser(9, first, false, ""), "WEBSESS01", uuid); err != nil || rr.RefuseReason != "" {
		t.Fatalf("web client with a console session: %+v, %v", rr, err)
	}
	if relay.AuthorizeRelayPairForSession(uuid, "panel-web-remote", "WEBSESS01", 9, second) {
		t.Error("the ticket took another console session of the account")
	}
	if !relay.AuthorizeRelayPairForSession(uuid, "panel-web-remote", "WEBSESS01", 9, first) {
		t.Error("the ticket does not name the console session that asked")
	}
}

// TestTheBridgeGetsTheSecretOnlyForASignedInViewerOnHTTPS: the console's
// bridge passes the RelayResponse on to the browser, so the caller secret
// goes on it only when the proof says the browser's upgrade came over
// HTTPS, and only for a signed-in viewer with its console session: a
// guest's bridge names the account that made the link, which must not
// vouch for the guest (second review).
func TestTheBridgeGetsTheSecretOnlyForASignedInViewerOnHTTPS(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeManaged)
	_, targetAddr := attachTestUDPPair(t, srv)
	putOnlinePeer(srv, "WEBSECR01", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)
	addr := serveTCPOnLoopback(t, srv)
	handle := strings.Repeat("f6", 16)
	for i, c := range []struct {
		name   string
		proof  []byte
		secret bool
	}{
		{"signed-in viewer on HTTPS", srv.PanelProofForBrowser(9, handle, true, ""), true},
		{"signed-in viewer without HTTPS", srv.PanelProofForBrowser(9, handle, false, ""), false},
		{"guest on HTTPS", srv.PanelProofForBrowser(7, "", true, ""), false},
	} {
		rr, err := relayRequestOverTCPWithUUID(t, addr, c.proof, "WEBSECR01", fmt.Sprintf("panel-proof-secret-%d-WEBSECR01", i))
		if err != nil || rr.RefuseReason != "" {
			t.Fatalf("%s: %+v, %v", c.name, rr, err)
		}
		if got := rr.GetNdCallerSecret() != ""; got != c.secret {
			t.Errorf("%s: secret delivered = %v, want %v", c.name, got, c.secret)
		}
	}
}

// TestTheProofSaysWhetherTheBrowserCameOverHTTPS: the proof's last field
// says HTTPS; it reads back with or without an account and a session,
// and another value or a field after it makes no proof.
func TestTheProofSaysWhetherTheBrowserCameOverHTTPS(t *testing.T) {
	srv := New(config.DefaultConfig(), nil, nil)
	message := func(frame []byte) *pb.RendezvousMessage {
		var msg pb.RendezvousMessage
		header := 1
		if frame[0]&3 == 1 {
			header = 2
		}
		if err := proto.Unmarshal(frame[header:], &msg); err != nil {
			t.Fatal(err)
		}
		return &msg
	}
	handle := strings.Repeat("a7", 16)
	for _, c := range []struct {
		name string
		msg  *pb.RendezvousMessage
		want panelClaims
		ok   bool
	}{
		{"account, session and HTTPS", message(srv.PanelProofForBrowser(9, handle, true, "")), panelClaims{9, handle, true, ""}, true},
		{"account and HTTPS", message(srv.PanelProofForBrowser(9, "", true, "")), panelClaims{9, "", true, ""}, true},
		{"guest on HTTPS", message(srv.PanelProofForBrowser(0, "", true, "")), panelClaims{0, "", true, ""}, true},
		{"without HTTPS", message(srv.PanelProofForBrowser(9, handle, false, "")), panelClaims{9, handle, false, ""}, true},
		{"browser address", message(srv.PanelProofForBrowser(9, handle, true, "198.51.100.7")), panelClaims{9, handle, true, "198.51.100.7"}, true},
		{"browser address without HTTPS", message(srv.PanelProofForBrowser(0, "", false, "2001:db8::7")), panelClaims{0, "", false, "2001:db8::7"}, true},
		{"no address", message(srv.PanelProofForBrowser(9, "", true, "not-an-ip")), panelClaims{9, "", true, ""}, true},
	} {
		got, ok := srv.readPanel(c.msg)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: %+v %v, want %+v %v", c.name, got, ok, c.want, c.ok)
		}
	}
	bad := message(srv.PanelProofForBrowser(9, handle, false, ""))
	unknown := append([]byte(nil), bad.ProtoReflect().GetUnknown()...)
	unknown = protowire.AppendTag(unknown, panelTLSField, protowire.VarintType)
	unknown = protowire.AppendVarint(unknown, 2)
	bad.ProtoReflect().SetUnknown(unknown)
	if _, ok := srv.readPanel(bad); ok {
		t.Error("an HTTPS flag of 2 made a proof")
	}
	after := message(srv.PanelProofForBrowser(9, handle, true, ""))
	unknown = append([]byte(nil), after.ProtoReflect().GetUnknown()...)
	unknown = protowire.AppendTag(unknown, panelSessionField, protowire.BytesType)
	unknown = protowire.AppendBytes(unknown, []byte(handle))
	after.ProtoReflect().SetUnknown(unknown)
	if _, ok := srv.readPanel(after); ok {
		t.Error("a field after the HTTPS flag made a proof")
	}
}
