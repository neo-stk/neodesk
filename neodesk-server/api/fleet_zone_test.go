package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/serverzone"
)

// auckland makes Pacific/Auckland the server's time zone for the test.
// 11:30 UTC on 14 March 2026 is 00:30 on 15 March there (NZDT, +13).
func auckland(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(loc))
	return loc
}

// A workflow's delayed task says when it starts with the date and time in
// the server's time zone and the zone's short name.
func TestFleetDelayedTaskNamesItsStartInTheServerZone(t *testing.T) {
	srv, _ := fleetServer(t)
	auckland(t)
	srv.now = func() time.Time { return time.Date(2026, 3, 14, 11, 29, 30, 0, time.UTC) }
	status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/draft/execute", `{"dry_run":false,
		"nodes":[{"id":"n1","type":"trigger_manual","config":{"targets":"PEERAAA1"}},
			{"id":"n2","type":"transform_delay","config":{"seconds":"60"}},
			{"id":"n3","type":"action_script","config":{"script":"hostname","shell":"bash"}}],
		"connections":[{"from":"n1","to":"n2"},{"from":"n2","to":"n3"}]}`)
	if status != http.StatusOK {
		t.Fatalf("execute: %d %s", status, body)
	}
	if want := "starts at 15 Mar 2026, 00:30 NZDT."; !strings.Contains(body, want) {
		t.Errorf("output %s\nwant it to say %q", body, want)
	}
}

// A task's schedule runs on the server's time zone: a daily cron at
// midnight runs at 11:00 UTC (midnight in Auckland), and a "once" time
// written without a zone is a time in Auckland.
func TestFleetSchedulesUseTheServerZone(t *testing.T) {
	auckland(t)
	now := time.Date(2026, 3, 14, 10, 30, 0, 0, time.UTC)
	if next, err := fleetNextRun("cron", "0 0 * * *", now); err != nil || next != "2026-03-14T11:00:00Z" {
		t.Errorf("cron at midnight runs next at %q (%v), want 2026-03-14T11:00:00Z", next, err)
	}
	if next, err := fleetNextRun("once", "2026-03-15 00:30", now); err != nil || next != "2026-03-14T11:30:00Z" {
		t.Errorf("once at 2026-03-15 00:30 runs at %q (%v), want 2026-03-14T11:30:00Z", next, err)
	}
}

// A workflow's schedule trigger matches the minute in the server's time
// zone: "30 0 * * *" fires at 11:30 UTC, which is 00:30 in Auckland, and
// not at 00:30 UTC.
func TestFleetScheduledWorkflowsUseTheServerZone(t *testing.T) {
	srv, database := fleetServer(t)
	auckland(t)
	wf := `{"name":"Nightly","nodes":[
		{"id":"n1","type":"trigger_schedule","config":{"targets":"PEERAAA1","cron":"30 0 * * *"}},
		{"id":"n2","type":"action_script","config":{"script":"hostname","shell":"bash"}}
	],"connections":[{"id":"c1","from":"n1","to":"n2"}]}`
	if status, text := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows", wf); status != http.StatusCreated {
		t.Fatalf("save workflow: %d %s", status, text)
	}
	srv.runScheduledWorkflows(time.Date(2026, 3, 14, 0, 30, 0, 0, time.UTC))
	if got := len(commandsNamed(t, database, "PEERAAA1", "fleet.run")); got != 0 {
		t.Fatalf("00:30 UTC (13:30 in Auckland) started %d runs", got)
	}
	srv.runScheduledWorkflows(time.Date(2026, 3, 14, 11, 30, 0, 0, time.UTC))
	if got := len(commandsNamed(t, database, "PEERAAA1", "fleet.run")); got != 1 {
		t.Fatalf("11:30 UTC (00:30 in Auckland) started %d runs, want 1", got)
	}
}

// A time window that is closed says the time it checked, in the server's
// time zone with the zone's short name.
func TestFleetTimeWindowNamesTheTimeItChecked(t *testing.T) {
	srv, _ := fleetServer(t)
	auckland(t)
	srv.now = func() time.Time { return time.Date(2026, 3, 14, 11, 29, 30, 0, time.UTC) }
	status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/draft/execute", `{"dry_run":true,
		"nodes":[{"id":"n1","type":"trigger_manual","config":{"targets":"PEERAAA1"}},
			{"id":"n2","type":"cond_time_window","config":{"start_time":"08:00","end_time":"17:00"}},
			{"id":"n3","type":"action_script","config":{"script":"hostname","shell":"bash"}}],
		"connections":[{"from":"n1","to":"n2"},{"from":"n2","to":"n3"}]}`)
	if status != http.StatusOK {
		t.Fatalf("execute: %d %s", status, body)
	}
	if want := "outside the time window now (15 Mar 2026, 00:29 NZDT)"; !strings.Contains(body, want) {
		t.Errorf("output %s\nwant it to say %q", body, want)
	}
}
