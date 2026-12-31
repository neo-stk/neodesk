package maintenance

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	serverdb "github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The window of a fleet task holds its devices until the last one
// reported and the grace time after; a device that didn't come back from
// the task then alerts. The start and the end go to the integrations as
// maintenance.started and maintenance.ended, once.
func TestAFleetTaskWindowEndsWhenItsLastDeviceReported(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		addOfflineRule(t, db)
		now := time.Now().Truncate(time.Second)
		c := &clock{t: now}
		f := &fleet{}
		f.set(offlineSince("PC000001", now.Add(-10*time.Minute)))
		r := newRig(t, db, c, f)
		var mu sync.Mutex
		var events []integrations.Event
		r.svc.o.Emit = func(_ context.Context, ev integrations.Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}
		var audits []string
		r.svc.o.Audit = func(_ context.Context, action, details string) {
			mu.Lock()
			audits = append(audits, action+" "+details)
			mu.Unlock()
		}
		var doneAt time.Time
		r.svc.o.FleetDone = func(_ context.Context, id string) (time.Time, bool) {
			if id != "42" || doneAt.IsZero() {
				return time.Time{}, false
			}
			return doneAt, true
		}
		addWindow(t, db, &Window{ID: "mw_task", Name: "Fleet task Updates", Scope: "PC000001", Schedule: Once, Source: SourceFleetTask,
			FleetTaskID: "42", StartMS: httpx.MilliTime(now.Add(-20 * time.Minute).UnixMilli()), GraceMin: 15, CreatedMS: 1})
		r.svc.Sweep(context.Background())
		r.sweep(t)

		// Two hours on, the task still runs: still held
		c.set(now.Add(2 * time.Hour))
		r.svc.Sweep(context.Background())
		r.sweep(t)
		if n := r.mail.n.Load(); n != 0 {
			t.Fatalf("%d mails while the task runs", n)
		}
		// The last device reported at +2h; 10 minutes later is grace
		doneAt = now.Add(2 * time.Hour)
		c.set(doneAt.Add(10 * time.Minute))
		r.svc.Sweep(context.Background())
		r.sweep(t)
		if n := r.mail.n.Load(); n != 0 {
			t.Fatalf("%d mails in the grace time", n)
		}
		c.set(doneAt.Add(16 * time.Minute))
		r.svc.Sweep(context.Background())
		r.svc.Sweep(context.Background())
		r.sweep(t)
		if n := r.mail.n.Load(); n != 1 {
			t.Fatalf("%d mails after the grace time, want 1", n)
		}
		w, _ := GetWindow(context.Background(), db, "mw_task")
		if int64(w.EndMS) != doneAt.UnixMilli() {
			t.Errorf("end %d, want the time the last device reported", w.EndMS)
		}
		var types []string
		for _, ev := range events {
			types = append(types, string(ev.Type))
		}
		if len(events) != 2 || events[0].Type != integrations.MaintenanceStarted || events[1].Type != integrations.MaintenanceEnded ||
			events[1].Data["held_alerts"] != 1 || events[1].Data["fleet_task_id"] != "42" {
			t.Fatalf("events %v %+v", types, events)
		}
		// The task's end wasn't known at the start: the start says none
		// instead of the 24 hours after which an open window gives up
		if end, ok := events[0].Data["end"]; !ok || end != nil {
			t.Errorf("maintenance.started of the open window has the end %v, want null", end)
		}
		if events[1].Data["end"] != doneAt.UTC().Format(time.RFC3339) {
			t.Errorf("maintenance.ended has the end %v, want %s", events[1].Data["end"], doneAt.UTC().Format(time.RFC3339))
		}
		if audit := strings.Join(audits, "\n"); !strings.Contains(audit, "maintenance_window_started Window mw_task: Fleet task Updates, until its fleet task is done") {
			t.Errorf("audit of the start: %s", audit)
		}
	})
}

func TestFleetTaskWindowHoldsMoreThan500DevicesWithoutResolving(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ids := make([]string, 501)
		for i := range ids {
			ids[i] = fmt.Sprintf("PC%06d", i+1)
		}
		now := time.Now().Truncate(time.Second)
		w := &Window{
			ID: "mw_big", Name: "Fleet task Big", Scope: strings.Join(ids, "\n"),
			Schedule: Once, Source: SourceFleetTask, FleetTaskID: "99",
			StartMS: httpx.MilliTime(now.Add(-time.Minute).UnixMilli()), GraceMin: 15, CreatedMS: 1,
		}
		addWindow(t, db, w)
		svc := New(Options{
			DB: db,
			Resolve: func(_ context.Context, scope string) ([]string, error) {
				if len(serverdb.SplitFleetTargets(scope)) > 500 {
					return nil, fmt.Errorf("too many targets")
				}
				return serverdb.SplitFleetTargets(scope), nil
			},
			Now: func() time.Time { return now },
		})
		all, got, err := svc.Devices(context.Background(), w)
		if err != nil || all || len(got) != 501 {
			t.Fatalf("Devices() = all:%v len:%d err:%v, want false, 501, nil", all, len(got), err)
		}
		if holder := svc.HoldFor(context.Background(), ids[500], now); holder == nil || holder.ID != "mw_big" {
			t.Fatalf("HoldFor(%s) = %+v, want mw_big", ids[500], holder)
		}
	})
}
