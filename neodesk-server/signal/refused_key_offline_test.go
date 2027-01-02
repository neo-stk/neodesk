package signal

import (
	"bytes"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// A reinstalled computer comes back with the same ID and a new key. The server
// refuses the key; the device must then show offline at once, not stay online
// from before the refusal until the stale sweep (#1420).
func TestRefusedKeyMarksTheDeviceOffline(t *testing.T) {
	own := bytes.Repeat([]byte{0x42}, 32)
	other := bytes.Repeat([]byte{0x43}, 32)
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	if err := database.UpsertPeer(&db.Peer{ID: "REINST01"}); err != nil {
		t.Fatal(err)
	}
	enrollWithKey(t, database, "REINST01", own)

	const addr = "198.51.100.7:40000"
	register := func(pk []byte) pb.RegisterPkResponse_Result {
		msg := newRegisterPk("REINST01")
		msg.Pk = pk
		return registerPkResult(srv.processRegisterPk(msg, addr))
	}

	// Approved and online with its enrolled key, from its own address.
	if got := register(own); got != pb.RegisterPkResponse_OK {
		t.Fatalf("first key = %v, want OK", got)
	}
	if p, _ := database.GetPeer("REINST01"); p == nil || p.Status != "ONLINE" {
		t.Fatalf("after approval the device is %+v, want ONLINE", p)
	}

	sub := srv.EventBus().SubscribeBuffered("", 64)
	t.Cleanup(func() { srv.EventBus().Unsubscribe(sub) })

	// Reinstalled: the same ID shows a new key from the same address.
	if got := register(other); got != pb.RegisterPkResponse_NOT_SUPPORT {
		t.Fatalf("the new key = %v, want NOT_SUPPORT", got)
	}
	if !srv.peers.KeyRefused("REINST01") {
		t.Error("the key should be refused")
	}
	if p, _ := database.GetPeer("REINST01"); p == nil || p.Status != "OFFLINE" {
		t.Fatalf("while its key is refused the device is %+v, want OFFLINE", p)
	}
	if !sawPeerOffline(sub, "REINST01") {
		t.Error("the console was not told the refused device went offline")
	}
}

// A computer that joined and lost its key before it registered here has no live
// entry. Its refused key counts from the address it was last heard of at, and
// from no other: anybody can send a RegisterPk for a device that is away.
func TestRefusedKeyOfADeviceThatNeverRegistered(t *testing.T) {
	const id, home, elsewhere = "JOINED01", "198.51.100.7:40000", "203.0.113.9:40000"
	own, other := bytes.Repeat([]byte{0x42}, 32), bytes.Repeat([]byte{0x43}, 32)
	srv, database := newTestSignalServer(t, config.EnrollmentModeManaged)
	if err := database.UpsertPeer(&db.Peer{ID: id, UUID: "test-uuid-" + id, IP: "198.51.100.7", Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	enrollWithKey(t, database, id, own)
	sub := srv.EventBus().SubscribeBuffered("", 64)
	t.Cleanup(func() { srv.EventBus().Unsubscribe(sub) })
	uuid := newRegisterPk(id).Uuid
	register := func(pk []byte, addr string, want pb.RegisterPkResponse_Result, status string, refused bool) {
		t.Helper()
		msg := newRegisterPk(id)
		msg.Pk, msg.Uuid = pk, uuid
		if got := registerPkResult(srv.processRegisterPk(msg, addr)); got != want {
			t.Errorf("key %x from %s = %v, want %v", pk[:1], addr, got, want)
		}
		if p, _ := database.GetPeer(id); p == nil || p.Status != status {
			t.Errorf("after key %x from %s the device is %+v, want %s", pk[:1], addr, p, status)
		}
		if got := srv.keyRefusedStored(id); got != refused {
			t.Errorf("after key %x from %s its refusal is noted: %v, want %v", pk[:1], addr, got, refused)
		}
	}
	register(other, elsewhere, pb.RegisterPkResponse_NOT_SUPPORT, "ONLINE", false)
	// Another computer behind the same router
	uuid = []byte("a-neighbour")
	register(other, home, pb.RegisterPkResponse_UUID_MISMATCH, "ONLINE", false)
	uuid = newRegisterPk(id).Uuid
	register(other, home, pb.RegisterPkResponse_NOT_SUPPORT, "OFFLINE", true)
	if !sawPeerOffline(sub, id) {
		t.Error("the console was not told the refused device went offline")
	}
	register(own, home, pb.RegisterPkResponse_OK, "ONLINE", false)
	// Live with its own key: nobody else changes anything
	register(other, elsewhere, pb.RegisterPkResponse_NOT_SUPPORT, "ONLINE", false)
	uuid = []byte("a-neighbour")
	register(other, home, pb.RegisterPkResponse_UUID_MISMATCH, "ONLINE", false)
}

// Without a uuid the server can't tell the computer from a neighbour's.
func TestRefusedKeyOfADeviceWithoutAUUID(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeManaged)
	if err := database.UpsertPeer(&db.Peer{ID: "NOUUID01", IP: "198.51.100.7", Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	enrollWithKey(t, database, "NOUUID01", bytes.Repeat([]byte{0x42}, 32))
	msg := newRegisterPk("NOUUID01")
	msg.Pk = bytes.Repeat([]byte{0x43}, 32)
	if got := registerPkResult(srv.processRegisterPk(msg, "198.51.100.7:40000")); got != pb.RegisterPkResponse_NOT_SUPPORT {
		t.Errorf("another key = %v, want NOT_SUPPORT", got)
	}
	if p, _ := database.GetPeer("NOUUID01"); p == nil || p.Status != "ONLINE" || srv.keyRefusedStored("NOUUID01") {
		t.Errorf("the device is %+v, its refusal noted: %v", p, srv.keyRefusedStored("NOUUID01"))
	}
}

// sawPeerOffline reports whether an EventPeerOffline for id reaches the bus
// within a short window.
func sawPeerOffline(sub *events.Subscriber, id string) bool {
	deadline := time.After(300 * time.Millisecond)
	for {
		select {
		case ev := <-sub.Ch:
			if ev.Type == events.EventPeerOffline && ev.Data["id"] == id {
				return true
			}
		case <-deadline:
			return false
		}
	}
}
