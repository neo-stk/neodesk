package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Every resource control route asks server.config, as the console's
// routes in front of them do (#384).
func TestResourceControlRoutesNeedServerConfig(t *testing.T) {
	n := 0
	for pattern, g := range routeTable(t) {
		if !strings.Contains(pattern, "/resources") && !strings.Contains(pattern, "/resource-policy") || strings.Contains(pattern, "/fleet/") {
			continue
		}
		n++
		if len(g.permissions) != 1 || g.permissions[0] != auth.PermServerConfig {
			t.Errorf("%s asks %v, want server.config", pattern, g.permissions)
		}
		if strings.Contains(pattern, "{id}") && !g.has("scopedDevice") {
			t.Errorf("%s does not check the device scope", pattern)
		}
	}
	if n != 8 {
		t.Errorf("%d resource control routes, want 8", n)
	}

	srv, _ := newInternalServer(t, nil)
	viewer := Identity{Username: "watcher", Role: auth.RoleViewer}
	for _, call := range [][3]string{
		{http.MethodGet, "/api/devices/PEERAAA1/resources", ""},
		{http.MethodPost, "/api/devices/PEERAAA1/resources/usb", `{"storage_policy":"blocked"}`},
		{http.MethodDelete, "/api/devices/PEERAAA1/resources/usb", ""},
		{http.MethodPost, "/api/devices/PEERAAA1/resources/report", `{"updated_at":"","kinds":{}}`},
		{http.MethodPost, "/api/devices/PEERAAA1/resources/events", `{"events":[]}`},
		{http.MethodGet, "/api/org/default/resource-policy", ""},
		{http.MethodPut, "/api/org/default/resource-policy", `{}`},
		{http.MethodGet, "/api/org/default/resource-policy/compliance", ""},
	} {
		if status, body := callAs(t, srv, viewer, call[0], call[1], call[2]); status != http.StatusForbidden {
			t.Errorf("%s %s as a viewer: %d %s, want 403", call[0], call[1], status, body)
		}
	}
}

// A device's rules are saved per kind with the values that allow
// everything for the fields left out, read back over the default's,
// and a device fetches the same (#384).
func TestDeviceResourceRules(t *testing.T) {
	srv, _ := newInternalServer(t, nil)

	status, body := asConsole(t, srv, http.MethodGet, "/api/devices/PEERAAA1/resources", "")
	if status != http.StatusOK || body != `{"device_id":"PEERAAA1","policy":null,"sources":{},"updated_at":null}` {
		t.Fatalf("before any rule: %d %s", status, body)
	}

	status, body = asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/usb",
		`{"storage_policy":"whitelist","whitelist":[" 0781:5583 ","046D:C52B","","0781:5583"]}`)
	if status != http.StatusOK {
		t.Fatalf("save usb: %d %s", status, body)
	}
	if got := decode(t, body); got["kind"] != "usb" || got["success"] != true {
		t.Errorf("save usb answered %s", body)
	}
	status, body = asConsole(t, srv, http.MethodPut, "/api/org/default/resource-policy",
		`{"usb":{"storage_policy":"blocked"},"optical":{"policy":"blocked","audit_log":false},"quotas":null}`)
	if status != http.StatusOK {
		t.Fatalf("save the default: %d %s", status, body)
	}

	status, body = asConsole(t, srv, http.MethodGet, "/api/devices/PEERAAA1/resources", "")
	if status != http.StatusOK {
		t.Fatalf("read: %d %s", status, body)
	}
	var got struct {
		DeviceID string                     `json:"device_id"`
		Policy   map[string]json.RawMessage `json:"policy"`
		Sources  map[string]string          `json:"sources"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if want := `{"storage_policy":"whitelist","whitelist":["0781:5583","046d:c52b"],"audit_log":true}`; string(got.Policy["usb"]) != want {
		t.Errorf("usb is %s, want the device's own %s", got.Policy["usb"], want)
	}
	if want := `{"policy":"blocked","audit_log":false}`; string(got.Policy["optical"]) != want {
		t.Errorf("optical is %s, want the default's %s", got.Policy["optical"], want)
	}
	if len(got.Policy) != 2 || got.Sources["usb"] != "device" || got.Sources["optical"] != "default" {
		t.Errorf("policy %v sources %v, want usb of the device and optical of the default", got.Policy, got.Sources)
	}

	// Another device follows the default alone
	_, body = asConsole(t, srv, http.MethodGet, "/api/devices/PEERBBB2/resources", "")
	if !strings.Contains(body, `"usb":{"storage_policy":"blocked","whitelist":[],"audit_log":true}`) || !strings.Contains(body, `"usb":"default"`) {
		t.Errorf("a device without rules of its own: %s", body)
	}
}

// What the routes refuse (#384).
func TestDeviceResourceRulesRefuse(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	for _, c := range []struct {
		path, body string
		status     int
		error      string
	}{
		{"/api/devices/PEERAAA1/resources/usb", `{"mode":"allowlist"}`, 400, "usb: unknown field \"mode\""},
		{"/api/devices/PEERAAA1/resources/usb", `{"storage_policy":"sometimes"}`, 400, "usb: storage_policy must be allowed, blocked or whitelist"},
		{"/api/devices/PEERAAA1/resources/usb", `{"whitelist":["usb stick"]}`, 400, "usb: whitelist: \"usb stick\" is not a valid entry"},
		{"/api/devices/PEERAAA1/resources/usb", `["a"]`, 400, "usb: the rule needs a JSON object"},
		{"/api/devices/PEERAAA1/resources/usb", `{"storage_policy":`, 400, "usb: the rule is not valid JSON"},
		{"/api/devices/PEERAAA1/resources/optical", `{"policy":"blocked","audit_log":"yes"}`, 400, "optical: audit_log has the wrong type"},
		{"/api/devices/PEERAAA1/resources/monitors", `{"max_count":40}`, 400, "monitors: max_count must be from 0 to 16"},
		{"/api/devices/PEERAAA1/resources/monitors", `{"resolution":"800x600"}`, 400, "monitors: resolution must be one of any, 1920x1080, 2560x1440, 3840x2160"},
		{"/api/devices/PEERAAA1/resources/monitors", `{"power_schedule":"at night"}`, 400, "monitors: power_schedule must be empty or off:HH:MM-HH:MM"},
		{"/api/devices/PEERAAA1/resources/disks", `{"hidden_partitions":["D:\u0007"]}`, 400, "disks: hidden_partitions: \"D:\\a\" is not a valid entry"},
		{"/api/devices/PEERAAA1/resources/quotas", `{"cpu_limit_percent":150}`, 400, "quotas: cpu_limit_percent must be from 1 to 100"},
		{"/api/devices/PEERAAA1/resources/quotas", `{"bandwidth_limit_bps":-1}`, 400, "quotas: bandwidth_limit_bps must be from 0 to 100000000000"},
		{"/api/devices/PEERAAA1/resources/quotas", `{"disk_quota_bytes":2000000000000000}`, 400, "quotas: disk_quota_bytes must be from 0 to 1000000000000000"},
		{"/api/devices/PEERAAA1/resources/monitors", `{"brightness_percent":101}`, 400, "monitors: brightness_percent must be from 1 to 100"},
		// The names before the units were in them are gone.
		{"/api/devices/PEERAAA1/resources/quotas", `{"cpu_limit":50}`, 400, "quotas: unknown field \"cpu_limit\""},
		{"/api/devices/PEERAAA1/resources/quotas", `{"bandwidth_limit":10}`, 400, "quotas: unknown field \"bandwidth_limit\""},
		{"/api/devices/PEERAAA1/resources/monitors", `{"brightness":50}`, 400, "monitors: unknown field \"brightness\""},
		{"/api/devices/PEERAAA1/resources/printers", `{}`, 404, "Unknown kind of rule"},
		{"/api/devices/NOSUCH01/resources/usb", `{}`, 404, "Device not found"},
	} {
		status, body := asConsole(t, srv, http.MethodPost, c.path, c.body)
		if status != c.status || decode(t, body)["error"] != c.error {
			t.Errorf("POST %s %s: %d %s, want %d %q", c.path, c.body, status, body, c.status, c.error)
		}
	}
	if status, body := asConsole(t, srv, http.MethodGet, "/api/devices/NOSUCH01/resources", ""); status != http.StatusNotFound {
		t.Errorf("an unknown device's rules: %d %s, want 404", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/org/default/resource-policy", `{"usb":{},"printers":{}}`); status != http.StatusBadRequest || decode(t, body)["error"] != "Unknown kind of rule printers" {
		t.Errorf("a default with an unknown kind: %d %s, want 400", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/org/default/resource-policy", `[]`); status != http.StatusBadRequest {
		t.Errorf("a default that is no object: %d %s, want 400", status, body)
	}
	if list, err := database.ListResourcePolicies(); err != nil || len(list) != 0 {
		t.Errorf("a refused call stored %d rules (%v)", len(list), err)
	}
}

// The default is replaced as a whole, and a kind left out or null goes
// (#384).
func TestDefaultResourceRules(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	if status, body := asConsole(t, srv, http.MethodGet, "/api/org/default/resource-policy", ""); status != http.StatusOK || body != `{"policy":null,"updated_at":null}` {
		t.Fatalf("before any default: %d %s", status, body)
	}
	asConsole(t, srv, http.MethodPut, "/api/org/default/resource-policy", `{"usb":{"storage_policy":"blocked"},"disks":{"readonly":true}}`)
	status, body := asConsole(t, srv, http.MethodPut, "/api/org/default/resource-policy", `{"disks":{"readonly":true},"usb":null}`)
	if status != http.StatusOK {
		t.Fatalf("replace: %d %s", status, body)
	}
	_, body = asConsole(t, srv, http.MethodGet, "/api/org/default/resource-policy", "")
	var got struct {
		Policy    map[string]json.RawMessage `json:"policy"`
		UpdatedAt string                     `json:"updated_at"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`).MatchString(got.UpdatedAt) {
		t.Errorf("updated_at is %q, want an API time like 2026-12-02T14:03:05.123Z", got.UpdatedAt)
	}
	if len(got.Policy) != 1 || string(got.Policy["disks"]) != `{"readonly":true,"encryption_required":false,"smart_monitoring":false,"hidden_partitions":[]}` {
		t.Errorf("after a replace: %s", body)
	}
	asConsole(t, srv, http.MethodPut, "/api/org/default/resource-policy", `{}`)
	if _, body := asConsole(t, srv, http.MethodGet, "/api/org/default/resource-policy", ""); !strings.HasPrefix(body, `{"policy":null`) {
		t.Errorf("after an empty default: %s", body)
	}
}

// The summary counts the devices with a rule that limits something,
// their own or the default's, per kind; a rule that allows everything
// limits nothing (#384).
func TestResourceCompliance(t *testing.T) {
	srv, _ := fleetServer(t)
	compliance := func() map[string]any {
		t.Helper()
		status, body := asConsole(t, srv, http.MethodGet, "/api/org/default/resource-policy/compliance", "")
		if status != http.StatusOK {
			t.Fatalf("compliance: %d %s", status, body)
		}
		return decode(t, body)
	}
	category := func(c map[string]any, kind string) string {
		b, _ := json.Marshal(c["categories"].(map[string]any)[kind])
		return string(b)
	}
	c := compliance()
	if c["total_devices"] != 3.0 || c["no_policy"] != 3.0 || c["with_policy"] != 0.0 || category(c, "usb") != `{"enforced":0,"total":3}` {
		t.Fatalf("without rules: %v", c)
	}
	asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/usb", `{"storage_policy":"blocked"}`)
	// Allows everything: limits nothing
	asConsole(t, srv, http.MethodPost, "/api/devices/PEERBBB2/resources/optical", `{"policy":"allowed"}`)
	asConsole(t, srv, http.MethodPost, "/api/devices/PEERBBB2/resources/usb", `{"storage_policy":"allowed","audit_log":false}`)
	c = compliance()
	if c["with_policy"] != 1.0 || c["no_policy"] != 2.0 || category(c, "usb") != `{"enforced":1,"total":3}` || category(c, "optical") != `{"enforced":0,"total":3}` {
		t.Fatalf("with one device's rule: %v", c)
	}
	asConsole(t, srv, http.MethodPut, "/api/org/default/resource-policy", `{"optical":{"policy":"blocked"}}`)
	c = compliance()
	// PEERBBB2's own optical rule allows everything and wins over the default
	if c["with_policy"] != 2.0 || c["no_policy"] != 1.0 || category(c, "optical") != `{"enforced":2,"total":3}` {
		t.Fatalf("with a default: %v", c)
	}
}

// Removing a device's own rule of one kind hands that kind back to the
// default; its other kinds stay (#519).
func TestDeviceResourceRuleRemoved(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	for _, call := range [][2]string{
		{"/api/devices/PEERAAA1/resources/usb", `{"storage_policy":"allowed"}`},
		{"/api/devices/PEERAAA1/resources/optical", `{"policy":"blocked"}`},
	} {
		if status, body := asConsole(t, srv, http.MethodPost, call[0], call[1]); status != http.StatusOK {
			t.Fatalf("save %s: %d %s", call[0], status, body)
		}
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/org/default/resource-policy", `{"usb":{"storage_policy":"blocked"}}`); status != http.StatusOK {
		t.Fatalf("save the default: %d %s", status, body)
	}

	status, body := asConsole(t, srv, http.MethodDelete, "/api/devices/PEERAAA1/resources/usb", "")
	if status != http.StatusOK {
		t.Fatalf("remove usb: %d %s", status, body)
	}
	if !strings.Contains(body, `"usb":{"storage_policy":"blocked","whitelist":[],"audit_log":true}`) ||
		!strings.Contains(body, `"sources":{"optical":"device","usb":"default"}`) {
		t.Errorf("after removing usb the device follows %s, want the default's usb and its own optical", body)
	}
	list, err := database.ResourcePolicies("device", "PEERAAA1")
	if err != nil || len(list) != 1 || list[0].Kind != "optical" {
		t.Errorf("the device keeps %d rules (%v), want its optical one", len(list), err)
	}

	// Again: nothing to remove, the same answer
	if status, body := asConsole(t, srv, http.MethodDelete, "/api/devices/PEERAAA1/resources/usb", ""); status != http.StatusOK || !strings.Contains(body, `"usb":"default"`) {
		t.Errorf("removing it again: %d %s", status, body)
	}
	for _, c := range []struct {
		path   string
		status int
		error  string
	}{
		{"/api/devices/PEERAAA1/resources/printers", 404, "Unknown kind of rule"},
		{"/api/devices/NOSUCH01/resources/usb", 404, "Device not found"},
	} {
		if status, body := asConsole(t, srv, http.MethodDelete, c.path, ""); status != c.status || decode(t, body)["error"] != c.error {
			t.Errorf("DELETE %s: %d %s, want %d %q", c.path, status, body, c.status, c.error)
		}
	}
}

// Devices report per kind whether they follow the rules they fetched. The
// summary counts the devices that follow all of them, break one (in part,
// not at all, or not supported on their system), and those without a
// report on the rules they follow now (#481).
func TestResourceComplianceReports(t *testing.T) {
	srv, database := fleetServer(t)
	save := func(scope, id, kind, settings, at string) {
		t.Helper()
		if err := database.SaveResourcePolicy(&db.ResourcePolicy{Scope: scope, ScopeID: id, Kind: kind, Settings: settings, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	report := func(id, body string) {
		t.Helper()
		if status, answer := asConsole(t, srv, http.MethodPost, "/api/devices/"+id+"/resources/report", body); status != http.StatusOK {
			t.Fatalf("report of %s: %d %s", id, status, answer)
		}
	}
	compliance := func() (map[string]any, string) {
		t.Helper()
		status, body := asConsole(t, srv, http.MethodGet, "/api/org/default/resource-policy/compliance", "")
		if status != http.StatusOK {
			t.Fatalf("compliance: %d %s", status, body)
		}
		c := decode(t, body)
		devices, _ := json.Marshal(c["devices"])
		return c, string(devices)
	}
	counts := func(c map[string]any) [5]any {
		return [5]any{c["with_policy"], c["compliant"], c["non_compliant"], c["unreported"], c["compliance_percent"]}
	}

	save(db.ResourceScopeDefault, "", "usb", `{"storage_policy":"blocked","whitelist":[],"audit_log":true}`, "2026-12-01T10:00:00Z")
	save(db.ResourceScopeDevice, "PEERBBB2", "optical", `{"policy":"blocked","audit_log":true}`, "2026-12-01T11:00:00Z")
	c, devices := compliance()
	if counts(c) != [5]any{3.0, 0.0, 0.0, 3.0, 0.0} || devices != `{}` {
		t.Fatalf("before any report: %v %s", c, devices)
	}

	// PEERAAA1 echoes updated_at as the answer gives it now, PEERBBB2 as
	// older servers gave it: both name the rules as stored
	report("PEERAAA1", `{"updated_at":"2026-12-01T10:00:00.000Z","kinds":{"usb":{"state":"compliant"}}}`)
	report("PEERBBB2", `{"updated_at":"2026-12-01T11:00:00Z","kinds":{"usb":{"state":"compliant"},"optical":{"state":"unsupported","detail":"no optical drive control on macOS"}}}`)
	// A report on rules older than the ones the device follows now
	report("PEERCCC3", `{"updated_at":"2026-12-01T09:00:00Z","kinds":{"usb":{"state":"compliant"}}}`)
	c, devices = compliance()
	if counts(c) != [5]any{3.0, 1.0, 1.0, 1.0, 33.0} {
		t.Fatalf("after the reports: %v", c)
	}
	if devices != `{"PEERAAA1":{"usb":"compliant"},"PEERBBB2":{"optical":"unsupported","usb":"compliant"}}` {
		t.Errorf("devices after the reports: %s", devices)
	}

	// A device that follows a rule only in part breaks it; a report
	// replaces the one before
	report("PEERAAA1", `{"updated_at":"2026-12-01T10:00:00Z","kinds":{"usb":{"state":"partial"}}}`)
	c, _ = compliance()
	if counts(c) != [5]any{3.0, 0.0, 2.0, 1.0, 0.0} {
		t.Fatalf("after a partial report: %v", c)
	}

	// New default rules: no report is about them yet
	save(db.ResourceScopeDefault, "", "usb", `{"storage_policy":"allowed","whitelist":[],"audit_log":true}`, "2026-12-01T12:00:00Z")
	save(db.ResourceScopeDefault, "", "disks", `{"readonly":true,"encryption_required":false,"smart_monitoring":false,"hidden_partitions":[]}`, "2026-12-01T12:00:00Z")
	c, devices = compliance()
	if counts(c) != [5]any{3.0, 0.0, 0.0, 3.0, 0.0} || devices != `{}` {
		t.Fatalf("after new default rules: %v %s", c, devices)
	}
	// A kind that no longer limits anything is not asked for
	report("PEERCCC3", `{"updated_at":"2026-12-01T12:00:00Z","kinds":{"usb":{"state":"noncompliant"},"disks":{"state":"compliant"}}}`)
	c, devices = compliance()
	if counts(c) != [5]any{3.0, 1.0, 0.0, 2.0, 33.0} || devices != `{"PEERCCC3":{"disks":"compliant"}}` {
		t.Fatalf("after a report on the new rules: %v %s", c, devices)
	}
}

// A report names known kinds and states only, with a short detail; an
// unknown device is 404 (#481).
func TestResourceReportRefused(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	for _, body := range []string{
		`[]`,
		`{"updated_at":"x","kinds":{"printers":{"state":"compliant"}}}`,
		`{"updated_at":"x","kinds":{"usb":{"state":"fine"}}}`,
		`{"updated_at":"x","kinds":{"usb":{"state":"compliant","detail":"a\nb"}}}`,
		`{"updated_at":"x","kinds":{"usb":{"state":"compliant","detail":"` + strings.Repeat("a", 201) + `"}}}`,
		`{"updated_at":"` + strings.Repeat("1", 65) + `","kinds":{}}`,
	} {
		if status, answer := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/report", body); status != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", body, status, answer)
		}
	}
	if status, answer := asConsole(t, srv, http.MethodPost, "/api/devices/NOSUCHPEER/resources/report", `{"updated_at":"","kinds":{}}`); status != http.StatusNotFound {
		t.Errorf("unknown device: %d %s, want 404", status, answer)
	}
	list, err := database.ResourcePolicies(db.ResourceScopeReport, "PEERAAA1")
	if err != nil || len(list) != 0 {
		t.Errorf("refused reports stored %d rows (%v)", len(list), err)
	}
	// A report on rules the device follows doesn't change them
	asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/report", `{"updated_at":"","kinds":{"usb":{"state":"compliant"}}}`)
	if status, body := asConsole(t, srv, http.MethodGet, "/api/devices/PEERAAA1/resources", ""); body != `{"device_id":"PEERAAA1","policy":null,"sources":{},"updated_at":null}` {
		t.Errorf("rules after a report: %d %s", status, body)
	}
}

// The usage limits name their unit: percent, bits per second and bytes,
// and the device reads them under those names.
func TestResourceQuotasNameTheirUnits(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	status, body := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/quotas",
		`{"cpu_limit_percent":50,"bandwidth_limit_bps":20000000,"disk_quota_bytes":10000000000}`)
	if status != http.StatusOK {
		t.Fatalf("save: %d %s", status, body)
	}
	asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/monitors", `{"brightness_percent":80}`)
	_, body = asConsole(t, srv, http.MethodGet, "/api/devices/PEERAAA1/resources", "")
	for _, want := range []string{
		`"quotas":{"cpu_limit_percent":50,"ram_limit_percent":100,"bandwidth_limit_bps":20000000,"disk_quota_bytes":10000000000,"process_whitelist":[]}`,
		`"monitors":{"max_count":0,"resolution":"any","brightness_percent":80,"power_schedule":""}`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the rules are %s, want %s in them", body, want)
		}
	}
}

// The device's rules come with what it last reported on them, and why
// where it said so (#546), but only reports on the rules it follows now.
func TestDeviceResourceRulesCarryTheReports(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	rules := func() map[string]any {
		t.Helper()
		status, body := asConsole(t, srv, http.MethodGet, "/api/devices/PEERAAA1/resources", "")
		if status != http.StatusOK {
			t.Fatalf("rules: %d %s", status, body)
		}
		return decode(t, body)
	}
	if status, body := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/usb", `{"storage_policy":"blocked"}`); status != http.StatusOK {
		t.Fatalf("save: %d %s", status, body)
	}
	if _, ok := rules()["reports"]; ok {
		t.Fatal("reports before the device reported")
	}
	updated, _ := rules()["updated_at"].(string)
	report := `{"updated_at":"` + updated + `","kinds":{"usb":{"state":"unsupported","detail":"The system runs from a USB drive"},"optical":{"state":"compliant"}}}`
	if status, body := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/report", report); status != http.StatusOK {
		t.Fatalf("report: %d %s", status, body)
	}
	got, _ := json.Marshal(rules()["reports"])
	// optical has no rule, so its report says nothing
	if want := `{"usb":{"detail":"The system runs from a USB drive","state":"unsupported"}}`; string(got) != want {
		t.Errorf("reports %s, want %s", got, want)
	}
	// New rules: the report was on the old ones
	time.Sleep(1100 * time.Millisecond)
	asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/usb", `{"storage_policy":"whitelist","whitelist":["0781:5583"]}`)
	if r, ok := rules()["reports"]; ok {
		t.Errorf("reports on older rules: %v", r)
	}
}

// The drives a device logs go to the activity log while its rules have
// the log switch on, one entry each with what the device reported, and
// are left out once the switch is off or the device has no such rule;
// events that aren't drives are refused (#710).
func TestDeviceResourceEventsGoToTheActivityLog(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	events := func(body string) (int, map[string]any) {
		t.Helper()
		status, answer := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/events", body)
		var out map[string]any
		_ = json.Unmarshal([]byte(answer), &out)
		return status, out
	}
	stick := `{"kind":"usb","vendor_id":"0781","product_id":"5583","label":"SanDisk Ultra","result":"blocked","seen_at":"2026-12-04T10:00:00Z"}`
	disc := `{"kind":"optical","vendor_id":"","product_id":"","label":"HOLIDAY_2026","result":"allowed","seen_at":"2026-12-04T10:01:00Z"}`
	both := `{"events":[` + stick + `,` + disc + `]}`

	// No rules: nothing is logged
	if status, answer := events(both); status != http.StatusOK || answer["logged"] != float64(0) {
		t.Fatalf("without rules: %d %v", status, answer)
	}
	if got := srv.auditLog.RecentByAction(audit.ActionUSBStoragePluggedIn, 10); len(got) != 0 {
		t.Fatalf("logged without a rule: %+v", got)
	}

	// USB logged (the switch's default), optical switched off
	status, body := asConsole(t, srv, http.MethodPut, "/api/org/default/resource-policy",
		`{"usb":{"storage_policy":"blocked"},"optical":{"policy":"allowed","audit_log":false}}`)
	if status != http.StatusOK {
		t.Fatalf("rules: %d %s", status, body)
	}
	if status, answer := events(both); status != http.StatusOK || answer["logged"] != float64(1) || answer["device_id"] != "PEERAAA1" {
		t.Fatalf("with rules: %d %v", status, answer)
	}
	got := srv.auditLog.RecentByAction(audit.ActionUSBStoragePluggedIn, 10)
	want := map[string]string{"vendor_id": "0781", "product_id": "5583", "label": "SanDisk Ultra", "result": "blocked", "seen_at": "2026-12-04T10:00:00Z"}
	if len(got) != 1 || got[0].Target != "PEERAAA1" || fmt.Sprint(got[0].Details) != fmt.Sprint(want) {
		t.Fatalf("the USB entry: %+v", got)
	}
	if got := srv.auditLog.RecentByAction(audit.ActionDiscDriveUsed, 10); len(got) != 0 {
		t.Fatalf("a disc logged with the switch off: %+v", got)
	}

	// The device's own optical rule logs discs
	if status, body := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/optical", `{"policy":"blocked","audit_log":true}`); status != http.StatusOK {
		t.Fatalf("optical rule: %d %s", status, body)
	}
	if status, answer := events(`{"events":[` + disc + `]}`); status != http.StatusOK || answer["logged"] != float64(1) {
		t.Fatalf("a disc: %d %v", status, answer)
	}
	if got := srv.auditLog.RecentByAction(audit.ActionDiscDriveUsed, 10); len(got) != 1 || got[0].Details["label"] != "HOLIDAY_2026" || got[0].Details["vendor_id"] != "" {
		t.Fatalf("the disc entry: %+v", got)
	}

	many := strings.TrimSuffix(strings.Repeat(stick+",", 51), ",")
	for _, bad := range []string{
		`[]`,
		`{"events":[{"kind":"printer","result":"allowed","seen_at":"2026-12-04T10:00:00Z"}]}`,
		`{"events":[{"kind":"usb","result":"maybe","seen_at":"2026-12-04T10:00:00Z"}]}`,
		`{"events":[{"kind":"usb","vendor_id":"78","result":"allowed","seen_at":"2026-12-04T10:00:00Z"}]}`,
		`{"events":[{"kind":"usb","label":"a\nb","result":"allowed","seen_at":"2026-12-04T10:00:00Z"}]}`,
		`{"events":[{"kind":"usb","label":"` + strings.Repeat("x", 101) + `","result":"allowed","seen_at":"2026-12-04T10:00:00Z"}]}`,
		`{"events":[{"kind":"usb","result":"allowed","seen_at":"yesterday"}]}`,
		`{"events":[` + many + `]}`,
	} {
		if status, answer := events(bad); status != http.StatusBadRequest {
			t.Errorf("%.80s: %d %v, want 400", bad, status, answer)
		}
	}
	if got := srv.auditLog.RecentByAction(audit.ActionUSBStoragePluggedIn, 10); len(got) != 1 {
		t.Errorf("refused events were logged: %d entries", len(got))
	}
	if status, _ := asConsole(t, srv, http.MethodPost, "/api/devices/NOSUCHDEV/resources/events", `{"events":[]}`); status != http.StatusNotFound {
		t.Errorf("an unknown device: %d, want 404", status)
	}
}

func TestResourceRemovalFailureStaysVisible(t *testing.T) {
	srv, _ := fleetServer(t)
	if status, body := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/optical", `{"policy":"blocked"}`); status != http.StatusOK {
		t.Fatalf("save optical: %d %s", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodDelete, "/api/devices/PEERAAA1/resources/optical", ""); status != http.StatusOK {
		t.Fatalf("delete optical: %d %s", status, body)
	}
	// Device fails to lift the removed optical rule on empty policy.
	report := `{"updated_at":"","kinds":{"optical":{"state":"noncompliant","detail":"could not remove udev rule"}}}`
	if status, body := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/report", report); status != http.StatusOK {
		t.Fatalf("report: %d %s", status, body)
	}
	_, rulesBody := asConsole(t, srv, http.MethodGet, "/api/devices/PEERAAA1/resources", "")
	gotReports, _ := json.Marshal(decode(t, rulesBody)["reports"])
	if want := `{"optical":{"detail":"could not remove udev rule","state":"noncompliant"}}`; string(gotReports) != want {
		t.Fatalf("device reports = %s, want %s (%s)", gotReports, want, rulesBody)
	}
	_, compBody := asConsole(t, srv, http.MethodGet, "/api/org/default/resource-policy/compliance", "")
	comp := decode(t, compBody)
	if comp["with_policy"] != float64(1) || comp["non_compliant"] != float64(1) || comp["unreported"] != float64(0) {
		t.Fatalf("compliance after removal failure = %s", compBody)
	}
	devicesJSON, _ := json.Marshal(comp["devices"])
	if string(devicesJSON) != `{"PEERAAA1":{"optical":"noncompliant"}}` {
		t.Fatalf("compliance devices = %s", devicesJSON)
	}

	// Once cleanup succeeds, the absent rule's compliant report disappears again.
	if status, body := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/report",
		`{"updated_at":"","kinds":{"optical":{"state":"compliant"}}}`); status != http.StatusOK {
		t.Fatalf("compliant report: %d %s", status, body)
	}
	_, rulesBody = asConsole(t, srv, http.MethodGet, "/api/devices/PEERAAA1/resources", "")
	if _, has := decode(t, rulesBody)["reports"]; has {
		t.Fatalf("compliant report on absent rule should stay hidden: %s", rulesBody)
	}
	_, compBody = asConsole(t, srv, http.MethodGet, "/api/org/default/resource-policy/compliance", "")
	comp = decode(t, compBody)
	if comp["with_policy"] != float64(0) || comp["non_compliant"] != float64(0) {
		t.Fatalf("compliance after cleanup = %s", compBody)
	}
}

func TestDeletingDeviceOverrideClearsOldComplianceReport(t *testing.T) {
	srv, database := fleetServer(t)
	if err := database.SaveResourcePolicy(&db.ResourcePolicy{
		Scope: db.ResourceScopeDevice, ScopeID: "PEERAAA1", Kind: "monitors",
		Settings: `{"max_count":0,"resolution":"any","brightness_percent":70,"power_schedule":""}`, UpdatedAt: "2026-12-01T10:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.SaveResourcePolicy(&db.ResourcePolicy{
		Scope: db.ResourceScopeDefault, ScopeID: "", Kind: "monitors",
		Settings: `{"max_count":0,"resolution":"any","brightness_percent":35,"power_schedule":""}`, UpdatedAt: "2026-12-01T12:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if status, body := asConsole(t, srv, http.MethodPost, "/api/devices/PEERAAA1/resources/report",
		`{"updated_at":"2026-12-01T12:00:00Z","kinds":{"monitors":{"state":"compliant"}}}`); status != http.StatusOK {
		t.Fatalf("report: %d %s", status, body)
	}

	status, body := asConsole(t, srv, http.MethodDelete, "/api/devices/PEERAAA1/resources/monitors", "")
	if status != http.StatusOK {
		t.Fatalf("delete override: %d %s", status, body)
	}
	if _, hasReports := decode(t, body)["reports"]; hasReports {
		t.Fatalf("old override report survived Use default: %s", body)
	}
	_, compBody := asConsole(t, srv, http.MethodGet, "/api/org/default/resource-policy/compliance", "")
	comp := decode(t, compBody)
	if comp["compliant"] != float64(0) {
		t.Fatalf("compliance still counted old override as compliant: %s", compBody)
	}
}
