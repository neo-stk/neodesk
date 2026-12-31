package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

func TestApprovedEnrollmentResponseIncludesDeviceTokenField(t *testing.T) {
	resp := EnrollmentResponse{
		Status:      "approved",
		DeviceID:    "BD-TESTDEVICE0001",
		DeviceToken: "unique-per-device-token",
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["device_token"] != "unique-per-device-token" {
		t.Fatalf("approved enrollment must include device_token, got %v", decoded["device_token"])
	}
}

// A computer that waits for approval gets no device token, neither when it
// asks to join nor when it asks how far its request is.
func TestAWaitingComputerGetsNoDeviceToken(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	cfg := config.DefaultConfig()
	cfg.EnrollmentMode = config.EnrollmentModeManaged
	srv := New(cfg, database, peer.NewMap(), nil, "test")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/devices/register", srv.handleDeviceRegister)
	mux.HandleFunc("GET /api/devices/register/status", srv.handleDeviceRegisterStatus)
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/api/devices/register", strings.NewReader(`{"device_id":"WAITING1","uuid":"uuid-waiting-1","hostname":"w","platform":"linux"}`)),
		httptest.NewRequest(http.MethodGet, "/api/devices/register/status?device_id=WAITING1", nil),
	} {
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var answer map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || answer["status"] != "pending" {
			t.Fatalf("%s %s: %d %s, want pending", req.Method, req.URL.Path, rec.Code, rec.Body)
		}
		if token, there := answer["device_token"]; there {
			t.Errorf("%s %s: a waiting computer got the device token %v", req.Method, req.URL.Path, token)
		}
	}
}
