package signal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	pb "github.com/neo-stk/neodesk/neodesk-server/proto"
)

var approveDeviceKey = bytes.Repeat([]byte{0x42}, 32) // the key newRegisterPk sends
var approveOtherKey = bytes.Repeat([]byte{0x43}, 32)

// seedFormerID registers an ID and deletes it for good, so the ID is held for
// another device and a heartbeat under it reaches checkEnrollmentPermission.
func seedFormerID(t *testing.T, database db.Database, id string) {
	t.Helper()
	if err := database.UpsertPeer(&db.Peer{ID: id, UUID: "u-" + id, PK: []byte("old-key"), Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	if err := database.HardDeletePeerReserving(id); err != nil {
		t.Fatal(err)
	}
}

// pendingRequest reads a device's waiting request, nil when there is none.
func pendingRequest(t *testing.T, database db.Database, id string) map[string]any {
	t.Helper()
	raw, err := database.GetConfig("pending_device_" + id)
	if err != nil || raw == "" {
		return nil
	}
	req := map[string]any{}
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatalf("pending request of %s: %v", id, err)
	}
	return req
}

// approveWaiting does to the database what the API's approval with allow former
// ID does: bind the key the request noted, make the device row, clear the
// reservation, delete the request. It leaves the in-memory transport alone, so
// the test sees what the held entry does on approval.
func approveWaiting(t *testing.T, database db.Database, id string) {
	t.Helper()
	req := pendingRequest(t, database, id)
	if req == nil {
		t.Fatalf("no request to approve for %s", id)
	}
	keyB64, _ := req["register_pk"].(string)
	pk, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil || len(pk) == 0 {
		t.Fatalf("request of %s noted no key to bind: %q", id, keyB64)
	}
	uuidHex, _ := req["register_uuid"].(string)
	if err := database.ReleaseFormerPeerID(id); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertPeer(&db.Peer{ID: id, UUID: uuidHex, PK: pk, Status: "OFFLINE", DeviceType: "neodesk-desktop"}); err != nil {
		t.Fatal(err)
	}
	if err := database.DeleteConfig("pending_device_" + id); err != nil {
		t.Fatal(err)
	}
}

// rejectFormerID does to a former ID what the API's rejection does: delete the
// request and write the rejection marker, and leave the reservation (it makes
// no peer row and no ban for an ID another device had).
func rejectFormerID(t *testing.T, database db.Database, id string) {
	t.Helper()
	if err := database.DeleteConfig("pending_device_" + id); err != nil {
		t.Fatal(err)
	}
	if err := database.SetConfig("rejected_device_"+id, `{"rejected":true}`); err != nil {
		t.Fatal(err)
	}
}

// heartbeater sends a heartbeat for id over the chosen transport and returns the
// RegisterPeerResponse, plus the client address to send a RegisterPk from.
func heartbeater(t *testing.T, srv *Server, id, transport string) (func(serial int32) *pb.RegisterPeerResponse, string) {
	t.Helper()
	if transport == "udp" {
		recv, target := attachTestUDPPair(t, srv)
		return func(serial int32) *pb.RegisterPeerResponse {
			srv.handleRegisterPeer(&pb.RegisterPeer{Id: id, Serial: serial}, target)
			return readUDPRendezvous(t, recv).GetRegisterPeerResponse()
		}, target.String()
	}
	const addr = "203.0.113.50:41000"
	return func(serial int32) *pb.RegisterPeerResponse {
		resp, _ := srv.handleRegisterPeerWS(&pb.RegisterPeer{Id: id, Serial: serial}, addr)
		return resp.GetRegisterPeerResponse()
	}, addr
}

func registerKey(srv *Server, id string, pk []byte, from string) pb.RegisterPkResponse_Result {
	msg := newRegisterPk(id)
	msg.Pk = pk
	return registerPkResult(srv.processRegisterPk(msg, from))
}

// A device deleted for good while its app ran comes back under its former ID;
// in open mode the same wait happens, where a new device would normally be
// admitted at once. A managed device's first contact can be a heartbeat too.
// Either way the app already trusts the server, so it sends heartbeats and
// never a RegisterPk of its own — the server has to ask it for its key while
// the request has none, so the approval binds it and one approval brings the
// device online. A different key is still refused. Over UDP and WebSocket.
//
// Without the ask the request never gets a key: in open mode the heartbeat was
// answered nothing, and in managed mode it was answered RequestPk false, so the
// approval bound no key and the returning app was refused as an unapproved
// first key.
func TestWaitingDeviceAskedForKeySoOneApprovalBringsItOnline(t *testing.T) {
	cases := []struct {
		name string
		mode string
		seed func(*testing.T, db.Database, string)
	}{
		{"open mode, former ID", config.EnrollmentModeOpen, seedFormerID},
		{"managed mode, new ID", config.EnrollmentModeManaged, func(*testing.T, db.Database, string) {}},
	}
	for _, tc := range cases {
		for _, transport := range []string{"udp", "ws"} {
			t.Run(tc.name+"/"+transport, func(t *testing.T) {
				srv, database := newTestSignalServer(t, tc.mode)
				const id = "WAITKEY1"
				tc.seed(t, database, id)
				hb, addr := heartbeater(t, srv, id, transport)

				if r := hb(1); r == nil || !r.GetRequestPk() {
					t.Fatalf("first heartbeat of a waiting device = %+v, want RequestPk true", r)
				}
				if pendingRequest(t, database, id) == nil {
					t.Fatal("the request was not queued for approval")
				}
				if got := registerKey(srv, id, approveDeviceKey, addr); got != pb.RegisterPkResponse_NOT_DEPLOYED {
					t.Fatalf("RegisterPk while waiting = %v, want NOT_DEPLOYED", got)
				}
				if noted, _ := pendingRequest(t, database, id)["register_pk"].(string); noted != base64.StdEncoding.EncodeToString(approveDeviceKey) {
					t.Fatalf("noted key = %q, want the device's key", noted)
				}
				if r := hb(2); r == nil || r.GetRequestPk() {
					t.Fatalf("heartbeat after the key was noted = %+v, want RequestPk false", r)
				}

				// One approval, with the held transport left in place.
				approveWaiting(t, database, id)
				if got := registerKey(srv, id, approveOtherKey, "198.51.100.9:40000"); got != pb.RegisterPkResponse_NOT_SUPPORT {
					t.Fatalf("a different key after approval = %v, want NOT_SUPPORT", got)
				}
				if got := registerKey(srv, id, approveDeviceKey, addr); got != pb.RegisterPkResponse_OK {
					t.Fatalf("the device's own key after one approval = %v, want OK", got)
				}
				if p, err := database.GetPeer(id); err != nil || p == nil || !bytes.Equal(p.PK, approveDeviceKey) {
					t.Fatalf("device is not online with its key after one approval: %+v, %v", p, err)
				}
			})
		}
	}
}

// After an administrator releases a former ID in open mode, the waiting
// computer must come online by itself: the mode admits any new device and the
// ID is no longer held, so the heartbeat asks for the key again and the
// RegisterPk registers it and closes the request. Without the fix the held
// transport stays "waiting, key noted", RequestPk stays false, and it never
// registers.
func TestReleaseInOpenModeLetsTheWaitingDeviceRegister(t *testing.T) {
	for _, transport := range []string{"udp", "ws"} {
		t.Run(transport, func(t *testing.T) {
			srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
			const id = "RELEASE1"
			seedFormerID(t, database, id)
			hb, addr := heartbeater(t, srv, id, transport)

			hb(1)
			registerKey(srv, id, approveDeviceKey, addr)
			if r := hb(2); r == nil || r.GetRequestPk() {
				t.Fatalf("a waiting device with its key noted = %+v, want RequestPk false", r)
			}

			// The administrator releases the ID, as the API does.
			if err := database.ReleaseFormerPeerID(id); err != nil {
				t.Fatal(err)
			}

			if r := hb(3); r == nil || !r.GetRequestPk() {
				t.Fatalf("heartbeat after the ID was released = %+v, want RequestPk true", r)
			}
			if got := registerKey(srv, id, approveDeviceKey, addr); got != pb.RegisterPkResponse_OK {
				t.Fatalf("RegisterPk after the ID was released = %v, want OK", got)
			}
			if pendingRequest(t, database, id) != nil {
				t.Fatal("the request was not closed when the device joined in open mode")
			}
			if p, err := database.GetPeer(id); err != nil || p == nil {
				t.Fatalf("released device did not get a row: %+v, %v", p, err)
			}
		})
	}
}

// A device waiting in managed mode comes online by itself when the mode is
// switched to open: its ID is not a former one, so it no longer has to wait,
// the heartbeat asks for its key and the RegisterPk registers it. Without the
// fix it stays "waiting, key noted" and never registers.
func TestManagedToOpenWhileWaitingLetsItRegister(t *testing.T) {
	for _, transport := range []string{"udp", "ws"} {
		t.Run(transport, func(t *testing.T) {
			srv, database := newTestSignalServer(t, config.EnrollmentModeManaged)
			const id = "M2OPEN01"
			hb, addr := heartbeater(t, srv, id, transport)

			hb(1)
			registerKey(srv, id, approveDeviceKey, addr)
			if r := hb(2); r == nil || r.GetRequestPk() {
				t.Fatalf("a waiting managed device with its key noted = %+v, want RequestPk false", r)
			}

			srv.cfg.EnrollmentMode = config.EnrollmentModeOpen

			if r := hb(3); r == nil || !r.GetRequestPk() {
				t.Fatalf("heartbeat after the mode became open = %+v, want RequestPk true", r)
			}
			if got := registerKey(srv, id, approveDeviceKey, addr); got != pb.RegisterPkResponse_OK {
				t.Fatalf("RegisterPk after the mode became open = %v, want OK", got)
			}
			if pendingRequest(t, database, id) != nil {
				t.Fatal("the request was not closed when the device joined in open mode")
			}
		})
	}
}

// A retained transport whose join was rejected must not linger: the next
// heartbeat drops it, and it can neither be a session target nor a session
// initiator while the ID is held for another device. Without the fix the entry
// stays in memory and, in open mode, could initiate a session.
func TestRejectedWaitingTransportIsDroppedAndTakesNoSession(t *testing.T) {
	for _, transport := range []string{"udp", "ws"} {
		t.Run(transport, func(t *testing.T) {
			srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
			const id = "REJECT01"
			seedFormerID(t, database, id)

			beat := func(serial int32) {
				if transport == "udp" {
					srv.handleRegisterPeer(&pb.RegisterPeer{Id: id, Serial: serial}, udpAddr("203.0.113.60", 41000))
				} else {
					srv.handleRegisterPeerWS(&pb.RegisterPeer{Id: id, Serial: serial}, "203.0.113.60:41000")
				}
			}

			beat(1)
			if srv.peers.Get(id) == nil {
				t.Fatal("a waiting device's transport should be held so the approval can reach it")
			}

			// The administrator rejects the request, as the API does.
			rejectFormerID(t, database, id)

			beat(2)
			if entry := srv.peers.Get(id); entry != nil {
				t.Errorf("a rejected device's transport was not dropped: %+v", entry)
			}
			if srv.targetAcceptsInboundSession(id) {
				t.Error("a rejected former ID accepted an inbound session")
			}
			if _, ok := srv.finalizeAuthorizedInitiator(id, udpAddr("203.0.113.60", 41000), "TARGET01", false, true); ok {
				t.Error("a rejected former ID was allowed to initiate a session")
			}
		})
	}
}

// A waiting device must not be advertised as online to other clients, even in
// open mode where its transport is held in memory. Without the fix
// pendingEnrollmentIDs looked at managed mode only, so an open-mode former ID
// would show online in people's address books.
func TestWaitingDeviceIsOfflineInTheOnlineQuery(t *testing.T) {
	for _, mode := range []string{config.EnrollmentModeOpen, config.EnrollmentModeManaged} {
		t.Run(mode, func(t *testing.T) {
			srv, database := newTestSignalServer(t, mode)
			const id = "ONLINEQ1"
			if mode == config.EnrollmentModeOpen {
				seedFormerID(t, database, id)
			}
			srv.handleRegisterPeer(&pb.RegisterPeer{Id: id, Serial: 1}, udpAddr("203.0.113.70", 41000))
			if srv.peers.Get(id) == nil {
				t.Fatal("the waiting transport was not held")
			}
			pending := srv.pendingEnrollmentIDs([]byte{0xFF})
			if _, ok := pending[id]; !ok {
				t.Fatalf("a waiting device %s is not hidden from the online query: %v", id, pending)
			}
		})
	}
}

// A waiting device may not be a session target or a session initiator while it
// waits for approval, in open mode and in managed mode.
func TestWaitingDeviceTakesNoSession(t *testing.T) {
	for _, mode := range []string{config.EnrollmentModeOpen, config.EnrollmentModeManaged} {
		t.Run(mode, func(t *testing.T) {
			srv, database := newTestSignalServer(t, mode)
			const id = "NOSESS01"
			if mode == config.EnrollmentModeOpen {
				seedFormerID(t, database, id)
			}
			srv.handleRegisterPeer(&pb.RegisterPeer{Id: id, Serial: 1}, udpAddr("203.0.113.80", 41000))
			if pendingRequest(t, database, id) == nil {
				t.Fatal("the device is not waiting for approval")
			}
			if srv.targetAcceptsInboundSession(id) {
				t.Error("a waiting device accepted an inbound session")
			}
			if _, ok := srv.finalizeAuthorizedInitiator(id, udpAddr("203.0.113.80", 41000), "TARGET01", false, true); ok {
				t.Error("a waiting device was allowed to initiate a session")
			}
		})
	}
}
