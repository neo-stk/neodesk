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
