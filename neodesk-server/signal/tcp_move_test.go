package signal

import (
	"net"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// A device that registers over TCP after UDP is reached on its connection, and
// for a moment on its UDP address too. An ID change comes on a connection of
// its own and leaves the device on UDP, and a heartbeat over UDP, answered with
// the question for the key, brings a device back there, whatever its connection
// answers.
func TestADeviceIsReachedWhereItRegisteredLast(t *testing.T) {
	defer setWSSignalKeepAliveInterval(setWSSignalKeepAliveInterval(0))
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	tcpAddr := serveTCPOnLoopback(t, srv)
	recv, udp := attachTestUDPPair(t, srv)
	sent := 0
	overUDP := func(id string) {
		t.Helper()
		sent++
		if !srv.sendToPeer(id, registerPeerResponse(true)) {
			t.Fatalf("message %d for %s wasn't sent", sent, id)
		}
		if got := readUDPRendezvous(t, recv).GetRegisterPeerResponse(); got == nil {
			t.Fatalf("message %d for %s: %v over UDP", sent, id, got)
		}
	}

	srv.handleRegisterPk(registerPk("SWITCH001", false).GetRegisterPk(), udp)
	readUDPRendezvous(t, recv)
	overUDP("SWITCH001")

	apps(t, srv, tcpAddr, func(t *testing.T, app appConn, _ net.Conn) {
		app.write(t, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RegisterPk{RegisterPk: &pb.RegisterPk{
			Id: "SWITCH002", OldId: "SWITCH001", Uuid: []byte("uuid-of-SWITCH001")}}})
		if r := app.read(t).GetRegisterPkResponse(); r.GetResult() != pb.RegisterPkResponse_OK {
			t.Fatalf("ID change: %v", r)
		}
		overUDP("SWITCH002")

		msg := registerPk("SWITCH002", false)
		msg.GetRegisterPk().Uuid = []byte("uuid-of-SWITCH001")
		app.write(t, msg)
		if r := app.read(t).GetRegisterPkResponse(); r.GetResult() != pb.RegisterPkResponse_OK {
			t.Fatalf("RegisterPk over TCP: %v", r)
		}
		if !srv.sendToPeer("SWITCH002", registerPeerResponse(true)) || app.read(t).GetRegisterPeerResponse() == nil {
			t.Fatal("the device on TCP got nothing on its connection")
		}
		if readUDPRendezvous(t, recv).GetRegisterPeerResponse() == nil {
			t.Fatal("the device got nothing on the UDP address it had a moment ago")
		}

		srv.handleRegisterPeer(&pb.RegisterPeer{Id: "SWITCH002", Serial: 1}, udp)
		if !registerPeerAsksForKey(t, readUDPRendezvous(t, recv)) {
			t.Fatal("the heartbeat over UDP doesn't ask for the key")
		}
		srv.handleRegisterPk(msg.GetRegisterPk(), udp)
		readUDPRendezvous(t, recv)
		srv.peers.TouchHeartbeat("SWITCH002")
		overUDP("SWITCH002")

		// Back for the next kind of app. The change reserves SWITCH002 as a
		// former ID; free it so the next app can change into it again.
		if err := srv.db.ChangePeerID("SWITCH002", "SWITCH001", "client"); err != nil {
			t.Fatal(err)
		}
		if err := srv.db.ClearFormerPeerID("SWITCH002"); err != nil {
			t.Fatal(err)
		}
		srv.peers.Rename("SWITCH002", "SWITCH001")
	})

	srv.peers.MoveToTCP("SWITCH001", 0)
	if route, ok := srv.peers.Route("SWITCH001"); !ok || route.ConnType != peer.ConnTCP || route.UDPAddr != nil || route.LastUDPAddr != nil {
		t.Errorf("a device on TCP for a while: %+v, want no UDP address", route)
	}
	srv.handleRegisterPeer(&pb.RegisterPeer{Id: "SWITCH001", Serial: 1}, udp)
	srv.peers.BindWS("SWITCH001", "a WebSocket")
	if route, ok := srv.peers.Route("SWITCH001"); !ok || route.ConnType != peer.ConnWS || route.UDPAddr != nil {
		t.Errorf("a device on WebSocket: %+v, want no UDP address", route)
	}
}
