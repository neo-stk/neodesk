package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A device's report on the Data protection rules replaces its last one, and a
// type keeps the time since when the device says the same (#1464).
func TestDLPReport(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	report := func(body string) {
		t.Helper()
		if status, answer := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/dlp-report", body); status != http.StatusOK || answer != `{"device_id":"PEERAAA1","success":true}` {
			t.Fatalf("%s: %d %s", body, status, answer)
		}
	}
	read := func() []dlpDeviceReport {
		t.Helper()
		status, answer := asConsole(t, srv, http.MethodGet, "/api/dlp-reports", "")
		var got struct{ Devices []dlpDeviceReport }
		if err := json.Unmarshal([]byte(answer), &got); status != http.StatusOK || err != nil || got.Devices == nil {
			t.Fatalf("the reports: %d %s", status, answer)
		}
		return got.Devices
	}
	find := func(id string) dlpDeviceReport {
		t.Helper()
		for _, d := range read() {
			if d.DeviceID == id {
				return d
			}
		}
		t.Fatalf("device %s is not in the reports", id)
		return dlpDeviceReport{}
	}
	// Every device the caller sees is listed; before a report this one has no types.
	if got := find("PEERAAA1"); len(got.Types) != 0 {
		t.Fatalf("before a report: %+v", got)
	}
	// An entry per rule: one rule of the type the device can't apply is enough
	report(`{"types":[{"policy_type":"file_transfer","supported":true,"reason":""},{"policy_type":"usb","supported":false,"reason":"not yet"},
		{"policy_type":"file_transfer","supported":false,"reason":"unknown key"},{"policy_type":"file_transfer","supported":true}]}`)
	dev := find("PEERAAA1")
	if dev.UpdatedAt == "" || len(dev.Types) != 2 {
		t.Fatalf("after a report: %+v", dev)
	}
	for i, want := range []dlpReportType{{"file_transfer", dlpReport{Reason: "unknown key"}}, {"usb", dlpReport{Reason: "not yet"}}} {
		have := dev.Types[i]
		if have.Since == "" {
			t.Errorf("%s has no since", have.PolicyType)
		}
		if have.Since = ""; have != want {
			t.Errorf("type %d is %+v, want %+v", i, have, want)
		}
	}

	// Both said the same since long ago; then the device applies one of them
	const longAgo = "2026-01-02T03:04:05Z"
	rows, err := database.ResourcePolicies(db.ResourceScopeDLPReport, "PEERAAA1")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		var stored dlpReport
		_ = json.Unmarshal([]byte(row.Settings), &stored)
		row.Settings = strings.Replace(row.Settings, stored.Since, longAgo, 1)
		row.UpdatedAt = longAgo
	}
	if err := database.ReplaceResourcePolicies(db.ResourceScopeDLPReport, "PEERAAA1", rows); err != nil {
		t.Fatal(err)
	}
	report(`{"types":[{"policy_type":"file_transfer","supported":true},{"policy_type":"usb","supported":false,"reason":"another word"}]}`)
	dev = find("PEERAAA1")
	files, usb := dev.Types[0], dev.Types[1]
	if !files.Supported || files.Reason != "" || files.Since == longAgo {
		t.Errorf("a type applied from now on: %+v", files)
	}
	if usb.Supported || usb.Reason != "another word" || usb.Since != longAgo {
		t.Errorf("a type that is still not applied: %+v, want since %s", usb, longAgo)
	}
	if dev.UpdatedAt == longAgo {
		t.Error("the report keeps the time of the one before")
	}

	// Without rules there is nothing to say, and the resource rules' summary
	// doesn't count these reports
	if _, answer := asConsole(t, srv, http.MethodGet, "/api/devices/PEERAAA1/resources", ""); answer != `{"device_id":"PEERAAA1","policy":null,"sources":{},"updated_at":null}` {
		t.Errorf("the resource rules after a report: %s", answer)
	}
	report(`{"types":[]}`)
	if got := find("PEERAAA1"); len(got.Types) != 0 {
		t.Errorf("after an empty report: %+v", got)
	}
}

func TestDLPReportPartial(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	report := func(body string) {
		t.Helper()
		if status, _ := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/dlp-report", body); status != http.StatusOK {
			t.Fatalf("report %s: %d", body, status)
		}
	}
	readType := func() dlpReport {
		t.Helper()
		status, answer := asConsole(t, srv, http.MethodGet, "/api/dlp-reports", "")
		var got struct{ Devices []dlpDeviceReport }
		if err := json.Unmarshal([]byte(answer), &got); status != http.StatusOK || err != nil {
			t.Fatalf("reports: %d %s", status, answer)
		}
		for _, d := range got.Devices {
			if d.DeviceID == "PEERAAA1" && len(d.Types) == 1 {
				return d.Types[0].dlpReport
			}
		}
		t.Fatalf("PEERAAA1 has no single type: %s", answer)
		return dlpReport{}
	}
	// An app that isn't installed as a service: it applies the file rules, but
	// only in part (a local administrator could remove them).
	report(`{"types":[{"policy_type":"file_transfer","supported":true,"partial":true,"reason":"not a service"}]}`)
	if r := readType(); !r.Supported || !r.Partial || r.Reason != "not a service" || r.Since == "" {
		t.Fatalf("a partial type is not kept: %+v", r)
	}
	// Any applied rule of a type that is only partial makes the whole type
	// partial (an OR across the entries).
	report(`{"types":[{"policy_type":"file_transfer","supported":true,"partial":false},{"policy_type":"file_transfer","supported":true,"partial":true,"reason":"one part only"}]}`)
	if r := readType(); !r.Partial {
		t.Errorf("one partial rule should make the type partial: %+v", r)
	}
	// Fix the since long ago; the same state (still partial) keeps it.
	const longAgo = "2026-01-02T03:04:05Z"
	rows, err := database.ResourcePolicies(db.ResourceScopeDLPReport, "PEERAAA1")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		var s dlpReport
		_ = json.Unmarshal([]byte(row.Settings), &s)
		row.Settings = strings.Replace(row.Settings, s.Since, longAgo, 1)
		row.UpdatedAt = longAgo
	}
	if err := database.ReplaceResourcePolicies(db.ResourceScopeDLPReport, "PEERAAA1", rows); err != nil {
		t.Fatal(err)
	}
	report(`{"types":[{"policy_type":"file_transfer","supported":true,"partial":true}]}`)
	if r := readType(); r.Since != longAgo {
		t.Errorf("the same state should keep the since: %+v", r)
	}
	// Now fully applied (part -> all): the state changed, so the since resets
	// and partial clears.
	report(`{"types":[{"policy_type":"file_transfer","supported":true,"partial":false}]}`)
	if r := readType(); r.Partial || r.Since == longAgo {
		t.Errorf("part->all should reset the since and clear partial: %+v", r)
	}
}

func TestDLPReportRefused(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	const path = "/api/devices/PEERAAA1/dlp-report"
	for _, body := range []string{
		``, `[]`, `{}`, `{"types":null}`, `{"types":{}}`,
		`{"types":[{"supported":true}]}`,
		`{"types":[{"policy_type":"usb"}]}`,
		`{"types":[{"policy_type":"usb","supported":"yes"}]}`,
		`{"types":[{"policy_type":"u\nsb","supported":true}]}`,
		`{"types":[{"policy_type":"` + strings.Repeat("a", 101) + `","supported":true}]}`,
		`{"types":[{"policy_type":"file_transfer","supported":true},{"policy_type":"usb","supported":false,"reason":"` + strings.Repeat("a", 201) + `"}]}`,
	} {
		if status, answer := asConsole(t, srv, http.MethodPost, path, body); status != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", body, status, answer)
		}
	}
	if rows, err := database.ResourcePolicies(db.ResourceScopeDLPReport, "PEERAAA1"); err != nil || len(rows) != 0 {
		t.Errorf("refused reports stored %d rows (%v)", len(rows), err)
	}
	const good = `{"types":[{"policy_type":"usb","supported":true}]}`
	if status, answer := asConsole(t, srv, http.MethodPost, "/api/devices/NOSUCHPEER/dlp-report", good); status != http.StatusNotFound {
		t.Errorf("unknown device: %d %s, want 404", status, answer)
	}
	if status, answer := callAs(t, srv, Identity{Username: "watcher", Role: auth.RoleViewer}, http.MethodPost, path, good); status != http.StatusForbidden {
		t.Errorf("a viewer's report: %d %s, want 403", status, answer)
	}
	if g := routeTable(t)["POST /api/devices/{id}/dlp-report"]; !g.has("scopedDevice") {
		t.Error("the report does not check the device scope")
	}
}
