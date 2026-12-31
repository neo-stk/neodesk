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

// The console's response routes check the action's permission in the API
// token as well as in its account: a token made without device.respond
// neither blocks nor locks a device nor withdraws its action, and one
// without device.isolate doesn't isolate, though its account may do all.
func TestResponseRoutesNeedTheTokensOwnPermission(t *testing.T) {
	w, gdb, _ := apiWorld(t, storetest.Migrated(t), false)

	pk := make([]byte, 32)
	_, _ = rand.Read(pk)
	if err := gdb.UpsertPeer(&db.Peer{ID: "RESPDEV1", UUID: "dXVpZC1yZXNw", PK: pk}); err != nil {
		t.Fatal(err)
	}
	identity, _ := json.Marshal(map[string]any{"capabilities": []string{api.CapResponseLockScreen}})
	if err := gdb.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: "RESPDEV1", Kind: db.VerifiedIdentityKind,
		Status: "ok", Payload: string(identity), CollectedAt: httpx.TimeOf(time.Now()), ReceivedAt: httpx.TimeOf(time.Now())}); err != nil {
		t.Fatal(err)
	}
	const path = "/api/devices/RESPDEV1/response"
	narrow, _ := w.makeToken("super_admin", `{"name":"narrow","permissions":["device.view","device.edit"],"read_only":false,"expires_in_days":1}`)
	respond, _ := w.makeToken("super_admin", `{"name":"respond","permissions":["device.view","device.edit","device.respond"],"read_only":false,"expires_in_days":1}`)

	for _, action := range []string{"block_sessions", "lock_screen"} {
		res := w.bearer(narrow).postJSON(path, `{"action":"`+action+`"}`)
		if res.status != http.StatusForbidden || code(t, res) != "token_permission" {
			t.Fatalf("%s with a token without device.respond: %d %s", action, res.status, res.body)
		}
	}
	if st, _ := gdb.Response().GetResponseState("RESPDEV1"); st != nil && st.Blocked {
		t.Fatal("a token without device.respond blocked the device")
	}
	if res := w.bearer(respond).postJSON(path, `{"action":"isolate"}`); res.status != http.StatusForbidden || code(t, res) != "token_permission" {
		t.Fatalf("isolate with a token without device.isolate: %d %s", res.status, res.body)
	}

	res := w.bearer(respond).postJSON(path, `{"action":"lock_screen"}`)
	if res.status != http.StatusAccepted {
		t.Fatalf("lock with a token given device.respond: %d %s", res.status, res.body)
	}
	var taken struct {
		Action struct {
			ActionID string `json:"action_id"`
		} `json:"action"`
	}
	_ = json.Unmarshal([]byte(res.body), &taken)
	if taken.Action.ActionID == "" {
		t.Fatalf("no action in %s", res.body)
	}
	cancel := path + "/" + taken.Action.ActionID + "/cancel"
	if res := w.bearer(narrow).postJSON(cancel, `{}`); res.status != http.StatusForbidden || code(t, res) != "token_permission" {
		t.Fatalf("withdraw with a token without device.respond: %d %s", res.status, res.body)
	}
	if res := w.bearer(respond).postJSON(cancel, `{}`); res.status != http.StatusOK || !strings.Contains(res.body, `"withdrawn"`) {
		t.Fatalf("withdraw with a token given device.respond: %d %s", res.status, res.body)
	}
}
