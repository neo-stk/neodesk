package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLargeHeartbeatOnTheAPIPort(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, _ := newConnectionModeFixture(t)
	post := func(output int) (int, map[string]any) {
		t.Helper()
		envelope := sealClientHeartbeat(t, srv, deviceID, devicePriv, uint64(output), map[string]any{
			"id": deviceID, "uuid": deviceUUID, "note": strings.Repeat("x", output),
		}, responsePub)
		body, _ := json.Marshal(map[string]any{"id": deviceID, "uuid": deviceUUID, "neodesk_envelope": envelope})
		req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(body))
		req.RemoteAddr = "198.51.100.10:1234"
		rec := httptest.NewRecorder()
		srv.handleClientHeartbeat(rec, req)
		var answer map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		return rec.Code, answer
	}
	if code, answer := post(500_000); code != http.StatusOK || answer["neodesk_envelope"] == nil {
		t.Errorf("500,000 bytes of telemetry: %d %v, want a sealed answer", code, answer)
	}
	// Not a 200, which an app takes for delivered
	if code, answer := post(600_000); code != http.StatusRequestEntityTooLarge {
		t.Errorf("over the limit: %d %v, want 413", code, answer)
	}
}
