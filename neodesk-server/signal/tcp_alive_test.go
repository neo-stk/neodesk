package signal

import (
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// appConn is an app's TCP connection to the signal server: encrypted, or
// plain as from apps without a key exchange.
type appConn interface {
	write(t *testing.T, msg *pb.RendezvousMessage)
	read(t *testing.T) *pb.RendezvousMessage
}

type plainApp struct{ conn net.Conn }

func (p plainApp) write(t *testing.T, msg *pb.RendezvousMessage) {
	t.Helper()
	if err := codec.WriteRawProto(p.conn, msg); err != nil {
		t.Fatal(err)
	}
}

func (p plainApp) read(t *testing.T) *pb.RendezvousMessage {
	t.Helper()
	data, err := codec.ReadRawBytes(p.conn, 2*time.Second)
	if err != nil {
		return nil
	}
	msg := &pb.RendezvousMessage{}
	if err := proto.Unmarshal(data, msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

// apps dials the server as each kind of app.
func apps(t *testing.T, srv *Server, addr string, run func(t *testing.T, app appConn, conn net.Conn)) {
	for name, version := range map[string]uint32{"key exchange 0": 0, "key exchange 1": 1} {
		t.Run(name, func(t *testing.T) {
			c := dialKx(t, addr, srv.kp.PublicKey, version)
			run(t, c, c.conn)
		})
	}
	t.Run("plain", func(t *testing.T) {
		conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if first, err := codec.ReadRawProto(conn, 5*time.Second); err != nil || first.GetKeyExchange() == nil {
			t.Fatalf("server KeyExchange: %v %v", first, err)
		}
		run(t, plainApp{conn}, conn)
	})
}

func registerPk(id string, noDevice bool) *pb.RendezvousMessage {
	return &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RegisterPk{RegisterPk: &pb.RegisterPk{
		Id: id, Uuid: []byte("uuid-of-" + id), Pk: make([]byte, 32), NoRegisterDevice: noDevice,
	}}}
}

func registeredOK(t *testing.T, app appConn, id string) {
	t.Helper()
	app.write(t, registerPk(id, false))
	if r := app.read(t).GetRegisterPkResponse(); r == nil || r.GetResult() != pb.RegisterPkResponse_OK {
		t.Fatalf("RegisterPk answer %v", r)
	}
}

// emptyFrame reads the next frame, which has to be the sign of life.
func emptyFrame(t *testing.T, conn net.Conn) {
	t.Helper()
	if data, err := codec.ReadRawBytes(conn, 2*time.Second); err != nil || len(data) != 0 {
		t.Fatalf("no sign of life: %d bytes, %v", len(data), err)
	}
}

// A device that registers over TCP hears from the server all the time. Its
// answers, empty frames that are never encrypted, keep the connection and the
// device online, and what follows still opens.
func TestARegisteredTCPConnectionGetsSignsOfLife(t *testing.T) {
	defer setWSSignalKeepAliveInterval(setWSSignalKeepAliveInterval(20 * time.Millisecond))
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	addr := serveTCPOnLoopback(t, srv)
	n := 0
	apps(t, srv, addr, func(t *testing.T, app appConn, conn net.Conn) {
		n++
		id := "TCPALIVE" + string(rune('0'+n))
		registeredOK(t, app, id)
		before := srv.peers.Get(id).HeartbeatCount
		for i := 0; i < 5; i++ {
			emptyFrame(t, conn)
			if err := codec.WriteRawBytes(conn, nil); err != nil {
				t.Fatal(err)
			}
		}
		emptyFrame(t, conn)
		if got := srv.peers.Get(id).HeartbeatCount - before; got < 4 {
			t.Errorf("%d heartbeats from 5 answers", got)
		}

		// The first frame with something in it is the answer
		app.write(t, punchRequest("NOBODY001", 0))
		for {
			head := make([]byte, 1)
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, err := conn.Read(head); err != nil {
				t.Fatalf("the connection ended: %v", err)
			}
			if head[0] != 0 {
				break
			}
		}
	})
}

// A device the server no longer knows registers anew: its connection ends
// with the next answer instead of keeping it online.
func TestADeletedDevicesTCPConnectionEnds(t *testing.T) {
	defer setWSSignalKeepAliveInterval(setWSSignalKeepAliveInterval(20 * time.Millisecond))
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	addr := serveTCPOnLoopback(t, srv)
	c := dialKx(t, addr, srv.kp.PublicKey, 1)
	registeredOK(t, c, "TCPGONE01")
	emptyFrame(t, c.conn)
	srv.peers.Remove("TCPGONE01")
	for i := 0; i < 50; i++ {
		if codec.WriteRawBytes(c.conn, nil) != nil {
			return
		}
		if _, err := codec.ReadRawBytes(c.conn, 2*time.Second); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("the connection stays open")
			}
			return
		}
	}
	t.Fatal("the connection stays open")
}

// Whoever asks something on a connection of its own takes the next frame for
// the answer, so it never gets an empty one.
func TestOtherTCPConnectionsGetNoSignsOfLife(t *testing.T) {
	defer setWSSignalKeepAliveInterval(setWSSignalKeepAliveInterval(10 * time.Millisecond))
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	addr := serveTCPOnLoopback(t, srv)
	for name, msg := range map[string]*pb.RendezvousMessage{
		"connects to a device":  punchRequest("NOBODY001", 0),
		"asks for a relay":      relayRequest("NOBODY001", "a-relay-uuid"),
		"registers no device":   registerPk("TCPASKS01", true),
		"registers a wrong one": registerPk("not an id", false),
		"NAT test": {Union: &pb.RendezvousMessage_TestNatRequest{
			TestNatRequest: &pb.TestNatRequest{},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			c := dialKx(t, addr, srv.kp.PublicKey, 1)
			c.write(t, msg)
			c.read(t)
			if data, err := codec.ReadRawBytes(c.conn, 150*time.Millisecond); err == nil && len(data) == 0 {
				t.Fatal("got a sign of life")
			}
		})
	}
}

// The cleanup counts from the last answer, or a kept connection would be cut
// every two minutes.
func TestAnAnsweredTCPConnectionIsNotOld(t *testing.T) {
	pc := &tcpPunchConn{createdAt: time.Now().Add(-time.Hour)}
	if time.Since(pc.lastSeen()) < time.Minute {
		t.Error("a connection nobody answers on counts from its start")
	}
	pc.alive.seen.Store(time.Now().UnixNano())
	if time.Since(pc.lastSeen()) > time.Minute {
		t.Error("an answer doesn't count")
	}
}

// setWSSignalKeepAliveInterval changes how often a connection gets a sign of
// life and returns what it was.
func setWSSignalKeepAliveInterval(d time.Duration) (old time.Duration) {
	old = time.Duration(atomic.SwapInt64(&wsSignalKeepAliveIntervalNs, int64(d)))
	return old
}

// setWSSignalIdleKeepAliveDelay changes after which silence the sign of life
// goes out and returns what it was.
func setWSSignalIdleKeepAliveDelay(d time.Duration) (old time.Duration) {
	old = time.Duration(atomic.SwapInt64(&wsSignalIdleKeepAliveDelayNs, int64(d)))
	return old
}
