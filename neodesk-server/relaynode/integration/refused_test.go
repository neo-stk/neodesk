package integration

import (
	"net"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// TestANodeTellsWhichAddressItRefused: a client that comes to a relay
// node without a session is told to central when it happens, with the
// node, its address and the reason, as the central relay tells of its own
// (#888).
func TestANodeTellsWhichAddressItRefused(t *testing.T) {
	s := newServer(t)
	type refusal struct {
		node, addr, reason string
		n                  int64
	}
	heard := make(chan refusal, 8)
	s.glue.OnConnectionRefused(func(node, addr, reason string, n int64) { heard <- refusal{node, addr, reason, n} })
	a := s.startNode(s.site("Site A", "10.1.0.0/16"), nil)

	c, err := net.Dial("tcp", a.relayAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := codec.WriteRawProto(c, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{
		RequestRelay: &pb.RequestRelay{Uuid: "nobody-announced-this", LicenceKey: s.kp.PublicKeyBase64()},
	}}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-heard:
		if want := (refusal{a.id, "127.0.0.1", "unknown_session", 1}); got != want {
			t.Fatalf("central heard %+v, want %+v", got, want)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("central heard of no refused connection")
	}
}
