package signal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// A waiting request notes the uuid and key of one RegisterPk: the one that
// matches its key or uuid, or its address when it has neither.
func TestWaitingRequestKeepsTheKeyOfItsComputer(t *testing.T) {
	own, other := bytes.Repeat([]byte{0x42}, 32), bytes.Repeat([]byte{0x43}, 32)
	text := base64.StdEncoding.EncodeToString
	const machine, home, elsewhere = "test-uuid-WAITPK1", "198.51.100.7:40000", "203.0.113.9:40000"
	hexUUID := fmt.Sprintf("%x", machine)
	for _, c := range []struct {
		name    string
		request map[string]any
		uuid    string
		pk      []byte
		from    string
		notes   bool
	}{
		{"from its address", map[string]any{}, machine, own, home, true},
		{"from another address", map[string]any{}, machine, own, elsewhere, false},
		{"its key", map[string]any{"uuid": machine, "public_key": text(own)}, machine, own, elsewhere, true},
		{"another key", map[string]any{"uuid": machine, "public_key": text(other)}, machine, own, home, false},
		{"its uuid of a sign-in", map[string]any{"uuid": text([]byte(machine))}, machine, own, elsewhere, true},
		{"another uuid", map[string]any{"uuid": "another-machine"}, machine, own, home, false},
		{"its uuid noted before", map[string]any{"register_uuid": hexUUID}, machine, own, elsewhere, true},
		{"another uuid noted before", map[string]any{"register_uuid": "00ff"}, machine, own, home, false},
		{"a key noted before", map[string]any{"register_uuid": hexUUID, "register_pk": text(other)}, machine, own, home, false},
		{"of a MeshCentral agent", map[string]any{"uuid": machine, "device_type": "mesh_agent"}, machine, own, home, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, database := newTestSignalServer(t, config.EnrollmentModeManaged)
			c.request["device_id"], c.request["ip"] = "WAITPK1", "198.51.100.7"
			before, _ := json.Marshal(c.request)
			if err := database.SetConfig("pending_device_WAITPK1", string(before)); err != nil {
				t.Fatal(err)
			}
			msg := &pb.RegisterPk{Id: "WAITPK1", Uuid: []byte(c.uuid), Pk: c.pk}
			if got := registerPkResult(srv.processRegisterPk(msg, c.from)); got != pb.RegisterPkResponse_NOT_DEPLOYED {
				t.Fatalf("RegisterPk = %v, want NOT_DEPLOYED", got)
			}
			raw, _ := database.GetConfig("pending_device_WAITPK1")
			if !c.notes {
				if raw != string(before) {
					t.Errorf("request = %s, want %s", raw, before)
				}
				return
			}
			got := map[string]any{}
			_ = json.Unmarshal([]byte(raw), &got)
			if got["register_uuid"] != hexUUID || got["register_pk"] != text(c.pk) || got["public_key"] != c.request["public_key"] {
				t.Errorf("request = %s, want the uuid and key of the RegisterPk", raw)
			}
		})
	}
}

// A request with a noted uuid takes the key that comes with it, and a uuid and
// key that differ from it go.
func TestWaitingRequestFollowsItsNotedUUID(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeManaged)
	msg := newRegisterPk("WAITPK2")
	if err := database.SetConfig("pending_device_WAITPK2", fmt.Sprintf(
		`{"device_id":"WAITPK2","ip":"198.51.100.7","uuid":"another-machine","public_key":"%s","register_uuid":"%x"}`,
		base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x43}, 32)), msg.Uuid)); err != nil {
		t.Fatal(err)
	}
	srv.processRegisterPk(msg, "198.51.100.7:40000")
	raw, _ := database.GetConfig("pending_device_WAITPK2")
	got := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &got)
	if got["uuid"] != nil || got["public_key"] != nil || got["register_pk"] != base64.StdEncoding.EncodeToString(msg.Pk) {
		t.Errorf("request = %s, want only the noted uuid and its key", raw)
	}
}
