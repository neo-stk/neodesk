package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// configStore fails the writes, or the reads, of the server's settings.
type configStore struct {
	db.Database
	failSet, failGet bool
}

func (c *configStore) SetConfig(key, value string) error {
	if c.failSet {
		return errUnreadable
	}
	return c.Database.SetConfig(key, value)
}

func (c *configStore) GetConfig(key string) (string, error) {
	if c.failGet {
		return "", errUnreadable
	}
	return c.Database.GetConfig(key)
}

// TestDeviceTwoFactorChangesNeedTheCurrentCode: while a device's two-factor
// code is on, a new setup and turning it off need a code of the stored
// secret, and a setting that can't be read or saved is an error.
func TestDeviceTwoFactorChangesNeedTheCurrentCode(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	const deviceID = "BD-TOTP-CODE"
	if err := database.UpsertPeer(&db.Peer{ID: deviceID, Status: "ONLINE", DeviceType: "os_agent"}); err != nil {
		t.Fatal(err)
	}
	store := &configStore{Database: database}
	srv := New(config.DefaultConfig(), store, peer.NewMap(), nil, "test")
	token, err := srv.issueEnrollmentDeviceToken(deviceID)
	if err != nil {
		t.Fatal(err)
	}
	do := func(action, code string, want int) deviceTOTPStatus {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"device_id": deviceID, "device_token": token, "action": action, "code": code})
		rec := httptest.NewRecorder()
		srv.handleDeviceSelfTOTP(rec, httptest.NewRequest(http.MethodPost, "/api/devices/self/totp", strings.NewReader(string(body))))
		if rec.Code != want {
			t.Fatalf("%s with the code %q: %d %s, want %d", action, code, rec.Code, rec.Body, want)
		}
		var out deviceTOTPStatus
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	codeOf := func(secret string) string {
		t.Helper()
		code, err := auth.ComputeTOTP(secret, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return code
	}

	first := do("setup", "", http.StatusOK).Secret
	do("enable", codeOf(first), http.StatusOK)
	do("setup", "", http.StatusBadRequest)
	do("disable", "", http.StatusBadRequest)
	if !do("status", "", http.StatusOK).Enabled {
		t.Error("the code is off after refused changes")
	}

	store.failGet = true
	do("setup", "", http.StatusInternalServerError)
	do("status", "", http.StatusInternalServerError)
	store.failGet, store.failSet = false, true
	do("disable", codeOf(first), http.StatusInternalServerError)
	store.failSet = false

	second := do("setup", codeOf(first), http.StatusOK).Secret
	if do("status", "", http.StatusOK).Enabled {
		t.Error("the code is on before the new secret was confirmed")
	}
	do("enable", codeOf(second), http.StatusOK)
	do("disable", codeOf(second), http.StatusOK)
	if do("status", "", http.StatusOK).Enabled {
		t.Error("the code is on after it was turned off")
	}
}
