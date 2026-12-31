package recordings_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
)

type heldRecording struct {
	ID         string  `json:"id"`
	Held       bool    `json:"held"`
	HoldMS     *string `json:"held_at"`
	HoldReason string  `json:"hold_reason"`
	HoldBy     string  `json:"hold_by"`
}

func heldOf(t *testing.T, a routetest.Answer) heldRecording {
	t.Helper()
	var data struct {
		Recording heldRecording `json:"recording"`
	}
	if err := json.Unmarshal(read(t, a).Data, &data); err != nil {
		t.Fatal(err)
	}
	return data.Recording
}

func listIDs(t *testing.T, a *routetest.Agent, query string) []string {
	t.Helper()
	got := a.Do("GET", "/api/recordings"+query, "")
	if got.Status != 200 {
		t.Fatalf("list %s: %d %s", query, got.Status, got.Body)
	}
	var data struct {
		Recordings []heldRecording `json:"recordings"`
	}
	_ = json.Unmarshal(read(t, got).Data, &data)
	var out []string
	for _, r := range data.Recordings {
		out = append(out, r.ID)
	}
	return out
}

// TestLegalHold: only recording.hold sets and lifts a hold, which takes a
// reason; recording.view sees it and filters by it; a held recording
// refuses delete with 409 recording_held until the hold is lifted; set,
// change and lift each write an audit entry with the recording, the
// device and the reason.
func TestLegalHold(t *testing.T) {
	w := newWorld(t, routetest.Overrides{
		"viewer":   {"recording.view": true},
		"operator": {"recording.view": true, "recording.hold": true},
	})
	admin := w.As("super_admin")
	held := startRecording(t, admin, "PC1", "terminal")
	free := startRecording(t, admin, "PC2", "terminal")
	holdBody := `{"reason":"Case 2026-17"}`

	// global_admin has every recording permission but recording.hold
	globalAdmin := w.As("global_admin")
	if got := globalAdmin.Do("PUT", "/api/recordings/"+held.ID+"/hold", holdBody); got.Status != 403 {
		t.Fatalf("hold without recording.hold: %d %s", got.Status, got.Body)
	}
	viewer := w.As("viewer")
	if got := viewer.Do("DELETE", "/api/recordings/"+held.ID+"/hold", ""); got.Status != 403 {
		t.Fatalf("lift without recording.hold: %d %s", got.Status, got.Body)
	}
	op := w.As("operator")
	if got := op.Do("PUT", "/api/recordings/"+held.ID+"/hold", `{"reason":"  "}`); got.Status != 400 || read(t, got).Code != "recording_hold_reason" {
		t.Fatalf("hold without a reason: %d %s", got.Status, got.Body)
	}
	if got := op.Do("PUT", "/api/recordings/"+held.ID+"/hold", `{}`); got.Status != 400 {
		t.Fatalf("hold without a body: %d %s", got.Status, got.Body)
	}
	got := op.Do("PUT", "/api/recordings/"+held.ID+"/hold", holdBody)
	if r := heldOf(t, got); got.Status != 200 || !r.Held || r.HoldMS == nil || r.HoldReason != "Case 2026-17" || r.HoldBy != "e2e_operator" {
		t.Fatalf("hold: %d %s", got.Status, got.Body)
	}

	// recording.view sees the hold and filters by it
	if r := heldOf(t, viewer.Do("GET", "/api/recordings/"+held.ID, "")); !r.Held || r.HoldReason != "Case 2026-17" {
		t.Fatalf("the viewer reads %+v", r)
	}
	if ids := listIDs(t, viewer, "?held=true"); strings.Join(ids, ",") != held.ID {
		t.Fatalf("held=true: %v", ids)
	}
	if ids := listIDs(t, viewer, "?held=false"); strings.Join(ids, ",") != free.ID {
		t.Fatalf("held=false: %v", ids)
	}
	if ids := listIDs(t, viewer, ""); len(ids) != 2 {
		t.Fatalf("no filter: %v", ids)
	}
	if got := viewer.Do("GET", "/api/recordings?held=maybe", ""); got.Status != 400 || read(t, got).Code != "recording_bad_held" {
		t.Fatalf("held=maybe: %d %s", got.Status, got.Body)
	}

	// Delete refuses the held one with a message the console shows
	got = globalAdmin.Do("DELETE", "/api/recordings/"+held.ID, "")
	if e := read(t, got); got.Status != 409 || e.Code != "recording_held" || !strings.Contains(e.Error, "legal hold") {
		t.Fatalf("delete of a held recording: %d %s", got.Status, got.Body)
	}
	if got := viewer.Do("GET", "/api/recordings/"+held.ID, ""); got.Status != 200 {
		t.Fatalf("the refused delete removed it: %d", got.Status)
	}
	if len(audit(w, "recording_deleted")) != 0 {
		t.Fatalf("a refused delete is in the audit log: %v", audit(w, "recording_deleted"))
	}

	// A second hold changes the reason
	if got := admin.Do("PUT", "/api/recordings/"+held.ID+"/hold", `{"reason":"Case 2026-18"}`); got.Status != 200 || heldOf(t, got).HoldReason != "Case 2026-18" {
		t.Fatalf("new reason: %d %s", got.Status, got.Body)
	}

	got = op.Do("DELETE", "/api/recordings/"+held.ID+"/hold", "")
	if r := heldOf(t, got); got.Status != 200 || r.Held || r.HoldReason != "" {
		t.Fatalf("lift: %d %s", got.Status, got.Body)
	}
	if got := op.Do("DELETE", "/api/recordings/"+held.ID+"/hold", ""); got.Status != 409 || read(t, got).Code != "recording_not_held" {
		t.Fatalf("lift without a hold: %d %s", got.Status, got.Body)
	}
	if got := globalAdmin.Do("DELETE", "/api/recordings/"+held.ID, ""); got.Status != 200 {
		t.Fatalf("delete after the lift: %d %s", got.Status, got.Body)
	}

	for _, c := range []struct{ action, want string }{
		{"recording_hold_set", "Recording " + held.ID + " of device PC1 put on legal hold, reason: Case 2026-17"},
		{"recording_hold_changed", "Legal hold of recording " + held.ID + " of device PC1 changed, reason: Case 2026-18"},
		{"recording_hold_lifted", "Legal hold of recording " + held.ID + " of device PC1 lifted, its reason was: Case 2026-18"},
	} {
		rows := audit(w, c.action)
		if len(rows) != 1 || !strings.HasPrefix(rows[0], c.action+"|"+c.want+"|") {
			t.Fatalf("%s: %v", c.action, rows)
		}
	}
}

// TestTheAppCantRemoveAHeldRecording: the app's remove of a recording
// under a legal hold leaves the recording there. The answer has no
// error.
func TestTheAppCantRemoveAHeldRecording(t *testing.T) {
	w := newWorld(t, nil)
	addDeviceToken(t, w, "tok-pc1", "PC1")
	file := "incoming_PC1_20261129090000123_display0_vp9.webm"
	if status, body := clientPost(t, w, "tok-pc1", "type=new&file="+file, nil); status != 200 {
		t.Fatalf("new: %d %s", status, body)
	}
	admin := w.As("super_admin")
	ids := listIDs(t, admin, "?device_id=PC1")
	if len(ids) != 1 {
		t.Fatalf("list: %v", ids)
	}
	if got := admin.Do("PUT", "/api/recordings/"+ids[0]+"/hold", `{"reason":"Case 2026-17"}`); got.Status != 200 {
		t.Fatalf("hold: %d %s", got.Status, got.Body)
	}
	if status, body := clientPost(t, w, "tok-pc1", "type=remove&file="+file, nil); status != 200 || strings.Contains(body, `"error"`) {
		t.Fatalf("remove of a held recording: %d %s", status, body)
	}
	if got := admin.Do("GET", "/api/recordings/"+ids[0], ""); got.Status != 200 {
		t.Fatalf("after the remove: %d", got.Status)
	}
}

// TestTheAppDropsAnEmptyRecording: the app drops the recording
// of a session that was too short before it sent anything of it, which is in
// the audit log. One it sent something of stays, while it runs too, and the app
// hears no error.
func TestTheAppDropsAnEmptyRecording(t *testing.T) {
	w := newWorld(t, nil)
	addDeviceToken(t, w, "tok-pc1", "PC1")
	admin := w.As("super_admin")
	for _, c := range []struct {
		file  string
		sent  string
		stays bool
	}{
		{"incoming_PC1_20261129090000123_display0_vp9.webm", "", false},
		{"incoming_PC1_20261129100000123_display0_vp9.webm", "header", true},
	} {
		if status, body := clientPost(t, w, "tok-pc1", "type=new&file="+c.file, nil); status != 200 {
			t.Fatalf("new: %d %s", status, body)
		}
		if c.sent != "" {
			if status, body := clientPost(t, w, "tok-pc1", fmt.Sprintf("type=part&file=%s&offset=0&length=%d", c.file, len(c.sent)), []byte(c.sent)); status != 200 {
				t.Fatalf("part: %d %s", status, body)
			}
		}
		if status, body := clientPost(t, w, "tok-pc1", "type=remove&file="+c.file, nil); status != 200 || strings.Contains(body, `"error"`) {
			t.Errorf("remove after %q: %d %s", c.sent, status, body)
		}
		if ids := listIDs(t, admin, "?device_id=PC1"); (len(ids) == 1) != c.stays {
			t.Errorf("recordings after the remove with %q in it: %v, want it there: %v", c.sent, ids, c.stays)
		}
		if entries := audit(w, "recording_deleted"); len(entries) != 1 {
			t.Errorf("audit after the remove with %q in it: %v, want the one of the empty recording", c.sent, entries)
		}
	}
}
