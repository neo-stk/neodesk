package api

import (
	"errors"
	"fmt"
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

// TestQuickSupportNoteFollowsTheDevice: the note of an open quick support
// session is under the ID the device has now, also when the ID changes
// during the session, and goes when the session ends.
func TestQuickSupportNoteFollowsTheDevice(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	put := func(status string) {
		t.Helper()
		body := fmt.Sprintf(`{"id":"0123456789abcdef","status":%q,"device_id":"QUICKONE","created_by_id":5,"grants":["clipboard"]}`, status)
		if code, answer := asConsole(t, srv, http.MethodPut, "/api/onboard/sessions/0123456789abcdef", body); code != http.StatusOK {
			t.Fatalf("store the session: %d %s", code, answer)
		}
	}
	noted := func(want string) {
		t.Helper()
		for _, id := range []string{"QUICKONE", "QUICKTWO", "QUICKTRE"} {
			if v, err := database.GetConfig(quickSupportDevicePrefix + id); err != nil || (v != "") != (id == want) {
				t.Errorf("note of %s: %q, %v; want one of %q only", id, v, err, want)
			}
		}
	}
	if err := database.UpsertPeer(&db.Peer{ID: "QUICKONE", Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	put("asking")
	noted("QUICKONE")
	if err := database.ChangePeerID("QUICKONE", "QUICKTWO", "test"); err != nil {
		t.Fatal(err)
	}
	noted("QUICKTWO")
	put("allowed")
	noted("QUICKTWO")
	for _, ids := range [][2]string{{"QUICKTWO", "QUICKTRE"}, {"QUICKTRE", "QUICKTWO"}} {
		if err := database.ChangePeerID(ids[0], ids[1], "test"); err != nil {
			t.Fatal(err)
		}
		put("allowed")
		noted(ids[1])
	}
	put("ended")
	noted("")
}

// TestQuickSupportNoteHoldsForTheSupporter: on a computer that is enrolled the
// note names the supporter's account, on a device the session made it holds
// for everybody. When one of two sessions of a device ends, the other's note
// holds.
func TestQuickSupportNoteHoldsForTheSupporter(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	device := func(deviceType string) {
		t.Helper()
		if err := database.UpsertPeer(&db.Peer{ID: "QUICKONE", DeviceType: deviceType, Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
	}
	put := func(session, status string, supporter int) {
		t.Helper()
		body := fmt.Sprintf(`{"id":%q,"status":%q,"device_id":"QUICKONE","created_by_id":%d}`, session, status, supporter)
		if code, answer := asConsole(t, srv, http.MethodPut, "/api/onboard/sessions/"+session, body); code != http.StatusOK {
			t.Fatalf("store the session: %d %s", code, answer)
		}
	}
	noted := func(want string) {
		t.Helper()
		if v, err := database.GetConfig(quickSupportDevicePrefix + "QUICKONE"); err != nil || v != want {
			t.Errorf("note %q, %v; want %q", v, err, want)
		}
	}
	const first, second = "0123456789abcdef", "fedcba9876543210"
	device("neodesk")
	put(first, "allowed", 5)
	noted(`{"account":5,"grants":[],"session":"` + first + `"}`)
	put(second, "allowed", 6)
	noted(`{"account":6,"grants":[],"session":"` + second + `"}`)
	put(second, "ended", 6)
	noted(`{"account":5,"grants":[],"session":"` + first + `"}`)
	put(first, "ended", 5)
	noted("")
	device(onboardDeviceType)
	put("00000000000000aa", "asking", 5)
	noted(`{"grants":[],"session":"00000000000000aa"}`)
}
