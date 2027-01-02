package api

import (
	"context"
	"crypto/ed25519"
	"net"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/crypto"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/internal/testports"
	pb "github.com/neo-stk/neodesk/neodesk-server/proto"
	sigServer "github.com/neo-stk/neodesk/neodesk-server/signal"
)

// The target of docs/device-response.md 7.5: from the click to the
// device's result in under 10 seconds for a device online on the signal
// server. The fake device registers over UDP with a real signal server,
// sends a sealed heartbeat when it hears the nudge, runs the lock it gets
// and answers at once, as the client does.
func TestResponseReachesAConnectedDeviceWithinTenSeconds(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen, CapHeartbeatNudge)

	offsets := []int{-1, 0, 1, 2, 3}
	cfg := config.DefaultConfig()
	cfg.EnrollmentMode = config.EnrollmentModeOpen
	cfg.SignalPort = testports.Block(t, offsets, offsets)
	cfg.RelayPort = cfg.SignalPort + 1
	kp, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	sig := sigServer.New(cfg, kp, d.srv.db)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := sig.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sig.Stop)
	d.srv.SetNudger(sig)

	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	to := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: cfg.SignalPort}
	register, _ := proto.Marshal(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RegisterPeer{RegisterPeer: &pb.RegisterPeer{Id: d.id, Serial: 1}}})
	await := func(what string, match func(*pb.RendezvousMessage) bool, within time.Duration) {
		t.Helper()
		deadline := time.Now().Add(within)
		buf := make([]byte, 65535)
		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(deadline)
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				break
			}
			msg := &pb.RendezvousMessage{}
			if proto.Unmarshal(buf[:n], msg) == nil && match(msg) {
				return
			}
		}
		t.Fatalf("the device got no %s", what)
	}
	if _, err := conn.WriteToUDP(register, to); err != nil {
		t.Fatal(err)
	}
	await("registration answer", func(m *pb.RendezvousMessage) bool { return m.GetRegisterPeerResponse() != nil }, 5*time.Second)
	// A stored device registers with its key, as the client does
	uuid := []byte(d.uuid)
	registerPk, _ := proto.Marshal(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RegisterPk{RegisterPk: &pb.RegisterPk{
		Id: d.id, Uuid: uuid, Pk: d.priv.Public().(ed25519.PublicKey)}}})
	if _, err := conn.WriteToUDP(registerPk, to); err != nil {
		t.Fatal(err)
	}
	await("key answer", func(m *pb.RendezvousMessage) bool {
		return m.GetRegisterPkResponse().GetResult() == pb.RegisterPkResponse_OK
	}, 5*time.Second)

	start := time.Now()
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen})
	if err != nil {
		t.Fatal(err)
	}
	await("nudge", func(m *pb.RendezvousMessage) bool { return m.GetNdHeartbeatNow() != nil }, 10*time.Second)
	cmds := commandsOf(d.beat(t, nil), "response.lock_screen")
	if len(cmds) != 1 {
		t.Fatalf("the nudged heartbeat got %d lock commands", len(cmds))
	}
	d.answer(t, map[string]any{"id": cmds[0]["id"], "status": "ok", "result": map[string]any{
		"v": 1, "action_id": a.ActionID, "outcome": "done", "data": map[string]any{"locked": 1}}})
	elapsed := time.Since(start)
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseDone {
		t.Fatalf("action %+v", got)
	}
	if elapsed >= 10*time.Second {
		t.Fatalf("click to result took %v, the target is under 10 s", elapsed)
	}
	t.Logf("click to result: %v", elapsed)
}
