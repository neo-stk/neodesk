package signal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// enrollWithKey stores the key a device was enrolled with, as the API does.
func enrollWithKey(t *testing.T, database db.Database, id string, key []byte) {
	t.Helper()
	if err := database.SetConfig(enrolledKeyConfigPrefix+id, base64.StdEncoding.EncodeToString(key)); err != nil {
		t.Fatal(err)
	}
}

// A device the server knows without a key takes the one it was enrolled with,
// in every enrollment mode. Without one its key waits for an administrator,
// and the first that came stays the one to decide on.
func TestFirstKeyIsTheOneTheDeviceWasEnrolledWith(t *testing.T) {
	own, other := bytes.Repeat([]byte{0x42}, 32), bytes.Repeat([]byte{0x43}, 32)
	for _, mode := range []string{config.EnrollmentModeOpen, config.EnrollmentModeManaged, config.EnrollmentModeLocked} {
		t.Run(mode, func(t *testing.T) {
			srv, database := newTestSignalServer(t, mode)
			register := func(id string, pk []byte, addr string) pb.RegisterPkResponse_Result {
				msg := newRegisterPk(id)
				msg.Pk = pk
				return registerPkResult(srv.processRegisterPk(msg, addr))
			}
			keyOf := func(id string) []byte {
				device, err := database.GetPeer(id)
				if err != nil || device == nil {
					t.Fatalf("GetPeer %s: %+v, %v", id, device, err)
				}
				return device.PK
			}
			for _, device := range []*db.Peer{
				{ID: "ENROLLED1", DeviceType: "neodesk-desktop"},
				{ID: "APPROVED1", Hostname: "front-desk", DeviceType: "rustdesk"},
				{ID: "MeshAgent1", DeviceType: "mesh_agent"},
				{ID: "SENSOR001", DeviceType: "iot"},
				{ID: "SUPPORT01", UUID: "test-uuid-SUPPORT01", DeviceType: quickSupportDeviceType},
				{ID: "SUPPORT02", DeviceType: quickSupportDeviceType},
				{ID: "SUPPORT03", UUID: "test-uuid-SUPPORT03", DeviceType: quickSupportDeviceType},
			} {
				if err := database.UpsertPeer(device); err != nil {
					t.Fatal(err)
				}
			}
			enrollWithKey(t, database, "ENROLLED1", own)
			enrollWithKey(t, database, "SENSOR001", own)
			for _, id := range []string{"SUPPORT01", "SUPPORT02"} {
				if err := database.SetConfig(quickSupportDevicePrefix+id, `{"session":"0123456789abcdef","grants":[]}`); err != nil {
					t.Fatal(err)
				}
			}

			if got := register("ENROLLED1", other, "203.0.113.9:40000"); got != pb.RegisterPkResponse_NOT_SUPPORT || len(keyOf("ENROLLED1")) != 0 {
				t.Errorf("another key than the enrolled one = %v, stored %x", got, keyOf("ENROLLED1"))
			}
			if raw, _ := database.GetConfig("device_key_request_ENROLLED1"); raw != "" {
				t.Errorf("another key than the enrolled one waits: %s", raw)
			}
			if got := register("ENROLLED1", own, "198.51.100.7:40000"); got != pb.RegisterPkResponse_OK || !bytes.Equal(keyOf("ENROLLED1"), own) {
				t.Errorf("the enrolled key = %v, stored %x", got, keyOf("ENROLLED1"))
			}

			// Without an enrolled key an administrator decides
			for i, pk := range [][]byte{own, other} {
				if got := register("APPROVED1", pk, "198.51.100.7:40000"); got != pb.RegisterPkResponse_NOT_SUPPORT || len(keyOf("APPROVED1")) != 0 {
					t.Errorf("key %d of a device without an enrolled one = %v, stored %x", i, got, keyOf("APPROVED1"))
				}
			}
			var waiting map[string]string
			raw, _ := database.GetConfig("device_key_request_APPROVED1")
			if err := json.Unmarshal([]byte(raw), &waiting); err != nil || waiting["public_key"] != base64.StdEncoding.EncodeToString(own) ||
				waiting["ip"] != "198.51.100.7" || waiting["hostname"] != "" || waiting["requested_at"] == "" {
				t.Errorf("waiting key = %s, %v, want the first one with its address", raw, err)
			}
			// It isn't online with a refused key, also after a restart
			beat := &pb.RegisterPeer{Id: "APPROVED1", Serial: 1}
			srv.handleRegisterPeer(beat, udpAddr("198.51.100.7", 40000))
			register("APPROVED1", own, "198.51.100.7:40000")
			srv.peers.Remove("APPROVED1")
			srv.handleRegisterPeer(beat, udpAddr("198.51.100.7", 40000))
			if entry := srv.peers.Get("APPROVED1"); entry == nil || entry.Reachable(config.RegTimeout) {
				t.Errorf("a device whose key is refused: %+v, want it not online", entry)
			}
			if err := database.SetPeerKey("APPROVED1", own); err != nil {
				t.Fatal(err)
			}
			if got := register("APPROVED1", own, "198.51.100.7:40000"); got != pb.RegisterPkResponse_OK {
				t.Errorf("the approved key = %v, want OK", got)
			}

			for _, id := range []string{"MeshAgent1", "SENSOR001", "SUPPORT02", "SUPPORT03"} {
				if got := register(id, own, "198.51.100.7:40000"); got != pb.RegisterPkResponse_NOT_SUPPORT || len(keyOf(id)) != 0 {
					t.Errorf("a key for %s = %v, stored %x", id, got, keyOf(id))
				}
				if raw, _ := database.GetConfig("device_key_request_" + id); raw != "" {
					t.Errorf("a key of %s waits: %s", id, raw)
				}
			}

			// A quick support session names the uuid of its device
			elsewhere := newRegisterPk("SUPPORT01")
			elsewhere.Uuid = []byte("another-machine")
			if got := registerPkResult(srv.processRegisterPk(elsewhere, "203.0.113.9:40000")); got != pb.RegisterPkResponse_UUID_MISMATCH {
				t.Errorf("a quick support device with another uuid = %v, want UUID_MISMATCH", got)
			}
			if got := register("SUPPORT01", own, "198.51.100.7:40000"); got != pb.RegisterPkResponse_OK || !bytes.Equal(keyOf("SUPPORT01"), own) {
				t.Errorf("a quick support device = %v, stored %x", got, keyOf("SUPPORT01"))
			}
		})
	}
}

// A device changes its ID with its uuid or the key the server has for it. The
// change sets no key.
func TestIDChangeOfADeviceWithoutARegisteredKey(t *testing.T) {
	own, other := bytes.Repeat([]byte{0x42}, 32), bytes.Repeat([]byte{0x43}, 32)
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	for _, device := range []*db.Peer{
		{ID: "NOTHING01"},
		{ID: "ENROLLED1", UUID: "test-uuid-ENROLLED1"},
	} {
		if err := database.UpsertPeer(device); err != nil {
			t.Fatal(err)
		}
	}
	enrollWithKey(t, database, "ENROLLED1", own)
	change := func(oldID, newID, uuid string, pk []byte) pb.RegisterPkResponse_Result {
		return registerPkResult(srv.processRegisterPk(&pb.RegisterPk{Id: newID, OldId: oldID, Uuid: []byte(uuid), Pk: pk}, "198.51.100.7:40000"))
	}
	for _, c := range []struct {
		name, oldID, uuid string
		pk                []byte
		want              pb.RegisterPkResponse_Result
	}{
		{"no uuid and no key stored", "NOTHING01", "any-machine", nil, pb.RegisterPkResponse_NOT_SUPPORT},
		{"a key for a device without one", "NOTHING01", "any-machine", own, pb.RegisterPkResponse_NOT_SUPPORT},
		{"its uuid and another key", "ENROLLED1", "test-uuid-ENROLLED1", other, pb.RegisterPkResponse_NOT_SUPPORT},
		{"its uuid", "ENROLLED1", "test-uuid-ENROLLED1", nil, pb.RegisterPkResponse_OK},
	} {
		if got := change(c.oldID, "RENAMED1", c.uuid, c.pk); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	msg := newRegisterPk("RENAMED1")
	msg.Uuid = []byte("test-uuid-ENROLLED1")
	if got := registerPkResult(srv.processRegisterPk(msg, "198.51.100.7:40000")); got != pb.RegisterPkResponse_OK {
		t.Errorf("the enrolled key under the new ID = %v, want OK", got)
	}
}

// Another key than a device's own, with its uuid, waits for an administrator
// while the device isn't online with its own, and goes once the device
// registers with that again. A key that came with a join stays.
func TestAnotherKeyWaitsWhileTheDeviceIsAway(t *testing.T) {
	const id, home, elsewhere = "KEYED0001", "198.51.100.7:40000", "203.0.113.9:40000"
	own, other := bytes.Repeat([]byte{0x42}, 32), bytes.Repeat([]byte{0x43}, 32)
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	register := func(pk []byte, addr string, want pb.RegisterPkResponse_Result) {
		t.Helper()
		msg := newRegisterPk(id)
		msg.Pk = pk
		if got := registerPkResult(srv.processRegisterPk(msg, addr)); got != want {
			t.Errorf("key %x from %s = %v, want %v", pk[:1], addr, got, want)
		}
	}
	waits := func(when, address string) {
		t.Helper()
		raw, _ := database.GetConfig("device_key_request_" + id)
		var waiting map[string]string
		_ = json.Unmarshal([]byte(raw), &waiting)
		if waiting["ip"] != address || address != "" && waiting["public_key"] != base64.StdEncoding.EncodeToString(other) {
			t.Errorf("%s: waiting key %q, want one from %q", when, raw, address)
		}
	}

	register(own, home, pb.RegisterPkResponse_OK)
	register(other, elsewhere, pb.RegisterPkResponse_NOT_SUPPORT)
	waits("online with its own key", "")

	srv.peers.Remove(id)
	register(other, elsewhere, pb.RegisterPkResponse_NOT_SUPPORT)
	waits("offline", "203.0.113.9")
	register(own, home, pb.RegisterPkResponse_OK)
	waits("back with its own key", "")

	register(other, home, pb.RegisterPkResponse_NOT_SUPPORT)
	waits("reset, at the address it was online from", "198.51.100.7")

	if err := database.SetConfig("device_key_request_"+id, `{"public_key":"`+base64.StdEncoding.EncodeToString(other)+`","ip":"192.0.2.1"}`); err != nil {
		t.Fatal(err)
	}
	register(own, home, pb.RegisterPkResponse_OK)
	waits("a key of a join", "192.0.2.1")
}

// After a restart a key that came before the device waits until the device's
// first heartbeat. The key of a reset computer still waits after its own.
func TestAnotherKeyGoesWithTheDevicesHeartbeat(t *testing.T) {
	const id, home, elsewhere = "KEYED0002", "198.51.100.7:40000", "203.0.113.9:40000"
	other := bytes.Repeat([]byte{0x43}, 32)
	for name, beat := range map[string]func(srv *Server){
		"UDP": func(srv *Server) {
			srv.handleRegisterPeer(&pb.RegisterPeer{Id: id, Serial: 1}, udpAddr("198.51.100.7", 40000))
		},
		"WebSocket": func(srv *Server) {
			srv.handleRegisterPeerWS(&pb.RegisterPeer{Id: id, Serial: 1}, home)
		},
	} {
		for _, c := range []struct {
			from  string
			waits bool
		}{{elsewhere, false}, {home, true}} {
			t.Run(name+" from "+c.from, func(t *testing.T) {
				srv, database := newTestSignalServer(t, config.EnrollmentModeManaged)
				own := newRegisterPk(id)
				if err := database.UpsertPeer(&db.Peer{ID: id, UUID: "test-uuid-" + id, PK: own.Pk, IP: "198.51.100.7", DeviceType: "rustdesk"}); err != nil {
					t.Fatal(err)
				}
				msg := newRegisterPk(id)
				msg.Pk = other
				srv.processRegisterPk(msg, c.from)
				waiting := func() bool {
					raw, _ := database.GetConfig("device_key_request_" + id)
					return raw != ""
				}
				if !waiting() {
					t.Fatal("the key doesn't wait while the device is away")
				}
				beat(srv)
				if waiting() != c.waits {
					t.Errorf("after the heartbeat the key waits: %v, want %v", waiting(), c.waits)
				}
				// The reset computer answers with its key again
				if c.waits {
					if srv.processRegisterPk(msg, c.from); !waiting() {
						t.Error("the reset computer's key doesn't wait any more")
					}
				}
			})
		}
	}
}
