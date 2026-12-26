package integrations

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// The start of a fleet task's batch and the end of each attempt are stored
// with the runs they are about, so they reach the queue also when the
// server stopped before it could say so on its bus (#890): each once, the
// start first, an attempt that is retried with its own end, and nothing
// for an end that came too late.
func TestFleetEventsSurviveAStop(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		ctx := context.Background()
		s := newService(t, sdb, &clock{t: time.Now()}, &audit{})
		fleet := gdb.Fleet()
		task := &db.FleetTask{Name: "Disk", Type: "script", Targets: "111111111", ScheduleType: "immediate", Timeout: 60}
		if err := fleet.CreateFleetTask(task); err != nil {
			t.Fatal(err)
		}
		id := strconv.FormatInt(task.ID, 10)
		ended := func(attempt, status string) *db.FleetEvent {
			return &db.FleetEvent{Type: string(events.EventFleetRunFinished), Data: map[string]string{"run_id": "1", "device_id": "111111111",
				"task_id": id, "task": "Disk", "batch": "1", "attempt": attempt, "status": status}}
		}
		run := &db.FleetRun{TaskID: task.ID, Batch: 1, DeviceID: "111111111", Attempt: 1}
		if err := fleet.StartFleetRuns(task.ID, 1, "", []*db.FleetRun{run}, &db.FleetEvent{Type: string(events.EventFleetTaskStarted),
			Data: map[string]string{"task_id": id, "task": "Disk", "batch": "1", "device_count": "1"}}); err != nil {
			t.Fatal(err)
		}
		run.Status = db.FleetRunFailed
		if done, err := fleet.FinishFleetRun(run, ended("1", "failed")); !done || err != nil {
			t.Fatalf("the first attempt's end: %v %v", done, err)
		}
		if done, err := fleet.FinishFleetRun(run, ended("1", "timeout")); done || err != nil {
			t.Fatalf("a second end of the attempt: %v %v", done, err)
		}
		// the retry takes over the same row before any feed looked
		run.Attempt, run.Status = 2, db.FleetRunPending
		if err := fleet.UpdateFleetRun(run); err != nil {
			t.Fatal(err)
		}
		run.Status = db.FleetRunSuccess
		if done, err := fleet.FinishFleetRun(run, ended("2", "success")); !done || err != nil {
			t.Fatalf("the second attempt's end: %v %v", done, err)
		}
		for range 2 {
			if _, err := s.ForwardFleetEvents(ctx); err != nil {
				t.Fatal(err)
			}
		}
		got := queued(t, sdb)
		start, first, second := got["fleet.task_started:"+id+":1"], got["fleet.run_finished:1:1"], got["fleet.run_finished:1:2"]
		if len(got) != 3 || start.ID == "" || first.Data["status"] != "failed" || second.Data["status"] != "success" {
			t.Fatalf("queued %v: %+v", keysOf(got), got)
		}
		if start.ID >= first.ID || first.ID >= second.ID {
			t.Errorf("out of order: %s, %s, %s", start.ID, first.ID, second.ID)
		}
		var left int
		if err := sdb.QueryRow(ctx, `SELECT COUNT(*) FROM fleet_run_events`).Scan(&left); err != nil || left != 0 {
			t.Errorf("%d events are still stored (%v)", left, err)
		}
	})
}
