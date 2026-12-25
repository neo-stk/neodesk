package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// unreadDevice fails one of the reads that say whether a device may join.
type unreadDevice struct {
	db.Database
	fails string
}

func (d *unreadDevice) IsPeerBanned(id string) (bool, error) {
	if d.fails == "ban" {
		return false, errUnreadable
	}
	return d.Database.IsPeerBanned(id)
}

func (d *unreadDevice) IsPeerSoftDeleted(id string) (bool, error) {
	if d.fails == "removal" {
		return false, errUnreadable
	}
	return d.Database.IsPeerSoftDeleted(id)
}

func (d *unreadDevice) GetPeer(id string) (*db.Peer, error) {
	if d.fails == "device" {
		return nil, errUnreadable
	}
	return d.Database.GetPeer(id)
}

func (d *unreadDevice) GetConfig(key string) (string, error) {
	if d.fails == "rejection" && key == rejectedDevicePrefix+"289485454" || d.fails == "key" && key == ndMgmtPublicKeyConfigPref+"289485454" {
		return "", errUnreadable
	}
	return d.Database.GetConfig(key)
}

// TestADeviceThatCannotBeCheckedStaysOut: while the server can't read what
// it knows about a device ID, no way in admits it, the device it has stays
// as it is, the join code keeps its use, and the same code works once the
// database answers again.
func TestADeviceThatCannotBeCheckedStaysOut(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	srv := onboardServer(database)
	key := newJoinKey(t)
	enrolledLabComputer(t, srv, key)
	store := &unreadDevice{Database: database}
	srv.db = store
	code := makeOnboardCode(t, srv, map[string]any{"kind": "join", "name": "Lab"}).Code
	stranger := func() map[string]any {
		return map[string]any{"uuid": "machine-1", "hostname": "stranger", "public_key": newJoinKey(t).b64}
	}
	for _, read := range []string{"ban", "removal", "rejection", "device", "key"} {
		store.fails = read
		if status, out := joinAs(t, srv, code, stranger()); status != http.StatusInternalServerError || out.Error != "admit_failed" {
			t.Errorf("join without the %s: %d %+v, want 500 admit_failed", read, status, out)
		}
		for _, mode := range []string{config.EnrollmentModeOpen, config.EnrollmentModeManaged} {
			srv.cfg.EnrollmentMode = mode
			rec := httptest.NewRecorder()
			srv.handleDeviceRegister(rec, httptest.NewRequest(http.MethodPost, "/api/devices/register",
				strings.NewReader(`{"device_id":"289485454","uuid":"machine-1","hostname":"stranger"}`)))
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
				t.Errorf("registration in %s mode without the %s: %d %s, want 503 with Retry-After", mode, read, rec.Code, rec.Body)
			}
			paired := srv.enrollPairedDevice(httptest.NewRequest(http.MethodPost, "/api/pairing/redeem", nil),
				&EnrollmentRequest{DeviceID: "289485454", UUID: "machine-1", Hostname: "stranger", PublicKey: newJoinKey(t).b64})
			if paired.Status != "rejected" || paired.Error != enrollmentUncheckedCode {
				t.Errorf("pairing in %s mode without the %s: %+v", mode, read, paired)
			}
		}
		if read != "key" {
			rec := httptest.NewRecorder()
			srv.handleDeviceRegisterStatus(rec, httptest.NewRequest(http.MethodGet, "/api/devices/register/status?device_id=289485454", nil))
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("status without the %s: %d %s, want 503", read, rec.Code, rec.Body)
			}
		}
		store.fails = ""
		p, err := database.GetPeer("289485454")
		if err != nil || p == nil || p.Hostname != "anna" {
			t.Fatalf("the device after the failed %s read: %+v (%v)", read, p, err)
		}
	}
	srv.cfg.EnrollmentMode = config.EnrollmentModeManaged
	if status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
		"code": code, "kind": "join", "device": map[string]any{"device_id": "289485455", "uuid": "machine-2", "hostname": "new"},
	}); status != http.StatusOK || !out.Device.Created {
		t.Errorf("the code after the database is back: %d %+v", status, out)
	}
}
