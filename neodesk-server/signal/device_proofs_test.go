package signal

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/clientaddr"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// setVerified stores the attestation record of a device that just proved its
// chip.
func setVerified(t *testing.T, database db.Database, id string) {
	t.Helper()
	if err := database.SetConfig("device_attest_rec_"+id,
		`{"status":"verified","chip_pub":"chip","last_verified":"`+time.Now().UTC().Format(time.RFC3339)+`"}`); err != nil {
		t.Fatal(err)
	}
}

// proofWanted reports whether the device has to prove its chip again.
func proofWanted(t *testing.T, database db.Database, id string) bool {
	t.Helper()
	value, err := database.GetConfig("device_attest_rec_" + id)
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(value), &rec); err != nil {
		t.Fatal(err)
	}
	return rec["recheck_requested"] != nil
}

// With Refuse sessions to unverified devices on, an unverified device gets neither a punch hole
// nor a relay, over TCP and WebSocket, and the caller learns why; with it
// off, or once the device is verified, the session goes on.
func TestUnverifiedDeviceGetsNoSessionWhileRefused(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.cfg.P2PFirst = false
	srv.SetDeviceProofs(api.NewDeviceProofs(database))
	putOnlinePeer(srv, "CHIPTGT1", "198.51.100.81", 52000, peer.ConnUDP)
	putOnlinePeer(srv, "CHIPINI1", "203.0.113.81", 41000, peer.ConnTCP)
	if err := database.CreateOrganization(&db.Organization{ID: "org-1", Name: "Org", Slug: "org"}); err != nil {
		t.Fatal(err)
	}
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-1", DeviceID: "CHIPTGT1"}); err != nil {
		t.Fatal(err)
	}
	from := udpAddr("203.0.113.81", 41000)
	check := func(step string, want string) {
		t.Helper()
		for _, hint := range []peer.ConnType{peer.ConnTCP, peer.ConnWS} {
			rr := srv.handleRequestRelayTCP(&pb.RequestRelay{Id: "CHIPTGT1", Uuid: step + hint.String()}, from, hint).GetRelayResponse()
			if rr == nil || rr.RefuseReason != want {
				t.Errorf("%s: relay over %s: %+v, want reason %q", step, hint, rr, want)
			}
			phr := srv.handlePunchHoleRequestTCPWithHint(&pb.PunchHoleRequest{Id: "CHIPTGT1"}, from, hint).GetPunchHoleResponse()
			if got := phr.GetOtherFailure(); got != want {
				t.Errorf("%s: punch hole over %s: %+v, want reason %q", step, hint, phr, want)
			}
		}
	}
	policy := func(value string) {
		t.Helper()
		if err := database.SetOrgSetting("org-1", "policy_security", value); err != nil {
			t.Fatal(err)
		}
	}

	check("no-policy", "")
	policy(`{"refuse_unverified_sessions":true}`)
	check("on", refuseDeviceUnverified)
	setVerified(t, database, "CHIPTGT1")
	check("verified", "")
	if err := srv.proofs.RequireFreshProof("CHIPTGT1"); err != nil {
		t.Fatal(err)
	}
	check("registered-anew", refuseDeviceUnverified)
	policy(`{"refuse_unverified_sessions":false}`)
	check("off", "")
}

// A registration after a silence, from another address or after a restart of
// the server asks for a fresh proof, on every transport; a device that only
// shows its key again, or has a new port from its NAT, keeps its proof.
func TestNewRegistrationAsksForAFreshProof(t *testing.T) {
	const id = "CHIPREG1"
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.SetDeviceProofs(api.NewDeviceProofs(database))
	// as handleRegisterPk does
	key := func(ip string, port int) func() {
		return func() {
			addr := udpAddr(ip, port)
			got := registerPkResult(srv.processRegisterPk(newRegisterPk(id), addr.String()))
			srv.peers.MoveToUDP(id, addr)
			if got != pb.RegisterPkResponse_OK {
				t.Fatalf("RegisterPk from %s: %v", addr, got)
			}
		}
	}
	heartbeat := func(ip string, port int) func() {
		return func() { srv.handleRegisterPeer(&pb.RegisterPeer{Id: id}, udpAddr(ip, port)) }
	}
	ws := func(addr string) func() {
		return func() { srv.handleRegisterPeerWS(&pb.RegisterPeer{Id: id}, addr) }
	}
	silent := func() {
		entry := srv.peers.GetLocal(id)
		entry.LastReg = time.Now().Add(-2 * config.RegTimeout)
		srv.peers.Put(entry)
	}

	heartbeat("198.51.100.90", 50000)()
	key("198.51.100.90", 50000)()
	for _, step := range []struct {
		name     string
		before   func()
		register func()
		want     bool
	}{
		{"the key again", nil, key("198.51.100.90", 50000), false},
		{"a new port", nil, key("198.51.100.90", 50001), false},
		{"a heartbeat", nil, heartbeat("198.51.100.90", 50000), false},
		{"another address", nil, key("198.51.100.91", 50000), true},
		{"a heartbeat after a silence", silent, heartbeat("198.51.100.91", 50000), true},
		{"a restart, heartbeat first", func() { srv.peers.Remove(id) }, heartbeat("198.51.100.91", 50000), true},
		{"a restart, key first", func() { srv.peers.Remove(id) }, key("198.51.100.91", 50000), true},
		{"a restart over WebSocket", func() { srv.peers.Remove(id) }, ws("198.51.100.91:50000"), true},
	} {
		// where the device is now stays its stored address
		if err := database.UpdatePeerStatus(id, "ONLINE", clientaddr.Host(srv.peers.Get(id).IP), "signal"); err != nil {
			t.Fatal(err)
		}
		setVerified(t, database, id)
		if step.before != nil {
			step.before()
		}
		step.register()
		if got := proofWanted(t, database, id); got != step.want {
			t.Errorf("%s: fresh proof wanted %v, want %v", step.name, got, step.want)
		}
	}
}

type brokenProofs struct{}

func (brokenProofs) RefusesSession(string) (bool, error) { return false, errors.New("no database") }
func (brokenProofs) RequireFreshProof(string) error      { return errors.New("no database") }

// While the proofs can't be read or changed, no session starts and no new
// registration counts, so an old proof never stands in for a new one.
func TestUnreadableProofsRefuse(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	known := newRegisterPk("CHIPBAD1")
	if err := database.UpsertPeer(&db.Peer{ID: "CHIPBAD1", UUID: fmt.Sprintf("%x", known.Uuid), PK: known.Pk}); err != nil {
		t.Fatal(err)
	}
	srv.SetDeviceProofs(brokenProofs{})
	if got := srv.admitSession(nil, "", "CHIPINI1", "CHIPBAD1", 0, ""); got != refuseDeviceUnverified {
		t.Errorf("session: %q", got)
	}
	srv.handleRegisterPeer(&pb.RegisterPeer{Id: "CHIPBAD1"}, udpAddr("198.51.100.92", 50000))
	if srv.peers.Get("CHIPBAD1") != nil {
		t.Error("the device came online with its old proof")
	}
	if got := registerPkResult(srv.processRegisterPk(known, "198.51.100.92:50000")); got != pb.RegisterPkResponse_SERVER_ERROR {
		t.Errorf("RegisterPk: %v", got)
	}
}
