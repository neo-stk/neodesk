package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto/devicevault"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestAWaitingCompanionGetsItsPasswordAfterTheYes: while a managed Companion
// waits for an administrator of its computer, a password from the console stays
// here, tasks leave the computer out, and the reads say why. The first
// heartbeat after the yes gets the password. An app from before it never waits.
func TestAWaitingCompanionGetsItsPasswordAfterTheYes(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, responsePriv := newConnectionModeFixture(t)
	if err := srv.InitDeviceVault(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	identity := desktopIdentity(deviceID, deviceUUID, "normal")
	identity["product_sku"] = companionSKU
	identity["conn_mode"] = "incoming-only"
	identity["capabilities"] = []string{devicevault.PasswordCapability}
	seq := uint64(0)
	beat := func() map[string]any {
		seq++
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, seq, identity, responsePub)), responsePriv)
	}
	reads := func() (password, access map[string]any) {
		for _, read := range []struct {
			serve http.HandlerFunc
			out   *map[string]any
		}{{srv.handleGetDevicePassword, &password}, {srv.handleGetAccessPolicy, &access}} {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.SetPathValue("id", deviceID)
			rec := httptest.NewRecorder()
			read.serve(rec, req)
			if err := json.Unmarshal(rec.Body.Bytes(), read.out); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		}
		return
	}

	identity["companion"], identity["waits_for_administrator"] = false, true
	beat()
	if _, err := srv.storeDevicePassword(deviceID, devicePasswordTestPassword, devicePasswordTyped, devicePasswordManual, "boss"); err != nil {
		t.Fatal(err)
	}
	if _, pushed := beat()["device_password"]; pushed {
		t.Fatal("a waiting computer got the password")
	}
	password, access := reads()
	if password["waits_for_administrator"] != true || password["state"] != db.DevicePasswordPending || access["waits_for_administrator"] != true {
		t.Fatalf("the reads don't say that the computer waits: %v %v", password, access)
	}
	if got := srv.fleetRestriction(deviceID); got != fleetWaits {
		t.Fatalf("tasks: %q", got)
	}

	// The refusals say it, for the console in its language too
	status, out := createTask(t, srv, map[string]any{"name": "Script", "type": "script", "script": "whoami", "targets": deviceID})
	if status != http.StatusForbidden || out["code"] != fleetRestrictedCode || out["waits_for_administrator"] != true || out["error"] != fleetWaits+": "+deviceID {
		t.Fatalf("create task: %d %v", status, out)
	}
	status, body := asConsole(t, srv, http.MethodPost, "/api/peers/"+deviceID+"/telemetry/command", `{"command":"collect.hardware"}`)
	if status != http.StatusForbidden || !strings.Contains(body, fleetWaits) || !strings.Contains(body, `"waits_for_administrator":true`) {
		t.Fatalf("queue telemetry: %d %s", status, body)
	}

	identity["companion"] = true
	delete(identity, "waits_for_administrator")
	if _, pushed := beat()["device_password"]; !pushed {
		t.Fatal("no password after the yes")
	}
	password, access = reads()
	_, one := password["waits_for_administrator"]
	_, other := access["waits_for_administrator"]
	if one || other || srv.fleetRestriction(deviceID) != "" {
		t.Fatalf("still waiting after the yes: %v %v %q", password, access, srv.fleetRestriction(deviceID))
	}
}
