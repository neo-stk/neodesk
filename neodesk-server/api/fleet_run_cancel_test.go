package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// Run now starts a scheduled task once, on its devices, and leaves its
// schedule as it was; while that run is open a second one answers 409.
// Cancel closes the open runs as cancelled: the device that has not
// started skips its command, an answer that comes later is not taken,
// and the task shows as cancelled. Without an open run Cancel answers
// 409 (#381).
func TestFleetTaskRunNowAndCancel(t *testing.T) {
	srv, database := fleetServer(t)
	status, out := createTask(t, srv, map[string]any{"name": "Weekly", "type": "script", "script": "id", "targets": "PEERAAA1, PEERBBB2",
		"schedule_type": "cron", "schedule_value": "0 3 * * 0"})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	id := strconv.FormatInt(int64(out["id"].(float64)), 10)
	taskID := int64(out["id"].(float64))
	before, _ := database.Fleet().GetFleetTask(taskID)

	if status, text := asConsole(t, srv, http.MethodPost, "/api/fleet/tasks/"+id+"/cancel", "{}"); status != http.StatusConflict {
		t.Errorf("cancel before any run: %d %s, want 409", status, text)
	}
	status, text := asConsole(t, srv, http.MethodPost, "/api/fleet/tasks/"+id+"/run", "{}")
	if status != http.StatusOK || decode(t, text)["queued"] != float64(2) {
		t.Fatalf("run now: %d %s", status, text)
	}
	a := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)
	b := commandsNamed(t, database, "PEERBBB2", fleetRunCommand)
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("run now queued %d and %d commands, want 1 each", len(a), len(b))
	}
	if after, _ := database.Fleet().GetFleetTask(taskID); after.NextRun != before.NextRun || after.ScheduleValue != "0 3 * * 0" {
		t.Errorf("run now moved the schedule: next run %q, was %q", after.NextRun, before.NextRun)
	}
	if status, text := asConsole(t, srv, http.MethodPost, "/api/fleet/tasks/"+id+"/run", "{}"); status != http.StatusConflict {
		t.Errorf("run now while running: %d %s, want 409", status, text)
	}

	// PEERAAA1 has started it, PEERBBB2 not yet
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": a[0].ID, "status": "running", "result": map[string]any{"started_at": "2026-12-01T10:00:00Z"}})
	status, text = asConsole(t, srv, http.MethodPost, "/api/fleet/tasks/"+id+"/cancel", "{}")
	if status != http.StatusOK || decode(t, text)["cancelled"] != float64(2) || decode(t, text)["status"] != "cancelled" {
		t.Fatalf("cancel: %d %s", status, text)
	}
	if got := commandsNamed(t, database, "PEERBBB2", fleetRunCommand); len(got) != 0 {
		t.Errorf("the device that had not started still gets the command: %+v", got)
	}
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": a[0].ID, "status": "ok", "result": map[string]any{"exit_code": 0, "output": "done"}})
	runs, _ := database.Fleet().ListFleetRuns(taskID, 0)
	if len(runs) != 2 {
		t.Fatalf("runs: %+v", runs)
	}
	for _, run := range runs {
		if run.Status != db.FleetRunCancelled || !strings.Contains(run.Output, "Cancelled by") || run.FinishedAt.IsZero() {
			t.Errorf("a cancelled run: %+v", run)
		}
	}
	if task, _ := database.Fleet().GetFleetTask(taskID); task.Status != db.FleetRunCancelled {
		t.Errorf("the task is %q, want cancelled", task.Status)
	}
	if status, text := asConsole(t, srv, http.MethodPost, "/api/fleet/tasks/"+id+"/cancel", "{}"); status != http.StatusConflict {
		t.Errorf("a second cancel: %d %s, want 409", status, text)
	}

	// A new run after the cancelled one goes out again
	if status, text := asConsole(t, srv, http.MethodPost, "/api/fleet/tasks/"+id+"/run", "{}"); status != http.StatusOK {
		t.Errorf("run now after cancel: %d %s", status, text)
	}
	if got := commandsNamed(t, database, "PEERBBB2", fleetRunCommand); len(got) != 1 {
		t.Errorf("run now after cancel queued %d commands on PEERBBB2, want 1", len(got))
	}
	if status, _ := asConsole(t, srv, http.MethodPost, "/api/fleet/tasks/999/run", "{}"); status != http.StatusNotFound {
		t.Errorf("run now of a task that isn't there: %d", status)
	}
}

// Run now pressed many times at once starts the task once: one request
// starts it, the others hear that it is still running, and the device
// gets one command.
func TestRunNowAtOnceStartsOneRun(t *testing.T) {
	srv, database := fleetServer(t)
	_, out := createTask(t, srv, map[string]any{"name": "Weekly", "type": "script", "script": "id", "targets": "PEERAAA1",
		"schedule_type": "cron", "schedule_value": "0 3 * * 0"})
	path := "/api/fleet/tasks/" + strconv.FormatInt(int64(out["id"].(float64)), 10) + "/run"
	var wg sync.WaitGroup
	statuses := make([]int, 12)
	for i := range statuses {
		wg.Go(func() { statuses[i], _ = asConsole(t, srv, http.MethodPost, path, "{}") })
	}
	wg.Wait()
	slices.Sort(statuses)
	if statuses[0] != http.StatusOK || statuses[1] != http.StatusConflict || statuses[11] != http.StatusConflict {
		t.Errorf("answers %v, want one 200 and the rest 409", statuses)
	}
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 1 {
		t.Errorf("the device got %d commands, want 1", len(got))
	}
}

// A task whose start the scheduler takes over, a workflow's step with a
// delay, names its schedule once, also when a schedule made it.
func TestADelayedStepOfAScheduleNamesItOnce(t *testing.T) {
	srv, _ := fleetServer(t)
	bus := events.NewBus()
	srv.eventBus = bus
	started := bus.Subscribe(events.EventFleetTaskStarted)
	task := &db.FleetTask{Name: "Later", Type: "script", Script: "id", Targets: "PEERAAA1", ScheduleType: "once",
		NextRun: "2026-01-01T00:00:00Z", Timeout: 60, CreatedBy: "schedule:alice"}
	if err := srv.db.Fleet().CreateFleetTask(task); err != nil {
		t.Fatal(err)
	}
	srv.runDueFleetTasks(time.Now())
	if got := (<-started.Ch).Data["started_by"]; got != "schedule:alice" {
		t.Errorf("started by %q, want schedule:alice", got)
	}
}

// The task status of a cancelled run, next to the others.
func TestFleetTaskStatusCancelled(t *testing.T) {
	for _, c := range []struct {
		counts map[string]int
		want   string
	}{
		{map[string]int{db.FleetRunCancelled: 2}, db.FleetRunCancelled},
		{map[string]int{db.FleetRunCancelled: 1, db.FleetRunSuccess: 1}, db.FleetRunCancelled},
		{map[string]int{db.FleetRunCancelled: 1, db.FleetRunRunning: 1}, db.FleetRunRunning},
	} {
		if got := db.FleetTaskStatus(c.counts); got != c.want {
			t.Errorf("%v: %q, want %q", c.counts, got, c.want)
		}
	}
}
