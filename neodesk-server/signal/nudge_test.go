package signal

import (
	"net"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	pb "github.com/neo-stk/neodesk/neodesk-server/proto"
	"google.golang.org/protobuf/proto"
)

// A registered device gets the empty nudge over the transport it
// registered on, and a second nudge inside the gap is folded into one
// sent when the gap ends.
func TestNudgeReachesTheDeviceAndFoldsABurst(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	recv, addr := attachTestUDPPair(t, srv)
	srv.handleRegisterPeer(&pb.RegisterPeer{Id: "NUDGE1", Serial: 1}, addr)
	readUDPRendezvous(t, recv)

	if !srv.NudgeDevice("NUDGE1") {
		t.Fatal("NudgeDevice found no transport for a registered device")
	}
	msg := readUDPRendezvous(t, recv)
	if msg.GetNdHeartbeatNow() == nil {
		t.Fatalf("device got %T, want NdHeartbeatNow", msg.Union)
	}
	// The nudge carries nothing: its wire form is the tag and a zero length
	raw, err := proto.Marshal(nudgeMessage())
	if err != nil || len(raw) != 3 {
		t.Fatalf("nudge is %d bytes (%v), want 3: field 1001 with an empty body", len(raw), err)
	}

	start := time.Now()
	for range 5 {
		if !srv.NudgeDevice("NUDGE1") {
			t.Fatal("a nudge inside the gap was dropped instead of folded")
		}
	}
	if err := recv.SetReadDeadline(time.Now().Add(2 * nudgeGap)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1024)
	n, _, err := recv.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("the folded nudge did not come: %v", err)
	}
	folded := &pb.RendezvousMessage{}
	if err := proto.Unmarshal(buf[:n], folded); err != nil || folded.GetNdHeartbeatNow() == nil {
		t.Fatalf("the folded message is %v (%v), want NdHeartbeatNow", folded, err)
	}
	if waited := time.Since(start); waited < nudgeGap-200*time.Millisecond {
		t.Fatalf("the folded nudge came after %v, before the gap of %v ended", waited, nudgeGap)
	}
	// Five nudges in the gap made exactly one message
	if err := recv.SetReadDeadline(time.Now().Add(nudgeGap + 500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if n, _, err := recv.ReadFromUDP(buf); err == nil {
		t.Fatalf("a second folded nudge came (%d bytes)", n)
	} else if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
		t.Fatalf("read: %v", err)
	}
}

// A device without a transport gets nothing and the caller hears so.
func TestNudgeOfAnUnknownDeviceSendsNothing(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	if srv.NudgeDevice("NOTHERE1") || srv.NudgeDevice("") {
		t.Fatal("NudgeDevice claimed a transport for a device it doesn't hold")
	}
}
