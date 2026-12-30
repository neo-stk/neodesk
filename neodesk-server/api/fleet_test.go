package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// fleetServer is newInternalServer with organization org-a holding both
// of its devices (PEERAAA1 on Windows, PEERBBB2 on Linux) and org-b with
// a third one, PEERCCC3.
func fleetServer(t *testing.T) (*Server, db.Database) {
	t.Helper()
	srv, database := newInternalServer(t, nil)
	if err := database.UpsertPeer(&db.Peer{ID: "PEERCCC3", Hostname: "host-c", OS: "macOS", Status: "OFFLINE"}); err != nil {
		t.Fatal(err)
	}
	for _, org := range []string{"org-a", "org-b"} {
		if err := database.CreateOrganization(&db.Organization{ID: org, Name: org, Slug: org, CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
			t.Fatal(err)
		}
	}
	for device, org := range map[string]string{"PEERAAA1": "org-a", "PEERBBB2": "org-a", "PEERCCC3": "org-b"} {
		if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: org, DeviceID: device}); err != nil {
			t.Fatal(err)
		}
	}
	return srv, database
}

func decode(t *testing.T, body string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out
}

func pendingCommands(t *testing.T, database db.Database, device string) []*db.TelemetryCommand {
	t.Helper()
	list, err := database.GetPendingTelemetryCommands(device, 20)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func commandsNamed(t *testing.T, database db.Database, device, name string) []*db.TelemetryCommand {
	t.Helper()
	var out []*db.TelemetryCommand
	for _, c := range pendingCommands(t, database, device) {
		if c.Command == name {
			out = append(out, c)
		}
	}
	return out
}

// deviceAnswers sends a device's results as its verified telemetry does.
func deviceAnswers(t *testing.T, srv *Server, device string, results ...map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"telemetry_schema": 1, "results": results})
	if err != nil {
		t.Fatal(err)
	}
	srv.saveClientTelemetry(device, raw)
}

func makeCompanion(t *testing.T, database db.Database, device string) {
	t.Helper()
	if err := database.UpsertPeer(&db.Peer{ID: device, Hostname: "support", OS: "Windows", Status: "OFFLINE"}); err != nil {
		t.Fatal(err)
	}
	if err := database.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: device, Kind: "identity", Status: "ok",
		Payload: `{"product_sku":"neodesk-support"}`, CollectedAt: httpx.StoredTime("2026-11-27T00:00:00Z")}); err != nil {
		t.Fatal(err)
	}
}

func createTask(t *testing.T, srv *Server, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	status, text := asConsole(t, srv, http.MethodPost, "/api/fleet/tasks", string(raw))
	return status, decode(t, text)
}

// Every fleet route asks org.manage_devices, as the console's routes do,
// and the two agent routes take only the console.
func TestFleetRoutesNeedManageDevices(t *testing.T) {
	table := routeTable(t)
	n := 0
	for pattern, g := range table {
		if !strings.Contains(pattern, "/api/fleet/") {
			continue
		}
		n++
		if strings.HasSuffix(pattern, "/task-result") || strings.HasSuffix(pattern, "/software") || strings.HasSuffix(pattern, "/targets/resolve") {
			if !g.has("requireConsoleCaller") {
				t.Errorf("%s does not ask for the console", pattern)
			}
			continue
		}
		if len(g.permissions) != 1 || g.permissions[0] != auth.PermOrgManageDevices {
			t.Errorf("%s asks %v, want org.manage_devices", pattern, g.permissions)
		}
		if strings.Contains(pattern, "{orgId}") && !g.has("requireOrgMembership") {
			t.Errorf("%s does not check the organization", pattern)
		}
	}
	if n != 27 {
		t.Errorf("%d fleet routes, want 27 (every path the console passes on, and the targets the console resolves)", n)
	}

	srv, _ := fleetServer(t)
	viewer := Identity{Username: "watcher", Role: auth.RoleViewer}
	for _, path := range []string{"/api/fleet/tasks", "/api/fleet/workflows", "/api/fleet/compliance", "/api/fleet/resources/org-a"} {
		if status, body := callAs(t, srv, viewer, http.MethodGet, path, ""); status != http.StatusForbidden {
			t.Errorf("a viewer reads %s: %d %s", path, status, body)
		}
		if status, body := asConsole(t, srv, http.MethodGet, path, ""); status != http.StatusOK {
			t.Errorf("the console reads %s: %d %s", path, status, body)
		}
	}
	if status, _ := callAs(t, srv, viewer, http.MethodPost, "/api/fleet/tasks", `{"name":"x","type":"script","targets":"PEERAAA1","script":"id"}`); status != http.StatusForbidden {
		t.Errorf("a viewer creates a task: %d", status)
	}
}

// The devices of a task are entered as text: device ids, group names,
// org:, group: and tag:. A name that is nothing is refused with the names
// it could not find, a support agent named by id is refused, and one a
// group brings in is left out.
func TestFleetTaskTargets(t *testing.T) {
	srv, database := fleetServer(t)
	if err := database.UpdatePeerTags("PEERBBB2", "lab"); err != nil {
		t.Fatal(err)
	}
	makeCompanion(t, database, "SUPPORT9")
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-a", DeviceID: "SUPPORT9"}); err != nil {
		t.Fatal(err)
	}
	base := map[string]any{"name": "Who am I", "type": "script", "script": "whoami", "schedule_type": "once", "schedule_value": "2099-01-01T10:00"}
	with := func(targets string) map[string]any {
		body := map[string]any{"targets": targets}
		for k, v := range base {
			body[k] = v
		}
		return body
	}
	status, out := createTask(t, srv, with("PEERAAA1, NOPE1234, group:Nothing"))
	if status != http.StatusBadRequest || !strings.Contains(out["error"].(string), "NOPE1234, group:Nothing") {
		t.Errorf("unknown names: %d %v", status, out)
	}
	status, out = createTask(t, srv, with("SUPPORT9"))
	if status != http.StatusForbidden || out["code"] != "support_agent_restricted" {
		t.Errorf("a support agent by id: %d %v", status, out)
	}
	for targets, want := range map[string]string{
		"PEERAAA1 PEERBBB2":            "PEERAAA1,PEERBBB2",
		"org:org-a":                    "PEERAAA1,PEERBBB2",
		"tag:lab":                      "PEERBBB2",
		"org:org-b, tag:lab, PEERCCC3": "PEERCCC3,PEERBBB2",
	} {
		status, out := createTask(t, srv, with(targets))
		if status != http.StatusCreated {
			t.Errorf("%q: %d %v", targets, status, out)
			continue
		}
		var got []string
		for _, d := range out["devices"].([]any) {
			got = append(got, d.(string))
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%q resolved to %v, want %s", targets, got, want)
		}
		if targets == "org:org-a" {
			if skipped := out["skipped"].([]any); len(skipped) != 1 || skipped[0] != "SUPPORT9" {
				t.Errorf("the organization's support agent is not named as left out: %v", skipped)
			}
			if task := out["task"].(map[string]any); task["org_id"] != "org-a" || task["targets"] != "org:org-a" {
				t.Errorf("the task keeps its text and organization: %v", task)
			}
		}
	}
	// A caller held to org-a with org.manage_devices cannot name org-b's device
	if err := database.SetRolePermission(auth.RoleOperator, auth.PermOrgManageDevices, true); err != nil {
		t.Fatal(err)
	}
	scoped := Identity{Username: "orgop", Role: auth.RoleOperator, OrgID: "org-a"}
	for _, targets := range []string{"PEERCCC3", "org:org-b"} {
		raw, _ := json.Marshal(with(targets))
		if status, body := callAs(t, srv, scoped, http.MethodPost, "/api/fleet/tasks", string(raw)); status != http.StatusBadRequest {
			t.Errorf("another organization's %s: %d %s", targets, status, body)
		}
	}
	raw, _ := json.Marshal(with("PEERAAA1"))
	if status, body := callAs(t, srv, scoped, http.MethodPost, "/api/fleet/tasks", string(raw)); status != http.StatusCreated {
		t.Fatalf("its own organization's device: %d %s", status, body)
	}
	// It sees only its organization's tasks
	status, body := callAs(t, srv, scoped, http.MethodGet, "/api/fleet/tasks", "")
	for _, task := range decode(t, body)["tasks"].([]any) {
		if org := task.(map[string]any)["org_id"]; org != "org-a" {
			t.Errorf("an organization's operator sees a task of %q", org)
		}
	}
	if status != http.StatusOK {
		t.Errorf("list: %d", status)
	}
}

// A task belongs to the organization of its devices. When an edit moves
// it to another organization's devices, it moves with them: the first
// organization's members no longer see it.
func TestFleetTaskEditMovesItsOrganization(t *testing.T) {
	srv, database := fleetServer(t)
	if err := database.SetRolePermission(auth.RoleOperator, auth.PermOrgManageDevices, true); err != nil {
		t.Fatal(err)
	}
	status, out := createTask(t, srv, map[string]any{"name": "Move", "type": "script", "script": "id", "targets": "PEERAAA1",
		"schedule_type": "once", "schedule_value": "2099-01-01T10:00"})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	id := strconv.FormatInt(int64(out["id"].(float64)), 10)
	status, text := asConsole(t, srv, http.MethodPut, "/api/fleet/tasks/"+id, `{"targets":"PEERCCC3"}`)
	if status != http.StatusOK {
		t.Fatalf("edit: %d %s", status, text)
	}
	if org := decode(t, text)["task"].(map[string]any)["org_id"]; org != "org-b" {
		t.Errorf("the task moved to org-b's device and stays in %q", org)
	}
	scoped := Identity{Username: "orgop", Role: auth.RoleOperator, OrgID: "org-a"}
	_, text = callAs(t, srv, scoped, http.MethodGet, "/api/fleet/tasks", "")
	if tasks := decode(t, text)["tasks"].([]any); len(tasks) != 0 {
		t.Errorf("org-a's operator still sees the task on org-b's device: %v", tasks)
	}
	if status, _ := callAs(t, srv, scoped, http.MethodGet, "/api/fleet/tasks/"+id, ""); status != http.StatusNotFound {
		t.Errorf("org-a's operator loads the task: %d", status)
	}
}

// A group whose name has a space is one target when it is the whole
// text, with or without group:, as the hint asks for names separated by
// commas. Several targets without commas still split at spaces.
func TestFleetTaskTargetsGroupNameWithSpace(t *testing.T) {
	srv, database := fleetServer(t)
	if err := database.CreateDeviceGroup(&db.DeviceGroup{GUID: "g-laptops", Name: "All laptops", SourceType: "tag", TagFilter: "laptop"}); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdatePeerTags("PEERBBB2", "laptop"); err != nil {
		t.Fatal(err)
	}
	base := map[string]any{"name": "Laptops", "type": "script", "script": "id", "schedule_type": "once", "schedule_value": "2099-01-01T10:00"}
	for targets, want := range map[string]string{
		"All laptops":           "PEERBBB2",
		"  all LAPTOPS ":        "PEERBBB2",
		"group:All laptops":     "PEERBBB2",
		"PEERAAA1 PEERCCC3":     "PEERAAA1,PEERCCC3",
		"All laptops, PEERAAA1": "PEERBBB2,PEERAAA1",
	} {
		body := map[string]any{"targets": targets}
		for k, v := range base {
			body[k] = v
		}
		status, out := createTask(t, srv, body)
		if status != http.StatusCreated {
			t.Errorf("%q: %d %v", targets, status, out)
			continue
		}
		var got []string
		for _, d := range out["devices"].([]any) {
			got = append(got, d.(string))
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%q resolved to %v, want %s", targets, got, want)
		}
	}
}

// A task runs only on devices its creator could name. A tag, group or
// organization that also takes in devices the creator doesn't see brings
// in none of them: not when the task starts right away, and not when its
// schedule starts it later (without a request, so only the task's
// organization holds it).
func TestFleetTaskRunsOnlyWhereItsCreatorSees(t *testing.T) {
	srv, database := fleetServer(t)
	for _, device := range []string{"PEERAAA1", "PEERCCC3"} {
		if err := database.UpdatePeerTags(device, "lab"); err != nil {
			t.Fatal(err)
		}
	}
	// Fleet tasks need org.manage_devices, which technicians don't hold by
	// default: this one is given it
	if err := database.SetRolePermission(auth.RoleOperator, auth.PermOrgManageDevices, true); err != nil {
		t.Fatal(err)
	}
	scoped := Identity{Username: "orgop", Role: auth.RoleOperator, OrgID: "org-a"}
	now := time.Now()
	at := now.Add(time.Hour).UTC().Format(time.RFC3339)
	for _, body := range []string{
		`{"name":"Now","type":"script","targets":"tag:lab","script":"whoami"}`,
		`{"name":"Later","type":"script","targets":"tag:lab","script":"whoami","schedule_type":"once","schedule_value":"` + at + `"}`,
	} {
		status, text := callAs(t, srv, scoped, http.MethodPost, "/api/fleet/tasks", body)
		if status != http.StatusCreated {
			t.Fatalf("create %s: %d %s", body, status, text)
		}
		if devices := decode(t, text)["devices"].([]any); len(devices) != 1 || devices[0] != "PEERAAA1" {
			t.Errorf("%s resolved to %v, want PEERAAA1 only", body, devices)
		}
	}
	srv.runDueFleetTasks(now.Add(2 * time.Hour))
	if got := len(commandsNamed(t, database, "PEERAAA1", "fleet.run")); got != 2 {
		t.Errorf("org-a's device got %d fleet.run commands, want 2 (the task now and the scheduled one)", got)
	}
	if got := commandsNamed(t, database, "PEERCCC3", "fleet.run"); len(got) != 0 {
		t.Errorf("org-b's device got %d fleet.run commands from org-a's tasks", len(got))
	}

	// The same for a workflow's schedule
	wf := `{"name":"Nightly","nodes":[
		{"id":"n1","type":"trigger_schedule","config":{"targets":"tag:lab","cron":"* * * * *"}},
		{"id":"n2","type":"action_script","config":{"script":"hostname","shell":"bash"}}
	],"connections":[{"id":"c1","from":"n1","to":"n2"}]}`
	if status, text := callAs(t, srv, scoped, http.MethodPost, "/api/fleet/workflows", wf); status != http.StatusCreated {
		t.Fatalf("save workflow: %d %s", status, text)
	}
	srv.runScheduledWorkflows(now)
	if got := len(commandsNamed(t, database, "PEERAAA1", "fleet.run")); got != 3 {
		t.Errorf("org-a's device got %d fleet.run commands, want 3 with the workflow's", got)
	}
	if got := commandsNamed(t, database, "PEERCCC3", "fleet.run"); len(got) != 0 {
		t.Errorf("org-b's device got %d fleet.run commands from org-a's workflow", len(got))
	}
}

// Running a task queues one fleet.run per device and one run row each;
// the devices' answers set the runs and the task's status. A "running"
// answer keeps the command open and stops handing it out; a failed run
// goes again while retries are left; a device answers only its own
// commands.
func TestFleetTaskRunsOnDevices(t *testing.T) {
	srv, database := fleetServer(t)
	status, out := createTask(t, srv, map[string]any{
		"name": "Disk", "type": "script", "targets": "PEERAAA1, PEERBBB2", "script": "df -h", "retries": 1, "timeout_seconds": "120",
		"created_by": "alice",
	})
	if status != http.StatusCreated || out["queued"].(float64) != 2 {
		t.Fatalf("create: %d %v", status, out)
	}
	taskID := int64(out["id"].(float64))
	commands := map[string]*db.TelemetryCommand{}
	for _, device := range []string{"PEERAAA1", "PEERBBB2"} {
		list := commandsNamed(t, database, device, fleetRunCommand)
		if len(list) != 1 {
			t.Fatalf("%s has %d fleet.run commands", device, len(list))
		}
		commands[device] = list[0]
		var args fleetRunArgs
		if err := json.Unmarshal([]byte(list[0].Args), &args); err != nil || args.TaskID != taskID || args.RunID == 0 ||
			args.Type != "script" || args.Script != "df -h" || args.Shell != "auto" || args.Timeout != 120 ||
			!strings.Contains(list[0].Args, `"timeout_seconds":120`) {
			t.Errorf("args of %s: %s", device, list[0].Args)
		}
	}
	task, _ := database.Fleet().GetFleetTask(taskID)
	if task.Status != "pending" || task.CreatedBy != "alice" || task.LastRun == "" {
		t.Errorf("after queueing: %+v", task)
	}

	a, b := commands["PEERAAA1"], commands["PEERBBB2"]
	// B cannot answer A's command
	deviceAnswers(t, srv, "PEERBBB2", map[string]any{"id": a.ID, "status": "ok", "result": map[string]any{"exit_code": 0, "output": "forged"}})
	if runs, _ := database.Fleet().ListFleetRuns(taskID, 0); runs[0].Status != "pending" {
		t.Fatalf("another device answered A's run: %+v", runs[0])
	}

	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": a.ID, "status": "running", "result": map[string]any{"run_id": 1, "started_at": "2026-11-27T10:00:00Z"}})
	if left := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(left) != 0 {
		t.Error("a running command is handed out again")
	}
	if task, _ := database.Fleet().GetFleetTask(taskID); task.Status != "running" {
		t.Errorf("one device running: %s", task.Status)
	}
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": a.ID, "status": "ok", "result": map[string]any{
		"run_id": 1, "exit_code": 0, "output": "C: 40% used", "started_at": "2026-11-27T10:00:00Z", "finished_at": "2026-11-27T10:00:05Z"}})
	deviceAnswers(t, srv, "PEERBBB2", map[string]any{"id": b.ID, "status": "ok", "result": map[string]any{"exit_code": 2, "output": "df: no"}})

	runs, _ := database.Fleet().ListFleetRuns(taskID, 0)
	if runs[0].Status != "success" || runs[0].Output != "C: 40% used" || runs[0].FinishedAt.String() != "2026-11-27T10:00:05.000Z" {
		t.Errorf("A's run: %+v", runs[0])
	}
	// B failed with retries left: attempt 2 is queued
	if runs[1].Status != "pending" || runs[1].Attempt != 2 || runs[1].CommandID == b.ID {
		t.Fatalf("B's run after a failure with a retry left: %+v", runs[1])
	}
	if again := commandsNamed(t, database, "PEERBBB2", fleetRunCommand); len(again) != 1 || again[0].ID != runs[1].CommandID {
		t.Fatalf("B's retry command: %+v", again)
	}
	// The old command takes no answer any more
	deviceAnswers(t, srv, "PEERBBB2", map[string]any{"id": b.ID, "status": "ok", "result": map[string]any{"exit_code": 0}})
	if runs, _ := database.Fleet().ListFleetRuns(taskID, 0); runs[1].Status != "pending" {
		t.Errorf("an answer to the first attempt closed the second: %+v", runs[1])
	}
	deviceAnswers(t, srv, "PEERBBB2", map[string]any{"id": runs[1].CommandID, "status": "timeout", "result": map[string]any{"output": "still running"}})
	runs, _ = database.Fleet().ListFleetRuns(taskID, 0)
	if runs[1].Status != "timeout" || runs[1].Attempt != 2 {
		t.Errorf("B after its last attempt: %+v", runs[1])
	}
	if task, _ := database.Fleet().GetFleetTask(taskID); task.Status != "failed" {
		t.Errorf("one device timed out: %s", task.Status)
	}

	status, body := asConsole(t, srv, http.MethodGet, "/api/fleet/tasks/"+strconv.FormatInt(taskID, 10)+"/output", "")
	output := decode(t, body)
	if status != http.StatusOK || !strings.Contains(output["output"].(string), "[PEERAAA1 (host-a)] success, exit code 0\nC: 40% used") ||
		len(output["runs"].([]any)) != 2 {
		t.Errorf("output: %d %s", status, body)
	}
	status, body = asConsole(t, srv, http.MethodGet, "/api/fleet/tasks?status=failed", "")
	if list := decode(t, body)["tasks"].([]any); status != http.StatusOK || len(list) != 1 {
		t.Errorf("failed tasks: %s", body)
	}
	if status, body = asConsole(t, srv, http.MethodGet, "/api/fleet/tasks?device_id=PEERCCC3", ""); len(decode(t, body)["tasks"].([]any)) != 0 {
		t.Errorf("tasks of PEERCCC3: %s", body)
	}

	// Retry: the timed out run goes again; with none failed there is nothing to retry
	status, body = asConsole(t, srv, http.MethodPost, "/api/fleet/tasks/"+strconv.FormatInt(taskID, 10)+"/retry", "")
	if status != http.StatusOK || decode(t, body)["queued"].(float64) != 1 {
		t.Fatalf("retry: %d %s", status, body)
	}
	runs, _ = database.Fleet().ListFleetRuns(taskID, 0)
	if runs[1].Status != "pending" || runs[1].Attempt != 3 {
		t.Errorf("after the retry: %+v", runs[1])
	}
	if status, _ = asConsole(t, srv, http.MethodPost, "/api/fleet/tasks/"+strconv.FormatInt(taskID, 10)+"/retry", ""); status != http.StatusBadRequest {
		t.Errorf("a retry without failed runs: %d", status)
	}

	// Delete takes back the command no device picked up
	if status, _ = asConsole(t, srv, http.MethodDelete, "/api/fleet/tasks/"+strconv.FormatInt(taskID, 10), ""); status != http.StatusOK {
		t.Fatalf("delete: %d", status)
	}
	if left := commandsNamed(t, database, "PEERBBB2", fleetRunCommand); len(left) != 0 {
		t.Errorf("commands of a deleted task: %+v", left)
	}
}

// A task for a support agent's group never reaches the agent, and a
// device that has not finished an earlier run of the task is not queued
// again by the next one.
func TestFleetTaskSkipsSupportAgentsAndBusyDevices(t *testing.T) {
	srv, database := fleetServer(t)
	makeCompanion(t, database, "SUPPORT9")
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-a", DeviceID: "SUPPORT9"}); err != nil {
		t.Fatal(err)
	}
	status, out := createTask(t, srv, map[string]any{"name": "Every minute", "type": "update", "targets": "org:org-a",
		"schedule_type": "cron", "schedule_value": "* * * * *"})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	taskID := int64(out["id"].(float64))
	task, _ := database.Fleet().GetFleetTask(taskID)
	if task.NextRun == "" || task.Batch != 0 {
		t.Fatalf("a cron task before its time: %+v", task)
	}
	next, _ := time.Parse(time.RFC3339, task.NextRun)
	srv.fleetTick(next)
	task, _ = database.Fleet().GetFleetTask(taskID)
	if task.Batch != 1 || task.NextRun <= next.UTC().Format(time.RFC3339) {
		t.Fatalf("after its time: %+v", task)
	}
	if got := commandsNamed(t, database, "SUPPORT9", fleetRunCommand); len(got) != 0 {
		t.Errorf("the support agent got %d commands", len(got))
	}
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 1 {
		t.Fatalf("PEERAAA1 got %d commands", len(got))
	}
	// The next minute: both devices still have the first run open
	next2, _ := time.Parse(time.RFC3339, task.NextRun)
	srv.fleetTick(next2)
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 1 {
		t.Errorf("a second run queued %d commands for a device that has not finished the first", len(got))
	}
}

// With several instances, a round of the scheduler on one that doesn't
// hold its lease queues nothing; the lease holder's round queues the due
// task.
func TestFleetSchedulerRunsOnlyOnTheLeaseHolder(t *testing.T) {
	srv, database := fleetServer(t)
	status, out := createTask(t, srv, map[string]any{"name": "Every minute", "type": "update", "targets": "PEERAAA1",
		"schedule_type": "cron", "schedule_value": "* * * * *"})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	task, _ := database.Fleet().GetFleetTask(int64(out["id"].(float64)))
	next, _ := time.Parse(time.RFC3339, task.NextRun)

	srv.SetFleetLease(func() bool { return false })
	srv.fleetTick(next)
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 0 {
		t.Fatalf("without the lease the round queued %d commands", len(got))
	}
	srv.SetFleetLease(func() bool { return true })
	srv.fleetTick(next)
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 1 {
		t.Errorf("with the lease the round queued %d commands, want 1", len(got))
	}
}

// A task whose devices can't be read when its time comes stays due and
// starts as soon as they can.
func TestFleetSchedulerWaitsForReadableDevices(t *testing.T) {
	srv, database := fleetServer(t)
	if err := database.UpdatePeerTags("PEERAAA1", "kiosk"); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	status, out := createTask(t, srv, map[string]any{"name": "Once", "type": "update", "targets": "PEERBBB2, tag:kiosk",
		"schedule_type": "once", "schedule_value": at.Format(time.RFC3339)})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	for _, c := range []struct {
		fails string
		want  int
	}{{"tags", 0}, {"", 1}} {
		srv.db = unreadableGroups{database.(*db.SQLiteDB), c.fails}
		srv.fleetTick(at.Add(time.Minute))
		for _, device := range []string{"PEERAAA1", "PEERBBB2"} {
			if got := commandsNamed(t, database, device, fleetRunCommand); len(got) != c.want {
				t.Errorf("%q unreadable: %d commands for %s, want %d", c.fails, len(got), device, c.want)
			}
		}
	}
}

// The scheduler closes a run its device can no longer answer as timed
// out.
func TestFleetSchedulerClosesStaleRuns(t *testing.T) {
	srv, database := fleetServer(t)
	status, out := createTask(t, srv, map[string]any{"name": "T", "type": "restart", "targets": "PEERAAA1"})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	taskID := int64(out["id"].(float64))
	command := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)[0]
	// The device started it and then restarted: the command expires
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": command.ID, "status": "running", "result": map[string]any{}})
	if err := database.MarkTelemetryCommandRunning("PEERAAA1", command.ID, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	srv.fleetTick(time.Now())
	runs, _ := database.Fleet().ListFleetRuns(taskID, 0)
	if len(runs) != 1 || runs[0].Status != "timeout" {
		t.Errorf("a run whose command expired: %+v", runs)
	}
}

// While the devices of a group or a tag can't be read, a device keeps the
// resources it has, and a target text is refused whole.
func TestFleetNeverTakesAFailedReadAsNoDevices(t *testing.T) {
	srv, database := fleetServer(t)
	real := database.(*db.SQLiteDB)
	if err := database.UpdatePeerTags("PEERAAA1", "kiosk"); err != nil {
		t.Fatal(err)
	}
	lab := &db.DeviceGroup{Name: "Lab", SourceType: "manual"}
	kiosks := &db.DeviceGroup{Name: "Kiosks", SourceType: "tag", TagFilter: "kiosk"}
	for _, g := range []*db.DeviceGroup{lab, kiosks} {
		if err := database.CreateDeviceGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	if err := real.SetDeviceGroupPeers(lab.GUID, []string{"PEERAAA1"}); err != nil {
		t.Fatal(err)
	}
	for _, group := range []string{"Lab", "Kiosks"} {
		if status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a",
			`{"name":"Printer","type":"printer","address":"`+group+`","scope":"group","scope_value":"`+group+`"}`); status != http.StatusCreated {
			t.Fatalf("create: %d %s", status, body)
		}
	}
	lists := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand)
	last := lists[len(lists)-1]
	var args fleetResourcesArgs
	if err := json.Unmarshal([]byte(last.Args), &args); err != nil || len(args.Resources) != 2 {
		t.Fatalf("args: %s", last.Args)
	}
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": last.ID, "status": "ok", "result": map[string]any{"revision": args.Revision, "items": []any{}}})
	before := len(commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand))

	for fails, targets := range map[string]string{"": "PEERBBB2, tag:kiosk, Lab", "groups": "PEERBBB2, Lab", "members": "PEERBBB2, group:Lab", "tags": "PEERBBB2, tag:kiosk"} {
		srv.db = unreadableGroups{SQLiteDB: real, fails: fails}
		delete(srv.fleet.synced, "PEERAAA1")
		srv.fleetHeartbeat("PEERAAA1")
		if got := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand); len(got) != before {
			t.Errorf("%q unreadable: the device gets another list: %s", fails, got[len(got)-1].Args)
		}
		want := http.StatusInternalServerError
		if fails == "" {
			want = http.StatusOK
		}
		if status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/targets/resolve", `{"targets":"`+targets+`"}`); status != want {
			t.Errorf("%q unreadable: %s resolves to %d %s, want %d", fails, targets, status, body, want)
		}
	}
}

// Resources go to the devices of the organization as their full list; a
// device that applied the current list is not sent it again, a change
// sends it again, and the list shows how many devices applied it.
func TestFleetResourcesReachDevices(t *testing.T) {
	srv, database := fleetServer(t)
	makeCompanion(t, database, "SUPPORT9")
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-a", DeviceID: "SUPPORT9"}); err != nil {
		t.Fatal(err)
	}
	status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a",
		`{"name":"Office printer","type":"printer","address":"\\\\srv\\office","scope":"org","scope_value":""}`)
	if status != http.StatusCreated || decode(t, body)["queued"].(float64) != 2 {
		t.Fatalf("create: %d %s", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a", `{"name":"x","type":"fax","address":"y"}`); status != http.StatusBadRequest {
		t.Errorf("an unknown type: %d %s", status, body)
	}
	if status, _ := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/nope", `{"name":"x","type":"dns","address":"1.1.1.1"}`); status != http.StatusNotFound {
		t.Errorf("an unknown organization: %d", status)
	}
	if status, _ := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a", `{"name":"x","type":"dns","address":"1.1.1.1","scope":"device","scope_value":"PEERCCC3"}`); status != http.StatusBadRequest {
		t.Errorf("a device of another organization: %d", status)
	}
	if got := commandsNamed(t, database, "SUPPORT9", fleetResourcesCommand); len(got) != 0 {
		t.Error("the support agent got resources")
	}
	if got := commandsNamed(t, database, "PEERCCC3", fleetResourcesCommand); len(got) != 0 {
		t.Error("a device of another organization got resources")
	}
	cmd := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand)
	if len(cmd) != 1 {
		t.Fatalf("PEERAAA1 has %d resource lists", len(cmd))
	}
	var args fleetResourcesArgs
	if err := json.Unmarshal([]byte(cmd[0].Args), &args); err != nil || len(args.Resources) != 1 ||
		args.Resources[0].Address != `\\srv\office` || args.Revision != db.FleetResourceRevision(args.Resources) {
		t.Fatalf("args: %s", cmd[0].Args)
	}
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": cmd[0].ID, "status": "ok", "result": map[string]any{
		"revision": args.Revision, "items": []map[string]any{{"id": args.Resources[0].ID, "status": "ok"}}}})

	status, body = asConsole(t, srv, http.MethodGet, "/api/fleet/resources/org-a", "")
	list := decode(t, body)["resources"].([]any)
	res := list[0].(map[string]any)
	if status != http.StatusOK || len(list) != 1 || res["devices"].(float64) != 3 || res["applied"].(float64) != 1 {
		// SUPPORT9 is in the organization: it counts but never applies
		t.Errorf("list: %d %s", status, body)
	}

	// A heartbeat of the device that applied it queues nothing, nor one of
	// the device that has its list on the way
	srv.fleetHeartbeat("PEERAAA1")
	srv.fleetHeartbeat("PEERBBB2")
	if got := commandsNamed(t, database, "PEERBBB2", fleetResourcesCommand); len(got) != 1 {
		t.Errorf("a list on its way was queued again: %d", len(got))
	}
	if got := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand); len(got) != 0 {
		t.Errorf("an applied list was queued again: %d", len(got))
	}
	// A change goes out again, to both
	id := strconv.FormatInt(int64(res["id"].(float64)), 10)
	status, body = asConsole(t, srv, http.MethodPut, "/api/fleet/resources/org-a/"+id,
		`{"name":"Office printer","type":"printer","address":"\\\\srv\\office2","scope":"org","scope_value":""}`)
	if status != http.StatusOK || decode(t, body)["queued"].(float64) != 2 {
		t.Fatalf("update: %d %s", status, body)
	}
	if got := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand); len(got) != 1 || !strings.Contains(got[0].Args, `office2`) {
		t.Errorf("after the change: %+v", got)
	}
	// Deleting it sends the empty list to each device
	if status, _ := asConsole(t, srv, http.MethodDelete, "/api/fleet/resources/org-a/"+id, ""); status != http.StatusOK {
		t.Fatalf("delete: %d", status)
	}
	got := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand)
	if len(got) == 0 || !strings.Contains(got[len(got)-1].Args, `"resources":[]`) {
		t.Errorf("after the delete: %+v", got)
	}
	// Another organization's member may not read org-a's resources
	outsider := Identity{Username: "outsider", Role: auth.RoleOperator}
	if status, _ := callAs(t, srv, outsider, http.MethodGet, "/api/fleet/resources/org-a", ""); status != http.StatusForbidden {
		t.Errorf("a non-member reads the resources: %d", status)
	}
}

// Scans queue fleet.compliance; the device's answer gives the score
// (passed / all * 100) and the issues; the list shows every device of
// the organization, unscanned ones without a score.
func TestFleetCompliance(t *testing.T) {
	srv, database := fleetServer(t)
	makeCompanion(t, database, "SUPPORT9")
	if status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/compliance/SUPPORT9/scan", "{}"); status != http.StatusForbidden ||
		!strings.Contains(body, "support_agent_restricted") {
		t.Errorf("scan a support agent: %d %s", status, body)
	}
	if status, _ := asConsole(t, srv, http.MethodPost, "/api/fleet/compliance/NOPE1234/scan", "{}"); status != http.StatusNotFound {
		t.Errorf("scan an unknown device: %d", status)
	}
	if status, _ := asConsole(t, srv, http.MethodPost, "/api/fleet/compliance/PEERAAA1/remediate", `{"action":"auto"}`); status != http.StatusAccepted {
		t.Fatalf("remediate: %d", status)
	}
	cmd := commandsNamed(t, database, "PEERAAA1", fleetComplianceCommand)
	if len(cmd) != 1 || cmd[0].Args != `{"remediate":true}` {
		t.Fatalf("command: %+v", cmd)
	}
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": cmd[0].ID, "status": "ok", "result": map[string]any{
		"software": []map[string]any{{"name": "7-Zip", "version": "24.08", "publisher": "Igor Pavlov"}},
		"checks": []map[string]any{
			{"key": "firewall", "ok": true}, {"key": "disk_encryption", "ok": false, "detail": "off"},
			{"key": "os_updates", "ok": true}, {"key": "antivirus", "ok": true}, {"key": "screen_lock", "ok": false},
		}}})
	status, body := asConsole(t, srv, http.MethodGet, "/api/fleet/compliance?org_id=org-a", "")
	devices := decode(t, body)["devices"].([]any)
	if status != http.StatusOK || len(devices) != 2 {
		t.Fatalf("list: %d %s", status, body)
	}
	byID := map[string]map[string]any{}
	for _, d := range devices {
		row := d.(map[string]any)
		byID[row["device_id"].(string)] = row
	}
	if a := byID["PEERAAA1"]; a["score"].(float64) != 60 || a["issues"].(float64) != 2 || a["last_scan"] == "" || a["hostname"] != "host-a" {
		t.Errorf("scanned device: %v", a)
	}
	if b := byID["PEERBBB2"]; b["score"] != nil || b["last_scan"] != "" {
		t.Errorf("unscanned device: %v", b)
	}
	status, body = asConsole(t, srv, http.MethodGet, "/api/fleet/compliance/PEERAAA1", "")
	if one := decode(t, body); status != http.StatusOK || len(one["software"].([]any)) != 1 || len(one["checks"].([]any)) != 5 {
		t.Errorf("device: %d %s", status, body)
	}

	// The daily scan asks every device of an organization once
	if n := srv.scheduleFleetScans(time.Now(), false); n != 2 {
		t.Errorf("the daily scan queued %d, want PEERBBB2 and PEERCCC3", n)
	}
	if n := srv.scheduleFleetScans(time.Now(), false); n != 0 {
		t.Errorf("a second daily round queued %d", n)
	}
	if n := srv.scheduleFleetScans(time.Now().Add(25*time.Hour), false); n != 3 {
		t.Errorf("a day later the round queued %d", n)
	}
}

// A workflow walks from its triggers: the OS check narrows the devices,
// the script step makes one task for what is left, a dry run only says
// so, and steps that cannot run say that they do not.
func TestFleetWorkflowExecute(t *testing.T) {
	srv, database := fleetServer(t)
	// alice may message devices, which the workflow's "Send message" step needs
	srv.SetFleetPermission(func(_ context.Context, account, _, perm string) (bool, error) {
		return account == "alice" && perm == auth.PermDeviceRespond, nil
	})
	wf := `{"name":"Patch Windows","created_by":"alice","nodes":[
		{"id":"n1","type":"trigger_manual","category":"trigger","label":"Start","x":0,"y":0,"config":{"targets":"PEERAAA1, PEERBBB2"}},
		{"id":"n2","type":"cond_os","category":"condition","label":"Windows only","config":{"os":"windows"}},
		{"id":"n3","type":"action_script","category":"action","label":"Update","config":{"script":"winget upgrade --all","shell":"powershell"}},
		{"id":"n4","type":"action_message","category":"action","label":"Tell","config":{"message":"hi"}}
	],"connections":[{"id":"c5","from":"n1","to":"n2"},{"id":"c6","from":"n2","to":"n3"},{"id":"c7","from":"n3","to":"n4"}]}`
	status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows", wf)
	if status != http.StatusCreated {
		t.Fatalf("save: %d %s", status, body)
	}
	id := strconv.FormatInt(int64(decode(t, body)["id"].(float64)), 10)
	status, body = asConsole(t, srv, http.MethodGet, "/api/fleet/workflows/"+id, "")
	if data := decode(t, body)["data"].(map[string]any); status != http.StatusOK || len(data["nodes"].([]any)) != 4 || data["name"] != "Patch Windows" {
		t.Fatalf("load: %d %s", status, body)
	}
	if status, _ := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows", `{"name":"Bad","nodes":[{"id":"n1","type":"rocket"}],"connections":[]}`); status != http.StatusBadRequest {
		t.Errorf("an unknown step: %d", status)
	}

	status, body = asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/"+id+"/execute", `{"dry_run":true}`)
	dry := decode(t, body)
	output, _ := dry["output"].(string)
	if status != http.StatusOK || !strings.Contains(output, "Windows only: 1 device (PEERAAA1) on windows") ||
		!strings.Contains(output, "Tell: sends a message to every notification channel that takes workflow messages") || !strings.Contains(output, "1 tasks would start") {
		t.Errorf("dry run: %d %s", status, body)
	}
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 0 {
		t.Fatal("a dry run queued a command")
	}

	status, body = asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/"+id+"/execute", `{"dry_run":false}`)
	if status != http.StatusOK || len(decode(t, body)["tasks"].([]any)) != 1 {
		t.Fatalf("run: %d %s", status, body)
	}
	got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)
	if len(got) != 1 || !strings.Contains(got[0].Args, "winget upgrade --all") {
		t.Errorf("PEERAAA1: %+v", got)
	}
	if other := commandsNamed(t, database, "PEERBBB2", fleetRunCommand); len(other) != 0 {
		t.Errorf("the Linux device got the Windows step: %+v", other)
	}
	status, body = asConsole(t, srv, http.MethodGet, "/api/fleet/workflows/"+id+"/history", "")
	if history := decode(t, body)["history"].([]any); status != http.StatusOK || len(history) != 2 {
		t.Errorf("history: %d %s", status, body)
	}

	// A trigger without devices stops the run with a 400 and queues nothing
	status, body = asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/draft/execute", `{"dry_run":false,
		"nodes":[{"id":"n1","type":"trigger_manual","config":{}},{"id":"n2","type":"action_restart","config":{"service":"spooler"}}],
		"connections":[{"from":"n1","to":"n2"}]}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "set the devices") {
		t.Errorf("a trigger without devices: %d %s", status, body)
	}
}

// Workflows of a chain use the same step IDs, and each runs its own script on
// its own devices. Two paths to one step still make one task.
func TestFleetWorkflowChainRunsEachScript(t *testing.T) {
	srv, database := fleetServer(t)
	second := &db.FleetWorkflow{Name: "Second", CreatedBy: "alice",
		Nodes:       `[{"id":"n1","type":"trigger_manual","config":{"targets":"PEERBBB2"}},{"id":"n2","type":"action_script","config":{"script":"echo second"}}]`,
		Connections: `[{"from":"n1","to":"n2"}]`}
	if err := srv.db.Fleet().CreateFleetWorkflow(second); err != nil {
		t.Fatal(err)
	}
	status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/draft/execute", `{"dry_run":false,
		"nodes":[{"id":"n1","type":"trigger_manual","config":{"targets":"PEERAAA1"}},{"id":"n4","type":"trigger_manual","config":{"targets":"PEERAAA1"}},
			{"id":"n2","type":"action_script","config":{"script":"echo first"}},
			{"id":"n3","type":"result_chain","config":{"workflow_id":"`+strconv.FormatInt(second.ID, 10)+`"}}],
		"connections":[{"from":"n1","to":"n2"},{"from":"n4","to":"n2"},{"from":"n1","to":"n3"}]}`)
	if status != http.StatusOK || len(decode(t, body)["tasks"].([]any)) != 2 {
		t.Fatalf("run: %d %s", status, body)
	}
	for device, script := range map[string]string{"PEERAAA1": "echo first", "PEERBBB2": "echo second"} {
		if got := commandsNamed(t, database, device, fleetRunCommand); len(got) != 1 || !strings.Contains(got[0].Args, script) {
			t.Errorf("%s: %+v, want one command with %q", device, got, script)
		}
	}
}

// The availability probe of the console finds the fleet routes.
func TestFleetIsAvailable(t *testing.T) {
	srv, _ := fleetServer(t)
	if status, body := asConsole(t, srv, http.MethodGet, "/api/fleet/tasks", ""); status != http.StatusOK || !strings.Contains(body, `"tasks":[]`) {
		t.Errorf("GET /api/fleet/tasks: %d %s", status, body)
	}
}

// A verified heartbeat of a device of an organization with resources gets
// its list in the sealed answer.
func TestFleetResourcesGoOutWithTheHeartbeat(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, responsePriv := newConnectionModeFixture(t)
	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-h", Name: "H", Slug: "h", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-h", DeviceID: deviceID}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.Fleet().CreateFleetResource(&db.FleetResource{OrgID: "org-h", Name: "DNS", Type: "dns", Address: "9.9.9.9", Scope: "org", Active: true}); err != nil {
		t.Fatal(err)
	}
	payload := desktopIdentity(deviceID, deviceUUID, "")
	resp := postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, 1, payload, responsePub))
	sealed := openSealedHeartbeat(t, srv, resp, responsePriv)
	commands, _ := sealed["telemetry_commands"].([]any)
	if len(commands) != 1 {
		t.Fatalf("telemetry_commands %v, want the resource list", sealed["telemetry_commands"])
	}
	cmd := commands[0].(map[string]any)
	args, _ := cmd["args"].(map[string]any)
	if cmd["command"] != fleetResourcesCommand || args["revision"] == "" || len(args["resources"].([]any)) != 1 {
		t.Errorf("command %v", cmd)
	}
}

// What the server queues by itself writes no audit entry per device: the
// daily scan and the resource rollout reach every device of every
// organization, which would flood the security audit. What someone asks
// for is audited once per action, with who asked.
func TestFleetAuditsActionsNotDevices(t *testing.T) {
	srv, database := fleetServer(t)
	count := func() map[audit.Action]int {
		out := map[audit.Action]int{}
		for _, e := range srv.auditLog.Recent(500) {
			out[e.Action]++
		}
		return out
	}
	before := count()

	if n := srv.scheduleFleetScans(time.Now(), false); n != 3 {
		t.Fatalf("the daily scan queued %d", n)
	}
	srv.fleetTick(time.Now())
	if got := count(); got[audit.ActionTelemetryCommandQueued] != before[audit.ActionTelemetryCommandQueued] || len(got) != len(before) {
		t.Errorf("the daily scan wrote audit entries: %v, before %v", got, before)
	}

	if status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a", `{"name":"DNS","type":"dns","address":"1.1.1.1"}`); status != http.StatusCreated {
		t.Fatalf("resource: %d %s", status, body)
	}
	if status, out := createTask(t, srv, map[string]any{"name": "All", "type": "update", "targets": "org:org-a"}); status != http.StatusCreated || out["queued"].(float64) != 2 {
		t.Fatalf("task: %d %v", status, out)
	}
	if status, _ := asConsole(t, srv, http.MethodPost, "/api/fleet/compliance/PEERAAA1/scan", "{}"); status != http.StatusAccepted {
		t.Fatalf("scan: %d", status)
	}
	got := count()
	if got[audit.ActionTelemetryCommandQueued] != 0 {
		t.Errorf("%d telemetry_command_queued entries for fleet work, want none", got[audit.ActionTelemetryCommandQueued])
	}
	for _, action := range []audit.Action{audit.ActionFleetResourceChanged, audit.ActionFleetTaskCreated, audit.ActionFleetScanRequested} {
		if got[action] != 1 {
			t.Errorf("%s written %d times, want once", action, got[action])
		}
	}
	for _, e := range srv.auditLog.RecentByAction(audit.ActionFleetTaskCreated, 5) {
		if e.Actor != consoleBridge.Username || e.Details["devices_queued"] != "2" || e.Details["targets"] != "org:org-a" {
			t.Errorf("task entry %+v", e)
		}
	}
	if pending, _ := database.GetPendingTelemetryCommands("PEERAAA1", 20); len(pending) < 3 {
		t.Errorf("PEERAAA1 has %d commands, want the scans, the resources and the task", len(pending))
	}
}

func TestManagedCompanionFleetTasksAndTelemetry(t *testing.T) {
	srv, device, uuid, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	identity := desktopIdentity(device, uuid, "incoming-only")
	identity["product_sku"] = "neodesk-support"
	identity["companion"] = true
	identity["fleet_admin"] = true
	heartbeat := func(seq uint64) map[string]any {
		t.Helper()
		sealed := sealClientHeartbeat(t, srv, device, priv, seq, identity, responsePub)
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, device, uuid, sealed), responsePriv)
	}
	heartbeat(1)
	taskScripts := map[string]string{
		"script": "whoami", "restart": "", "update": "", "install": "htop",
		"file_deploy": `{"url":"https://example.com/file","path":"C:\\Test\\file"}`,
		"registry":    "Windows Registry Editor Version 5.00",
	}
	for kind, script := range taskScripts {
		t.Run(kind, func(t *testing.T) {
			status, out := createTask(t, srv, map[string]any{
				"name": kind, "type": kind, "script": script, "targets": device,
			})
			if status != http.StatusCreated || out["queued"] != float64(1) {
				t.Fatalf("create task: %d %v", status, out)
			}
		})
	}
	status, response := asConsole(t, srv, http.MethodPost, "/api/peers/"+device+"/telemetry/command",
		`{"command":"collect.hardware"}`)
	if status != http.StatusAccepted {
		t.Errorf("queue telemetry: %d %s", status, response)
	}
	status, response = asConsole(t, srv, http.MethodPost, "/api/fleet/compliance/"+device+"/scan", "{}")
	if status != http.StatusAccepted {
		t.Errorf("queue compliance: %d %s", status, response)
	}
	delivered := heartbeat(2)
	commands, _ := delivered["telemetry_commands"].([]any)
	for _, raw := range commands {
		command := raw.(map[string]any)
		if command["command"] == fleetRunCommand {
			args := command["args"].(map[string]any)
			delete(taskScripts, args["type"].(string))
		}
	}
	if len(taskScripts) != 0 || !strings.Contains(fmt.Sprint(commands), "collect.hardware") ||
		!strings.Contains(fmt.Sprint(commands), fleetComplianceCommand) {
		t.Errorf("sealed heartbeat missed tasks %v or telemetry: %v", taskScripts, commands)
	}

	status, response = asConsole(t, srv, http.MethodGet, "/api/peers/"+device+"/telemetry", "")
	if status != http.StatusOK || !strings.Contains(response, `"companion":true`) ||
		!strings.Contains(response, `"fleet_admin":true`) {
		t.Errorf("telemetry identity: %d %s", status, response)
	}
}

func TestIncomingOnlyFleetRefusals(t *testing.T) {
	for _, test := range []struct {
		name, product, message string
		generic                bool
	}{
		{"generic", "neodesk-support", "Incoming-only builds cannot run fleet tasks", true},
		{"old support", "neodesk-support", "Update NeoDesk Companion to run fleet tasks", false},
		{"old companion", "neodesk-companion", "Update NeoDesk Companion to run fleet tasks", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv, device, uuid, priv, responsePub, _ := newConnectionModeFixture(t)
			identity := desktopIdentity(device, uuid, "incoming-only")
			identity["product_sku"] = test.product
			if test.generic {
				identity["companion"] = false
			}
			postHeartbeat(t, srv, device, uuid, sealClientHeartbeat(t, srv, device, priv, 1, identity, responsePub))
			status, out := createTask(t, srv, map[string]any{
				"name": "Script", "type": "script", "script": "whoami", "targets": device,
			})
			if status != http.StatusForbidden || out["code"] != "support_agent_restricted" ||
				!strings.Contains(fmt.Sprint(out["error"]), test.message) {
				t.Errorf("create task: %d %v", status, out)
			}
			url := "/api/peers/" + device + "/telemetry/command"
			status, body := asConsole(t, srv, http.MethodPost, url, `{"command":"collect.hardware"}`)
			if status != http.StatusForbidden || !strings.Contains(body, "support_agent_restricted") ||
				!strings.Contains(body, test.message) {
				t.Errorf("queue telemetry: %d %s", status, body)
			}
			status, body = asConsole(t, srv, http.MethodPost, url, `{"command":"collect.metrics"}`)
			if status != http.StatusAccepted {
				t.Errorf("queue metrics: %d %s", status, body)
			}
		})
	}
}

// Incoming-only SKUs from old clients require an update to take fleet work.
func TestCompanionUnderBothProductNames(t *testing.T) {
	srv, database := fleetServer(t)
	for device, sku := range map[string]string{"COMPOLD01": "neodesk-support", "COMPNEW01": "neodesk-companion", "DESKTOP01": "neodesk-desktop"} {
		if err := database.UpsertPeer(&db.Peer{ID: device, Hostname: device, OS: "Windows", Status: "OFFLINE"}); err != nil {
			t.Fatal(err)
		}
		if err := database.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: device, Kind: "identity", Status: "ok",
			Payload: `{"product_sku":"` + sku + `"}`, CollectedAt: httpx.StoredTime("2026-11-27T00:00:00Z")}); err != nil {
			t.Fatal(err)
		}
	}
	for device, want := range map[string]string{"COMPOLD01": fleetUpdateNeeded, "COMPNEW01": fleetUpdateNeeded, "DESKTOP01": ""} {
		if got := srv.fleetRestriction(device); got != want {
			t.Errorf("%s: restriction %q, want %q", device, got, want)
		}
	}
}

// "Send alert" and "Send message" publish what they say on the event bus,
// with the channels the step names, when the workflow runs: not on a dry
// run and not when the run is stopped by a problem.
func TestFleetWorkflowSendsAlertsAndMessages(t *testing.T) {
	srv, _ := fleetServer(t)
	bus := events.NewBus()
	srv.SetEventBus(bus)
	sub := bus.SubscribeBuffered("", 16)
	defer bus.Unsubscribe(sub)
	published := func() []events.Event {
		var out []events.Event
		for {
			select {
			case ev := <-sub.Ch:
				if ev.Type == events.EventWorkflowAlert || ev.Type == events.EventWorkflowMessage {
					out = append(out, ev)
				}
			default:
				return out
			}
		}
	}
	wf := func(dry bool, alertConfig string) string {
		return `{"dry_run":` + strconv.FormatBool(dry) + `,"name":"Disk watch","nodes":[
		{"id":"n1","type":"trigger_manual","config":{"targets":"PEERAAA1, PEERBBB2"}},
		{"id":"n2","type":"result_alert","label":"Tell ops","config":` + alertConfig + `},
		{"id":"n3","type":"action_message","label":"Note","config":{"message":"Disk check ran"}}
		],"connections":[{"from":"n1","to":"n2"},{"from":"n2","to":"n3"}]}`
	}
	alert := `{"message":"Disk nearly full","severity":"critical","channels":"ch_1, ch_2"}`

	status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/draft/execute", wf(true, alert))
	if status != http.StatusOK || !strings.Contains(body, "Tell ops: sends an alert to 2 notification channels") {
		t.Fatalf("dry run: %d %s", status, body)
	}
	if got := published(); len(got) != 0 {
		t.Fatalf("a dry run sent %d notices", len(got))
	}

	status, body = asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/draft/execute", wf(false, alert))
	if status != http.StatusOK {
		t.Fatalf("run: %d %s", status, body)
	}
	got := published()
	if len(got) != 2 {
		t.Fatalf("%d notices, want the alert and the message", len(got))
	}
	a, m := got[0], got[1]
	if a.Type != events.EventWorkflowAlert || a.Data["message"] != "Disk nearly full" || a.Data["severity"] != "critical" ||
		a.Data["channels"] != "ch_1,ch_2" || a.Data["devices"] != "PEERAAA1, PEERBBB2" || a.Data["workflow"] != "Disk watch" || a.Data["step"] != "Tell ops" {
		t.Errorf("alert: %+v", a.Data)
	}
	if m.Type != events.EventWorkflowMessage || m.Data["message"] != "Disk check ran" || m.Data["channels"] != "" || m.Data["severity"] != "" {
		t.Errorf("message: %+v", m.Data)
	}

	// a severity that is none of the three stops the run and sends nothing
	status, body = asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/draft/execute", wf(false, `{"message":"x","severity":"loud"}`))
	if status != http.StatusBadRequest || !strings.Contains(body, "the severity is info, warning or critical") {
		t.Errorf("a wrong severity: %d %s", status, body)
	}
	if got := published(); len(got) != 0 {
		t.Errorf("a stopped run sent %d notices", len(got))
	}
}

// The console resolves the devices of a maintenance window as a task's:
// Companions and empty groups count, unknown names are refused, and only
// the console may ask.
func TestResolveFleetTargetsForTheConsole(t *testing.T) {
	srv, database := fleetServer(t)
	makeCompanion(t, database, "SUPPORT9")
	if err := database.UpdatePeerTags("PEERBBB2", "lab"); err != nil {
		t.Fatal(err)
	}
	resolve := func(targets string) (int, map[string]any) {
		raw, _ := json.Marshal(map[string]any{"targets": targets})
		status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/targets/resolve", string(raw))
		return status, decode(t, body)
	}
	status, out := resolve("SUPPORT9, tag:lab, org:org-b")
	if status != http.StatusOK || fmt.Sprint(out["devices"]) != "[SUPPORT9 PEERBBB2 PEERCCC3]" {
		t.Errorf("Companion, tag and organization: %d %v", status, out)
	}
	status, out = resolve("tag:nobody-has-this")
	if status != http.StatusOK || fmt.Sprint(out["devices"]) != "[]" {
		t.Errorf("an empty tag: %d %v", status, out)
	}
	status, out = resolve("PEERAAA1, NOPE1234")
	if status != http.StatusBadRequest || out["code"] != "unknown_targets" {
		t.Errorf("an unknown device: %d %v", status, out)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/fleet/targets/resolve", strings.NewReader(`{"targets":"PEERAAA1"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.9:50000"
	rec := httptest.NewRecorder()
	srv.ListenerHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
		t.Errorf("a caller from outside: %d", rec.Code)
	}
}

// A device that joins an organization after the scheduler's hourly round
// gets its first scan at the next round, not an hour later; the devices
// already asked are not asked again before their day is over (#520).
func TestFleetScanReachesANewOrganizationDeviceAtTheNextRound(t *testing.T) {
	srv, database := fleetServer(t)
	start := time.Now()
	srv.fleetTick(start)
	for _, device := range []string{"PEERAAA1", "PEERBBB2", "PEERCCC3"} {
		if got := commandsNamed(t, database, device, fleetComplianceCommand); len(got) != 1 {
			t.Fatalf("%s has %d scans after the first round", device, len(got))
		}
	}
	if err := database.UpsertPeer(&db.Peer{ID: "PEERDDD4", Hostname: "host-d", OS: "Linux", Status: "OFFLINE"}); err != nil {
		t.Fatal(err)
	}
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-b", DeviceID: "PEERDDD4"}); err != nil {
		t.Fatal(err)
	}
	srv.fleetTick(start.Add(fleetTick))
	if got := commandsNamed(t, database, "PEERDDD4", fleetComplianceCommand); len(got) != 1 {
		t.Errorf("the new device has %d scans 30 seconds later, want 1", len(got))
	}
	srv.fleetTick(start.Add(2 * fleetTick))
	for _, device := range []string{"PEERAAA1", "PEERDDD4"} {
		if got := commandsNamed(t, database, device, fleetComplianceCommand); len(got) != 1 {
			t.Errorf("%s has %d scans after another round, want 1", device, len(got))
		}
	}
	status, body := asConsole(t, srv, http.MethodGet, "/api/fleet/compliance?org_id=org-b", "")
	if status != http.StatusOK || strings.Count(body, `"status":"pending"`) != 2 {
		t.Errorf("org-b compliance: %d %s, want both devices pending", status, body)
	}
}

// A device's software list is no scan: the score, the last scan and a scan
// that is still open stay as they are, and the next round still scans a
// device that only reported its software.
func TestFleetSoftwareReportIsNoScan(t *testing.T) {
	srv, database := fleetServer(t)
	report := func(name string) {
		t.Helper()
		if status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/software", `{"device_id":"PEERAAA1","software":[{"name":"`+name+`"}]}`); status != http.StatusOK {
			t.Fatalf("report: %d %s", status, body)
		}
	}
	read := func() map[string]any {
		t.Helper()
		_, body := asConsole(t, srv, http.MethodGet, "/api/fleet/compliance/PEERAAA1", "")
		return decode(t, body)
	}
	program := func(one map[string]any) any {
		list := one["software"].([]any)
		if len(list) != 1 {
			return list
		}
		return list[0].(map[string]any)["name"]
	}
	report("7-Zip")
	if one := read(); one["score"] != nil || one["last_scan"] != "" || program(one) != "7-Zip" {
		t.Errorf("never scanned: %v", one)
	}
	if n := srv.scheduleFleetScans(time.Now(), true); n != 3 {
		t.Errorf("the round for new devices queued %d scans, want 3", n)
	}
	report("Git")
	cmd := commandsNamed(t, database, "PEERAAA1", fleetComplianceCommand)
	if len(cmd) != 1 {
		t.Fatalf("%d scans", len(cmd))
	}
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": cmd[0].ID, "status": "ok", "result": map[string]any{
		"software": []map[string]any{{"name": "Vim"}}, "checks": []map[string]any{{"key": "firewall", "ok": true}, {"key": "antivirus", "ok": false}}}})
	scanned := read()
	if scanned["score"] != 50.0 || program(scanned) != "Vim" {
		t.Errorf("the answer of the open scan: %v", scanned)
	}
	report("Nano")
	if one := read(); one["score"] != 50.0 || one["last_scan"] != scanned["last_scan"] || len(one["checks"].([]any)) != 2 || program(one) != "Nano" {
		t.Errorf("after a later report: %v", one)
	}
}

type failNthTaskFleet struct {
	db.FleetStore
	failOn int
	calls  int
}

func (f *failNthTaskFleet) CreateFleetTask(t *db.FleetTask) error {
	f.calls++
	if f.calls == f.failOn {
		return fmt.Errorf("disk full")
	}
	return f.FleetStore.CreateFleetTask(t)
}

type failNthTaskDB struct {
	*db.SQLiteDB
	fleet *failNthTaskFleet
}

func (d failNthTaskDB) Fleet() db.FleetStore { return d.fleet }

func TestWorkflowSplitsLargeTargetsAndReportsDispatchErrors(t *testing.T) {
	t.Run("splits 501 devices into two tasks", func(t *testing.T) {
		srv, database := fleetServer(t)
		for i := 0; i < 500; i++ {
			id := fmt.Sprintf("LARGE%04d", i)
			if err := database.UpsertPeer(&db.Peer{ID: id, Hostname: id, OS: "Linux", Status: "OFFLINE"}); err != nil {
				t.Fatal(err)
			}
			if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-b", DeviceID: id}); err != nil {
				t.Fatal(err)
			}
		}
		wfBody := `{"name":"Big","nodes":[` +
			`{"id":"t1","type":"trigger_manual","config":{"targets":"org:org-b"}},` +
			`{"id":"a1","type":"action_script","config":{"script":"hostname"}}` +
			`],"connections":[{"from":"t1","to":"a1"}]}`
		status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows", wfBody)
		if status != http.StatusCreated {
			t.Fatalf("create workflow: %d %s", status, body)
		}
		id := strconv.FormatInt(int64(decode(t, body)["id"].(float64)), 10)
		// Dry run counts both chunks.
		status, body = asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/"+id+"/execute", `{"dry_run":true}`)
		if status != http.StatusOK || !strings.Contains(decode(t, body)["output"].(string), "2 tasks would start") {
			t.Fatalf("dry run: %d %s", status, body)
		}
		// Real run creates two tasks and queues all 501 devices without error.
		status, body = asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/"+id+"/execute", `{}`)
		if status != http.StatusOK {
			t.Fatalf("execute: %d %s", status, body)
		}
		out := decode(t, body)
		tasks, _ := out["tasks"].([]any)
		if len(tasks) != 2 {
			t.Fatalf("tasks = %v, want 2", tasks)
		}
		if got := commandsNamed(t, database, "LARGE0499", fleetRunCommand); len(got) != 1 {
			t.Fatalf("501st device commands = %d, want 1", len(got))
		}
	})

	t.Run("a partly started workflow is no refusal and says its problems", func(t *testing.T) {
		srv, database := fleetServer(t)
		wfBody := `{"name":"TwoSteps","nodes":[` +
			`{"id":"t1","type":"trigger_manual","config":{"targets":"PEERAAA1"}},` +
			`{"id":"a1","type":"action_script","config":{"script":"echo one"}},` +
			`{"id":"a2","type":"action_script","config":{"script":"echo two"}}` +
			`],"connections":[{"from":"t1","to":"a1"},{"from":"t1","to":"a2"}]}`
		status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows", wfBody)
		if status != http.StatusCreated {
			t.Fatalf("create workflow: %d %s", status, body)
		}
		wfID := int64(decode(t, body)["id"].(float64))
		srv.db = failNthTaskDB{SQLiteDB: database.(*db.SQLiteDB), fleet: &failNthTaskFleet{FleetStore: database.Fleet(), failOn: 2}}
		status, body = asConsole(t, srv, http.MethodPost, "/api/fleet/workflows/"+strconv.FormatInt(wfID, 10)+"/execute", `{}`)
		if status != http.StatusOK {
			t.Fatalf("execute on partial failure: got %d %s, want 200", status, body)
		}
		out := decode(t, body)
		if problems, _ := out["problems"].([]any); len(problems) != 1 {
			t.Fatalf("problems = %v, want 1", out["problems"])
		}
		tasks, _ := out["tasks"].([]any)
		if len(tasks) != 1 {
			t.Fatalf("started tasks = %v, want 1", tasks)
		}
		runs, err := database.Fleet().ListFleetWorkflowRuns(wfID, 10)
		if err != nil || len(runs) != 1 || runs[0].Status != "problems" {
			t.Fatalf("workflow history = %+v %v, want problems", runs, err)
		}
	})
}

func TestFleetRetryAfterAnEdit(t *testing.T) {
	// A retry by itself repeats only what failed; the button sends the task
	// as it is now, but only to a device it still names
	for edit, byHand := range map[string]int{
		`{"targets":"PEERBBB2","type":"restart","script":""}`: 0,
		`{"targets":"PEERBBB2"}`:                              0,
		`{"script":"whoami"}`:                                 1,
	} {
		t.Run(edit, func(t *testing.T) {
			srv, database := fleetServer(t)
			status, out := createTask(t, srv, map[string]any{
				"name": "Daily", "type": "script", "targets": "PEERAAA1", "script": "hostname", "retries": 1,
			})
			if status != http.StatusCreated {
				t.Fatalf("create: %d %v", status, out)
			}
			path := "/api/fleet/tasks/" + strconv.FormatInt(int64(out["id"].(float64)), 10)
			command := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)[0]
			if status, text := asConsole(t, srv, http.MethodPut, path, edit); status != http.StatusOK {
				t.Fatalf("edit: %d %s", status, text)
			}
			deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": command.ID, "status": "error"})
			if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 0 {
				t.Errorf("tried again by itself after the edit: %+v", got)
			}
			status, text := asConsole(t, srv, http.MethodPost, path+"/retry", "")
			if (status == http.StatusOK) != (byHand == 1) {
				t.Errorf("retry by hand: %d %s", status, text)
			}
			got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)
			if len(got) != byHand || byHand == 1 && !strings.Contains(got[0].Args, "whoami") {
				t.Errorf("sent after the retry by hand: %+v", got)
			}
		})
	}
	t.Run("unchanged task still retries even when another sibling target disappeared", func(t *testing.T) {
		srv, database := fleetServer(t)
		status, out := createTask(t, srv, map[string]any{
			"name": "Daily", "type": "script", "targets": "PEERAAA1, PEERBBB2", "script": "hostname", "retries": 0,
		})
		if status != http.StatusCreated {
			t.Fatalf("create: %d %v", status, out)
		}
		path := "/api/fleet/tasks/" + strconv.FormatInt(int64(out["id"].(float64)), 10)
		command := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)[0]
		if err := database.DeletePeer("PEERBBB2"); err != nil {
			t.Fatal(err)
		}
		deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": command.ID, "status": "error"})
		if status, text := asConsole(t, srv, http.MethodPost, path+"/retry", ""); status != http.StatusOK {
			t.Fatalf("unchanged retry refused after sibling delete: %d %s", status, text)
		}
		if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 1 {
			t.Fatalf("retry commands = %d, want 1", len(got))
		}
	})
}

func TestFleetNetworkThresholdStopsWorkflowBeforeDispatch(t *testing.T) {
	for _, metric := range []string{"network", "Network"} {
		t.Run(metric, func(t *testing.T) {
			srv, database := fleetServer(t)
			body := `{"name":"Network limit","nodes":[` +
				`{"id":"start","type":"trigger_manual","config":{"targets":"PEERAAA1, PEERBBB2"}},` +
				`{"id":"limit","type":"cond_threshold","config":{"metric":"` + metric + `","operator":">","value":"999999"}},` +
				`{"id":"install","type":"action_install","config":{"package":"vim"}},` +
				`{"id":"other","type":"action_script","config":{"script":"hostname"}}` +
				`],"connections":[{"from":"start","to":"other"},{"from":"start","to":"limit"},{"from":"limit","to":"install"}]}`
			for _, path := range []string{"/api/fleet/workflows", "/api/fleet/workflows/draft/execute"} {
				status, text := asConsole(t, srv, http.MethodPost, path, body)
				if status != http.StatusBadRequest || !strings.Contains(strings.ToLower(text), "network") {
					t.Errorf("%s: %d %s", path, status, text)
				}
			}
			for _, device := range []string{"PEERAAA1", "PEERBBB2"} {
				if got := commandsNamed(t, database, device, fleetRunCommand); len(got) != 0 {
					t.Errorf("%s received %d commands", device, len(got))
				}
			}
		})
	}
}

func TestFleetHeartbeatCompletesMoreThan64Commands(t *testing.T) {
	srv, database := fleetServer(t)
	var answers []map[string]any
	var ids []int64
	for range 65 {
		id, err := srv.queueFleetCommand("PEERAAA1", fleetRunCommand, fleetRunArgs{}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		answers = append(answers, map[string]any{"id": id, "status": "ok"})
	}
	deviceAnswers(t, srv, "PEERAAA1", answers...)
	if open, err := database.OpenTelemetryCommands("PEERAAA1", ids); err != nil || len(open) != 0 {
		t.Fatalf("unfinished commands: %v, %v", open, err)
	}
}

func TestFleetSweepReconcilesCompletedCommand(t *testing.T) {
	srv, database := fleetServer(t)
	status, out := createTask(t, srv, map[string]any{
		"name": "Once", "type": "script", "targets": "PEERAAA1", "script": "hostname", "retries": 1,
	})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	taskID := int64(out["id"].(float64))
	cmd := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)[0]
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": cmd.ID, "status": "running", "result": map[string]any{}})
	// Command completed in the database before fleetRunAnswer ran.
	if err := database.CompleteTelemetryCommand("PEERAAA1", cmd.ID, "ok", `{"exit_code":0,"output":"done"}`); err != nil {
		t.Fatal(err)
	}
	srv.sweepStaleFleetRuns()
	runs, err := database.Fleet().ListFleetRuns(taskID, 0)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs: %+v %v", runs, err)
	}
	if runs[0].Status != db.FleetRunSuccess || runs[0].Output != "done" {
		t.Fatalf("run = %+v, want success with output done", runs[0])
	}
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 0 {
		t.Fatalf("completed command was retried: %+v", got)
	}

	// ExpireFleetRun must also refuse to expire a run whose command already
	// completed concurrently after the read.
	status2, out2 := createTask(t, srv, map[string]any{
		"name": "Race", "type": "script", "targets": "PEERBBB2", "script": "hostname",
	})
	if status2 != http.StatusCreated {
		t.Fatalf("create2: %d %v", status2, out2)
	}
	task2ID := int64(out2["id"].(float64))
	cmd2 := commandsNamed(t, database, "PEERBBB2", fleetRunCommand)[0]
	runs2, _ := database.Fleet().ListFleetRuns(task2ID, 0)
	if err := database.CompleteTelemetryCommand("PEERBBB2", cmd2.ID, "ok", `{"exit_code":0}`); err != nil {
		t.Fatal(err)
	}
	runs2[0].Status = db.FleetRunTimeout
	if expired, err := database.Fleet().ExpireFleetRun(runs2[0], nil); err != nil || expired {
		t.Fatalf("ExpireFleetRun expired a completed command: expired=%v err=%v", expired, err)
	}
}

func TestFleetRetryIsAtomicAcrossServers(t *testing.T) {
	srv, database := fleetServer(t)
	status, out := createTask(t, srv, map[string]any{
		"name": "Once", "type": "script", "targets": "PEERAAA1", "script": "hostname", "retries": 0,
	})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	taskID := int64(out["id"].(float64))
	cmd := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)[0]
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": cmd.ID, "status": "error"})

	task, err := database.Fleet().GetFleetTask(taskID)
	if err != nil {
		t.Fatal(err)
	}
	runsA, err := database.Fleet().ListFleetRuns(taskID, 0)
	if err != nil || len(runsA) != 1 {
		t.Fatalf("runsA: %+v %v", runsA, err)
	}
	// Second server read the same failed run before the first retried it.
	runB := *runsA[0]
	targets, _ := srv.fleetRetryTargets(task)

	if err := srv.retryFleetRun("server-a", task, runsA[0], targets); err != nil {
		t.Fatalf("first retry failed: %v", err)
	}
	if err := srv.retryFleetRun("server-b", task, &runB, targets); err == nil {
		t.Fatalf("second concurrent retry succeeded")
	}
	got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)
	if len(got) != 1 || got[0].ID != runsA[0].CommandID {
		t.Fatalf("queued commands = %+v, want only server-a's command %d", got, runsA[0].CommandID)
	}
	after, err := database.Fleet().ListFleetRuns(taskID, 0)
	if err != nil || len(after) != 1 || after[0].Status != db.FleetRunPending || after[0].CommandID != runsA[0].CommandID {
		t.Fatalf("run after losing retry = %+v %v, want server-a's pending run", after, err)
	}

	// A start between the failure and its retry sent the task already
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": got[0].ID, "status": "error"})
	failed, err := database.Fleet().ListFleetRuns(taskID, 0)
	if err != nil || len(failed) != 1 || failed[0].Status != db.FleetRunFailed {
		t.Fatalf("failed run: %+v %v", failed, err)
	}
	if task, err = database.Fleet().GetFleetTask(taskID); err != nil {
		t.Fatal(err)
	}
	if queued, _, err := srv.runFleetTask("test", task, "", targets); err != nil || queued != 1 {
		t.Fatalf("second start: %d %v", queued, err)
	}
	if err := srv.retryFleetRun("server-a", task, failed[0], targets); err == nil {
		t.Error("the retry was sent beside the later run")
	}
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 1 {
		t.Fatalf("the device has %d commands, want the later run's", len(got))
	}
}

func TestScheduledWorkflowRunsOnceAcrossServersAndRepeatedHour(t *testing.T) {
	srv1, database := fleetServer(t)
	srv2 := New(srv1.cfg, database, peer.NewMap(), nil, "1.0.0-test")

	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(berlin))

	wf := `{"name":"Autumn check","nodes":[
		{"id":"n1","type":"trigger_schedule","config":{"targets":"PEERAAA1","cron":"15,45 2 * * *"}},
		{"id":"n2","type":"action_script","config":{"script":"hostname","shell":"bash"}}
	],"connections":[{"id":"c1","from":"n1","to":"n2"}]}`
	status, text := asConsole(t, srv1, http.MethodPost, "/api/fleet/workflows", wf)
	if status != http.StatusCreated {
		t.Fatalf("save workflow: %d %s", status, text)
	}
	id := strconv.FormatInt(int64(decode(t, text)["id"].(float64)), 10)

	// Two server instances sharing one database tick in the same minute (02:15 CEST):
	// only the first must start the workflow.
	t0215CEST := time.Date(2026, 10, 25, 0, 15, 0, 0, time.UTC)
	srv1.runScheduledWorkflows(t0215CEST)
	srv2.runScheduledWorkflows(t0215CEST)
	if got := len(commandsNamed(t, database, "PEERAAA1", fleetRunCommand)); got != 1 {
		t.Fatalf("two servers in the same minute queued %d commands, want 1", got)
	}

	// 02:45 CEST runs once.
	t0245CEST := time.Date(2026, 10, 25, 0, 45, 0, 0, time.UTC)
	srv1.runScheduledWorkflows(t0245CEST)
	if got := len(commandsNamed(t, database, "PEERAAA1", fleetRunCommand)); got != 2 {
		t.Fatalf("after 02:45 CEST queued %d commands, want 2", got)
	}

	// Clocks fall back: 02:15 CET and 02:45 CET repeat the same local minutes
	// and must not run a second time.
	t0215CET := time.Date(2026, 10, 25, 1, 15, 0, 0, time.UTC)
	t0245CET := time.Date(2026, 10, 25, 1, 45, 0, 0, time.UTC)
	srv1.runScheduledWorkflows(t0215CET)
	srv1.runScheduledWorkflows(t0245CET)
	if got := len(commandsNamed(t, database, "PEERAAA1", fleetRunCommand)); got != 2 {
		t.Fatalf("repeated DST hour queued %d commands total, want 2", got)
	}

	// One that runs in every hour runs in the repeated hour too.
	status, text = asConsole(t, srv1, http.MethodPost, "/api/fleet/workflows", strings.Replace(wf, "15,45 2 * * *", "20 * * * *", 1))
	if status != http.StatusCreated {
		t.Fatalf("save workflow: %d %s", status, text)
	}
	srv1.runScheduledWorkflows(time.Date(2026, 10, 25, 0, 20, 0, 0, time.UTC))
	srv2.runScheduledWorkflows(time.Date(2026, 10, 25, 1, 20, 0, 0, time.UTC))
	srv1.runScheduledWorkflows(time.Date(2026, 10, 25, 1, 20, 0, 0, time.UTC))
	if got := len(commandsNamed(t, database, "PEERAAA1", fleetRunCommand)); got != 4 {
		t.Fatalf("the hourly workflow queued %d commands with the others, want 4", got)
	}

	_, histBody := asConsole(t, srv1, http.MethodGet, "/api/fleet/workflows/"+id+"/history", "")
	if strings.Contains(histBody, `"device_id"`) {
		t.Fatalf("scheduled run history leaked device_id: %s", histBody)
	}
}

func TestFleetScheduleShowsUnresolvedTargets(t *testing.T) {
	srv, database := fleetServer(t)
	task := &db.FleetTask{Name: "Once", Type: "update", Targets: "GONE1, PEERAAA1",
		ScheduleType: "once", NextRun: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}
	if err := database.Fleet().CreateFleetTask(task); err != nil {
		t.Fatal(err)
	}
	srv.runDueFleetTasks(time.Now())
	runs, err := database.Fleet().ListFleetRuns(task.ID, 0)
	if err != nil || len(runs) != 1 || runs[0].Status != db.FleetRunSkipped || !strings.Contains(runs[0].Output, "GONE1") {
		t.Fatalf("missing reason in task output: %+v, %v", runs, err)
	}
	saved, err := database.Fleet().GetFleetTask(task.ID)
	if err != nil || saved.Status != db.FleetRunFailed || saved.NextRun != "" {
		t.Fatalf("task after permanent target failure: %+v, %v", saved, err)
	}
}

func TestFleetBusyAndOverlappingBatchesKeepOpenRunsVisible(t *testing.T) {
	srv, database := fleetServer(t)

	// Case A: single offline device across two scheduled ticks.
	status, out := createTask(t, srv, map[string]any{
		"name": "Daily single", "type": "script", "script": "hostname", "targets": "PEERAAA1",
		"schedule_type": "cron", "schedule_value": "* * * * *", "retries": 1,
	})
	if status != http.StatusCreated {
		t.Fatalf("create single: %d %v", status, out)
	}
	singleID := int64(out["id"].(float64))
	single, _ := database.Fleet().GetFleetTask(singleID)
	t1, _ := time.Parse(time.RFC3339, single.NextRun)
	srv.fleetTick(t1)
	single, _ = database.Fleet().GetFleetTask(singleID)
	t2, _ := time.Parse(time.RFC3339, single.NextRun)
	srv.fleetTick(t2)
	single, _ = database.Fleet().GetFleetTask(singleID)
	if single.Batch != 1 || single.NextRun <= t2.UTC().Format(time.RFC3339) {
		t.Fatalf("all-busy tick replaced batch or stalled schedule: %+v", single)
	}
	_, outBody := asConsole(t, srv, http.MethodGet, "/api/fleet/tasks/"+strconv.FormatInt(singleID, 10)+"/output", "")
	if !strings.Contains(outBody, `"PEERAAA1"`) {
		t.Fatalf("output after all-busy tick lost PEERAAA1: %s", outBody)
	}
	cmd1 := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)[0]
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": cmd1.ID, "status": "error"})
	retryCmds := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)
	if len(retryCmds) != 1 || retryCmds[0].ID == cmd1.ID {
		t.Fatalf("expected retry after all-busy tick, got %+v", retryCmds)
	}
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": retryCmds[0].ID, "status": "ok", "result": map[string]any{"exit_code": 0}})
	single, _ = database.Fleet().GetFleetTask(singleID)
	if single.Status != db.FleetRunSuccess {
		t.Fatalf("single task status = %q, want success", single.Status)
	}

	// Case B: mixed batch where PEERAAA1 stays open from batch 1 while PEERBBB2 finishes batch 2.
	status, out = createTask(t, srv, map[string]any{
		"name": "Daily pair", "type": "script", "script": "hostname", "targets": "PEERAAA1, PEERBBB2",
		"schedule_type": "cron", "schedule_value": "* * * * *",
	})
	if status != http.StatusCreated {
		t.Fatalf("create pair: %d %v", status, out)
	}
	pairID := int64(out["id"].(float64))
	pairPath := "/api/fleet/tasks/" + strconv.FormatInt(pairID, 10)
	pair, _ := database.Fleet().GetFleetTask(pairID)
	p1, _ := time.Parse(time.RFC3339, pair.NextRun)
	srv.fleetTick(p1)
	cmdB1 := commandsNamed(t, database, "PEERBBB2", fleetRunCommand)[0]
	deviceAnswers(t, srv, "PEERBBB2", map[string]any{"id": cmdB1.ID, "status": "ok",
		"result": map[string]any{"exit_code": 0, "finished_at": "2026-12-30T10:01:00Z"}})

	pair, _ = database.Fleet().GetFleetTask(pairID)
	p2, _ := time.Parse(time.RFC3339, pair.NextRun)
	srv.fleetTick(p2)
	cmdB2 := commandsNamed(t, database, "PEERBBB2", fleetRunCommand)[0]
	deviceAnswers(t, srv, "PEERBBB2", map[string]any{"id": cmdB2.ID, "status": "ok",
		"result": map[string]any{"exit_code": 0, "finished_at": "2026-12-30T11:01:00Z"}})

	pair, _ = database.Fleet().GetFleetTask(pairID)
	if pair.Status != db.FleetRunRunning {
		t.Fatalf("pair status with open batch-1 run = %q, want running", pair.Status)
	}
	_, outPair := asConsole(t, srv, http.MethodGet, pairPath+"/output", "")
	if !strings.Contains(outPair, `"PEERAAA1"`) {
		t.Fatalf("pair output dropped open batch-1 run: %s", outPair)
	}
	_, openBody := asConsole(t, srv, http.MethodGet, pairPath+"?include_open=1", "")
	if !strings.Contains(openBody, `"PEERAAA1"`) {
		t.Fatalf("include_open=1 dropped open batch-1 run: %s", openBody)
	}

	// PEERAAA1 finishes batch 1 later than batch 2: status becomes success and
	// last_finished_at carries the later completion time for hold grace timing.
	cmdA1 := commandsNamed(t, database, "PEERAAA1", fleetRunCommand)[0]
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": cmdA1.ID, "status": "ok",
		"result": map[string]any{"exit_code": 0, "finished_at": "2026-12-30T11:30:00Z"}})
	pair, _ = database.Fleet().GetFleetTask(pairID)
	if pair.Status != db.FleetRunSuccess {
		t.Fatalf("pair status after batch-1 run finished = %q, want success", pair.Status)
	}
	_, doneBody := asConsole(t, srv, http.MethodGet, pairPath+"?include_open=1", "")
	if !strings.Contains(doneBody, `"last_finished_at":"2026-12-30T11:30:00Z"`) {
		t.Fatalf("include_open=1 did not report later batch-1 finish: %s", doneBody)
	}
}

func TestFleetClearsPartiallyAppliedResources(t *testing.T) {
	srv, database := fleetServer(t)
	fleet := database.Fleet()
	if err := fleet.SaveFleetResourcesSent("PEERAAA1", "partial", 42); err != nil {
		t.Fatal(err)
	}
	srv.fleetResourcesAnswer("PEERAAA1", 42, "error", json.RawMessage(`{"items":[{"id":1,"status":"ok"},{"id":2,"status":"error"}]}`))
	srv.fleetHeartbeat("PEERAAA1")
	got := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand)
	if len(got) != 1 || !strings.Contains(got[0].Args, `"resources":[]`) {
		t.Fatalf("expected removal of the first resource, got %+v", got)
	}
}

func TestFleetDeferredResourcesRetryOnNextHeartbeat(t *testing.T) {
	srv, database := fleetServer(t)
	status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a",
		`{"name":"Shared","type":"network_drive","address":"\\\\files.example.org\\share","scope":"device","scope_value":"PEERAAA1"}`)
	if status != http.StatusCreated {
		t.Fatalf("create resource: %d %s", status, body)
	}
	resID := int64(decode(t, body)["id"].(float64))

	cmds := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand)
	if len(cmds) != 1 {
		t.Fatalf("initial commands = %+v", cmds)
	}
	cmd1 := cmds[0]

	// Older client at Windows login screen reports error with "Nobody is signed in".
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{
		"id":     cmd1.ID,
		"status": "error",
		"result": map[string]any{
			"items": []map[string]any{
				{"id": resID, "status": "error", "message": "Nobody is signed in to this computer."},
			},
		},
	})
	srv.fleetHeartbeat("PEERAAA1")
	cmds = commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand)
	if len(cmds) != 1 || cmds[0].ID == cmd1.ID {
		t.Fatalf("expected retry after login-screen deferral, got %+v", cmds)
	}
	cmd2 := cmds[0]

	// Explicit deferred status from newer clients also retries after the sync interval.
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{
		"id":     cmd2.ID,
		"status": "deferred",
		"result": map[string]any{
			"items": []map[string]any{
				{"id": resID, "status": "deferred", "message": "Waiting for user sign-in."},
			},
		},
	})
	srv.fleet.syncMu.Lock()
	delete(srv.fleet.synced, "PEERAAA1")
	srv.fleet.syncMu.Unlock()
	srv.fleetHeartbeat("PEERAAA1")
	cmds = commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand)
	if len(cmds) != 1 || cmds[0].ID == cmd2.ID {
		t.Fatalf("expected retry after explicit deferred status, got %+v", cmds)
	}
	cmd3 := cmds[0]

	// Permanent failure stays suppressed for the same revision.
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{
		"id":     cmd3.ID,
		"status": "error",
		"result": map[string]any{
			"items": []map[string]any{
				{"id": resID, "status": "error", "message": "Access is denied."},
			},
		},
	})
	srv.fleet.syncMu.Lock()
	delete(srv.fleet.synced, "PEERAAA1")
	srv.fleet.syncMu.Unlock()
	srv.fleetHeartbeat("PEERAAA1")
	if cmds := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand); len(cmds) != 0 {
		t.Fatalf("permanent failure should stay suppressed, got %+v", cmds)
	}
}

func TestFleetReconcilesResourcesAfterImageRestoreOrReinstall(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, _ := newConnectionModeFixture(t)
	database := srv.db
	if err := database.CreateOrganization(&db.Organization{ID: "org-img", Name: "Img", Slug: "org-img", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-img", DeviceID: deviceID}); err != nil {
		t.Fatal(err)
	}
	res := &db.FleetResource{OrgID: "org-img", Name: "Proxy", Type: "proxy", Address: "http://proxy.example.org:8080", Scope: "org", Active: true}
	if err := database.Fleet().CreateFleetResource(res); err != nil {
		t.Fatal(err)
	}
	items := []db.FleetResourceItem{{ID: res.ID, Type: res.Type, Name: res.Name, Address: res.Address}}
	wantRev := db.FleetResourceRevision(items)
	if err := database.Fleet().SaveFleetResourcesSent(deviceID, wantRev, 91); err != nil {
		t.Fatal(err)
	}
	if err := database.Fleet().SaveFleetResourcesResult(deviceID, 91, true, wantRev, fmt.Sprintf(`[{"id":%d,"status":"ok"}]`, res.ID)); err != nil {
		t.Fatal(err)
	}

	var seq uint64
	sendHeartbeat := func(extra map[string]any) {
		t.Helper()
		seq++
		payload := map[string]any{"id": deviceID, "uuid": deviceUUID}
		for k, v := range extra {
			payload[k] = v
		}
		envelope := sealClientHeartbeat(t, srv, deviceID, devicePriv, seq, payload, responsePub)
		body, _ := json.Marshal(map[string]any{"id": deviceID, "uuid": deviceUUID, "neodesk_envelope": envelope})
		req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(string(body)))
		req.RemoteAddr = "198.51.100.22:4321"
		rec := httptest.NewRecorder()
		srv.handleClientHeartbeat(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("heartbeat status %d: %s", rec.Code, rec.Body.String())
		}
	}

	// Matching revision or older client omitting resources_revision queues nothing.
	sendHeartbeat(map[string]any{"resources_revision": wantRev})
	if cmds := commandsNamed(t, database, deviceID, fleetResourcesCommand); len(cmds) != 0 {
		t.Fatalf("matching revision queued %+v", cmds)
	}

	// Restored image reports empty local revision: applied state resets and resources re-queue.
	srv.fleet.syncMu.Lock()
	delete(srv.fleet.synced, deviceID)
	srv.fleet.syncMu.Unlock()
	sendHeartbeat(map[string]any{"resources_revision": ""})
	state, err := database.Fleet().GetFleetDeviceResources(deviceID)
	if err != nil || state == nil || state.Applied == wantRev {
		t.Fatalf("applied revision was not cleared after image restore: %+v (%v)", state, err)
	}
	if cmds := commandsNamed(t, database, deviceID, fleetResourcesCommand); len(cmds) != 1 {
		t.Fatalf("expected re-sync command after image restore, got %+v", cmds)
	}

	// Clean device with no assigned resources reporting "" does not get an empty list.
	if err := database.Fleet().DeleteFleetResource("org-img", res.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.SetPeerKey(deviceID, []byte("reinstalled-key")); err != nil {
		t.Fatal(err)
	}
	if cleared, err := database.Fleet().GetFleetDeviceResources(deviceID); err != nil || cleared != nil {
		t.Fatalf("SetPeerKey did not clear applied resources: %+v (%v)", cleared, err)
	}
	srv.fleet.syncMu.Lock()
	delete(srv.fleet.synced, deviceID)
	srv.fleet.syncMu.Unlock()
	empty := ""
	srv.fleetHeartbeatWithRevision(deviceID, &empty)
	if cmds := commandsNamed(t, database, deviceID, fleetResourcesCommand); len(cmds) != 1 {
		t.Fatalf("empty revision with no resources should not queue another command, got %+v", cmds)
	}

	// Restored image that still carries a removed revision gets an empty list to clear it.
	srv.fleet.syncMu.Lock()
	delete(srv.fleet.synced, deviceID)
	srv.fleet.syncMu.Unlock()
	stale := "stale-image-rev"
	srv.fleetHeartbeatWithRevision(deviceID, &stale)
	if cmds := commandsNamed(t, database, deviceID, fleetResourcesCommand); len(cmds) != 2 || !strings.Contains(cmds[1].Args, `"resources":[]`) {
		t.Fatalf("stale revision on device with no resources should queue empty list, got %+v", cmds)
	}

	// Restored image after a failed update still resets stale applied revision.
	if err := database.Fleet().SaveFleetResourcesSent(deviceID, "rev-prev", 92); err != nil {
		t.Fatal(err)
	}
	if err := database.Fleet().SaveFleetResourcesResult(deviceID, 92, true, "rev-prev", `[{"id":1,"status":"ok"}]`); err != nil {
		t.Fatal(err)
	}
	if err := database.Fleet().SaveFleetResourcesSent(deviceID, "rev-bad", 93); err != nil {
		t.Fatal(err)
	}
	if err := database.Fleet().SaveFleetResourcesResult(deviceID, 93, false, "rev-bad", `[{"id":2,"status":"error"}]`); err != nil {
		t.Fatal(err)
	}
	srv.fleet.syncMu.Lock()
	delete(srv.fleet.synced, deviceID)
	srv.fleet.syncMu.Unlock()
	srv.fleetHeartbeatWithRevision(deviceID, &empty)
	if afterFail, err := database.Fleet().GetFleetDeviceResources(deviceID); err != nil || afterFail == nil || afterFail.Applied != "" {
		t.Fatalf("applied revision after failed update + image restore = %+v (%v), want empty", afterFail, err)
	}
}

func TestFleetResourcesCountAcrossMultipleOrgs(t *testing.T) {
	srv, database := fleetServer(t)
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-b", DeviceID: "PEERAAA1"}); err != nil {
		t.Fatal(err)
	}
	status, bodyA := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a",
		`{"name":"DNS A","type":"dns","address":"192.0.2.53","scope":"device","scope_value":"PEERAAA1"}`)
	if status != http.StatusCreated {
		t.Fatalf("create org-a: %d %s", status, bodyA)
	}
	idA := int64(decode(t, bodyA)["id"].(float64))
	status, bodyB := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-b",
		`{"name":"Proxy B","type":"proxy","address":"http://proxy.example.org:8080","scope":"device","scope_value":"PEERAAA1"}`)
	if status != http.StatusCreated {
		t.Fatalf("create org-b: %d %s", status, bodyB)
	}
	idB := int64(decode(t, bodyB)["id"].(float64))

	cmds := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand)
	latest := cmds[len(cmds)-1]
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{
		"id":     latest.ID,
		"status": "ok",
		"result": map[string]any{
			"items": []map[string]any{
				{"id": idA, "status": "ok"},
				{"id": idB, "status": "ok"},
			},
		},
	})

	for _, org := range []string{"org-a", "org-b"} {
		status, body := asConsole(t, srv, http.MethodGet, "/api/fleet/resources/"+org, "")
		if status != http.StatusOK {
			t.Fatalf("list %s: %d %s", org, status, body)
		}
		list := decode(t, body)["resources"].([]any)
		row := list[0].(map[string]any)
		if row["devices"] != float64(1) || row["applied"] != float64(1) {
			t.Fatalf("%s resource count = devices:%v applied:%v, want 1/1 (%s)", org, row["devices"], row["applied"], body)
		}
	}
}

func TestFleetResourcesCountUnsupportedSeparately(t *testing.T) {
	srv, database := fleetServer(t)
	status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a",
		`{"name":"Office Share","type":"network_drive","address":"\\\\files.example.org\\share","scope":"org"}`)
	if status != http.StatusCreated {
		t.Fatalf("create drive: %d %s", status, body)
	}
	resID := int64(decode(t, body)["id"].(float64))

	// PEERAAA1 (Windows) applies it; PEERBBB2 (Linux) reports it unsupported in an ok list.
	cmdWin := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand)[0]
	cmdLin := commandsNamed(t, database, "PEERBBB2", fleetResourcesCommand)[0]
	deviceAnswers(t, srv, "PEERAAA1", map[string]any{
		"id": cmdWin.ID, "status": "ok",
		"result": map[string]any{"items": []map[string]any{{"id": resID, "status": "ok"}}},
	})
	deviceAnswers(t, srv, "PEERBBB2", map[string]any{
		"id": cmdLin.ID, "status": "ok",
		"result": map[string]any{"items": []map[string]any{{"id": resID, "status": "unsupported", "message": "Network drives apply on Windows only."}}},
	})

	status, body = asConsole(t, srv, http.MethodGet, "/api/fleet/resources/org-a", "")
	if status != http.StatusOK {
		t.Fatalf("list: %d %s", status, body)
	}
	row := decode(t, body)["resources"].([]any)[0].(map[string]any)
	if row["devices"] != float64(2) || row["applied"] != float64(1) || row["unsupported"] != float64(1) {
		t.Fatalf("counts = devices:%v applied:%v unsupported:%v, want 2/1/1 (%s)",
			row["devices"], row["applied"], row["unsupported"], body)
	}
}
