package signal

import (
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// unreadRemoval can't say whether a device was removed.
type unreadRemoval struct{ db.Database }

func (unreadRemoval) IsPeerSoftDeleted(string) (bool, error) {
	return false, errors.New("database is locked")
}

// TestRegistrationWaitsWhileARemovalCannotBeRead: a device registers, by
// key or heartbeat, only when the server knows that it was not removed, and
// again as soon as the database answers.
func TestRegistrationWaitsWhileARemovalCannotBeRead(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.db = unreadRemoval{database}
	if got := registerPkResult(srv.processRegisterPk(newRegisterPk("UNREAD01"), "203.0.113.11:50123")); got != pb.RegisterPkResponse_SERVER_ERROR {
		t.Errorf("key registration: %v, want SERVER_ERROR", got)
	}
	if !srv.rejectIfPeerSoftDeleted("UNREAD01", "203.0.113.11") {
		t.Error("the heartbeat goes on")
	}
	if p, err := database.GetPeer("UNREAD01"); err != nil || p != nil {
		t.Errorf("the device was stored: %+v (%v)", p, err)
	}
	srv.db = database
	if got := registerPkResult(srv.processRegisterPk(newRegisterPk("UNREAD01"), "203.0.113.11:50123")); got != pb.RegisterPkResponse_OK {
		t.Errorf("key registration once the database answers: %v, want OK", got)
	}
}

// unreadDevice can't load a device from its reads-th read on while broken.
type unreadDevice struct {
	db.Database
	broken bool
	reads  int
}

func (d *unreadDevice) GetPeer(id string) (*db.Peer, error) {
	if d.broken {
		if d.reads--; d.reads < 0 {
			return nil, errors.New("database is locked")
		}
	}
	return d.Database.GetPeer(id)
}

// TestHeartbeatWaitsWhileItsDeviceCannotBeRead: a heartbeat for a stored
// device registers nothing while the device can't be read, and is asked for
// its key once it can.
func TestHeartbeatWaitsWhileItsDeviceCannotBeRead(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	recv, sender := attachTestUDPPair(t, srv)
	home := udpAddr("203.0.113.90", 40000)
	putKeyedVictim(t, srv, database, "STORED01", home)
	srv.peers.Remove("STORED01")
	if err := database.UpdatePeerStatus("STORED01", "OFFLINE", home.IP.String(), "signal"); err != nil {
		t.Fatal(err)
	}
	store := &unreadDevice{Database: database, broken: true}
	srv.db = store
	heartbeat := &pb.RegisterPeer{Id: "STORED01", Serial: 1}

	srv.handleRegisterPeer(heartbeat, sender)
	if resp, accepted := srv.handleRegisterPeerWS(heartbeat, "198.51.100.9:51000"); resp != nil || accepted {
		t.Errorf("WebSocket: %+v, accepted %v, want no answer", resp, accepted)
	}
	if entry := srv.peers.Get("STORED01"); entry != nil {
		t.Errorf("the device is live at %s", entry.IP)
	}
	if p, err := database.GetPeer("STORED01"); err != nil || p.Status != "OFFLINE" || p.IP != home.IP.String() {
		t.Errorf("the stored device: %+v (%v)", p, err)
	}

	store.broken = false
	srv.handleRegisterPeer(heartbeat, sender)
	if !registerPeerAsksForKey(t, readUDPRendezvous(t, recv)) {
		t.Error("the heartbeat once the database answers isn't asked for the key")
	}
}

// TestALiveDeviceStaysWhileItsKeyCannotBeRead: a live device whose key is
// only stored does not move to another address while the key can't be read.
func TestALiveDeviceStaysWhileItsKeyCannotBeRead(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	recv, sender := attachTestUDPPair(t, srv)
	home := udpAddr("203.0.113.91", 40000)
	putKeyedVictim(t, srv, database, "STORED02", home)
	srv.peers.Put(&peer.Entry{ID: "STORED02", IP: home.String(), UDPAddr: home, ConnType: peer.ConnUDP, LastReg: time.Now()})
	srv.db = &unreadDevice{Database: database, broken: true}

	srv.handleRegisterPeer(&pb.RegisterPeer{Id: "STORED02", Serial: 1}, sender)
	if !registerPeerAsksForKey(t, readUDPRendezvous(t, recv)) {
		t.Error("the heartbeat isn't asked for the key")
	}
	if ip, _, _ := srv.peers.Endpoint("STORED02"); !ip.Equal(home.IP) {
		t.Errorf("the device moved to %s", ip)
	}
}

// TestAnEnrolledDeviceIsNotQueuedWhileItCannotBeRead: in Managed mode a
// failed read of an enrolled device puts it in no approval queue, whether it
// checks in, registers its key or starts a session, and it goes on as soon
// as the database answers.
func TestAnEnrolledDeviceIsNotQueuedWhileItCannotBeRead(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeManaged)
	_, sender := attachTestUDPPair(t, srv)
	if err := database.UpsertPeer(&db.Peer{ID: "ENROLLED1", UUID: hex.EncodeToString(victimUUID), PK: victimPK, IP: sender.IP.String()}); err != nil {
		t.Fatal(err)
	}
	store := &unreadDevice{Database: database, broken: true}
	srv.db = store
	heartbeat := &pb.RegisterPeer{Id: "ENROLLED1", Serial: 1}
	// The first read of a heartbeat works and the later ones fail, too
	for reads := range 2 {
		store.reads = reads
		srv.handleRegisterPeer(heartbeat, sender)
		store.reads = reads
		srv.handleRegisterPeerWS(heartbeat, sender.String())
		store.reads = reads
		srv.processRegisterPk(&pb.RegisterPk{Id: "ENROLLED1", Uuid: victimUUID, Pk: victimPK}, sender.String())
	}
	store.reads = 0
	if id, ok := srv.finalizeAuthorizedInitiator("ENROLLED1", sender, "TARGET01", false, true); ok {
		t.Errorf("a session as %q starts without a look at the device", id)
	}
	if allowed, err := srv.checkEnrollmentPermission("ENROLLED1", sender.IP.String()); err == nil || allowed {
		t.Errorf("enrollment: %v (%v), want an error", allowed, err)
	}
	if queued, err := database.GetConfig("pending_device_ENROLLED1"); err != nil || queued != "" {
		t.Errorf("the device waits for approval: %q (%v)", queued, err)
	}
	store.broken = false
	if _, ok := srv.finalizeAuthorizedInitiator("ENROLLED1", sender, "TARGET01", false, true); !ok {
		t.Error("the device can't start a session once the database answers")
	}
}

// unreadRequest can't say whether a device waits for approval.
type unreadRequest struct{ db.Database }

func (d unreadRequest) GetConfig(key string) (string, error) {
	if strings.HasPrefix(key, "pending_device_") {
		return "", errors.New("database is locked")
	}
	return d.Database.GetConfig(key)
}

// TestNoSessionWhileAnApprovalCannotBeRead: a device starts and takes a
// session only when the server knows that it does not wait for approval.
func TestNoSessionWhileAnApprovalCannotBeRead(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeManaged)
	if err := database.UpsertPeer(&db.Peer{ID: "ENROLLED2", PK: victimPK}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		store db.Database
		want  bool
	}{{unreadRequest{database}, false}, {database, true}} {
		srv.db = c.store
		if _, ok := srv.finalizeAuthorizedInitiator("ENROLLED2", udpAddr("203.0.113.92", 40000), "TARGET01", false, true); ok != c.want {
			t.Errorf("%T: starts a session: %v, want %v", c.store, ok, c.want)
		}
		if ok := srv.targetAcceptsInboundSession("ENROLLED2"); ok != c.want {
			t.Errorf("%T: takes a session: %v, want %v", c.store, ok, c.want)
		}
	}
}
