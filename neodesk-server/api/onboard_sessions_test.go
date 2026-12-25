package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestQuickSupportNoteFollowsTheDevice: the note of an open quick support
// session is under the ID the device has now, also when the ID changes
// during the session, and goes when the session ends.
func TestQuickSupportNoteFollowsTheDevice(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	put := func(status string) {
		t.Helper()
		body := fmt.Sprintf(`{"id":"0123456789abcdef","status":%q,"device_id":"QUICKONE","grants":["clipboard"]}`, status)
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
