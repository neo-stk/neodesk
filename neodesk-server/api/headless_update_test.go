package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// updateShown is headless_update of the device's telemetry answer, nil when
// it has none.
func updateShown(t *testing.T, srv *Server, deviceID string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/peers/"+deviceID+"/telemetry", nil)
	req.SetPathValue("id", deviceID)
	rec := httptest.NewRecorder()
	srv.handleGetPeerTelemetry(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("telemetry: %d %s", rec.Code, rec.Body)
	}
	update, _ := out["headless_update"].(map[string]any)
	return update
}

// TestHeadlessUpdateStatus (#1340): the console hears how the update of a
// NeoDesk Headless device stands from its signed heartbeat only, and only
// from that product.
func TestHeadlessUpdateStatus(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, _ := newConnectionModeFixture(t)
	seq := uint64(0)
	say := func(sku string, update any, more map[string]any) {
		t.Helper()
		body := headlessIdentity(deviceID, deviceUUID, "ops", false)
		body["product_sku"], body["headless_update"] = sku, update
		for key, value := range more {
			body[key] = value
		}
		seq++
		postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, seq, body, responsePub))
	}
	failed := map[string]any{"state": "failed", "version": "1.7.3", "reason": "the new version\n did not start"}

	say("neodesk-desktop", failed, nil)
	if got := updateShown(t, srv, deviceID); got != nil {
		t.Fatalf("a desktop app reported an update of Headless: %v", got)
	}
	say(headlessSKU, failed, nil)
	got := updateShown(t, srv, deviceID)
	if got["state"] != "failed" || got["version"] != "1.7.3" || got["reason"] != "the new version did not start" || got["since"] == "" {
		t.Fatalf("a signed report: %v", got)
	}
	since := got["since"]

	plain := headlessIdentity(deviceID, deviceUUID, "ops", false)
	plain["headless_update"] = map[string]any{"state": "idle"}
	raw, _ := json.Marshal(plain)
	req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(raw))
	req.RemoteAddr = "198.51.100.10:1234"
	srv.handleClientHeartbeat(httptest.NewRecorder(), req)
	say(headlessSKU, map[string]any{"state": "surprise"}, nil)
	say(headlessSKU, "failed", nil)
	say(headlessSKU, failed, map[string]any{"telemetry": map[string]any{"snapshots": []map[string]any{
		{"kind": headlessUpdateKind, "status": "ok", "data": map[string]any{"state": "idle"}},
	}}})
	if got = updateShown(t, srv, deviceID); got["state"] != "failed" || got["since"] != since {
		t.Fatalf("a report that doesn't count, or the same one again, changed it: %v", got)
	}

	say(headlessSKU, map[string]any{"state": "cannot_update", "reason": strings.Repeat("ä", 5000)}, nil)
	if got = updateShown(t, srv, deviceID); got["state"] != "cannot_update" || len([]rune(got["reason"].(string))) != headlessReasonMax {
		t.Fatalf("a long reason: %v", got)
	}
}
