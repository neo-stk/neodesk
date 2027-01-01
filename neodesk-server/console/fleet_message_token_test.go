package console

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A workflow's "Send message" step started with a console API token runs
// only when the token holds device.respond too: a token made without it
// is refused before the run starts (W95), though its account may. A
// token given the permission messages the devices.
func TestWorkflowMessageNeedsTheTokensOwnPermission(t *testing.T) {
	w, gdb, apiSrv := apiWorld(t, storetest.Migrated(t), false)
	apiSrv.SetFleetScope(w.s.FleetScope)
	apiSrv.SetFleetPermission(w.s.FleetPermission)

	pk := make([]byte, 32)
	_, _ = rand.Read(pk)
	if err := gdb.UpsertPeer(&db.Peer{ID: "MSGDEV1", UUID: "dXVpZC1tc2c", PK: pk}); err != nil {
		t.Fatal(err)
	}
	identity, _ := json.Marshal(map[string]any{"capabilities": []string{api.CapResponseMessage}})
	if err := gdb.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: "MSGDEV1", Kind: db.VerifiedIdentityKind,
		Status: "ok", Payload: string(identity), CollectedAt: httpx.TimeOf(time.Now()), ReceivedAt: httpx.TimeOf(time.Now())}); err != nil {
		t.Fatal(err)
	}
	body := `{"dry_run":false,"name":"Patch night","nodes":[
		{"id":"n1","type":"trigger_manual","config":{"targets":"MSGDEV1"}},
		{"id":"n2","type":"action_message","label":"Tell users","config":{"message":"Please save your work."}}
		],"connections":[{"from":"n1","to":"n2"}]}`
	run := func(value string, want int) string {
		t.Helper()
		res := w.bearer(value).postJSON("/api/panel/fleet/workflows/draft/execute", body)
		if res.status != want {
			t.Fatalf("run: %d %s, want %d", res.status, res.body, want)
		}
		return res.body
	}

	narrow, _ := w.makeToken("super_admin", `{"name":"narrow","permissions":["org.manage_devices","device.view"],"read_only":false,"expires_in_days":1}`)
	if out := run(narrow, http.StatusForbidden); !strings.Contains(out, "step_permission") || !strings.Contains(out, "device.respond") {
		t.Fatalf("a token without device.respond: %s", out)
	}
	if n := messagesQueued(t, gdb); n != 0 {
		t.Fatalf("%d messages queued for a token without device.respond", n)
	}
	given, _ := w.makeToken("super_admin", `{"name":"given","permissions":["org.manage_devices","device.view","device.respond"],"read_only":false,"expires_in_days":1}`)
	if out := run(given, http.StatusOK); !strings.Contains(out, "the message is shown on 1 devices") {
		t.Fatalf("a token given device.respond: %s", out)
	}
	if n := messagesQueued(t, gdb); n != 1 {
		t.Fatalf("%d messages queued, want 1", n)
	}
}

// messagesQueued counts the queued response.message commands of MSGDEV1.
func messagesQueued(t *testing.T, gdb db.Database) int {
	t.Helper()
	cmds, err := gdb.PendingTelemetryCommandsAfter("MSGDEV1", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range cmds {
		if c.Command == "response.message" {
			n++
		}
	}
	return n
}
