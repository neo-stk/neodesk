package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// A move releases nothing (W102): a device whose new sessions are blocked
// and that is isolated keeps both when it joins its first organization (a
// device of no organization placed by an organization's admin), joins a
// second one, leaves one of two (Acme's admin taking a shared device out
// of Acme) and leaves its last. No release action is asked, no audit entry
// is written. The device's response state then says it was set before the
// device joined, and not who set it, and an admin of its organization
// lifts it like any other.
func TestAMoveReleasesNothing(t *testing.T) {
	d := newResponseDevice(t, CapResponseBlockSessions, CapResponseIsolate)
	var audits []string
	d.srv.SetResponseAudit(func(e ResponseAuditEvent) { audits = append(audits, e.Action+"|"+e.Details) })
	for _, kind := range []string{db.ResponseBlockSessions, db.ResponseIsolate} {
		if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: kind, By: "server-admin"}); err != nil {
			t.Fatal(err)
		}
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 2, "outcome": "done", "blocked": true, "isolated": true}})
	if st, _ := d.srv.db.Response().GetResponseState(d.id); st == nil || !st.Blocked || !st.Isolated {
		t.Fatalf("in force before any move: %+v", st)
	}
	audits = nil
	for _, id := range []string{"acme", "globex"} {
		if err := d.srv.db.CreateOrganization(&db.Organization{ID: id, Name: id, Slug: id, Settings: "{}", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
			t.Fatal(err)
		}
	}
	change := func(method, org string) {
		t.Helper()
		w := httptest.NewRecorder()
		if method == http.MethodPost {
			r := httptest.NewRequest(method, "/api/org/"+org+"/devices", strings.NewReader(`{"device_id":"`+d.id+`"}`))
			r.SetPathValue("id", org)
			d.srv.handleAssignOrgDevice(w, r)
		} else {
			r := httptest.NewRequest(method, "/api/org/"+org+"/devices/"+d.id, nil)
			r.SetPathValue("id", org)
			r.SetPathValue("did", d.id)
			d.srv.handleUnassignOrgDevice(w, r)
		}
		if w.Code >= 300 {
			t.Fatalf("%s %s: %d %s", method, org, w.Code, w.Body)
		}
		open, err := d.srv.db.Response().ListOpenResponseActions(d.id)
		if err != nil {
			t.Fatal(err)
		}
		st, _ := d.srv.db.Response().GetResponseState(d.id)
		if len(open) != 0 || len(audits) != 0 || st == nil || !st.Blocked || !st.Isolated {
			t.Fatalf("%s %s released: open %d, audit %v, state %+v", method, org, len(open), audits, st)
		}
	}
	change(http.MethodPost, "acme")
	// Acme's admin reads the state: set before the device joined, by nobody named
	code, view := callResponse(t, d.srv, http.MethodGet, d.id, "admin", "acme", nil)
	state, _ := view["state"].(map[string]any)
	if code != http.StatusOK || state["set_before_join"] != true || state["isolated_by"] != "" || state["blocked_by"] != "" {
		t.Errorf("the state after the device joined: %d %v", code, state)
	}
	change(http.MethodPost, "globex")
	change(http.MethodDelete, "acme")
	change(http.MethodDelete, "globex")
	// An admin of the device's organization lifts it like any other
	change(http.MethodPost, "acme")
	if code, body := callResponse(t, d.srv, http.MethodPost, d.id, "admin", "acme", map[string]any{"action": "release"}); code >= 300 {
		t.Errorf("Acme's admin releases the device it now holds: %d %v", code, body)
	}
	if open, _ := d.srv.db.Response().ListOpenResponseActions(d.id); len(open) != 1 || open[0].Kind != db.ResponseRelease {
		t.Errorf("the release is not open: %+v", open)
	}
}
