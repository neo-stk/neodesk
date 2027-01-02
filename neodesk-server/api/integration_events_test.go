package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/db"
	eventsModule "github.com/neo-stk/neodesk/neodesk-server/events"
)

// busOf gives the server a bus and returns a function that waits for the
// next event of a type on it.
func busOf(t *testing.T, srv *Server) func(eventsModule.EventType) map[string]string {
	t.Helper()
	bus := eventsModule.NewBus()
	sub := bus.SubscribeBuffered("", 64)
	t.Cleanup(func() { bus.Unsubscribe(sub) })
	srv.SetEventBus(bus)
	return func(ty eventsModule.EventType) map[string]string {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case ev := <-sub.Ch:
				if ev.Type == ty {
					return ev.Data
				}
			case <-deadline:
				t.Fatalf("no %s on the bus", ty)
				return nil
			}
		}
	}
}

// wantFields checks every field of a bus event's data.
func wantFields(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %s is %q, want %q", what, k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%s: %v, want exactly %v", what, got, want)
	}
}

func post(t *testing.T, handler http.HandlerFunc, body string) int {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	r.RemoteAddr = "192.0.2.10:5000"
	handler(w, r)
	return w.Code
}

// TestClientFileAndAlarmReportsReachTheBus: the NeoDesk client's file
// transfer and alarm reports (post_file_audit, post_alarm_audit: id, type
// or typ, info as JSON text) are stored and go to the bus with the
// controller's address, the largest file, the count and size, and the
// alarm's name. Before, both answered 400 or 404 and were lost.
func TestClientFileAndAlarmReportsReachTheBus(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	if err := database.UpsertPeer(&db.Peer{ID: "1340238749", UUID: "686f73742d75756964"}); err != nil {
		t.Fatal(err)
	}
	next := busOf(t, srv)

	file := `{"id":"1340238749","uuid":"aG9zdC11dWlk","peer_id":"222222222","conn_id":3,"type":1,"path":"C:\\Users\\ann\\Desktop",
		"is_file":false,"info":"{\"ip\":\"198.51.100.7\",\"name\":\"OPS-PC\",\"num\":3,\"files\":[[\"report.xlsx\",5000],[\"notes.txt\",120]]}","nonce":"n1"}`
	if code := post(t, srv.handleAuditFilePost, file); code != http.StatusOK {
		t.Fatalf("file report: %d", code)
	}
	// two of the three files are listed: no size
	wantFields(t, "file_transfer", next(eventsModule.EventFileTransfer), map[string]string{
		"host_id": "1340238749", "peer_id": "222222222", "peer_name": "OPS-PC", "ip": "198.51.100.7", "direction": "upload",
		"path": `C:\Users\ann\Desktop`, "file_name": "report.xlsx", "file_count": "3",
	})
	files, err := database.ListAuditFiles(db.AuditFilter{HostID: "1340238749", Limit: 5})
	if err != nil || len(files) != 1 || files[0].IP != "198.51.100.7" || files[0].PeerName != "OPS-PC" || files[0].IsFile != 0 ||
		!strings.Contains(files[0].FilesJSON, "report.xlsx") {
		t.Fatalf("stored file record: %+v %v", files, err)
	}

	alarm := `{"id":"1340238749","uuid":"aG9zdC11dWlk","typ":9,"info":"{\"ip\":\"203.0.113.9\",\"message\":\"clipboard\"}","conn_id":3,"nonce":"n2"}`
	if code := post(t, srv.handleAuditAlarmPost, alarm); code != http.StatusOK {
		t.Fatalf("alarm report: %d", code)
	}
	wantFields(t, "session_alarm", next(eventsModule.EventSessionAlarm), map[string]string{
		"host_id": "1340238749", "peer_id": "", "ip": "203.0.113.9", "alarm": "session_scope_violation", "alarm_type": "9",
		"details": `{"ip":"203.0.113.9","message":"clipboard"}`,
	})
	// an ID the device doesn't allow (type 10) and no address in the details:
	// the event names none, though the record keeps where the report came from
	if code := post(t, srv.handleAuditAlarmPost, `{"id":"1340238749","uuid":"aG9zdC11dWlk","typ":10,"info":"{\"id\":\"999\"}","nonce":"n3"}`); code != http.StatusOK {
		t.Fatalf("alarm type 10: %d", code)
	}
	if got := next(eventsModule.EventSessionAlarm); got["ip"] != "" || got["alarm"] != "id_not_allowed" {
		t.Errorf("alarm type 10: %v", got)
	}
}

// TestFleetRunsReachTheBus: a task's run says on the bus which script ran
// (its SHA-256) on how many devices, and each device's end its exit code.
func TestFleetRunsReachTheBus(t *testing.T) {
	srv, database := fleetServer(t)
	next := busOf(t, srv)
	status, out := createTask(t, srv, map[string]any{
		"name": "Disk", "type": "script", "targets": "PEERAAA1, PEERBBB2", "script": "df -h", "timeout_seconds": "120", "created_by": "alice",
	})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	taskID := strconv.FormatInt(int64(out["id"].(float64)), 10)
	sum := sha256.Sum256([]byte("df -h"))
	started := next(eventsModule.EventFleetTaskStarted)
	wantFields(t, "fleet_task_started", started, map[string]string{
		"task_id": taskID, "task": "Disk", "type": "script", "org_id": "org-a", "batch": "1", "started_by": started["started_by"],
		"script_sha256": hex.EncodeToString(sum[:]), "device_count": "2", "skipped_count": "0",
	})
	if started["started_by"] == "" {
		t.Error("the run names nobody who started it")
	}
	b := commandsNamed(t, database, "PEERBBB2", fleetRunCommand)[0]
	deviceAnswers(t, srv, "PEERBBB2", map[string]any{"id": b.ID, "status": "ok", "result": map[string]any{"exit_code": 2, "output": "df: no"}})
	finished := next(eventsModule.EventFleetRunFinished)
	wantFields(t, "fleet_run_finished", finished, map[string]string{
		"task_id": taskID, "task": "Disk", "type": "script", "org_id": "org-a", "batch": "1", "run_id": finished["run_id"],
		"device_id": "PEERBBB2", "attempt": "1", "status": "failed", "exit_code": "2", "script_sha256": hex.EncodeToString(sum[:]),
	})
	if finished["run_id"] == "" || finished["run_id"] == "0" {
		t.Errorf("run id %q", finished["run_id"])
	}
}

// busEvents gives the server a bus and returns a function that collects
// what came of the types since the last call.
func busEvents(t *testing.T, srv *Server, types ...eventsModule.EventType) func() []eventsModule.Event {
	t.Helper()
	bus := eventsModule.NewBus()
	sub := bus.SubscribeBuffered("", 128)
	t.Cleanup(func() { bus.Unsubscribe(sub) })
	srv.SetEventBus(bus)
	want := map[eventsModule.EventType]bool{}
	for _, ty := range types {
		want[ty] = true
	}
	return func() []eventsModule.Event {
		var out []eventsModule.Event
		deadline := time.After(300 * time.Millisecond)
		for {
			select {
			case ev := <-sub.Ch:
				if want[ev.Type] {
					out = append(out, ev)
				}
			case <-deadline:
				return out
			}
		}
	}
}

// TestFleetRunEndsTellWhatTheAttemptSent: a run's end names the script and
// kind its attempt sent, also when the task was edited after it went out;
// a cancel ends the open runs with status cancelled; an end that loses the
// race to another (an answer after a timeout) says nothing, and a late
// "running" answer doesn't reopen it; a run whose command can't be queued
// ends after the run's start.
func TestFleetRunEndsTellWhatTheAttemptSent(t *testing.T) {
	srv, database := fleetServer(t)
	got := busEvents(t, srv, eventsModule.EventFleetTaskStarted, eventsModule.EventFleetRunFinished)
	status, out := createTask(t, srv, map[string]any{
		"name": "Disk", "type": "script", "targets": "PEERAAA1, PEERBBB2", "script": "df -h", "timeout_seconds": "120", "created_by": "alice",
	})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	taskID := int64(out["id"].(float64))
	got()
	// the task is edited after the run went out
	task, _ := database.Fleet().GetFleetTask(taskID)
	task.Script, task.Type = "rm -rf /tmp/x", "script"
	if err := database.Fleet().UpdateFleetTask(task); err != nil {
		t.Fatal(err)
	}
	a := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)[0]
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": a.ID, "status": "ok", "result": map[string]any{"exit_code": 0}})
	sum := sha256.Sum256([]byte("df -h"))
	evs := got()
	if len(evs) != 1 || evs[0].Data["script_sha256"] != hex.EncodeToString(sum[:]) || evs[0].Data["status"] != "success" || evs[0].Data["exit_code"] != "0" {
		t.Fatalf("the end after an edit: %+v", evs)
	}
	// an answer that comes after another end of the run changes nothing
	runs, _ := database.Fleet().ListFleetRuns(taskID, 0)
	var done *db.FleetRun
	for _, r := range runs {
		if r.DeviceID == "PEERAAA1" {
			done = r
		}
	}
	late := *done
	late.Status = db.FleetRunTimeout
	if srv.finishFleetRun(task, &late) {
		t.Error("a second end of the same run was written")
	}
	if evs := got(); len(evs) != 0 {
		t.Errorf("a second end said %+v", evs)
	}
	// B's run as an answer read it, before the cancel below
	var stale *db.FleetRun
	runs, _ = database.Fleet().ListFleetRuns(taskID, 0)
	for _, r := range runs {
		if r.DeviceID == "PEERBBB2" {
			stale = r
		}
	}
	// cancel: B's open run ends as cancelled
	if status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/tasks/"+strconv.FormatInt(taskID, 10)+"/cancel", ""); status != http.StatusOK {
		t.Fatalf("cancel: %d %s", status, body)
	}
	evs = got()
	if len(evs) != 1 || evs[0].Data["device_id"] != "PEERBBB2" || evs[0].Data["status"] != "cancelled" || evs[0].Data["exit_code"] != "" {
		t.Fatalf("the cancel said %+v", evs)
	}
	// a "running" answer of the cancelled command comes late: the run stays
	// cancelled
	srv.fleetRunAnswer("PEERBBB2", stale.CommandID, "running", json.RawMessage(`{"output":"half"}`))
	// the write of a "running" answer that read the run before the cancel
	stale.Status, stale.Output = db.FleetRunRunning, "half"
	if ok, err := database.Fleet().ProgressFleetRun(stale); ok || err != nil {
		t.Errorf("a running answer read before the cancel was written: %v %v", ok, err)
	}
	runs, _ = database.Fleet().ListFleetRuns(taskID, 0)
	for _, r := range runs {
		if r.DeviceID == "PEERBBB2" && r.Status != db.FleetRunCancelled {
			t.Errorf("a late running answer made the cancelled run %s", r.Status)
		}
	}

	// a command too large for the queue: the start, then the end
	task, _ = database.Fleet().GetFleetTask(taskID)
	task.Script = strings.Repeat("x", 60*1024)
	if _, _, err := srv.runFleetTask("alice", task, "", nil); err != nil {
		t.Fatal(err)
	}
	evs = got()
	if len(evs) < 2 || evs[0].Type != eventsModule.EventFleetTaskStarted || evs[1].Type != eventsModule.EventFleetRunFinished ||
		evs[1].Data["status"] != "failed" || evs[0].Data["device_count"] != "2" {
		t.Fatalf("a run that couldn't be queued: %+v", evs)
	}
}
