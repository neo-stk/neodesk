package integrations

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// queuedEvents are the events in the queue, in their order.
func queuedEvents(t *testing.T, sdb *store.DB) []Event {
	t.Helper()
	rows, err := sdb.Query(context.Background(), `SELECT body FROM integration_events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		ev, err := unmarshalEvent([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

// byType are the events in the queue by type, the last of each.
func byType(t *testing.T, sdb *store.DB) map[Type]Event {
	t.Helper()
	out := map[Type]Event{}
	for _, ev := range queuedEvents(t, sdb) {
		out[ev.Type] = ev
	}
	return out
}

// TestActivityEventsAsTheQueueHoldsThem: what the API and signal servers
// publish about file transfers, alarms, refused sessions and fleet runs
// becomes session.file_transfer, session.alarm, session.refused,
// fleet.task_started and fleet.run_finished with every field.
func TestActivityEventsAsTheQueueHoldsThem(t *testing.T) {
	each(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		s := newService(t, sdb, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		var started []string
		s.o.OnFleetTask = func(_ context.Context, by, id, task string, devices int64) {
			started = append(started, fmt.Sprintf("%s %s %s %d", by, id, task, devices))
		}
		for _, ev := range []events.Event{
			{Type: events.EventFileTransfer, Data: map[string]string{"host_id": "111111111", "peer_id": "222222222", "peer_name": "OPS-PC",
				"ip": "198.51.100.7", "direction": "upload", "path": `C:\Users\ann`, "file_name": "report.xlsx", "file_count": "3", "size": "5120"}},
			{Type: events.EventSessionAlarm, Data: map[string]string{"host_id": "111111111", "peer_id": "", "ip": "203.0.113.9",
				"alarm": "ip_not_allowed", "alarm_type": "0", "details": `{"ip":"203.0.113.9"}`}},
			{Type: events.EventSessionRefused, Data: map[string]string{"target_id": "111111111", "initiator_id": "222222222", "ip": "198.51.100.7",
				"reason": "initiator_feature_off", "feature": "file_transfer", "suppressed": "4"}},
			{Type: events.EventFleetTaskStarted, Data: map[string]string{"task_id": "7", "task": "Disk", "type": "script", "org_id": "org-a",
				"batch": "2", "started_by": "alice", "script_sha256": "abc123", "device_count": "2", "skipped_count": "1"}},
			{Type: events.EventFleetRunFinished, Data: map[string]string{"task_id": "7", "task": "Disk", "type": "script", "org_id": "org-a",
				"batch": "2", "run_id": "41", "device_id": "111111111", "attempt": "1", "status": "failed", "exit_code": "2", "script_sha256": "abc123"}},
		} {
			out, ok := s.translate(ctx, ev)
			if !ok {
				t.Fatalf("%s was not taken", ev.Type)
			}
			s.Emit(ctx, out)
		}
		got := byType(t, sdb)
		check := func(ty Type, device, org, subject string, want map[string]any) {
			t.Helper()
			ev, ok := got[ty]
			if !ok {
				t.Errorf("%s not queued", ty)
				return
			}
			if (device == "") != (ev.Device == nil) || (ev.Device != nil && ev.Device.ID != device) {
				t.Errorf("%s: device %+v, want %q", ty, ev.Device, device)
			}
			if ev.OrganizationID != org || ev.Subject != subject {
				t.Errorf("%s: organization %q, subject %q", ty, ev.OrganizationID, ev.Subject)
			}
			wantData(t, ev, want)
		}
		check(SessionFileTransfer, "111111111", "", "", map[string]any{"from_id": "222222222", "from_name": "OPS-PC", "from_ip": "198.51.100.7",
			"direction": "upload", "path": `C:\Users\ann`, "file_name": "report.xlsx", "file_count": 3, "size_bytes": 5120, "reported_by": "device"})
		check(SessionAlarm, "111111111", "", "ip_not_allowed", map[string]any{"alarm": "ip_not_allowed", "from_id": "", "from_ip": "203.0.113.9",
			"details": `{"ip":"203.0.113.9"}`, "reported_by": "device"})
		check(SessionRefused, "111111111", "", "initiator_feature_off", map[string]any{"from_id": "222222222", "from_ip": "198.51.100.7",
			"reason": "initiator_feature_off", "feature": "file_transfer", "suppressed": 4})
		check(FleetTaskStarted, "", "org-a", "Disk", map[string]any{"task_id": "7", "task": "Disk", "type": "script", "batch": "2",
			"started_by": "alice", "script_sha256": "abc123", "device_count": 2, "skipped_count": 1})
		if len(started) != 1 || started[0] != "alice 7 Disk 2" {
			t.Errorf("the detections were told %q", started)
		}
		check(FleetRunFinished, "111111111", "org-a", "Disk", map[string]any{"task_id": "7", "task": "Disk", "type": "script", "batch": "2",
			"run_id": "41", "attempt": 1, "status": "failed", "exit_code": 2, "script_sha256": "abc123"})

		// a transfer whose report gave no count and listed fewer files: no
		// number at all, never 0
		out, _ := s.translate(ctx, events.Event{Type: events.EventFileTransfer, Data: map[string]string{"host_id": "111111111",
			"direction": "download", "file_name": "a.txt"}})
		if _, has := out.Data["file_count"]; has {
			t.Errorf("a transfer without a count: %v", out.Data)
		}
		if _, has := out.Data["size_bytes"]; has {
			t.Errorf("a transfer without a size: %v", out.Data)
		}
		// a run the device gave no exit code for has none
		out, _ = s.translate(ctx, events.Event{Type: events.EventFleetRunFinished, Data: map[string]string{"run_id": "42", "device_id": "111111111",
			"attempt": "1", "status": "timeout", "exit_code": ""}})
		if _, has := out.Data["exit_code"]; has {
			t.Errorf("a run without an exit code: %v", out.Data)
		}
		// a refusal of a request that named no device still goes out
		if out, ok := s.translate(ctx, events.Event{Type: events.EventSessionRefused, Data: map[string]string{"ip": "192.0.2.1", "reason": "initiator_not_registered"}}); !ok || out.Device != nil {
			t.Errorf("refusal without a device: %v %+v", ok, out)
		}
		// numbers the bus left out or sent as no number are left out, and
		// a zero it sent stays
		for _, c := range []struct {
			ev      events.Event
			absent  []string
			present map[string]int64
		}{
			{events.Event{Type: events.EventSessionRefused, Data: map[string]string{"ip": "192.0.2.1", "reason": "billing_blocked"}},
				[]string{"suppressed"}, nil},
			{events.Event{Type: events.EventSessionRefused, Data: map[string]string{"ip": "192.0.2.1", "reason": "billing_blocked", "suppressed": "0"}},
				nil, map[string]int64{"suppressed": 0}},
			{events.Event{Type: events.EventFleetTaskStarted, Data: map[string]string{"task_id": "7", "device_count": "x", "skipped_count": "0"}},
				[]string{"device_count"}, map[string]int64{"skipped_count": 0}},
			{events.Event{Type: events.EventFleetRunFinished, Data: map[string]string{"run_id": "43", "device_id": "111111111", "status": "success", "exit_code": "0"}},
				[]string{"attempt"}, map[string]int64{"exit_code": 0}},
		} {
			out, _ := s.translate(ctx, c.ev)
			for _, k := range c.absent {
				if _, has := out.Data[k]; has {
					t.Errorf("%s: %s is %v, want it left out", c.ev.Type, k, out.Data[k])
				}
			}
			for k, v := range c.present {
				if got, has := out.Data[k]; !has || got != v {
					t.Errorf("%s: %s is %v (%v), want %d", c.ev.Type, k, got, has, v)
				}
			}
		}
	})
}

// TestFileNamesOnlyWhereTheTargetAsks: a webhook gets a file transfer's
// folder and file name only with include_file_names on; without it, and a
// channel always, gets them empty; the setting is a boolean of webhooks and
// syslog targets only.
func TestFileNamesOnlyWhereTheTargetAsks(t *testing.T) {
	each(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		s := newService(t, sdb, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		plain, named := newReceiver(t, 200), newReceiver(t, 200)
		webhook(t, s, plain.srv.URL, SessionFileTransfer)
		tg, _ := webhook(t, s, named.srv.URL, SessionFileTransfer)
		on := map[string]any{IncludeFileNames: true}
		if _, _, err := s.Update(ctx, tg.ID, Input{Settings: &on}); err != nil {
			t.Fatal(err)
		}
		ev, ok := s.translate(ctx, events.Event{Type: events.EventFileTransfer, Data: map[string]string{"host_id": "111111111",
			"peer_id": "222222222", "direction": "download", "path": `C:\Users\ann`, "file_name": "salaries.xlsx", "file_count": "1", "size": "10"}})
		if !ok {
			t.Fatal("not taken")
		}
		s.Emit(ctx, ev)
		step(s)
		got := func(r *receiver) map[string]any {
			t.Helper()
			evs := r.events(t)
			if len(evs) != 1 {
				t.Fatalf("%d deliveries", len(evs))
			}
			return evs[0].Data
		}
		if d := got(plain); d["path"] != "" || d["file_name"] != "" || d["size_bytes"] != float64(10) {
			t.Errorf("without the setting: %v", d)
		}
		if d := got(named); d["path"] != `C:\Users\ann` || d["file_name"] != "salaries.xlsx" {
			t.Errorf("with the setting: %v", d)
		}
		bad := map[string]any{IncludeFileNames: "yes"}
		if _, _, err := s.Update(ctx, tg.ID, Input{Settings: &bad}); err == nil {
			t.Error("a text was taken for include_file_names")
		}
		ch, _, err := s.Create(ctx, Input{Kind: "ntfy", Name: new("Phone"), Events: &[]Type{SessionFileTransfer},
			Settings: &map[string]any{"topic": "t", IncludeFileNames: true}}, "admin")
		if err == nil {
			t.Errorf("a channel took include_file_names: %+v", ch)
		}
		if d := fileNamesFor(&Target{Kind: "slack", Settings: on}, ev).Data; d["path"] != "" || d["file_name"] != "" {
			t.Errorf("a channel's copy: %v", d)
		}
		// the delivery log shows the event as its target gets it: the names
		// only to the target that sends them, none once the target is gone
		names := func(target string) (string, string) {
			t.Helper()
			ds, err := s.Deliveries(ctx, target, 10)
			if err != nil || len(ds) != 1 {
				t.Fatalf("deliveries of %s: %v %v", target, ds, err)
			}
			_, shown, err := s.Delivery(ctx, ds[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			path, _ := shown.Data["path"].(string)
			file, _ := shown.Data["file_name"].(string)
			return path, file
		}
		plainID := plainTarget(t, s, tg.ID)
		if p, f := names(plainID); p != "" || f != "" {
			t.Errorf("the delivery of the target without the setting shows %q %q", p, f)
		}
		if _, f := names(tg.ID); f != "salaries.xlsx" {
			t.Errorf("the delivery of the target with the setting shows %q", f)
		}
		ds, _ := s.Deliveries(ctx, tg.ID, 10)
		mustExec(t, sdb, `DELETE FROM integration_targets WHERE id = ?`, tg.ID)
		if _, shown, err := s.Delivery(ctx, ds[0].ID); err != nil || shown.Data["file_name"] != "" {
			t.Errorf("the delivery of a deleted target shows %v %v", shown.Data, err)
		}
	})
}

// plainTarget is the id of the one target besides other.
func plainTarget(t *testing.T, s *Service, other string) string {
	t.Helper()
	var id string
	if err := s.o.DB.QueryRow(context.Background(), `SELECT id FROM integration_targets WHERE id <> ?`, other).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
