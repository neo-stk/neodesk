package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// mayIsolate lets alice isolate and message; bob may message only.
func mayIsolate(srv *Server) {
	srv.SetFleetPermission(func(_ context.Context, account, _, perm string) (bool, error) {
		switch account {
		case "alice":
			return perm == auth.PermDeviceIsolate || perm == auth.PermDeviceRespond, nil
		case "bob":
			return perm == auth.PermDeviceRespond, nil
		}
		return false, nil
	})
}

func fenceOn(srv *Server, perHour, perSource int) {
	srv.SetResponseFence(func() ResponseFence {
		return ResponseFence{AutoIsolate: true, PerHour: perHour, PerOrgHour: perHour, PerSourceHour: perSource}
	})
}

func autoIsolate(d *responseDevice, source string, dry bool) AutoResult {
	return d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseIsolate, Account: "alice", Source: source,
		SourceName: "Brute force on servers", Alert: "alert 42", DryRun: dry})
}

func openIsolations(t *testing.T, d *responseDevice) int {
	t.Helper()
	list, err := d.srv.db.Response().ListResponseActions(d.id, 50)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, a := range list {
		if a.Kind == db.ResponseIsolate {
			n++
		}
	}
	return n
}

// Automatic isolation is off until switched on: nothing is sent, the log
// and the audit entry say why.
func TestAutomaticIsolationIsOffByDefault(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	mayIsolate(d.srv)
	audited := recordAudit(d.srv)
	if res := autoIsolate(d, "rule:7", false); res.Outcome != db.ResponseAutoRefused || !strings.Contains(res.Reason, "switched off") {
		t.Fatalf("with no fence: %+v", res)
	}
	d.srv.SetResponseFence(func() ResponseFence { return ResponseFence{} })
	if res := autoIsolate(d, "rule:7", false); res.Outcome != db.ResponseAutoRefused {
		t.Fatalf("with the fence's defaults: %+v", res)
	}
	if n := openIsolations(t, d); n != 0 {
		t.Fatalf("%d isolations sent while automatic isolation is off", n)
	}
	entries := audited.of("device_response_requested")
	if len(entries) != 2 || !strings.Contains(entries[0].Details, "automatic=rule:7") || !strings.Contains(entries[0].Details, `alert="alert 42"`) ||
		!strings.Contains(entries[0].Details, "as=alice") || entries[0].Actor != "alice" {
		t.Fatalf("audit %+v", entries)
	}
}

// Switched on, an automatic isolation always carries an end, at most 24
// hours away, and its entry names the alert, the source and the account.
func TestAutomaticIsolationAlwaysEnds(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	mayIsolate(d.srv)
	fenceOn(d.srv, 10, 5)
	audited := recordAudit(d.srv)
	res := d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseIsolate, Account: "alice", Source: "rule:7",
		Alert: "alert 42", UntilHours: 500})
	if res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("isolate: %+v", res)
	}
	st, err := d.srv.db.Response().GetResponseState(d.id)
	if err != nil || st == nil || !st.Isolated || st.IsolatedUntil == "" {
		t.Fatalf("state %+v (%v)", st, err)
	}
	until, err := time.Parse(time.RFC3339Nano, st.IsolatedUntil)
	if err != nil || until.After(time.Now().Add(24*time.Hour+time.Minute)) || until.Before(time.Now().Add(23*time.Hour)) {
		t.Fatalf("until %s, want 24 hours from now at most", st.IsolatedUntil)
	}
	entries := audited.of("device_response_requested")
	if len(entries) != 1 || !strings.Contains(entries[0].Details, "action_id="+res.ActionID) || !strings.Contains(entries[0].Details, "until=") {
		t.Fatalf("audit %+v", entries)
	}
	// Without an end of its own, 4 hours
	d2 := newResponseDevice(t, CapResponseIsolate)
	mayIsolate(d2.srv)
	fenceOn(d2.srv, 10, 5)
	if res := autoIsolate(d2, "rule:7", false); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("isolate: %+v", res)
	}
	st, _ = d2.srv.db.Response().GetResponseState(d2.id)
	until, err = time.Parse(time.RFC3339Nano, st.IsolatedUntil)
	if err != nil || until.Before(time.Now().Add(4*time.Hour-time.Minute)) || until.After(time.Now().Add(4*time.Hour+time.Minute)) {
		t.Fatalf("until %q, want 4 hours from now", st.IsolatedUntil)
	}
}

// The caps: per rule or workflow, and for the installation; the first
// cap hit of the hour raises one alert, and nothing more is isolated.
func TestAutomaticIsolationIsCapped(t *testing.T) {
	for _, c := range []struct {
		name    string
		seed    []string // sources of earlier isolations within the hour
		scope   string
		perHour int
	}{
		{"rule", []string{"rule:7", "rule:7"}, "source", 10},
		{"installation", []string{"rule:1", "workflow:3", "rule:2"}, "installation", 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newResponseDevice(t, CapResponseIsolate)
			mayIsolate(d.srv)
			fenceOn(d.srv, c.perHour, 2)
			var mu sync.Mutex
			var alerts []ResponseCapAlert
			d.srv.SetResponseCapAlert(func(a ResponseCapAlert) { mu.Lock(); alerts = append(alerts, a); mu.Unlock() })
			audited := recordAudit(d.srv)
			for _, src := range c.seed {
				if err := d.srv.db.Response().AddResponseAuto(&db.ResponseAutoEntry{DeviceID: "OTHER", Kind: db.ResponseIsolate,
					Source: src, Outcome: db.ResponseAutoIssued}); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 2; i++ {
				if res := autoIsolate(d, "rule:7", false); res.Outcome != db.ResponseAutoCapped {
					t.Fatalf("isolation %d: %+v", i+1, res)
				}
			}
			if n := openIsolations(t, d); n != 0 {
				t.Fatalf("%d isolations sent over the cap", n)
			}
			if len(alerts) != 1 || alerts[0].Scope != c.scope || alerts[0].Source != "rule:7" || alerts[0].DeviceID != d.id {
				t.Fatalf("cap alerts %+v", alerts)
			}
			if n := len(audited.of("device_response_capped")); n != 2 {
				t.Fatalf("%d cap entries, want 2", n)
			}
			// An older isolation no longer counts
			d2 := newResponseDevice(t, CapResponseIsolate)
			mayIsolate(d2.srv)
			fenceOn(d2.srv, c.perHour, 2)
			for _, src := range c.seed {
				_ = d2.srv.db.Response().AddResponseAuto(&db.ResponseAutoEntry{DeviceID: "OTHER", Kind: db.ResponseIsolate, Source: src,
					Outcome: db.ResponseAutoIssued, CreatedAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano)})
			}
			if res := autoIsolate(d2, "rule:7", false); res.Outcome != db.ResponseAutoIssued {
				t.Fatalf("after the hour: %+v", res)
			}
		})
	}
}

// A protected host is never isolated automatically, and there is no
// override for it.
func TestAutomaticIsolationNeverTakesAProtectedHost(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	peer, _ := d.srv.db.GetPeer(d.id)
	peer.Hostname = "wazuh-01"
	if err := d.srv.db.UpsertPeer(peer); err != nil {
		t.Fatal(err)
	}
	d.srv.SetResponseGuard(fakeGuard{"wazuh-01.example.com": "wazuh_manager"})
	mayIsolate(d.srv)
	fenceOn(d.srv, 10, 5)
	res := autoIsolate(d, "rule:7", false)
	if res.Outcome != db.ResponseAutoRefused || !strings.Contains(res.Reason, "protected host: wazuh_manager") {
		t.Fatalf("isolate a manager's host: %+v", res)
	}
	if n := openIsolations(t, d); n != 0 {
		t.Fatal("a protected host was isolated")
	}
}

// A dry run records what would happen and sends nothing.
func TestDryRunSendsNothing(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate, CapResponseLockScreen)
	mayIsolate(d.srv)
	fenceOn(d.srv, 10, 5)
	audited := recordAudit(d.srv)
	for _, kind := range []string{db.ResponseIsolate, db.ResponseLockScreen} {
		res := d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: kind, Account: "alice", Source: "workflow:3", DryRun: true})
		if res.Outcome != db.ResponseAutoDryRun {
			t.Fatalf("%s: %+v", kind, res)
		}
	}
	if list, _ := d.srv.db.Response().ListResponseActions(d.id, 50); len(list) != 0 {
		t.Fatalf("a dry run sent %d actions", len(list))
	}
	if n := len(audited.of("device_response_dry_run")); n != 2 {
		t.Fatalf("%d dry-run entries, want 2", n)
	}
	logged, _ := d.srv.db.Response().ListResponseAuto("workflow:3", db.ResponseAutoDryRun, 10)
	if len(logged) != 2 {
		t.Fatalf("log %+v", logged)
	}
	// dry runs don't count towards the cap
	fenceOn(d.srv, 1, 1)
	if res := autoIsolate(d, "workflow:3", false); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("after two dry runs: %+v", res)
	}
}

// The permission is the account's at each run: bob may not isolate, and
// alice loses the right before the next run.
func TestAutomaticActionNeedsThePermissionAtEachRun(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate, CapResponseLockScreen)
	fenceOn(d.srv, 10, 5)
	mayIsolate(d.srv)
	res := d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseIsolate, Account: "bob", Source: "rule:7"})
	if res.Outcome != db.ResponseAutoRefused || !strings.Contains(res.Reason, "bob may not take this action (device.isolate)") {
		t.Fatalf("bob isolates: %+v", res)
	}
	d.srv.SetFleetPermission(func(context.Context, string, string, string) (bool, error) { return false, nil })
	res = d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseLockScreen, Account: "alice", Source: "rule:7"})
	if res.Outcome != db.ResponseAutoRefused || !strings.Contains(res.Reason, "alice may not take this action (device.respond)") {
		t.Fatalf("alice after losing the right: %+v", res)
	}
	if list, _ := d.srv.db.Response().ListResponseActions(d.id, 50); len(list) != 0 {
		t.Fatalf("%d actions sent without the permission", len(list))
	}
}

// A device that can't take the action is skipped, not failed.
func TestAutomaticActionSkipsADeviceWithoutTheCapability(t *testing.T) {
	d := newResponseDevice(t)
	mayIsolate(d.srv)
	fenceOn(d.srv, 10, 5)
	res := d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseLockScreen, Account: "alice", Source: "workflow:3"})
	if res.Outcome != db.ResponseAutoSkipped || res.Reason != "capability missing: "+CapResponseLockScreen {
		t.Fatalf("%+v", res)
	}
	// An isolation is skipped for the device before the fence is asked
	d.srv.SetResponseFence(nil)
	res = d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseIsolate, Account: "alice", Source: "workflow:3"})
	if res.Outcome != db.ResponseAutoSkipped || res.Reason != "capability missing: "+CapResponseIsolate {
		t.Fatalf("isolate: %+v", res)
	}
}

// A workflow's isolate step: saved only by an account that may isolate,
// run on the alert's device through the fence, and its run says what
// happened per device.
func TestWorkflowIsolateStep(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	mayIsolate(d.srv)
	nodes := `[{"id":"t1","type":"trigger_event","config":{"min_severity":"warning"}},
		{"id":"s1","type":"action_isolate","label":"Cut off","config":{"until_hours":"2"}}]`
	conns := `[{"from":"t1","to":"s1"}]`
	as := func(account string) Identity {
		return Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: account}
	}
	status, out := callAs(t, d.srv, as("bob"), http.MethodPost, "/api/fleet/workflows", `{"name":"Contain","nodes":`+nodes+`,"connections":`+conns+`}`)
	if status != http.StatusForbidden || !strings.Contains(out, "device.isolate") {
		t.Fatalf("save by bob: %d %s", status, out)
	}
	if status, out := callAs(t, d.srv, as("alice"), http.MethodPost, "/api/fleet/workflows",
		`{"name":"Contain","nodes":`+strings.Replace(nodes, `"2"`, `"48"`, 1)+`,"connections":`+conns+`}`); status != http.StatusBadRequest {
		t.Fatalf("an isolation of 48 hours: %d %s", status, out)
	}
	status, out = callAs(t, d.srv, as("alice"), http.MethodPost, "/api/fleet/workflows", `{"name":"Contain","nodes":`+nodes+`,"connections":`+conns+`}`)
	if status != http.StatusCreated {
		t.Fatalf("save by alice: %d %s", status, out)
	}
	var saved struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal([]byte(out), &saved)

	ev := WorkflowEvent{ID: "evt_1", Severity: "critical", DeviceID: d.id}
	if _, err := d.srv.StartEventWorkflows(ev); err != nil {
		t.Fatal(err)
	}
	runs, _ := d.srv.db.Fleet().ListFleetWorkflowRuns(saved.ID, 5)
	if len(runs) != 1 || !strings.Contains(runs[0].Output, "refused on "+d.id+": automatic isolation is switched off") {
		t.Fatalf("run with the fence off: %+v", runs)
	}
	fenceOn(d.srv, 10, 5)
	ev.ID = "evt_2"
	if _, err := d.srv.StartEventWorkflows(ev); err != nil {
		t.Fatal(err)
	}
	runs, _ = d.srv.db.Fleet().ListFleetWorkflowRuns(saved.ID, 5)
	if !strings.Contains(runs[0].Output, "Cut off: sent to 1 device ("+d.id+")") || strings.Contains(runs[0].Output, "Nothing to run") {
		t.Fatalf("run with the fence on: %s", runs[0].Output)
	}
	logged, _ := d.srv.db.Response().ListResponseAuto("workflow:"+strconv.FormatInt(saved.ID, 10), db.ResponseAutoIssued, 5)
	if len(logged) != 1 || logged[0].Account != "alice" || !strings.Contains(logged[0].Alert, d.id) {
		t.Fatalf("log %+v", logged)
	}
	st, _ := d.srv.db.Response().GetResponseState(d.id)
	until, _ := time.Parse(time.RFC3339Nano, st.IsolatedUntil)
	if st == nil || !st.Isolated || until.After(time.Now().Add(2*time.Hour+time.Minute)) {
		t.Fatalf("state %+v", st)
	}
}

// An automatic action runs within the device scope of its account, and a
// run whose account is gone or disabled says so.
func TestAutomaticActionStaysInTheAccountsScope(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	mayIsolate(d.srv)
	var asked []string
	d.srv.SetFleetScope(fakeFleetScope(&asked))
	for account, want := range map[string]string{
		"alice":   `outside the device scope of "alice"`,
		"dave":    `the account "dave" it runs for is disabled`,
		"mallory": `the account "mallory" it runs for no longer exists`,
	} {
		res := d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseLockScreen, Account: account, Source: "rule:7"})
		if res.Outcome != db.ResponseAutoRefused || res.Reason != want {
			t.Fatalf("%s: %+v, want %q", account, res, want)
		}
	}
	if list, _ := d.srv.db.Response().ListResponseActions(d.id, 50); len(list) != 0 {
		t.Fatalf("%d actions sent outside the scope", len(list))
	}
	logged, _ := d.srv.db.Response().ListResponseAuto("rule:7", db.ResponseAutoRefused, 10)
	if len(logged) != 3 {
		t.Fatalf("log %+v", logged)
	}
	// bob sees every device (and may message)
	if res := d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseLockScreen, Account: "bob", Source: "rule:7"}); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("bob: %+v", res)
	}
}

// Lock, block, end sessions and message count under the actions' caps,
// per rule or workflow and for the installation; isolations don't count
// there.
func TestAutomaticActionsAreCapped(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	mayIsolate(d.srv)
	d.srv.SetResponseFence(func() ResponseFence {
		return ResponseFence{ActionsPerHour: 3, ActionsPerOrgHour: 3, ActionsPerSourceHour: 2}
	})
	var alerts []ResponseCapAlert
	d.srv.SetResponseCapAlert(func(a ResponseCapAlert) { alerts = append(alerts, a) })
	store := d.srv.db.Response()
	for _, e := range []*db.ResponseAutoEntry{
		{DeviceID: "OTHER", Kind: db.ResponseIsolate, Source: "rule:7", Outcome: db.ResponseAutoIssued},
		{DeviceID: "OTHER", Kind: db.ResponseIsolate, Source: "rule:7", Outcome: db.ResponseAutoIssued},
		{DeviceID: "OTHER", Kind: db.ResponseMessage, Source: "rule:7", Outcome: db.ResponseAutoIssued},
	} {
		if err := store.AddResponseAuto(e); err != nil {
			t.Fatal(err)
		}
	}
	lock := func(source string) AutoResult {
		return d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseLockScreen, Account: "alice", Source: source,
			SourceName: "Brute force"})
	}
	if res := lock("rule:7"); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("second action of rule 7: %+v", res)
	}
	if res := lock("rule:7"); res.Outcome != db.ResponseAutoCapped || !strings.Contains(res.Reason, "took 2 actions within the hour") {
		t.Fatalf("third action of rule 7: %+v", res)
	}
	if res := lock("workflow:3"); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("first action of workflow 3: %+v", res)
	}
	if res := lock("workflow:4"); res.Outcome != db.ResponseAutoCapped || !strings.Contains(res.Reason, "the installation's cap") {
		t.Fatalf("fourth action of the installation: %+v", res)
	}
	if len(alerts) != 2 || alerts[0].Group != "actions" || alerts[0].Scope != "source" || alerts[1].Scope != "installation" {
		t.Fatalf("cap alerts %+v", alerts)
	}
}

// The caps count per organization, devices in none together, below the one
// of the installation: one organization at its cap leaves the others theirs.
func TestAutomaticCapsCountPerOrganization(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	mayIsolate(d.srv)
	d.srv.SetResponseFence(func() ResponseFence {
		return ResponseFence{AutoIsolate: true, PerHour: 6, PerOrgHour: 2, PerSourceHour: 2}
	})
	for _, id := range []string{"acme", "globex"} {
		if err := d.srv.db.CreateOrganization(&db.Organization{ID: id, Name: id, Slug: id, Settings: "{}", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "globex", DeviceID: d.id}); err != nil {
		t.Fatal(err)
	}
	var alerts []ResponseCapAlert
	d.srv.SetResponseCapAlert(func(a ResponseCapAlert) { alerts = append(alerts, a) })
	isolated := func(org, source string) {
		t.Helper()
		if err := d.srv.db.Response().AddResponseAuto(&db.ResponseAutoEntry{DeviceID: "OTHER", OrgID: org, Kind: db.ResponseIsolate,
			Source: source, Outcome: db.ResponseAutoIssued}); err != nil {
			t.Fatal(err)
		}
	}
	isolated("acme", "rule:1")
	isolated("acme", "rule:2")
	isolated("", "rule:3")
	if res := autoIsolate(d, "rule:7", false); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("the first of globex: %+v", res)
	}
	isolated("globex", "rule:8")
	if res := autoIsolate(d, "rule:7", false); res.Outcome != db.ResponseAutoCapped || !strings.Contains(res.Reason, "isolated 2 devices of the organization") {
		t.Fatalf("over globex's cap: %+v", res)
	}
	isolated("", "rule:4")
	if res := autoIsolate(d, "rule:9", false); res.Outcome != db.ResponseAutoCapped || !strings.Contains(res.Reason, "the installation's cap") {
		t.Fatalf("over the installation's cap: %+v", res)
	}
	if len(alerts) != 2 || alerts[0].Scope != "organization" || alerts[0].Limit != 2 || alerts[1].Scope != "installation" || alerts[1].Limit != 6 {
		t.Fatalf("cap alerts %+v", alerts)
	}
}

// A rule's cap counts per organization too: a rule for the whole server at
// its cap for one organization goes on for the others. An action counts for
// the organization of the rule's connection, else for the device's.
func TestARulesCapCountsPerOrganization(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	mayIsolate(d.srv)
	d.srv.SetResponseFence(func() ResponseFence {
		return ResponseFence{AutoIsolate: true, PerHour: 50, PerOrgHour: 10, PerSourceHour: 2}
	})
	for _, id := range []string{"acme", "globex"} {
		if err := d.srv.db.CreateOrganization(&db.Organization{ID: id, Name: id, Slug: id, Settings: "{}", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
			t.Fatal(err)
		}
		if err := d.srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: id, DeviceID: d.id}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := d.srv.db.Response().AddResponseAuto(&db.ResponseAutoEntry{DeviceID: "OTHER", OrgID: "acme", Kind: db.ResponseIsolate,
			Source: "rule:7", Outcome: db.ResponseAutoIssued}); err != nil {
			t.Fatal(err)
		}
	}
	run := func(org string) AutoResult {
		return d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseIsolate, Account: "alice", Source: "rule:7", OrgID: org})
	}
	if res := run("globex"); res.Outcome != db.ResponseAutoIssued {
		t.Errorf("for globex: %+v, want it issued", res)
	}
	for _, org := range []string{"acme", ""} {
		if res := run(org); res.Outcome != db.ResponseAutoCapped {
			t.Errorf("for %q: %+v, want acme's cap of the rule", org, res)
		}
	}
}

// The caps' defaults: 10 isolations an hour per organization and 50 for the
// installation. A cap that was saved for the installation alone holds per
// organization, and none is above the one over it.
func TestFenceCaps(t *testing.T) {
	for in, want := range map[[3]int][3]int{
		{0, 0, 0}: {50, 10, 5}, {10, 0, 5}: {50, 10, 5}, {3, 0, 5}: {15, 3, 3}, {400, 0, 5}: {1000, 400, 5},
		{20, 30, 40}: {20, 20, 20}, {0, 7, 2}: {35, 7, 2}, {5000, 5000, 5000}: {1000, 1000, 1000},
	} {
		all, org, own := FenceCaps(in[0], in[1], in[2], FencePerOrgHourDefault, FencePerSourceHourDefault)
		if got := [3]int{all, org, own}; got != want {
			t.Errorf("%v: %v, want %v", in, got, want)
		}
	}
}

// A cap holds when many alerts arrive at once: the entries are claimed
// in the database before they are counted.
func TestAutomaticCapHoldsUnderParallelRuns(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	mayIsolate(d.srv)
	d.srv.SetResponseFence(func() ResponseFence { return ResponseFence{ActionsPerHour: 50, ActionsPerSourceHour: 3} })
	var wg sync.WaitGroup
	var mu sync.Mutex
	outcomes := map[string]int{}
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseLockScreen, Account: "alice", Source: "rule:7"})
			mu.Lock()
			outcomes[res.Outcome]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if outcomes[db.ResponseAutoIssued] != 3 || outcomes[db.ResponseAutoCapped] != 9 {
		t.Fatalf("outcomes %v, want 3 issued and 9 capped", outcomes)
	}
}

// An automatic block ends: 4 hours unless said, at most 24, and the
// server lifts it then, unless a person changed the block since.
func TestAutomaticBlockEnds(t *testing.T) {
	d := newResponseDevice(t, CapResponseBlockSessions)
	mayIsolate(d.srv)
	res := d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseBlockSessions, Account: "alice", Source: "rule:7"})
	if res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("block: %+v", res)
	}
	logged, _ := d.srv.db.Response().ListResponseAuto("rule:7", db.ResponseAutoIssued, 10)
	if len(logged) != 1 {
		t.Fatalf("log %+v", logged)
	}
	until, err := time.Parse(time.RFC3339, logged[0].Until)
	if err != nil || until.Before(time.Now().Add(4*time.Hour-time.Minute)) || until.After(time.Now().Add(4*time.Hour+time.Minute)) {
		t.Fatalf("until %q, want 4 hours from now", logged[0].Until)
	}
	d.srv.sweepResponse(time.Now().Add(3 * time.Hour))
	if st, _ := d.srv.db.Response().GetResponseState(d.id); st == nil || !st.Blocked {
		t.Fatalf("lifted before its end: %+v", st)
	}
	d.srv.sweepResponse(time.Now().Add(4*time.Hour + time.Minute))
	if st, _ := d.srv.db.Response().GetResponseState(d.id); st == nil || st.Blocked {
		t.Fatalf("not lifted at its end: %+v", st)
	}
	if left, _ := d.srv.db.Response().ListResponseAuto("rule:7", db.ResponseAutoLifted, 10); len(left) != 1 {
		t.Fatalf("lifted entries %+v", left)
	}

	// A block a person set since stays
	d2 := newResponseDevice(t, CapResponseBlockSessions)
	mayIsolate(d2.srv)
	res = d2.srv.RunAutoResponse(AutoResponse{DeviceID: d2.id, Kind: db.ResponseBlockSessions, Account: "alice", Source: "rule:7",
		UntilHours: 99})
	if res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("block: %+v", res)
	}
	if _, err := d2.srv.IssueResponse(ResponseRequest{DeviceID: d2.id, Kind: db.ResponseAllowSessions, By: "carol"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d2.srv.IssueResponse(ResponseRequest{DeviceID: d2.id, Kind: db.ResponseBlockSessions, By: "carol"}); err != nil {
		t.Fatal(err)
	}
	d2.srv.sweepResponse(time.Now().Add(25 * time.Hour))
	if st, _ := d2.srv.db.Response().GetResponseState(d2.id); st == nil || !st.Blocked || st.BlockedBy != "carol" {
		t.Fatalf("a person's block was lifted: %+v", st)
	}
}

// An automatic release only ends an isolation the same rule or workflow
// set, never one a person or another rule set.
func TestAutomaticReleaseOnlyUndoesItsOwnIsolation(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	mayIsolate(d.srv)
	fenceOn(d.srv, 10, 5)
	release := func(source string) AutoResult {
		return d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseRelease, Account: "alice", Source: source})
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate, By: "carol",
		Until: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if res := release("rule:7"); res.Outcome != db.ResponseAutoSkipped || !strings.Contains(res.Reason, "not set by this rule") {
		t.Fatalf("release of a person's isolation: %+v", res)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseRelease, By: "carol"}); err != nil {
		t.Fatal(err)
	}
	if res := autoIsolate(d, "rule:7", false); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("isolate: %+v", res)
	}
	if res := release("workflow:3"); res.Outcome != db.ResponseAutoSkipped {
		t.Fatalf("release by another workflow: %+v", res)
	}
	if res := release("rule:7"); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("release by the same rule: %+v", res)
	}
}

// A dry run of an isolation works while automatic isolation is off.
func TestIsolationDryRunWhileTheFenceIsOff(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	mayIsolate(d.srv)
	if res := autoIsolate(d, "rule:7", true); res.Outcome != db.ResponseAutoDryRun {
		t.Fatalf("dry run with the fence off: %+v", res)
	}
}

// A workflow's block step carries its end like an isolation: the run
// says it, and the log holds it for the server to lift the block then.
func TestWorkflowBlockStepEnds(t *testing.T) {
	d := newResponseDevice(t, CapResponseBlockSessions)
	mayIsolate(d.srv)
	nodes := `[{"id":"t1","type":"trigger_event","config":{"min_severity":"warning"}},
		{"id":"s1","type":"action_block_sessions","label":"Block","config":{"until_hours":"2"}}]`
	as := Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "alice"}
	status, out := callAs(t, d.srv, as, http.MethodPost, "/api/fleet/workflows", `{"name":"Block","nodes":`+nodes+`,"connections":[{"from":"t1","to":"s1"}]}`)
	if status != http.StatusCreated {
		t.Fatalf("save: %d %s", status, out)
	}
	if _, err := d.srv.StartEventWorkflows(WorkflowEvent{ID: "evt_1", Severity: "critical", DeviceID: d.id}); err != nil {
		t.Fatal(err)
	}
	logged, _ := d.srv.db.Response().ListResponseAuto("", db.ResponseAutoIssued, 5)
	if len(logged) != 1 {
		t.Fatalf("log %+v", logged)
	}
	until, err := time.Parse(time.RFC3339, logged[0].Until)
	if err != nil || until.After(time.Now().Add(2*time.Hour+time.Minute)) || until.Before(time.Now().Add(2*time.Hour-time.Minute)) {
		t.Fatalf("until %q, want 2 hours from now", logged[0].Until)
	}
}

// A token runs only the response steps its own list allows, on every way
// to start a run, as on save (W78, W95): its account may take them all.
// The draft and a saved workflow are refused before they start; a
// chained workflow's steps are refused as they run; whoever renames a
// workflow becomes its account, so a rename needs the steps' permissions
// too; a dry run sends nothing and stays open.
func TestATokenRunsOnlyTheStepsItMayTake(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen, CapResponseIsolate)
	d.srv.SetFleetPermission(func(_ context.Context, account, token, perm string) (bool, error) {
		if token == "tok_narrow" && (perm == auth.PermDeviceIsolate || perm == auth.PermDeviceRespond) {
			return false, nil
		}
		return account == "alice", nil
	})
	fenceOn(d.srv, 10, 5)
	narrow := Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "alice", Token: "tok_narrow"}
	session := Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "alice"}
	nodes := `[{"id":"t1","type":"trigger_manual","config":{"targets":"` + d.id + `"}},
		{"id":"s1","type":"action_lock","label":"Lock","config":{"devices":"` + d.id + `"}},
		{"id":"s2","type":"action_isolate","label":"Cut","config":{"devices":"` + d.id + `","until_hours":"2"}}]`
	conns := `[{"from":"t1","to":"s1"},{"from":"s1","to":"s2"}]`
	wf := `{"name":"W","nodes":` + nodes + `,"connections":` + conns + `}`
	issued := func() int {
		t.Helper()
		logged, _ := d.srv.db.Response().ListResponseAuto("", db.ResponseAutoIssued, 50)
		return len(logged)
	}
	if st, out := callAs(t, d.srv, narrow, http.MethodPost, "/api/fleet/workflows", wf); st != http.StatusForbidden {
		t.Fatalf("save with the narrow token: %d %s", st, out)
	}
	// The probe's case: the same steps as a draft
	st, out := callAs(t, d.srv, narrow, http.MethodPost, "/api/fleet/workflows/draft/execute", `{"dry_run":false,"name":"W","nodes":`+nodes+`,"connections":`+conns+`}`)
	if st != http.StatusForbidden || !strings.Contains(out, "step_permission") || !strings.Contains(out, "can run a workflow") || issued() != 0 {
		t.Fatalf("the draft with the narrow token: %d %s, %d issued", st, out, issued())
	}
	if st, out := callAs(t, d.srv, narrow, http.MethodPost, "/api/fleet/workflows/draft/execute", `{"dry_run":true,"name":"W","nodes":`+nodes+`,"connections":`+conns+`}`); st != http.StatusOK || issued() != 0 {
		t.Fatalf("a dry run with the narrow token: %d %s", st, out)
	}
	// A workflow the account saved, run with the token
	st, out = callAs(t, d.srv, session, http.MethodPost, "/api/fleet/workflows", wf)
	if st != http.StatusCreated {
		t.Fatalf("save by alice: %d %s", st, out)
	}
	var saved struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal([]byte(out), &saved)
	id := strconv.FormatInt(saved.ID, 10)
	if st, out := callAs(t, d.srv, narrow, http.MethodPost, "/api/fleet/workflows/"+id+"/execute", `{"dry_run":false}`); st != http.StatusForbidden || issued() != 0 {
		t.Fatalf("the saved workflow with the narrow token: %d %s, %d issued", st, out, issued())
	}
	// A rename makes the editor its account: the token may not
	if st, out := callAs(t, d.srv, narrow, http.MethodPut, "/api/fleet/workflows/"+id, `{"name":"Renamed"}`); st != http.StatusForbidden {
		t.Fatalf("a rename with the narrow token: %d %s", st, out)
	}
	// A workflow that only chains the saved one: its steps are refused as
	// they run
	parent := `{"dry_run":false,"name":"P","nodes":[{"id":"t1","type":"trigger_manual","config":{"targets":"` + d.id + `"}},
		{"id":"c1","type":"result_chain","config":{"workflow_id":"` + id + `"}}],"connections":[{"from":"t1","to":"c1"}]}`
	st, out = callAs(t, d.srv, narrow, http.MethodPost, "/api/fleet/workflows/draft/execute", parent)
	if issued() != 0 {
		t.Fatalf("the chained steps ran with the narrow token: %d %s", st, out)
	}
	refused, _ := d.srv.db.Response().ListResponseAuto("", db.ResponseAutoRefused, 50)
	if len(refused) != 2 || !strings.Contains(refused[0].Reason, "may not take this action") {
		t.Fatalf("the chained run %d %s; refused %+v", st, out, refused)
	}
	// The account's own session runs them
	if st, out := callAs(t, d.srv, session, http.MethodPost, "/api/fleet/workflows/"+id+"/execute", `{"dry_run":false}`); st != http.StatusOK || issued() != 2 {
		t.Fatalf("the saved workflow in alice's session: %d %s, %d issued", st, out, issued())
	}
}

// A workflow's step "Wazuh active response" goes through the gate of
// automatic isolation: saved only by an account that may isolate and only
// with a command that leaves nothing to end (Wazuh doesn't end what
// NeoDesk sends), run only while automatic isolation is on, counted with
// the isolations under the fence's caps, never on a protected host,
// refused once the account lost the permission, skipped for a device
// without a linked agent; a dry run calls nothing, also with the fence off.
func TestWorkflowWazuhActiveResponseStep(t *testing.T) {
	d := newResponseDevice(t)
	mayIsolate(d.srv)
	type call struct {
		device, command string
	}
	var calls []call
	skip := false
	d.srv.SetWazuhActiveResponse(func(_ context.Context, device, command string, fields map[string]string) (bool, error) {
		if skip {
			return true, errors.New("not_linked")
		}
		calls = append(calls, call{device, command})
		return false, nil
	})
	step := func(command, dry string) string {
		return `[{"id":"t1","type":"trigger_event","config":{"min_severity":"info","per_hour":"20"}},
			{"id":"s1","type":"action_wazuh_ar","label":"Restart","config":{"command":"` + command + `","dry_run":"` + dry + `"}}]`
	}
	conns := `[{"from":"t1","to":"s1"}]`
	as := func(account string) Identity {
		return Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: account}
	}
	save := func(account, nodes string) (int, string) {
		return callAs(t, d.srv, as(account), http.MethodPost, "/api/fleet/workflows", `{"name":"W","nodes":`+nodes+`,"connections":`+conns+`}`)
	}
	if status, out := save("bob", step("restart-wazuh", "false")); status != http.StatusForbidden {
		t.Fatalf("save by bob: %d %s", status, out)
	}
	if status, out := save("alice", step("firewall-drop", "false")); status != http.StatusBadRequest || !strings.Contains(out, "Wazuh doesn't end firewall-drop") {
		t.Fatalf("a command that doesn't end: %d %s", status, out)
	}
	// restart-wazuh reads no address: one in the step would be refused
	// at every run, so the save refuses it
	withAddress := strings.Replace(step("restart-wazuh", "false"), `"command":"restart-wazuh"`, `"command":"restart-wazuh","srcip":"192.0.2.7"`, 1)
	if status, out := save("alice", withAddress); status != http.StatusBadRequest || !strings.Contains(out, "reads no address") {
		t.Fatalf("a step with an address restart-wazuh doesn't read: %d %s", status, out)
	}
	// The run refuses a command that doesn't end by itself even when the
	// save and the plan were passed by
	if res := d.srv.RunAutoWazuhAR(AutoResponse{DeviceID: d.id, Account: "alice", Source: "workflow:9"}, "firewall-drop",
		map[string]string{"srcip": "192.0.2.7"}); res.Outcome != db.ResponseAutoRefused || !strings.Contains(res.Reason, "doesn't end firewall-drop") {
		t.Fatalf("firewall-drop run by itself: %+v", res)
	}
	status, out := save("alice", step("restart-wazuh", "false"))
	if status != http.StatusCreated {
		t.Fatalf("save by alice: %d %s", status, out)
	}
	event := 0
	run := func() {
		t.Helper()
		event++
		if _, err := d.srv.StartEventWorkflows(WorkflowEvent{ID: "e" + strconv.Itoa(event), Severity: "critical", DeviceID: d.id}); err != nil {
			t.Fatal(err)
		}
	}
	last := func() *db.ResponseAutoEntry {
		t.Helper()
		logged, _ := d.srv.db.Response().ListResponseAuto("", "", 1)
		if len(logged) != 1 {
			t.Fatal("nothing logged")
		}
		return logged[0]
	}
	// Automatic isolation is off
	run()
	if e := last(); len(calls) != 0 || e.Outcome != db.ResponseAutoRefused || !strings.Contains(e.Reason, "switched off") {
		t.Fatalf("with the fence off: %+v, calls %+v", e, calls)
	}
	fenceOn(d.srv, 10, 2)
	audited := recordAudit(d.srv)
	run()
	if len(calls) != 1 || calls[0].device != d.id || calls[0].command != "restart-wazuh" || last().Outcome != db.ResponseAutoIssued {
		t.Fatalf("calls %+v, last %+v", calls, last())
	}
	if e := audited.of("wazuh_active_response_requested"); len(e) != 1 || !strings.Contains(e[0].Details, "status=issued") || e[0].Actor != "alice" {
		t.Fatalf("audit %+v", e)
	}
	// An isolation of the same workflow counts under the same caps
	if err := d.srv.db.Response().AddResponseAuto(&db.ResponseAutoEntry{DeviceID: "OTHER", Kind: db.ResponseIsolate,
		Source: last().Source, Outcome: db.ResponseAutoIssued}); err != nil {
		t.Fatal(err)
	}
	run()
	if e := last(); len(calls) != 1 || e.Outcome != db.ResponseAutoCapped {
		t.Fatalf("over the cap: %+v, calls %+v", e, calls)
	}
	fenceOn(d.srv, 10, 5)
	// alice loses device.isolate: refused at the next run
	d.srv.SetFleetPermission(func(_ context.Context, account, _, perm string) (bool, error) {
		return account == "alice" && perm == auth.PermDeviceRespond, nil
	})
	run()
	if e := last(); len(calls) != 1 || e.Outcome != db.ResponseAutoRefused {
		t.Fatalf("without device.isolate: %+v", e)
	}
	mayIsolate(d.srv)
	skip = true
	run()
	if e := last(); e.Outcome != db.ResponseAutoSkipped {
		t.Fatalf("no linked agent: %+v", e)
	}
	skip = false
	// Never on a protected host
	peer, _ := d.srv.db.GetPeer(d.id)
	peer.Hostname = "wazuh-01"
	if err := d.srv.db.UpsertPeer(peer); err != nil {
		t.Fatal(err)
	}
	d.srv.SetResponseGuard(fakeGuard{"wazuh-01.example.com": "wazuh_manager"})
	run()
	if e := last(); len(calls) != 1 || e.Outcome != db.ResponseAutoRefused || !strings.Contains(e.Reason, "protected host: wazuh_manager") {
		t.Fatalf("a protected host: %+v", e)
	}
	d.srv.SetResponseGuard(nil)
	// A dry run calls nothing, also with the fence off
	d.srv.SetResponseFence(nil)
	wf := &db.FleetWorkflow{Name: "Dry", Nodes: step("restart-wazuh", "true"), Connections: conns, CreatedBy: "alice"}
	if err := d.srv.db.Fleet().CreateFleetWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	run()
	if len(calls) != 1 {
		t.Fatalf("a dry run called the Wazuh service: %+v", calls)
	}
	if dry, _ := d.srv.db.Response().ListResponseAuto("workflow:"+strconv.FormatInt(wf.ID, 10), db.ResponseAutoDryRun, 10); len(dry) != 1 {
		t.Fatalf("dry runs %+v", dry)
	}
}

// A "Wazuh alert" rule of an organization's connection acts only on that
// organization's devices (W102), decided by the device's organizations
// when the action is taken: a device of another organization is skipped
// and logged, one of the connection's organization gets the action, and
// a rule of the server's connection (no organization) acts on any device.
func TestARuleOfAnOrganizationsConnectionActsOnlyOnItsDevices(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	mayIsolate(d.srv)
	var asked []string
	d.srv.SetFleetScope(fakeFleetScope(&asked))
	for _, id := range []string{"acme", "globex"} {
		if err := d.srv.db.CreateOrganization(&db.Organization{ID: id, Name: id, Slug: id, Settings: "{}", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "acme", DeviceID: d.id}); err != nil {
		t.Fatal(err)
	}
	run := func(org string) AutoResult {
		return d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseLockScreen, Account: "bob", Source: "rule:9", OrgID: org})
	}
	if res := run("globex"); res.Outcome != db.ResponseAutoSkipped || res.Reason != "the device is not in the organization of the rule's connection" {
		t.Fatalf("Globex's rule on Acme's device: %+v", res)
	}
	if list, _ := d.srv.db.Response().ListResponseActions(d.id, 50); len(list) != 0 {
		t.Fatalf("%d actions sent by another organization's rule", len(list))
	}
	if res := run("acme"); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("Acme's rule on Acme's device: %+v", res)
	}
	if res := run(""); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("the server connection's rule: %+v", res)
	}
}
