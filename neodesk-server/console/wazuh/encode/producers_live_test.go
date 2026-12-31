package encode

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// The producers that are cheap to run in a test build their events here
// with their own code: the audit feed's AuditEvent and the bridge from
// the server's bus, through Emit and the queue. The encoder must make the
// same line of each as of the hand-written copy in producerEvents, but
// for the event's id and time, so a producer that renames a key fails
// this test instead of leaving the copies green.
func TestProducersMatchTheFixtures(t *testing.T) {
	ctx := context.Background()
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	if err := integrations.Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO users (id, username, password_hash, role) VALUES (7, 'olga', 'x', 'admin'), (12, 'kbviewer', 'x', 'viewer')`)
	s := integrations.New(integrations.Options{DB: db, BaseURL: func() string { return base }})
	fixtures := producerEvents()

	compare := func(ty integrations.Type, got integrations.Event) {
		t.Helper()
		want := leaves(t, mustEncode(t, queued(t, fixtures[ty]), inputFor(ty)))
		have := leaves(t, mustEncode(t, got, inputFor(ty)))
		for _, m := range []map[string]any{want, have} {
			delete(m, "neodesk.event.id")
			delete(m, "neodesk.event.time")
		}
		if !reflect.DeepEqual(want, have) {
			t.Errorf("%s: the producer's event encodes to\n%v\nthe fixture to\n%v", ty, have, want)
		}
	}

	// the audit feed
	for ty, fx := range fixtures {
		if ty != integrations.AuditEntry && ty[:min(len(ty), 7)] != "signin." {
			continue
		}
		d := fx.Data["audit"].(integrations.AuditData)
		e := auditlog.Stored{ID: d.ID, CreatedAt: d.CreatedAt, UserID: d.UserID, Action: d.Action, Details: d.Details,
			IP: d.IP, TargetUserID: d.TargetUserID, Seq: d.Seq, PrevHash: d.PrevHash, Hash: d.Hash}
		ev := s.AuditEvent(ctx, e)
		ev.Link = base + ev.Link // as Emit makes it absolute
		compare(ty, ev)
		compare(ty, queued(t, ev))
	}

	// The audit fixtures use the feed's own AuditData, so a renamed key
	// changes both sides: hold every field the encoder reads from the feed
	// to its value.
	ev := s.AuditEvent(ctx, auditlog.Stored{ID: 1, CreatedAt: "2026-12-05T10:15:00.123000Z", UserID: ptr(int64(7)),
		Action: "role_changed", Details: ptr("viewer to admin"), IP: ptr("198.51.100.7"), TargetUserID: ptr(int64(12)),
		Seq: 4711, PrevHash: "cd", Hash: "ab"})
	v := leaves(t, mustEncode(t, queued(t, ev), input()))
	for p, want := range map[string]any{"neodesk.actor.id": "7", "neodesk.actor.name": "olga", "neodesk.actor.ip": "198.51.100.7",
		"neodesk.target_user.id": "12", "neodesk.target_user.name": "kbviewer", "neodesk.audit.seq": json.Number("4711"),
		"neodesk.audit.hash": "ab", "neodesk.audit.prev_hash": "cd", "neodesk.audit.action": "role_changed",
		"neodesk.audit.details": "viewer to admin", "neodesk.event.time": "2026-12-05T10:15:00.123Z"} {
		if v[p] != want {
			t.Errorf("audit feed: %s is %v, want %v", p, v[p], want)
		}
	}
	ev = s.AuditEvent(ctx, auditlog.Stored{ID: 2, CreatedAt: "2026-12-05T10:15:00.123000Z", UserID: ptr(int64(7)),
		Action: "totp_failed", Details: ptr("Method: recovery"), Seq: 4712, PrevHash: "ab", Hash: "ef"})
	v = leaves(t, mustEncode(t, queued(t, ev), input()))
	if v["neodesk.signin.second_factor"] != "recovery" || v["neodesk.signin.channel"] != "console" || v["neodesk.signin.method"] != "password" {
		t.Errorf("audit feed sign-in: %v", v)
	}

	// the bridge: devices the server doesn't have first, then the rest
	bus := events.NewBus()
	bctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { s.Bridge(bctx, bus); close(done) }()
	defer func() { cancel(); <-done }()
	for bus.Count() == 0 {
		time.Sleep(time.Millisecond)
	}
	publish := func(ty events.EventType, data map[string]string) {
		bus.Publish(events.Event{Type: ty, Data: data})
	}
	publish(events.EventPeerDeleted, map[string]string{"id": "123456789", "hard": "true"})
	publish(events.EventEnrollmentPending, map[string]string{"device_id": "123456789", "ip": "203.0.113.20"})
	got := queuedEvents(t, db, 2)

	exec(`INSERT INTO peers (id, hostname) VALUES ('123456789', 'pc-01'), ('123456790', 'pc-01')`)
	exec(`INSERT INTO organizations (id, name, slug) VALUES ('3', 'Acme', 'acme')`)
	exec(`INSERT INTO org_devices (org_id, device_id) VALUES ('3', '123456789'), ('3', '123456790')`)
	publish(events.EventPeerOnline, map[string]string{"id": "123456789"})
	publish(events.EventPeerOffline, map[string]string{"id": "123456789"})
	publish(events.EventPeerIDChanged, map[string]string{"old_id": "123456789", "new_id": "123456790", "source": "console"})
	publish("help_request", map[string]string{"id": "hr1", "device_id": "123456789", "status": "pending",
		"message": "Printer does not print", "hostname": "pc-01", "org_id": "3"})
	publish("help_request", map[string]string{"id": "hr1", "device_id": "123456789", "status": "resolved", "handled_by": "olga"})
	wf := map[string]string{"workflow_id": "wf1", "workflow": "Nightly checks", "step": "s3", "message": "Disk check failed on 2 devices",
		"devices": "123456789,123456790", "started_by": "olga", "org_id": "3"}
	publish(events.EventWorkflowMessage, wf)
	wfa := map[string]string{"severity": "warning"}
	for k, v := range wf {
		wfa[k] = v
	}
	publish(events.EventWorkflowAlert, wfa)
	// what devices report, what the signal server refused
	publish(events.EventFileTransfer, map[string]string{"host_id": "123456789", "peer_id": "987654321", "peer_name": "OPS-PC",
		"ip": "198.51.100.7", "direction": "download", "path": `C:\Users\olga\Documents`, "file_name": "report.xlsx",
		"file_count": "3", "size": "5120"})
	publish(events.EventSessionAlarm, map[string]string{"host_id": "123456789", "peer_id": "987654321", "ip": "203.0.113.9",
		"alarm": "ip_not_allowed", "alarm_type": "0", "details": `{"ip":"203.0.113.9"}`})
	publish(events.EventSessionRefused, map[string]string{"target_id": "123456789", "initiator_id": "987654321", "ip": "198.51.100.7",
		"reason": "initiator_feature_off", "feature": "file_transfer", "suppressed": "0"})
	// the security events the signal server and the relay publish
	for kind, reason := range map[string]string{"address_blocked": "ip_blocked", "banned_device": "banned", "key_mismatch": "uuid_mismatch"} {
		publish(events.EventSecurity, map[string]string{"kind": kind, "ip": "203.0.113.9", "device_id": "123456789", "reason": reason})
	}
	publish(events.EventSecurity, map[string]string{"kind": "relay_refused", "reason": "node_no_ticket", "node_id": "node-fra-1",
		"count": "4", "reported_by": "node"})
	queuedEvents(t, db, 16)
	// the fleet feed: what the API server stores with a task's runs
	stored := func(ty events.EventType, data map[string]string) {
		raw, _ := json.Marshal(data)
		exec(`INSERT INTO fleet_run_events (type, data, created_at) VALUES ('` + string(ty) + `', '` + string(raw) + `', '2026-12-05T10:15:00.123Z')`)
	}
	stored(events.EventFleetTaskStarted, map[string]string{"task_id": "7", "task": "Disk check", "type": "script", "org_id": "3",
		"batch": "2", "started_by": "olga", "script_sha256": strings.Repeat("ef", 32), "device_count": "12", "skipped_count": "1"})
	stored(events.EventFleetRunFinished, map[string]string{"task_id": "7", "task": "Disk check", "type": "script", "org_id": "3",
		"batch": "2", "device_id": "123456789", "run_id": "41", "attempt": "1", "status": "failed", "exit_code": "2",
		"script_sha256": strings.Repeat("ef", 32)})
	if _, err := s.ForwardFleetEvents(ctx); err != nil {
		t.Fatal(err)
	}
	queuedEvents(t, db, 18)
	// the session feed: a relayed session of 21 minutes from the session
	// table, with its recording
	exec(`INSERT INTO peer_connection_sessions (id, host_id, peer_id, peer_name, peer_ip, username, transport, relay_uuid, relay_via,
			started_at, ended_at, source, conn_kind, unattended, end_reason, reported)
		VALUES (5501, '123456789', '987654321', 'OPS-PC', '198.51.100.7', 'olga', 'request_relay', 'r1', 'central',
			'2026-12-05 09:54:00', '2026-12-05 10:15:00', 'signal', 'remote', 'no', 'closed', 0)`)
	// the recordings' table as far as the feed reads it
	exec(`CREATE TABLE IF NOT EXISTS recording_recordings (id TEXT PRIMARY KEY, session_id INTEGER, state TEXT NOT NULL DEFAULT 'finished', started_ms INTEGER NOT NULL DEFAULT 0)`)
	exec(`INSERT INTO recording_recordings (id, session_id, started_ms) VALUES ('rec-0193a5b0', 5501, 1)`)
	if _, err := s.ForwardSessions(ctx); err != nil {
		t.Fatal(err)
	}
	got = queuedEvents(t, db, 20)

	seen := map[integrations.Type]bool{}
	for _, ev := range got {
		seen[ev.Type] = true
		compare(ev.Type, ev)
	}
	for _, ty := range []integrations.Type{integrations.DeviceDeleted, integrations.JoinRequested, integrations.DeviceOnline,
		integrations.DeviceOffline, integrations.DeviceIDChanged, integrations.HelpRequestOpened, integrations.HelpRequestClosed,
		integrations.SessionStarted, integrations.SessionEnded, integrations.WorkflowMessage, integrations.WorkflowAlert,
		integrations.SessionFileTransfer, integrations.SessionAlarm, integrations.SessionRefused,
		integrations.FleetTaskStarted, integrations.FleetRunFinished,
		integrations.SecurityAddressBlocked, integrations.SecurityBannedDevice, integrations.SecurityKeyMismatch,
		integrations.SecurityRelayRefused} {
		if !seen[ty] {
			t.Errorf("the producers queued no %s", ty)
		}
	}
}

// queuedEvents waits until the queue holds n events and reads them as a
// sink gets them.
func queuedEvents(t *testing.T, db *store.DB, n int) []integrations.Event {
	t.Helper()
	var out []integrations.Event
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		out = nil
		rows, err := db.Query(context.Background(), `SELECT body FROM integration_events ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var body string
			if err := rows.Scan(&body); err != nil {
				t.Fatal(err)
			}
			var ev integrations.Event
			if err := json.Unmarshal([]byte(body), &ev); err != nil {
				t.Fatal(err)
			}
			out = append(out, ev)
		}
		rows.Close()
		if len(out) >= n {
			return out
		}
	}
	var types []integrations.Type
	for _, ev := range out {
		types = append(types, ev.Type)
	}
	t.Fatalf("the queue holds %d events (%v), want %d", len(out), types, n)
	return nil
}
