package signal

import (
	"context"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	cryptopkg "github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"google.golang.org/protobuf/proto"
)

// setBlocked writes the device's response state as the API's block and
// allow do.
func setBlocked(t *testing.T, database db.Database, id string, blocked bool) {
	t.Helper()
	store := database.Response()
	st, err := store.GetResponseState(id)
	if err != nil {
		t.Fatal(err)
	}
	prev := int64(0)
	if st == nil {
		st = &db.ResponseState{DeviceID: id}
	} else {
		prev = st.Revision
	}
	st.Blocked, st.Revision = blocked, prev+1
	if err := store.SaveResponseState(st, prev); err != nil {
		t.Fatal(err)
	}
}

// A session to a device whose new sessions are blocked is refused on the
// broker path (punch hole) and the relay path (no relay ticket), over TCP
// and WebSocket, and allowed again after the block is lifted.
func TestBlockedDeviceGetsNoNewSession(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.cfg.P2PFirst = false
	putOnlinePeer(srv, "BLOCKTGT1", "198.51.100.71", 52000, peer.ConnUDP)
	putOnlinePeer(srv, "BLOCKINI1", "203.0.113.71", 41000, peer.ConnTCP)
	from := udpAddr("203.0.113.71", 41000)

	relay := func(uuid string, hint peer.ConnType) *pb.RelayResponse {
		t.Helper()
		rr := srv.handleRequestRelayTCP(&pb.RequestRelay{Id: "BLOCKTGT1", Uuid: uuid}, from, hint).GetRelayResponse()
		if rr == nil {
			t.Fatal("no RelayResponse")
		}
		return rr
	}
	punch := func(hint peer.ConnType) *pb.PunchHoleResponse {
		t.Helper()
		return srv.handlePunchHoleRequestTCPWithHint(&pb.PunchHoleRequest{Id: "BLOCKTGT1"}, from, hint).GetPunchHoleResponse()
	}

	setBlocked(t, database, "BLOCKTGT1", true)
	for _, hint := range []peer.ConnType{peer.ConnTCP, peer.ConnWS} {
		if rr := relay("blocked-relay-"+hint.String(), hint); rr.RefuseReason != refuseDeviceBlocked {
			t.Fatalf("relay over %s to a blocked device: %+v", hint, rr)
		}
		if phr := punch(hint); phr == nil || phr.Failure != pb.PunchHoleResponse_OFFLINE {
			t.Fatalf("punch hole over %s to a blocked device: %+v", hint, phr)
		}
	}
	if srv.admitSession(nil, "blocked-ticket", "BLOCKINI1", "BLOCKTGT1", 0, "") != refuseDeviceBlocked {
		t.Fatal("a relay ticket was issued for a blocked device")
	}

	setBlocked(t, database, "BLOCKTGT1", false)
	srv.forgetBlock("BLOCKTGT1") // what the response event does
	if rr := relay("allowed-relay", peer.ConnTCP); rr.RefuseReason != "" || rr.Uuid == "" {
		t.Fatalf("relay after the block was lifted: %+v", rr)
	}
	if phr := punch(peer.ConnTCP); phr != nil && phr.Failure == pb.PunchHoleResponse_OFFLINE {
		t.Fatalf("punch hole after the block was lifted: %+v", phr)
	}
}

// The block is read from the database once and kept; a response event on
// the bus drops the copy, so a lifted block counts at once on every pod.
func TestBlockIsKeptUntilAnEventNamesTheDevice(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.eventBus = events.NewBus()
	ctx, cancel := context.WithCancel(context.Background())
	srv.ctx = ctx
	srv.startBlockListener()
	t.Cleanup(func() { cancel(); srv.wg.Wait() })

	setBlocked(t, database, "CACHED1", true)
	if !srv.sessionsBlocked("CACHED1") {
		t.Fatal("a blocked device takes sessions")
	}
	// Lifted in the database without an event: the copy holds
	setBlocked(t, database, "CACHED1", false)
	if !srv.sessionsBlocked("CACHED1") {
		t.Fatal("the block was read again without an event")
	}
	srv.eventBus.Publish(events.Event{Type: events.EventDeviceResponse, Data: map[string]string{"device_id": "CACHED1"}})
	deadline := time.Now().Add(2 * time.Second)
	for srv.sessionsBlocked("CACHED1") {
		if time.Now().After(deadline) {
			t.Fatal("the event didn't drop the copy")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Over UDP too: the punch hole is refused with the reason, and the relay
// request carries it.
func TestBlockedDeviceIsRefusedOverUDPWithTheReason(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.cfg.P2PFirst = false
	_, targetAddr := attachTestUDPPair(t, srv)
	putOnlinePeer(srv, "BLOCKUDP1", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)
	initiator, initiatorAddr := openLANInitiator(t)
	putOnlinePeer(srv, "BLOCKINI2", "127.0.0.1", initiatorAddr.Port, peer.ConnUDP)
	setBlocked(t, database, "BLOCKUDP1", true)

	srv.handlePunchHoleRequest(&pb.PunchHoleRequest{Id: "BLOCKUDP1"}, initiatorAddr)
	if phr := readUDPRendezvous(t, initiator).GetPunchHoleResponse(); phr == nil || phr.OtherFailure != refuseDeviceBlocked {
		t.Fatalf("UDP punch hole to a blocked device: %+v", phr)
	}
	srv.handleRequestRelay(&pb.RequestRelay{Id: "BLOCKUDP1", Uuid: "blocked-udp-relay"}, initiatorAddr)
	if rr := readUDPRendezvous(t, initiator).GetRelayResponse(); rr == nil || rr.RefuseReason != refuseDeviceBlocked {
		t.Fatalf("UDP relay request to a blocked device: %+v", rr)
	}
}

// A LAN exchange that started before the block gives no local answer
// once the device is blocked.
func TestLANExchangeStopsForABlockedDevice(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.cfg.SameNATRelay = false
	srv.cfg.P2PFallbackMs = 60000
	targetRecv, targetAddr := attachTestUDPPair(t, srv)
	initiatorConn, initiatorAddr := openLANInitiator(t)
	t.Cleanup(func() { srv.cancelPendingLAN(pendingLANKey("LANBLOCK1", initiatorAddr)) })
	putOnlinePeer(srv, "LANBLINI1", initiatorAddr.IP.String(), initiatorAddr.Port, peer.ConnUDP)
	putOnlinePeer(srv, "LANBLOCK1", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)

	srv.handlePunchHoleRequest(&pb.PunchHoleRequest{Id: "LANBLOCK1"}, initiatorAddr)
	fetch := readUDPRendezvous(t, targetRecv).GetFetchLocalAddr()
	if fetch == nil {
		t.Fatal("expected FetchLocalAddr at target")
	}
	setBlocked(t, database, "LANBLOCK1", true)
	srv.forgetBlock("LANBLOCK1")
	srv.handleLocalAddr(&pb.LocalAddr{Id: "LANBLOCK1", SocketAddr: fetch.SocketAddr,
		LocalAddr: cryptopkg.EncodeAddr(udpAddr("192.168.1.30", 54321))}, targetAddr)
	if err := initiatorConn.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	if n, _, err := initiatorConn.ReadFromUDP(buf); err == nil {
		msg := &pb.RendezvousMessage{}
		if proto.Unmarshal(buf[:n], msg) == nil && msg.GetPunchHoleResponse().GetIsLocal() {
			t.Fatal("a blocked device's LAN address went to the caller")
		}
	}
}

// eventDuringRead is a database in which something happens right after a
// response state was read.
type eventDuringRead struct {
	db.Database
	then func()
}

type eventDuringReadStore struct {
	db.ResponseStore
	d *eventDuringRead
}

func (d *eventDuringRead) Response() db.ResponseStore {
	return eventDuringReadStore{d.Database.Response(), d}
}

func (r eventDuringReadStore) GetResponseState(id string) (*db.ResponseState, error) {
	st, err := r.ResponseStore.GetResponseState(id)
	if then := r.d.then; then != nil {
		r.d.then = nil
		then()
	}
	return st, err
}

// A block that comes while the state is read counts for that session and the
// next: the answer read before it is not kept.
func TestABlockDuringTheReadCounts(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.db = &eventDuringRead{Database: database, then: func() {
		setBlocked(t, database, "RACED1", true)
		srv.forgetBlock("RACED1")
	}}
	if first, next := srv.sessionsBlocked("RACED1"), srv.sessionsBlocked("RACED1"); !first || !next {
		t.Errorf("blocked: %v, then %v", first, next)
	}
}
