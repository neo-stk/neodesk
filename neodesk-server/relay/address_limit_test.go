package relay

import (
	"errors"
	"fmt"
	"net"
	"os"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// An address holds few connections open that show no approved session, and
// many sessions at the same time, whatever strangers behind it do.
func TestAddressLimitTellsSessionsFromStrangers(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.RelayPort = 0
	srv := New(cfg)
	srv.SetAddressLimit(2)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.ServeConn(conn)
		}
	}()
	srv.ctx = t.Context()
	dial := func(uuid string) net.Conn {
		t.Helper()
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if uuid != "" {
			if err := codec.WriteRawProto(conn, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{
				RequestRelay: &pb.RequestRelay{Uuid: uuid},
			}}); err != nil {
				t.Fatal(err)
			}
		}
		return conn
	}
	closed := func(conn net.Conn) bool {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		_, err := conn.Read(make([]byte, 1))
		return !errors.Is(err, os.ErrDeadlineExceeded)
	}
	session := func(i int) (net.Conn, net.Conn) {
		t.Helper()
		uuid := fmt.Sprintf("address-limit-%s-%d", t.Name(), i)
		authorizeTestRelayPair(t, uuid)
		return dial(uuid), dial(uuid)
	}

	// Both sides of each session come from the same address here
	const sessions = 2 * SessionsPerLimit / 2
	for i := range sessions {
		session(i)
		deadline := time.Now().Add(15 * time.Second)
		for srv.ActiveSessions.Load() != int64(i+1) || srv.connLimiter.TotalActive() != 0 {
			if time.Now().After(deadline) {
				t.Fatalf("session %d didn't start: %d running", i+1, srv.ActiveSessions.Load())
			}
			time.Sleep(time.Millisecond)
		}
	}
	if a, b := session(sessions); !closed(a) || !closed(b) {
		t.Fatal("a session over the limit runs")
	}

	first, second := dial(""), dial("")
	if closed(first) || closed(second) {
		t.Fatal("a connection within the limit was closed")
	}
	if !closed(dial("")) {
		t.Fatal("a third connection without a session was taken")
	}
	if n := srv.ActiveSessions.Load(); n != sessions {
		t.Fatalf("%d sessions run after the strangers came, want %d", n, sessions)
	}
}
