package api

import (
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// houseTime is the API's time form: milliseconds, UTC.
var houseTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`)

// The response view answers every time in the API's form, and one that
// isn't set as null.
func TestResponseViewTimesAreInTheHouseFormOrNull(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen, CapResponseIsolate)
	_, view := callResponse(t, d.srv, http.MethodGet, d.id, "super_admin", "", nil)
	state, _ := view["state"].(map[string]any)
	for _, k := range []string{"blocked_since", "isolated_since", "isolated_until", "report_at"} {
		if v, ok := state[k]; !ok || v != nil {
			t.Fatalf("unset %s is %#v, want null", k, state[k])
		}
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate, Until: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	_, view = callResponse(t, d.srv, http.MethodGet, d.id, "super_admin", "", nil)
	state, _ = view["state"].(map[string]any)
	for _, k := range []string{"isolated_since", "isolated_until"} {
		if v, _ := state[k].(string); !houseTime.MatchString(v) {
			t.Fatalf("%s %#v", k, state[k])
		}
	}
	actions, _ := view["actions"].([]any)
	if len(actions) != 2 {
		t.Fatalf("actions %v", actions)
	}
	for _, raw := range actions {
		a := raw.(map[string]any)
		if v, _ := a["requested_at"].(string); !houseTime.MatchString(v) {
			t.Fatalf("requested_at %#v", a["requested_at"])
		}
		if a["finished_at"] != nil || a["shown_at"] != nil {
			t.Fatalf("open action's times %v", a)
		}
		if a["action"] == "lock_screen" {
			if v, _ := a["expires_at"].(string); !houseTime.MatchString(v) {
				t.Fatalf("expires_at %#v", a["expires_at"])
			}
		}
	}
}

// A confirmed isolation stays isolated in the view when a newer revision
// is on its way, also after the device went quiet; "may have rolled back"
// is only for one it never confirmed.
func TestConfirmedIsolationStaysIsolatedInTheView(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate, CapResponseBlockSessions)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate}); err != nil {
		t.Fatal(err)
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 1, "outcome": "done", "isolated": true, "confirmed": true}})
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions}); err != nil {
		t.Fatal(err)
	}
	st, _ := d.srv.db.Response().GetResponseState(d.id)
	if v := isolationView(st, time.Now()); v != "isolated" {
		t.Fatalf("confirmed isolation with a block on its way: %s", v)
	}
	if v := isolationView(st, time.Now().Add(time.Hour)); v != "isolated" {
		t.Fatalf("confirmed isolation of a quiet device: %s", v)
	}
	// Never confirmed: pending, then may have rolled back
	other := newResponseDevice(t, CapResponseIsolate)
	if _, err := other.srv.IssueResponse(ResponseRequest{DeviceID: other.id, Kind: db.ResponseIsolate}); err != nil {
		t.Fatal(err)
	}
	ost, _ := other.srv.db.Response().GetResponseState(other.id)
	if v := isolationView(ost, time.Now()); v != "pending" {
		t.Fatalf("unconfirmed isolation: %s", v)
	}
	if v := isolationView(ost, time.Now().Add(time.Hour)); v != "may_have_rolled_back" {
		t.Fatalf("unconfirmed isolation of a quiet device: %s", v)
	}
}

// The report's time is stored with milliseconds, the isolation's start with
// nanoseconds: a report in the same millisecond counts as after it.
func TestAReportInTheSameMillisecondIsNotBefore(t *testing.T) {
	since := "2026-12-23T16:31:22.123456789Z"
	for report, before := range map[string]bool{
		"2026-12-23T16:31:22.123Z": false, "2026-12-23T16:31:22.124Z": false, "2026-12-23T16:31:22.122Z": true, "": true,
	} {
		if got := reportedBefore(report, since); got != before {
			t.Errorf("report at %q before %s: %v, want %v", report, since, got, before)
		}
	}
}

// The view carries the version of the allow list the server would send
// now, which the console compares with the version the device reports.
func TestResponseViewCarriesTheAllowVersion(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	_, view := callResponse(t, d.srv, http.MethodGet, d.id, "super_admin", "", nil)
	_, want, err := d.srv.responseAllowList(d.id)
	if err != nil || len(want) != 64 || view["allow_version"] != want {
		t.Fatalf("allow_version %v, want %q (%v)", view["allow_version"], want, err)
	}
	d.srv.SetResponseEndpoints(nil)
	if _, view = callResponse(t, d.srv, http.MethodGet, d.id, "super_admin", "", nil); view["allow_version"] != "" {
		t.Fatalf("allow_version without endpoints: %v", view["allow_version"])
	}
}
