package api

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// saveEventWorkflow saves a workflow whose trigger (its type and config
// as JSON members) starts a script on the alert's device.
func saveEventWorkflow(t *testing.T, srv *Server, org, trigger string) int64 {
	t.Helper()
	wf := &db.FleetWorkflow{OrgID: org, Name: "Collect logs", CreatedBy: "alice",
		Nodes: `[{"id":"t1",` + trigger + `},
			{"id":"a1","type":"action_script","label":"Collect","config":{"script":"collect-logs"}}]`,
		Connections: `[{"from":"t1","to":"a1"}]`}
	if err := srv.db.Fleet().CreateFleetWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	return wf.ID
}

func scriptsOn(t *testing.T, database db.Database, device string) int {
	t.Helper()
	n := 0
	for _, c := range commandsNamed(t, database, device, fleetRunCommand) {
		if strings.Contains(c.Args, "collect-logs") {
			n++
		}
	}
	return n
}

// A raised alert starts exactly one run, on the device it is about and
// not on the trigger's device list, however often it is handed in.
func TestAlertStartsOneRunForItsDevice(t *testing.T) {
	srv, database := fleetServer(t)
	id := saveEventWorkflow(t, srv, "", `"type":"trigger_event","config":{"rule_id":"7","targets":"PEERBBB2"}`)
	ev := WorkflowEvent{ID: "evt_1", RuleID: "7", RuleName: "Disk almost full", Severity: "warning", Kind: "disk_usage",
		DeviceID: "PEERAAA1", OrgID: "org-a"}
	for i := 0; i < 3; i++ {
		res, err := srv.StartEventWorkflows(ev)
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{true: 1, false: 0}[i == 0]; res.Started != want {
			t.Fatalf("hand-in %d started %d runs", i+1, res.Started)
		}
	}
	if n := scriptsOn(t, database, "PEERAAA1"); n != 1 {
		t.Fatalf("the alert's device got %d tasks, want 1", n)
	}
	if n := scriptsOn(t, database, "PEERBBB2"); n != 0 {
		t.Fatalf("the trigger's own device list got %d tasks", n)
	}
	runs, _ := database.Fleet().ListFleetWorkflowRuns(id, 10)
	if len(runs) != 1 || runs[0].Status != "ok" || runs[0].DeviceID != "PEERAAA1" || runs[0].StartedBy != "schedule:alice" ||
		!strings.Contains(runs[0].Output, `started by the alert "Disk almost full" (warning) on PEERAAA1`) {
		t.Fatalf("runs %+v", runs)
	}
	// Another rule's alert starts nothing
	if res, _ := srv.StartEventWorkflows(WorkflowEvent{ID: "evt_2", RuleID: "8", Severity: "critical", DeviceID: "PEERAAA1"}); res.Started != 0 {
		t.Fatal("an alert of another rule started the trigger")
	}
}

// What a workflow's own steps make never starts a trigger: NeoDesk's
// notices about itself are skipped by their kind, and an alert without a
// device (as the Send alert step's events are) has nothing to run on.
func TestWorkflowsOwnEventsStartNoRun(t *testing.T) {
	srv, database := fleetServer(t)
	saveEventWorkflow(t, srv, "", `"type":"trigger_event","config":{"min_severity":"info"}`)
	for _, ev := range []WorkflowEvent{
		{ID: "evt_cap", Kind: "response_cap", Severity: "critical", DeviceID: "PEERAAA1"},
		{ID: "evt_brake", Kind: "wazuh_alert_brake", Severity: "critical", DeviceID: "PEERAAA1"},
		{ID: "evt_nodevice", Kind: "cpu_usage", Severity: "critical"},
	} {
		if res, err := srv.StartEventWorkflows(ev); err != nil || res.Started != 0 || res.Matched != 0 {
			t.Fatalf("%s: %+v %v", ev.ID, res, err)
		}
	}
	if n := scriptsOn(t, database, "PEERAAA1"); n != 0 {
		t.Fatalf("%d tasks from NeoDesk's own notices", n)
	}
	// The same severity from a rule starts it
	if res, _ := srv.StartEventWorkflows(WorkflowEvent{ID: "evt_rule", Kind: "cpu_usage", Severity: "critical", DeviceID: "PEERAAA1"}); res.Started != 1 {
		t.Fatalf("a rule's alert: %+v", res)
	}
}

// A trigger starts at most its runs per device and hour; another device
// has its own count.
func TestEventRunsAreLimitedPerDeviceAndHour(t *testing.T) {
	srv, database := fleetServer(t)
	id := saveEventWorkflow(t, srv, "", `"type":"trigger_event","config":{"min_severity":"warning","per_hour":"2"}`)
	for i := 1; i <= 4; i++ {
		res, err := srv.StartEventWorkflows(WorkflowEvent{ID: "evt_" + strconv.Itoa(i), Severity: "critical", DeviceID: "PEERAAA1"})
		if err != nil {
			t.Fatal(err)
		}
		if limited := i > 2; (res.Limited == 1) != limited || (res.Started == 1) == limited {
			t.Fatalf("alert %d: %+v", i, res)
		}
	}
	if n := scriptsOn(t, database, "PEERAAA1"); n != 2 {
		t.Fatalf("%d runs on PEERAAA1, want the limit of 2", n)
	}
	if res, _ := srv.StartEventWorkflows(WorkflowEvent{ID: "evt_b", Severity: "critical", DeviceID: "PEERBBB2"}); res.Started != 1 {
		t.Fatalf("another device: %+v", res)
	}
	runs, _ := database.Fleet().ListFleetWorkflowRuns(id, 10)
	limited := 0
	for _, r := range runs {
		if r.Status == "limited" {
			limited++
			if !strings.Contains(r.Output, "its limit") {
				t.Fatalf("limited run says %q", r.Output)
			}
		}
	}
	if limited != 2 {
		t.Fatalf("%d limited runs recorded, want 2", limited)
	}
}

// An organization's workflow starts on its own devices' alerts only, and
// "Wazuh alert" takes only alerts raised from Wazuh at its level.
func TestEventTriggersKeepToTheirOrganizationAndSource(t *testing.T) {
	srv, database := fleetServer(t)
	saveEventWorkflow(t, srv, "org-b", `"type":"trigger_event","config":{"min_severity":"info"}`)
	if res, _ := srv.StartEventWorkflows(WorkflowEvent{ID: "evt_a", Severity: "critical", DeviceID: "PEERAAA1", OrgID: "org-a"}); res.Matched != 0 {
		t.Fatalf("org-b's workflow took org-a's alert: %+v", res)
	}
	saveEventWorkflow(t, srv, "", `"type":"trigger_wazuh_alert","config":{"min_level":"10"}`)
	for _, c := range []struct {
		ev   WorkflowEvent
		want int
	}{
		{WorkflowEvent{ID: "w1", Source: "", Severity: "critical", DeviceID: "PEERCCC3"}, 0},
		{WorkflowEvent{ID: "w2", Source: "wazuh", WazuhLevel: 7, Severity: "critical", DeviceID: "PEERCCC3"}, 0},
		{WorkflowEvent{ID: "w3", Source: "wazuh", WazuhLevel: 12, Severity: "critical", DeviceID: "PEERCCC3", OrgID: "org-b"}, 1},
	} {
		before := scriptsOn(t, database, "PEERCCC3")
		if _, err := srv.StartEventWorkflows(c.ev); err != nil {
			t.Fatal(err)
		}
		// w3 also matches org-b's severity trigger: count the Wazuh one by
		// what it adds beyond that
		got := scriptsOn(t, database, "PEERCCC3") - before
		if c.ev.ID == "w3" {
			got--
		}
		if got != c.want {
			t.Fatalf("%s: %d runs of the Wazuh trigger, want %d", c.ev.ID, got, c.want)
		}
	}
}

// A person's run and a schedule don't start an event trigger's branch,
// and a trigger that names neither rule nor severity can't be saved.
func TestEventTriggerWaitsForItsAlert(t *testing.T) {
	srv, database := fleetServer(t)
	id := saveEventWorkflow(t, srv, "", `"type":"trigger_event","config":{"rule_id":"7"}`)
	status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/"+strconv.FormatInt(id, 10)+"/execute", `{"dry_run":false}`)
	if status != http.StatusOK || !strings.Contains(body, "starts when its alert is raised") {
		t.Fatalf("run: %d %s", status, body)
	}
	if n := scriptsOn(t, database, "PEERAAA1") + scriptsOn(t, database, "PEERBBB2"); n != 0 {
		t.Fatalf("a manual run started the event branch on %d devices", n)
	}
	for _, config := range []string{`{"event":"disk_full","targets":"PEERAAA1"}`, `{"min_severity":"loud"}`, `{"rule_id":"7","per_hour":"50"}`} {
		status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows", `{"name":"x","nodes":[{"id":"t1","type":"trigger_event","config":`+config+`}],"connections":[]}`)
		if status != http.StatusBadRequest {
			t.Fatalf("save with %s: %d %s", config, status, body)
		}
	}
}

// The limit across devices: a trigger starts at most per_hour_all runs an
// hour whatever device the alerts are about.
func TestEventRunsAreLimitedAcrossDevices(t *testing.T) {
	srv, _ := fleetServer(t)
	saveEventWorkflow(t, srv, "", `"type":"trigger_event","config":{"min_severity":"info","per_hour_all":"2"}`)
	started := 0
	for i, device := range []string{"PEERAAA1", "PEERBBB2", "PEERCCC3"} {
		res, err := srv.StartEventWorkflows(WorkflowEvent{ID: "evt_" + strconv.Itoa(i), Severity: "critical", DeviceID: device})
		if err != nil {
			t.Fatal(err)
		}
		started += res.Started
		if i == 2 && res.Limited != 1 {
			t.Fatalf("the third device: %+v", res)
		}
	}
	if started != 2 {
		t.Fatalf("%d runs across devices, want the limit of 2", started)
	}
}

// Deliveries at once never pass the limit together: the run is claimed
// first and counted after.
func TestEventRunLimitHoldsUnderParallelDeliveries(t *testing.T) {
	srv, database := fleetServer(t)
	saveEventWorkflow(t, srv, "", `"type":"trigger_event","config":{"min_severity":"info","per_hour":"2"}`)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = srv.StartEventWorkflows(WorkflowEvent{ID: "evt_p" + strconv.Itoa(i), Severity: "critical", DeviceID: "PEERAAA1"})
		}(i)
	}
	wg.Wait()
	if n := scriptsOn(t, database, "PEERAAA1"); n != 2 {
		t.Fatalf("%d runs from 12 deliveries at once, want the limit of 2", n)
	}
}

// The rows of events over a limit are kept a day, then pruned.
func TestLimitedRunsArePruned(t *testing.T) {
	srv, database := fleetServer(t)
	id := saveEventWorkflow(t, srv, "", `"type":"trigger_event","config":{"min_severity":"info","per_hour":"1"}`)
	for i := 0; i < 3; i++ {
		_, _ = srv.StartEventWorkflows(WorkflowEvent{ID: "evt_l" + strconv.Itoa(i), Severity: "critical", DeviceID: "PEERAAA1"})
	}
	count := func() (limited int) {
		runs, _ := database.Fleet().ListFleetWorkflowRuns(id, 50)
		for _, r := range runs {
			if r.Status == "limited" {
				limited++
			}
		}
		return limited
	}
	if n := count(); n != 2 {
		t.Fatalf("%d limited rows, want 2", n)
	}
	srv.fleet.limitedPruned.Store(0)
	srv.SetClock(func() time.Time { return time.Now().Add(25 * time.Hour) })
	_, _ = srv.StartEventWorkflows(WorkflowEvent{ID: "evt_later", Severity: "critical", DeviceID: "PEERBBB2"})
	if n := count(); n != 0 {
		t.Fatalf("%d limited rows a day later, want none", n)
	}
}

// The endpoint rules of the device audit file (117908 to 117917) raise
// NeoDesk alerts since #990, so they start "Wazuh alert" triggers: a
// stream of them, also when an action of the run itself causes the next
// one, starts no more runs than the trigger's limits per device and
// across devices. An alert without a device (the rollout's stop) starts
// nothing.
func TestEndpointRuleAlertsStayWithinTheTriggerLimits(t *testing.T) {
	srv, database := fleetServer(t)
	saveEventWorkflow(t, srv, "", `"type":"trigger_wazuh_alert","config":{"wazuh_rule_ids":"117910","per_hour":"2","per_hour_all":"3"}`)
	ev := func(i int, device string) WorkflowEvent {
		return WorkflowEvent{ID: "e117910_" + strconv.Itoa(i), Source: "wazuh", Kind: "wazuh_alert", WazuhLevel: 12,
			WazuhRuleID: "117910", Severity: "critical", DeviceID: device}
	}
	for i := 0; i < 10; i++ {
		if _, err := srv.StartEventWorkflows(ev(i, "PEERAAA1")); err != nil {
			t.Fatal(err)
		}
	}
	if n := scriptsOn(t, database, "PEERAAA1"); n != 2 {
		t.Fatalf("%d runs from 10 alerts of one device, want its limit of 2", n)
	}
	for i, device := range []string{"PEERBBB2", "PEERCCC3"} {
		_, _ = srv.StartEventWorkflows(ev(20+i, device))
	}
	if n := scriptsOn(t, database, "PEERBBB2") + scriptsOn(t, database, "PEERCCC3"); n != 1 {
		t.Fatalf("%d runs on the other devices, want 1 under the limit of 3 across devices", n)
	}
	saveEventWorkflow(t, srv, "", `"type":"trigger_event","config":{"min_severity":"info"}`)
	res, err := srv.StartEventWorkflows(WorkflowEvent{ID: "rollout-stop", Source: "", Kind: "wazuh_rollout_stopped", Severity: "critical"})
	if err != nil || res.Started != 0 || res.Matched != 0 {
		t.Fatalf("an alert without a device: %+v (%v)", res, err)
	}
}
