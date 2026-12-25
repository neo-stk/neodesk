package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// noDeviceNotes is a database that can't note a device's open quick support
// session.
type noDeviceNotes struct{ db.Database }

func (d noDeviceNotes) SetConfig(key, value string) error {
	if strings.HasPrefix(key, quickSupportDevicePrefix) {
		return errors.New("write failed")
	}
	return d.Database.SetConfig(key, value)
}

// A session whose device can't be noted would run without the limits the
// person set, so storing it fails.
func TestASessionWhoseDeviceCannotBeNotedIsNotStored(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), noDeviceNotes{database}, peer.NewMap(), nil, "test")
	req := httptest.NewRequest(http.MethodPut, "/api/onboard/sessions/0123456789abcdef",
		strings.NewReader(`{"id":"0123456789abcdef","status":"allowed","device_id":"523456789","grants":[]}`))
	req.SetPathValue("id", "0123456789abcdef")
	rec := httptest.NewRecorder()
	srv.handleSupportSessionPut(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("answer %d %s, want 500", rec.Code, rec.Body)
	}
}
