package relay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/serverkey"
	"google.golang.org/protobuf/proto"
)

const (
	testServerKey = "pVnHZp3YQ0DvjqKpwkoh1iLiYcNh2e6xcV3UYp1yGpQ="
	// rustDeskKey is what a stock RustDesk client sends when its Key
	// field is empty: RustDesk's own server key
	rustDeskKey = "OeVuKk5nlHiXp+APNn0Y3pC1Iwpwn44JGqrQCsWqmBw="
)

// keyCheckRelay is a started relay with its own ticket store and the
// server key check on or off.
func keyCheckRelay(t *testing.T, enforced bool) (*Server, *AuthorizationRegistry, *serverkey.Check, string) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)
	cfg.SetServerKeyCheck(enforced)
	srv := New(cfg)
	reg := NewAuthorizationRegistry()
	srv.SetTicketClaims(reg)
	check := serverkey.New(testServerKey, cfg.ServerKeyCheck)
	srv.SetServerKeyCheck(check)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	return srv, reg, check, fmt.Sprintf("127.0.0.1:%d", cfg.RelayPort)
}

// relayLeg dials the relay and sends RequestRelay{uuid, id, licence_key}:
// the initiator's side names the device (id), the device's side does not.
func relayLeg(t *testing.T, addr, uuid, id, key string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := codec.WriteRawProto(conn, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{
		RequestRelay: &pb.RequestRelay{Uuid: uuid, Id: id, LicenceKey: key},
	}}); err != nil {
		t.Fatal(err)
	}
	return conn
}

// closedSoon reports whether the relay closed conn within a second.
func closedSoon(conn net.Conn) bool {
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	_, err := conn.Read(make([]byte, 1))
	return errors.Is(err, io.EOF) || (err != nil && !isTimeout(err))
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// On a new install a relay connection without the server's key is closed,
// as hbbr closes it, before it claims the session: the two sides with the
// key still pair afterwards.
func TestRelayRefusesALegWithoutTheServerKey(t *testing.T) {
	srv, reg, _, addr := keyCheckRelay(t, true)
	const uuid = "key-check-refused-uuid"
	reg.AuthorizeFor(uuid, "INIT1", "TGT1", 0)

	for name, key := range map[string]string{"no key": "", "RustDesk's key": rustDeskKey} {
		if leg := relayLeg(t, addr, uuid, "", key); !closedSoon(leg) {
			t.Errorf("a device side with %s is not closed", name)
		}
	}
	if leg := relayLeg(t, addr, uuid, "TGT1", ""); !closedSoon(leg) {
		t.Error("an initiator side without the key is not closed")
	}

	relayLeg(t, addr, uuid, "TGT1", testServerKey)
	relayLeg(t, addr, uuid, "", testServerKey)
	waitRelayPairing(t, srv)
}

// An upgraded install pairs the sides without the key and counts the
// devices behind them: of one side without the key, the one that names
// the device is the initiator, the other one the device; when both sides
// came without it, both devices count.
func TestAnUpgradedRelayKeepsKeylessDevices(t *testing.T) {
	srv, reg, check, addr := keyCheckRelay(t, false)
	const uuid = "key-check-keyless-uuid"
	reg.AuthorizeFor(uuid, "INIT2", "TGT2", 0)
	relayLeg(t, addr, uuid, "TGT2", testServerKey)
	relayLeg(t, addr, uuid, "", rustDeskKey)
	waitRelayPairing(t, srv)
	if n, _ := check.Recent(); n != 1 {
		t.Fatalf("devices without the key = %d, want the device TGT2", n)
	}

	const uuid2 = "key-check-keyless-uuid-2"
	reg.AuthorizeFor(uuid2, "INIT2", "TGT3", 0)
	// Neither side names the device here, as a client may leave it out:
	// both devices count
	relayLeg(t, addr, uuid2, "", "")
	relayLeg(t, addr, uuid2, "", "")
	deadline := time.Now().Add(15 * time.Second)
	for srv.ActiveSessions.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.ActiveSessions.Load() < 2 {
		t.Fatal("two sides without the key did not pair on an upgraded install")
	}
	// TGT2 again would be 1 more; INIT2 and TGT3 are new
	if n, _ := check.Recent(); n != 3 {
		t.Errorf("devices without the key = %d, want TGT2, INIT2 and TGT3", n)
	}
}

// The WebSocket relay checks the key like the TCP one.
func TestWSRelayRefusesALegWithoutTheServerKey(t *testing.T) {
	srv, reg, _, _ := keyCheckRelay(t, true)
	const uuid = "key-check-ws-uuid"
	reg.AuthorizeFor(uuid, "INIT4", "TGT4", 0)
	url := fmt.Sprintf("ws://127.0.0.1:%d/", srv.cfg.WSRelayPort())
	time.Sleep(100 * time.Millisecond)
	dial := func(key string) *websocket.Conn {
		ws, _, err := websocket.Dial(t.Context(), url, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ws.CloseNow() })
		data, _ := proto.Marshal(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{
			RequestRelay: &pb.RequestRelay{Uuid: uuid, LicenceKey: key},
		}})
		if err := ws.Write(t.Context(), websocket.MessageBinary, data); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	refused := dial("")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, _, err := refused.Read(ctx); err == nil || ctx.Err() != nil {
		t.Errorf("a WebSocket side without the key is not closed: %v", err)
	}
	dial(testServerKey)
	dial(testServerKey)
	waitRelayPairing(t, srv)
}

// A relay node's leg between two sites comes in through ServeClaimed with
// no RequestRelay of a client: the node proved itself with its own key,
// and the leg pairs with a client side that has the server's key.
func TestARelayNodeLegIsNotCheckedForTheServerKey(t *testing.T) {
	srv, reg, _, addr := keyCheckRelay(t, true)
	const uuid = "key-check-node-leg-uuid"
	reg.AuthorizeFor(uuid, "INIT5", "TGT5", 0)
	relayLeg(t, addr, uuid, "TGT5", testServerKey)
	time.Sleep(100 * time.Millisecond)
	if !reg.Claim(uuid) {
		t.Fatal("the node's side could not claim the session")
	}
	node, other := net.Pipe()
	t.Cleanup(func() { node.Close(); other.Close() })
	go srv.ServeClaimed(node, uuid)
	waitRelayPairing(t, srv)
}
