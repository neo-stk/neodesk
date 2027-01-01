package signal

import (
	"bytes"
	"context"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/relay"
)

type wsFrames struct{ *websocket.Conn }

func (c wsFrames) writeFrame(b []byte) error {
	return c.Write(context.Background(), websocket.MessageBinary, b)
}

// readFrame skips the empty frames that keep the connection open.
func (c wsFrames) readFrame(timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		_, b, err := c.Read(ctx)
		if err != nil || len(b) > 0 {
			return b, err
		}
	}
}

// dialWS opens the ID server's WebSocket and asks for the subprotocols.
func dialWS(t *testing.T, srv *Server, subprotocols ...string) wsFrames {
	t.Helper()
	srv.ctx = t.Context()
	if srv.kp == nil {
		kp, err := crypto.GenerateKeyPair()
		if err != nil {
			t.Fatal(err)
		}
		srv.kp = kp
	}
	web := httptest.NewServer(srv.WSHandler())
	t.Cleanup(web.Close)
	ws, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(web.URL, "http")+"/ws/id",
		&websocket.DialOptions{Subprotocols: subprotocols})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	return wsFrames{ws}
}

func healthCheck(token string) *pb.RendezvousMessage {
	return &pb.RendezvousMessage{Union: &pb.RendezvousMessage_Hc{Hc: &pb.HealthCheck{Token: token}}}
}

// An app that asks for the key exchange on the WebSocket gets the one of the
// TCP port, and every message after it is sealed, also one the server sends
// by itself. Empty frames stay empty.
func TestTheWebSocketRunsTheKeyExchangeForAnAppThatAsks(t *testing.T) {
	old := setWSSignalKeepAliveInterval(20 * time.Millisecond)
	defer setWSSignalKeepAliveInterval(old)
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	ws := dialWS(t, srv, "another", wsKeyExchange)
	if got := ws.Subprotocol(); got != "neodesk-kx" {
		t.Fatalf("the answer names the subprotocol %q", got)
	}
	c := runKx(t, ws, srv.kp.PublicKey, 2)

	c.write(t, healthCheck("sealed"))
	if got := c.read(t).GetHc().GetToken(); got != "sealed" {
		t.Fatalf("answer %q", got)
	}
	c.write(t, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RegisterPeer{RegisterPeer: &pb.RegisterPeer{Id: "WSKX00001"}}})
	if c.read(t).GetRegisterPeerResponse() == nil {
		t.Fatal("no answer to RegisterPeer")
	}
	if _, frame, err := ws.Read(t.Context()); err != nil || len(frame) != 0 {
		t.Fatalf("keepalive of %d bytes, %v", len(frame), err)
	}
	if !srv.sendToPeer("WSKX00001", healthCheck("pushed")) {
		t.Fatal("the message did not go out")
	}
	if got := c.read(t).GetHc().GetToken(); got != "pushed" {
		t.Fatalf("the server's own message %q", got)
	}
}

// The other apps, and those behind a proxy that drops the header, get plain
// messages and no subprotocol in the answer.
func TestTheWebSocketStaysPlainForAnAppThatDoesNotAsk(t *testing.T) {
	for name, asked := range map[string][]string{"nothing": nil, "another subprotocol": {"another"}} {
		t.Run(name, func(t *testing.T) {
			srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
			ws := dialWS(t, srv, asked...)
			if got := ws.Subprotocol(); got != "" {
				t.Fatalf("the answer names the subprotocol %q", got)
			}
			plain, err := proto.Marshal(healthCheck("plain"))
			if err != nil {
				t.Fatal(err)
			}
			if err := ws.writeFrame(plain); err != nil {
				t.Fatal(err)
			}
			if got, err := ws.readFrame(2 * time.Second); err != nil || !bytes.Equal(got, plain) {
				t.Fatalf("first message %x, %v, want %x", got, err, plain)
			}
		})
	}
}

// ends reports whether the server closes ws without another message.
func (c wsFrames) ends(t *testing.T) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, frame, err := c.Read(ctx)
	return err != nil && ctx.Err() == nil && len(frame) == 0
}

// Who asked for the key exchange completes it within the time limit: a plain
// message in its place ends the connection without an answer, and so do an
// empty one and silence.
func TestTheWebSocketEndsWithoutTheKeyExchangeItWasAskedFor(t *testing.T) {
	old := wsSignalFirstReadNs
	wsSignalFirstReadNs = int64(300 * time.Millisecond)
	defer func() { wsSignalFirstReadNs = old }()
	plain, err := proto.Marshal(healthCheck("plain"))
	if err != nil {
		t.Fatal(err)
	}
	for name, says := range map[string][][]byte{"a plain message": {plain, plain}, "an empty message": {{}}, "silence": nil} {
		t.Run(name, func(t *testing.T) {
			srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
			ws := dialWS(t, srv, wsKeyExchange)
			if _, err := ws.readFrame(2 * time.Second); err != nil {
				t.Fatalf("server KeyExchange: %v", err)
			}
			since := time.Now()
			for _, frame := range says {
				_ = ws.writeFrame(frame)
			}
			if !ws.ends(t) {
				t.Fatal("the connection goes on")
			}
			if waited := time.Since(since); says != nil && waited > 250*time.Millisecond {
				t.Errorf("it ended after %v, with the time limit", waited)
			}
		})
	}
}

// Every app that asks knows version 2 of the key exchange, so the WebSocket
// takes no other.
func TestTheWebSocketTakesKeyExchangeVersion2Only(t *testing.T) {
	for _, version := range []uint32{0, 1} {
		srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
		ws := dialWS(t, srv, wsKeyExchange)
		c := runKx(t, ws, srv.kp.PublicKey, version)
		c.write(t, healthCheck("older"))
		if !ws.ends(t) {
			t.Errorf("version %d: the connection goes on", version)
		}
	}
}

// A message that doesn't open under the app's key ends the connection.
func TestTheSealedWebSocketEndsWithAMessageThatDoesNotOpen(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	ws := dialWS(t, srv, wsKeyExchange)
	c := runKx(t, ws, srv.kp.PublicKey, 2)
	c.send[0] ^= 1
	c.write(t, healthCheck("changed"))
	if !ws.ends(t) {
		t.Fatal("the connection goes on")
	}
}

// A sealed WebSocket is a secure channel for the caller secret, as the TCP
// port with the key exchange is, for a ticket made at once and for one the
// target's answer makes. A plain one isn't.
func TestTheCallerSecretGoesOverASealedWebSocket(t *testing.T) {
	for _, sealed := range []bool{true, false} {
		srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
		srv.cfg.P2PFirst = false
		_, targetAddr := attachTestUDPPair(t, srv)
		putOnlinePeer(srv, "WSSECRET1", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)
		_, token := signedInController(t, database, "wssecret-"+uuid.NewString()[:8])
		var asked []string
		if sealed {
			asked = []string{wsKeyExchange}
		}
		ws := dialWS(t, srv, asked...)
		c := &kxTestClient{frames: ws}
		if sealed {
			c = runKx(t, ws, srv.kp.PublicKey, 2)
		} else {
			c.plain = true
		}
		check := func(when, relayUUID string) {
			t.Helper()
			rr := c.read(t).GetRelayResponse()
			if rr == nil || rr.GetRefuseReason() != "" {
				t.Fatalf("%s, sealed %v: %v", when, sealed, rr)
			}
			pair, got := liveHash(t, relayUUID), rr.GetNdCallerSecret()
			if pair.CallerSecretHash == "" || (got != "") != sealed || sealed && relay.CallerSecretHash(got) != pair.CallerSecretHash {
				t.Errorf("%s, sealed %v: secret %q for the ticket's hash %q", when, sealed, got, pair.CallerSecretHash)
			}
		}
		relayUUID := "wssecret-" + uuid.NewString()
		request := relayRequest("WSSECRET1", relayUUID)
		request.GetRequestRelay().Token = token
		c.write(t, request)
		check("at the request", relayUUID)

		var initiator *net.UDPAddr
		srv.wsPunchConns.Range(func(key, _ any) bool {
			initiator, _ = net.ResolveUDPAddr("udp", key.(string))
			return false
		})
		punch := punchRequest("WSSECRET1", 0)
		punch.GetPunchHoleRequest().Token = token
		c.write(t, punch)
		if c.read(t).GetPunchHoleResponse() == nil {
			t.Fatal("no answer to the punch request")
		}
		answered := "wssecret-" + uuid.NewString()
		srv.handleRelayResponseForward(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{RelayResponse: &pb.RelayResponse{
			SocketAddr: crypto.EncodeAddr(initiator), Uuid: answered, Union: &pb.RelayResponse_Id{Id: "WSSECRET1"},
		}}}, targetAddr)
		check("at the target's answer", answered)
	}
}
