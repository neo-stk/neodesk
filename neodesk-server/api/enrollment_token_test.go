package api

import (
	"encoding/json"
	"testing"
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
