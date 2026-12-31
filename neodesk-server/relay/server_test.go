package relay

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

func waitRelayPairing(t *testing.T, srv *Server) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if srv.ActiveSessions.Load() >= 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("relay pairing did not complete within 15 s, active sessions = %d", srv.ActiveSessions.Load())
}

func authorizeTestRelayPair(t *testing.T, uuid string) {
	t.Helper()
	if !AuthorizeRelayPair(uuid, "test-initiator", "test-target") {
		t.Fatalf("authorize relay UUID %q", uuid)
	}
}

func TestRelayPairing(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)
	srv := New(cfg)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	uuid := "test-session-uuid-123"
	authorizeTestRelayPair(t, uuid)

	addr := fmt.Sprintf("127.0.0.1:%d", cfg.RelayPort)
	connA := relayLeg(t, addr, uuid, "PEER_B", "")
	connB := relayLeg(t, addr, uuid, "PEER_A", "")

	// Wait for pairing to complete. The relay server does NOT send
	// RelayResponse confirmation — it immediately starts transparent
	// bidirectional byte copy after pairing (sending RelayResponse would
	// break the E2E encryption handshake in production).
	waitRelayPairing(t, srv)

	// Test bidirectional data relay (no confirmation message expected)
	testData := []byte("Hello from A to B!")
	connA.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := connA.Write(testData); err != nil {
		t.Fatalf("write data A->B: %v", err)
	}

	buf := make([]byte, 1024)
	connB.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := connB.Read(buf)
	if err != nil {
		t.Fatalf("read data B: %v", err)
	}
	if string(buf[:n]) != string(testData) {
		t.Errorf("data mismatch: got %q, want %q", buf[:n], testData)
	}

	// Test reverse direction
	reverseData := []byte("Reply from B to A!")
	connB.SetWriteDeadline(time.Now().Add(5 * time.Second))
	connB.Write(reverseData)

	connA.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err = connA.Read(buf)
	if err != nil {
		t.Fatalf("read data A: %v", err)
	}
	if string(buf[:n]) != string(reverseData) {
		t.Errorf("reverse data mismatch: got %q, want %q", buf[:n], reverseData)
	}

	// Verify stats
	if srv.ActiveSessions.Load() != 1 {
		t.Errorf("active sessions: got %d, want 1", srv.ActiveSessions.Load())
	}
	if srv.TotalRelayed.Load() != 1 {
		t.Errorf("total relayed: got %d, want 1", srv.TotalRelayed.Load())
	}
}

func TestRelaySimultaneousPairing(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)
	srv := New(cfg)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	uuid := "simul-pair-uuid-789"
	authorizeTestRelayPair(t, uuid)
	addr := fmt.Sprintf("127.0.0.1:%d", cfg.RelayPort)
	done := make(chan struct{}, 2)
	for _, id := range []string{"PEER_A", "PEER_B"} {
		go func() {
			relayLeg(t, addr, uuid, id, "")
			done <- struct{}{}
		}()
	}
	<-done
	<-done

	waitRelayPairing(t, srv)
}

func TestRelayAcceptsTargetBeforeLateAuthorization(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)

	registry := NewAuthorizationRegistry()
	srv := New(cfg)
	srv.SetTicketClaims(registry)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()

	const relayUUID = "late-signal-authorization-uuid"
	addr := fmt.Sprintf("127.0.0.1:%d", cfg.RelayPort)
	relayLeg(t, addr, relayUUID, "", "")

	deadline := time.Now().Add(15 * time.Second)
	for {
		total, _ := srv.authWait.snapshot()
		if total == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("target did not enter bounded authorization wait")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if !registry.AuthorizeFor(relayUUID, "INIT-LATE", "TARGET-LATE", 0) {
		t.Fatal("late signal authorization failed")
	}

	relayLeg(t, addr, relayUUID, "", "")

	waitRelayPairing(t, srv)
}

func TestRelayAuthWaitTimesOutAndReleasesCapacity(t *testing.T) {
	srv := New(config.DefaultConfig())
	srv.ctx, srv.cancel = context.WithCancel(context.Background())
	defer srv.cancel()

	started := time.Now()
	if srv.claimRelayUUID("never-authorized-server-uuid", "198.51.100.250:40000") {
		t.Fatal("unknown relay UUID must be rejected")
	}
	if elapsed := time.Since(started); elapsed < config.RelayAuthWait ||
		elapsed > config.RelayAuthWait+time.Second {
		t.Fatalf("auth wait duration = %v, want approximately %v", elapsed, config.RelayAuthWait)
	}
	if total, _ := srv.authWait.snapshot(); total != 0 {
		t.Fatalf("auth wait slots leaked: %d", total)
	}
}

func TestRelayHealthCheck(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)
	srv := New(cfg)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.RelayPort), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Send health check
	hc := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_Hc{
			Hc: &pb.HealthCheck{Token: "relay-test-123"},
		},
	}
	codec.WriteRawProto(conn, hc)

	resp, err := codec.ReadRawProto(conn, 5*time.Second)
	if err != nil {
		t.Fatalf("read HC response: %v", err)
	}
	if resp.GetHc() == nil || resp.GetHc().Token != "relay-test-123" {
		t.Error("expected health check response with matching token")
	}
}

// A Stop right after Start shuts the WebSocket listener down too (BUGS
// L165): the listener's http.Server exists before Start returns, so Stop
// neither races with the goroutine that serves it nor misses it and waits
// for a listener nobody closes.
func TestRelayStopRightAfterStart(t *testing.T) {
	for i := 0; i < 20; i++ {
		cfg := config.DefaultConfig()
		cfg.RelayPort = relayPort(t)
		srv := New(cfg)
		if err := srv.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		stopped := make(chan struct{})
		go func() {
			srv.Stop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(15 * time.Second):
			t.Fatalf("run %d: Stop did not return: the WebSocket listener on :%d kept running", i, cfg.WSRelayPort())
		}
	}
}
