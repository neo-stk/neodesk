package signal

import (
	"bytes"
	"encoding/hex"
	"net"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/crypto"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
	pb "github.com/neo-stk/neodesk/neodesk-server/proto"
	"google.golang.org/protobuf/proto"
)

var (
	victimUUID = []byte("victim-machine-uid")
	victimPK   = bytes.Repeat([]byte{0x56}, 32)
)

// putKeyedVictim stores a peer with a key in the database and online over
// UDP at addr.
func putKeyedVictim(t *testing.T, srv *Server, database db.Database, id string, addr *net.UDPAddr) {
	t.Helper()
	if err := database.UpsertPeer(&db.Peer{
		ID:     id,
		UUID:   hex.EncodeToString(victimUUID),
		PK:     victimPK,
		IP:     addr.IP.String(),
		Status: "ONLINE",
	}); err != nil {
		t.Fatal(err)
	}
	srv.peers.Put(&peer.Entry{
		ID:         id,
		UUID:       victimUUID,
		PK:         victimPK,
		IP:         addr.String(),
		UDPAddr:    addr,
		ConnType:   peer.ConnUDP,
		LastReg:    time.Now(),
		StatusTier: peer.StatusOnline,
	})
}

func registerPeerAsksForKey(t *testing.T, msg *pb.RendezvousMessage) bool {
	t.Helper()
	rpr := msg.GetRegisterPeerResponse()
	if rpr == nil {
		t.Fatalf("expected RegisterPeerResponse, got %+v", msg)
	}
	return rpr.GetRequestPk()
}

func TestHeartbeatFromAnotherIPDoesNotMoveKeyedPeer(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeLocked)
	recv, attacker := attachTestUDPPair(t, srv)
	victimAddr := udpAddr("203.0.113.80", 40000)
	putKeyedVictim(t, srv, database, "VICTIM01", victimAddr)

	srv.handleRegisterPeer(&pb.RegisterPeer{Id: "VICTIM01", Serial: 1}, attacker)

	if !registerPeerAsksForKey(t, readUDPRendezvous(t, recv)) {
		t.Fatal("a heartbeat from another IP must be answered with request_pk")
	}
	if ip, _, _ := srv.peers.Endpoint("VICTIM01"); !ip.Equal(victimAddr.IP) {
		t.Fatalf("victim moved to %s on a heartbeat alone", ip)
	}
	if found := srv.peers.FindByAddr(attacker); found != nil {
		t.Fatalf("the sender's address resolves to %s", found.ID)
	}
	if id, ok := srv.requireAuthorizedInitiator(attacker, "OTHER001", "", 0); ok && id == "VICTIM01" {
		t.Fatal("the sender was authorized as the victim")
	}
}

// TestANewPortOnTheSameIPShowsItsKey: a heartbeat from another port on the IP
// of a live peer asks for the key and leaves the peer where it is. The app
// answers on that socket, which moves it at once. A peer that isn't live
// any more comes back at its new port.
func TestANewPortOnTheSameIPShowsItsKey(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	recv, newAddr := attachTestUDPPair(t, srv)
	known := udpAddr(newAddr.IP.String(), 1)
	putKeyedVictim(t, srv, database, "ROAMING01", known)
	heartbeat := func(asks bool, at *net.UDPAddr) {
		t.Helper()
		srv.handleRegisterPeer(&pb.RegisterPeer{Id: "ROAMING01", Serial: 1}, newAddr)
		if got := registerPeerAsksForKey(t, readUDPRendezvous(t, recv)); got != asks {
			t.Errorf("the heartbeat asks for the key: %v, want %v", got, asks)
		}
		if route, _ := srv.peers.Route("ROAMING01"); route.UDPAddr.Port != at.Port {
			t.Errorf("the peer is reached at %s, want %s", route.UDPAddr, at)
		}
	}
	heartbeat(true, known)
	srv.handleRegisterPk(&pb.RegisterPk{Id: "ROAMING01", Uuid: victimUUID, Pk: victimPK}, newAddr)
	if got := registerPkResult(readUDPRendezvous(t, recv)); got != pb.RegisterPkResponse_OK {
		t.Fatalf("matching RegisterPk = %v, want OK", got)
	}
	heartbeat(false, newAddr)

	srv.peers.Put(&peer.Entry{ID: "ROAMING01", UUID: victimUUID, PK: victimPK, IP: known.String(), UDPAddr: known,
		ConnType: peer.ConnUDP, LastReg: time.Now().Add(-config.RegTimeout - time.Second)})
	heartbeat(false, newAddr)
}

// upserts counts the device rows written whole.
type upserts struct {
	db.Database
	n int
}

func (u *upserts) UpsertPeer(p *db.Peer) error { u.n++; return u.Database.UpsertPeer(p) }

// TestAKeyShownAgainWritesOnceAMinute: a live device that shows its key from
// port after port of its IP moves each time. Its row is written once a minute,
// with when it was seen.
func TestAKeyShownAgainWritesOnceAMinute(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	written := &upserts{Database: database}
	srv.db = written
	putKeyedVictim(t, srv, database, "ROAMING02", udpAddr("203.0.113.87", 40000))
	for port := 41000; port < 41004; port++ {
		addr := udpAddr("203.0.113.87", port)
		srv.handleRegisterPk(&pb.RegisterPk{Id: "ROAMING02", Uuid: victimUUID, Pk: victimPK}, addr)
		if route, _ := srv.peers.Route("ROAMING02"); route.UDPAddr == nil || route.UDPAddr.Port != port {
			t.Errorf("the device is reached at %s, want %s", route.UDPAddr, addr)
		}
	}
	if written.n != 1 {
		t.Errorf("the row was written %d times, want once", written.n)
	}
	row, err := database.GetPeer("ROAMING02")
	if err != nil || row == nil || row.Status != "ONLINE" || row.IP != "203.0.113.87" || time.Since(row.LastOnline.Time) > time.Minute {
		t.Errorf("the row: %+v, %v; want it online there just now", row, err)
	}
	srv.handleRegisterPk(&pb.RegisterPk{Id: "ROAMING02", Uuid: victimUUID, Pk: victimPK}, udpAddr("203.0.113.88", 41000))
	if written.n != 2 {
		t.Errorf("from another IP the row was written %d times, want it written again", written.n)
	}
}

// TestAnotherWebSocketOfTheSameIPShowsItsKey: a heartbeat on a second WebSocket
// from the IP of a peer that is live on one leaves the peer on the first.
func TestAnotherWebSocketOfTheSameIPShowsItsKey(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	putKeyedVictim(t, srv, database, "SOCKETS06", udpAddr("203.0.113.86", 40000))
	srv.peers.BindWS("SOCKETS06", "a WebSocket")
	for remote, accepted := range map[string]bool{"203.0.113.86:40000": true, "203.0.113.86:41000": false} {
		if resp, ok := srv.handleRegisterPeerWS(&pb.RegisterPeer{Id: "SOCKETS06", Serial: 1}, remote); ok != accepted || registerPeerAsksForKey(t, resp) == accepted {
			t.Errorf("heartbeat from %s: %+v, taken as the peer's %v, want %v", remote, resp, ok, accepted)
		}
	}
	if entry := srv.peers.Get("SOCKETS06"); entry.IP != "203.0.113.86:40000" {
		t.Errorf("the peer moved to %s", entry.IP)
	}
}

func TestMatchingRegisterPkOverUDPMovesKeyedPeer(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	recv, newAddr := attachTestUDPPair(t, srv)
	putKeyedVictim(t, srv, database, "MOVED0001", udpAddr("203.0.113.81", 40000))

	srv.handleRegisterPk(&pb.RegisterPk{Id: "MOVED0001", Uuid: victimUUID, Pk: victimPK}, newAddr)

	if got := registerPkResult(readUDPRendezvous(t, recv)); got != pb.RegisterPkResponse_OK {
		t.Fatalf("matching RegisterPk = %v, want OK", got)
	}
	if found := srv.peers.FindByAddr(newAddr); found == nil || found.ID != "MOVED0001" {
		t.Fatalf("after a matching RegisterPk the new address resolves to %+v", found)
	}
	srv.handleRegisterPeer(&pb.RegisterPeer{Id: "MOVED0001", Serial: 1}, newAddr)
	if registerPeerAsksForKey(t, readUDPRendezvous(t, recv)) {
		t.Fatal("the heartbeat after the move must not ask for the key again")
	}
}

func TestHeartbeatAfterRestartFromAnotherIPDoesNotRegisterKeyedPeer(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	recv, attacker := attachTestUDPPair(t, srv)
	putKeyedVictim(t, srv, database, "RESTART02", udpAddr("203.0.113.82", 40000))
	srv.peers.Remove("RESTART02")

	srv.handleRegisterPeer(&pb.RegisterPeer{Id: "RESTART02", Serial: 1}, attacker)

	if !registerPeerAsksForKey(t, readUDPRendezvous(t, recv)) {
		t.Fatal("a heartbeat from another IP than the stored one must be answered with request_pk")
	}
	if entry := srv.peers.Get("RESTART02"); entry != nil {
		t.Fatalf("the heartbeat registered the peer at %s", entry.IP)
	}
}

func TestWSHeartbeatDoesNotMoveKeyedUDPPeer(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	victimAddr := udpAddr("203.0.113.83", 40000)
	putKeyedVictim(t, srv, database, "VICTIM03", victimAddr)

	resp, accepted := srv.handleRegisterPeerWS(&pb.RegisterPeer{Id: "VICTIM03", Serial: 1}, "198.51.100.7:51000")
	if accepted {
		t.Fatal("the WebSocket was accepted as the victim's transport")
	}

	if resp == nil || !registerPeerAsksForKey(t, resp) {
		t.Fatalf("a WebSocket heartbeat for a UDP peer must ask for the key, got %+v", resp)
	}
	if entry := srv.peers.Get("VICTIM03"); entry.ConnType != peer.ConnUDP || entry.IP != victimAddr.String() {
		t.Fatalf("victim moved to %s %s", entry.ConnType, entry.IP)
	}
}

func TestRegisterPkWithoutIdentityIsRefusedForKnownPeer(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeLocked)
	victimAddr := udpAddr("203.0.113.84", 40000)
	putKeyedVictim(t, srv, database, "VICTIM04", victimAddr)
	attacker := "198.51.100.8:47777"
	srv.tcpPunchConns.Store(peer.NormalizeAddr(attacker), &tcpPunchConn{createdAt: time.Now()})

	for _, msg := range []*pb.RegisterPk{
		{Id: "VICTIM04"},
		{Id: "VICTIM04", Uuid: victimUUID},
		{Id: "VICTIM04", Pk: victimPK},
	} {
		if got := registerPkResult(srv.processRegisterPk(msg, attacker)); got == pb.RegisterPkResponse_OK {
			t.Fatalf("RegisterPk uuid=%d pk=%d bytes was accepted", len(msg.Uuid), len(msg.Pk))
		}
	}
	if entry := srv.peers.Get("VICTIM04"); entry.IP != victimAddr.String() {
		t.Fatalf("victim's address became %s", entry.IP)
	}
	if bound := srv.peerIDBySessionAddr(attacker); bound != "" {
		t.Fatalf("the sender's session was bound to %q", bound)
	}
}

// No-register-device RegisterPk is a key-only exchange: it must not bind the
// WebSocket as the transport of the id it names.
func TestWSNoRegisterDeviceDoesNotBindPeer(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.SignalPort = 29210
	cfg.RelayPort = 29211
	dir := t.TempDir()
	cfg.DBPath = dir + "/test.db"
	cfg.KeyFile = dir + "/id_ed25519"
	database, err := db.OpenSQLite(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	database.Migrate()
	defer database.Close()
	kp, err := crypto.LoadOrGenerateKeyPair(cfg.KeyFile)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, kp, database)
	ctx := t.Context()
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	victimAddr := udpAddr("203.0.113.85", 40000)
	putKeyedVictim(t, srv, database, "VICTIM05", victimAddr)
	time.Sleep(200 * time.Millisecond)

	ws, _, err := websocket.Dial(ctx, "ws://127.0.0.1:29212/", nil)
	if err != nil {
		t.Fatalf("WS dial: %v", err)
	}
	defer ws.CloseNow()
	data, _ := proto.Marshal(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RegisterPk{
		RegisterPk: &pb.RegisterPk{Id: "VICTIM05", NoRegisterDevice: true},
	}})
	if err := ws.Write(ctx, websocket.MessageBinary, data); err != nil {
		t.Fatal(err)
	}
	readWSProtoSkippingKeepAlive(t, ctx, ws)

	if entry := srv.PeerMap().Get("VICTIM05"); entry.ConnType != peer.ConnUDP || entry.WSConn != nil {
		t.Fatalf("victim bound to the WebSocket: %s %v", entry.ConnType, entry.WSConn != nil)
	}
}

// A row with only one identity field stored (an approval stores the uuid,
// old rows hold only the pk) still needs both fields in the RegisterPk.
func TestRegisterPkNeedsBothFieldsWhenOneIsStored(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	if err := database.UpsertPeer(&db.Peer{ID: "UUIDONLY1", UUID: hex.EncodeToString(victimUUID), Status: "OFFLINE"}); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertPeer(&db.Peer{ID: "PKONLY001", PK: victimPK, Status: "OFFLINE"}); err != nil {
		t.Fatal(err)
	}

	if got := registerPkResult(srv.processRegisterPk(&pb.RegisterPk{Id: "UUIDONLY1", Uuid: victimUUID}, "198.51.100.26:5000")); got == pb.RegisterPkResponse_OK {
		t.Fatal("RegisterPk with the stored uuid and no pk was accepted")
	}
	if got := registerPkResult(srv.processRegisterPk(&pb.RegisterPk{Id: "PKONLY001", Pk: victimPK}, "198.51.100.26:5001")); got == pb.RegisterPkResponse_OK {
		t.Fatal("RegisterPk with the stored pk and no uuid was accepted")
	}
	if got := registerPkResult(srv.processRegisterPk(&pb.RegisterPk{Id: "PKONLY001", Uuid: victimUUID, Pk: victimPK}, "198.51.100.26:5002")); got != pb.RegisterPkResponse_OK {
		t.Fatalf("RegisterPk with the stored pk and a uuid = %v, want OK", got)
	}
}

// onePeerElsewhere is the directory of a cluster in which one peer is live on
// another pod.
type onePeerElsewhere struct{ entry peer.Entry }

func (d *onePeerElsewhere) Publish([]*peer.Entry) peer.PublishResult   { return peer.PublishResult{} }
func (d *onePeerElsewhere) Withdraw([]string)                          {}
func (d *onePeerElsewhere) ByIP(string) []*peer.Entry                  { return nil }
func (d *onePeerElsewhere) LookupAddr(string) (*peer.Entry, bool)      { return nil, false }
func (d *onePeerElsewhere) LookupMany([]string) map[string]*peer.Entry { return nil }
func (d *onePeerElsewhere) Lookup(id string) (*peer.Entry, bool) {
	e := d.entry
	return &e, id == e.ID
}

// TestAPeerOfAnotherPodShowsItsKey: a heartbeat here for a peer that is live on
// another pod at another port asks for the key before the peer moves here.
func TestAPeerOfAnotherPodShowsItsKey(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	recv, newAddr := attachTestUDPPair(t, srv)
	known := udpAddr(newAddr.IP.String(), 1)
	putKeyedVictim(t, srv, database, "OTHERPOD1", known)
	entry := srv.peers.Get("OTHERPOD1")
	srv.peers.Remove("OTHERPOD1")
	entry.Owner = "pod-b"
	srv.peers.SetDirectory(&onePeerElsewhere{*entry}, "pod-a")

	srv.handleRegisterPeer(&pb.RegisterPeer{Id: "OTHERPOD1", Serial: 1}, newAddr)
	if !registerPeerAsksForKey(t, readUDPRendezvous(t, recv)) || srv.peers.GetLocal("OTHERPOD1") != nil {
		t.Errorf("after the heartbeat: %+v, want the question for the key and the peer where it was", srv.peers.GetLocal("OTHERPOD1"))
	}
	srv.handleRegisterPk(&pb.RegisterPk{Id: "OTHERPOD1", Uuid: victimUUID, Pk: victimPK}, newAddr)
	if got := registerPkResult(readUDPRendezvous(t, recv)); got != pb.RegisterPkResponse_OK || srv.peers.GetLocal("OTHERPOD1") == nil {
		t.Errorf("after its key: %v, %+v", got, srv.peers.GetLocal("OTHERPOD1"))
	}
}
