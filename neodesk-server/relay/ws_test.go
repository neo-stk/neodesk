package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"google.golang.org/protobuf/proto"
)

// relayPort is a free port for a test relay whose WebSocket port, two
// above it (WSRelayPort), is free as well. The relay opens that one in the
// background and only logs when it cannot, so with another process on it
// the test's dial would reach that process.
func relayPort(t *testing.T) int {
	t.Helper()
	for range 100 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		ws, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port+2))
		ln.Close()
		if err == nil {
			ws.Close()
			return port
		}
	}
	t.Fatal("no free port whose WebSocket port is free too")
	return 0
}

func TestWSRelayHealthCheck(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)

	srv := New(cfg)
	ctx := t.Context()
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	time.Sleep(200 * time.Millisecond)

	// Connect to the WS relay port, two above the relay port
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/", cfg.WSRelayPort())
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("WS dial: %v", err)
	}
	defer ws.CloseNow()

	// Send health check
	hc := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_Hc{
			Hc: &pb.HealthCheck{Token: "relay-ws-test"},
		},
	}
	data, _ := proto.Marshal(hc)
	ws.Write(ctx, websocket.MessageBinary, data)

	// Read response
	_, respData, err := ws.Read(ctx)
	if err != nil {
		t.Fatalf("WS read: %v", err)
	}

	resp := &pb.RendezvousMessage{}
	proto.Unmarshal(respData, resp)

	if resp.GetHc() == nil || resp.GetHc().Token != "relay-ws-test" {
		t.Errorf("unexpected response: %v", resp)
	}
}

func TestWSRelayPairing(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)

	srv := New(cfg)
	ctx := t.Context()
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	time.Sleep(200 * time.Millisecond)

	uuid := "ws-relay-test-uuid-456"
	authorizeTestRelayPair(t, uuid)
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/", cfg.WSRelayPort())

	// Connect first side
	ws1, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("WS dial 1: %v", err)
	}
	defer ws1.CloseNow()

	// Send RequestRelay from first side
	rr := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_RequestRelay{
			RequestRelay: &pb.RequestRelay{Uuid: uuid},
		},
	}
	data, _ := proto.Marshal(rr)
	ws1.Write(ctx, websocket.MessageBinary, data)

	// Small delay before second connection
	time.Sleep(50 * time.Millisecond)

	// Connect second side
	ws2, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("WS dial 2: %v", err)
	}
	defer ws2.CloseNow()

	// Send RequestRelay from second side with same UUID
	ws2.Write(ctx, websocket.MessageBinary, data)

	// Verify the connection pair was established (no RelayResponse from server —
	// clients expect peer SignedId next; see startRelay comment).
	time.Sleep(300 * time.Millisecond)

	if srv.TotalRelayed.Load() < 1 {
		t.Errorf("expected at least 1 relay session, got %d", srv.TotalRelayed.Load())
	}
}

func TestWSRelayRejectsUnknownUUID(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)

	srv := New(cfg)
	ctx := t.Context()
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	time.Sleep(100 * time.Millisecond)

	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/", cfg.WSRelayPort())
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()

	data, err := proto.Marshal(&pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_RequestRelay{
			RequestRelay: &pb.RequestRelay{Uuid: "unknown-ws-relay-uuid"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.Write(ctx, websocket.MessageBinary, data); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if srv.ActiveSessions.Load() != 0 || srv.TotalRelayed.Load() != 0 {
		t.Fatalf("unknown WS UUID must not create a session: active=%d total=%d",
			srv.ActiveSessions.Load(), srv.TotalRelayed.Load())
	}
}

// TestWSRelayLargeMessagePreserved ensures payloads larger than io.Copy's default
// buffer (~32 KiB) stay as a single WebSocket message after relay.
func TestWSRelayLargeMessagePreserved(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)
	srv := New(cfg)
	ctx := t.Context()
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	time.Sleep(200 * time.Millisecond)

	uuid := "ws-relay-large-msg-293"
	authorizeTestRelayPair(t, uuid)
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/", cfg.WSRelayPort())

	ws1, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("WS dial 1: %v", err)
	}
	defer ws1.CloseNow()
	ws1.SetReadLimit(MaxWSRelayMessage)

	rr := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_RequestRelay{
			RequestRelay: &pb.RequestRelay{Uuid: uuid},
		},
	}
	reqData, _ := proto.Marshal(rr)
	if err := ws1.Write(ctx, websocket.MessageBinary, reqData); err != nil {
		t.Fatalf("WS1 RequestRelay: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	ws2, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("WS dial 2: %v", err)
	}
	defer ws2.CloseNow()
	ws2.SetReadLimit(MaxWSRelayMessage)
	if err := ws2.Write(ctx, websocket.MessageBinary, reqData); err != nil {
		t.Fatalf("WS2 RequestRelay: %v", err)
	}

	deadline := time.Now().Add(15 * time.Second)
	for srv.TotalRelayed.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if srv.TotalRelayed.Load() < 1 {
		t.Fatal("relay pair not established")
	}

	const payloadSize = 100 * 1024 // well above 32 KiB io.Copy default buffer
	payload := make([]byte, payloadSize)
	for i := range payload {
		payload[i] = byte(i % 251)
	}

	if err := ws1.Write(ctx, websocket.MessageBinary, payload); err != nil {
		t.Fatalf("send large payload: %v", err)
	}

	readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	typ, got, err := ws2.Read(readCtx)
	if err != nil {
		t.Fatalf("recv large payload: %v", err)
	}
	if typ != websocket.MessageBinary {
		t.Fatalf("message type = %v, want binary", typ)
	}
	if len(got) != payloadSize {
		t.Fatalf("payload len = %d, want %d (message was split or truncated)", len(got), payloadSize)
	}
	for i := range payload {
		if got[i] != payload[i] {
			t.Fatalf("payload mismatch at byte %d", i)
		}
	}
}

func TestRelayBridgesMixedTCPAndWS(t *testing.T) {
	// Panel Web Remote (TCP :21117) + WS Mode peer (:21119) must pair
	// via BytesCodec↔WS translation, not reject or crash.
	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)
	srv := New(cfg)
	ctx := t.Context()
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	time.Sleep(200 * time.Millisecond)

	uuid := "mixed-transport-uuid-397"
	authorizeTestRelayPair(t, uuid)
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/", cfg.WSRelayPort())

	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("WS dial: %v", err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(MaxWSRelayMessage)

	rr := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_RequestRelay{
			RequestRelay: &pb.RequestRelay{Uuid: uuid},
		},
	}
	data, _ := proto.Marshal(rr)
	if err := ws.Write(ctx, websocket.MessageBinary, data); err != nil {
		t.Fatalf("WS write: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.RelayPort), 5*time.Second)
	if err != nil {
		t.Fatalf("TCP dial: %v", err)
	}
	defer conn.Close()
	if err := codec.WriteRawProto(conn, &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_RequestRelay{
			RequestRelay: &pb.RequestRelay{Uuid: uuid},
		},
	}); err != nil {
		t.Fatalf("TCP write: %v", err)
	}

	deadline := time.Now().Add(15 * time.Second)
	for srv.TotalRelayed.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if srv.TotalRelayed.Load() < 1 {
		t.Fatal("mixed TCP/WS pair not established")
	}
	if srv.ActiveSessions.Load() < 1 {
		t.Fatalf("active sessions = %d, want >= 1", srv.ActiveSessions.Load())
	}

	// TCP → WS: BytesCodec frame becomes one WS binary message
	payloadTCP := []byte("hello-from-tcp-peer-payload-397")
	if err := codec.WriteRawBytesMax(conn, payloadTCP, codec.MaxPeerFrameSize); err != nil {
		t.Fatalf("TCP send: %v", err)
	}
	readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	typ, got, err := ws.Read(readCtx)
	if err != nil {
		t.Fatalf("WS recv: %v", err)
	}
	if typ != websocket.MessageBinary {
		t.Fatalf("message type = %v, want binary", typ)
	}
	if !bytes.Equal(got, payloadTCP) {
		t.Fatalf("WS got %q, want %q", got, payloadTCP)
	}

	// WS → TCP: WS binary message becomes BytesCodec frame
	payloadWS := []byte("hello-from-ws-peer-payload-397")
	if err := ws.Write(ctx, websocket.MessageBinary, payloadWS); err != nil {
		t.Fatalf("WS send: %v", err)
	}
	gotTCP, err := codec.ReadRawBytesMax(conn, 3*time.Second, codec.MaxPeerFrameSize)
	if err != nil {
		t.Fatalf("TCP recv: %v", err)
	}
	if !bytes.Equal(gotTCP, payloadWS) {
		t.Fatalf("TCP got %q, want %q", gotTCP, payloadWS)
	}
}

// A WebSocket client that never sends its RequestRelay is closed after the
// first-read deadline instead of holding the socket for ever.
func TestWSRelayClosesSilentClient(t *testing.T) {
	old := atomic.SwapInt64(&wsFirstReadNs, int64(200*time.Millisecond))
	t.Cleanup(func() { atomic.StoreInt64(&wsFirstReadNs, old) })
	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)

	srv := New(cfg)
	ctx := t.Context()
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	time.Sleep(200 * time.Millisecond)

	ws, _, err := websocket.Dial(ctx, fmt.Sprintf("ws://127.0.0.1:%d/", cfg.WSRelayPort()), nil)
	if err != nil {
		t.Fatalf("WS dial: %v", err)
	}
	defer ws.CloseNow()

	readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	start := time.Now()
	_, _, err = ws.Read(readCtx)
	if err == nil || errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("silent client still connected after %s (err=%v)", time.Since(start).Round(time.Millisecond), err)
	}
}
