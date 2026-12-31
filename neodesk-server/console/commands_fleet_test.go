package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// commandsWorld is a console with the real API server, a NeoDesk Desktop
// device CMDDESK1 and an old NeoDesk Companion CMDCOMP1, which takes no
// fleet work until it is updated.
func commandsWorld(t *testing.T) (*world, db.Database) {
	t.Helper()
	sdb := storetest.Migrated(t)
	gdb := storetest.GoServer(t, sdb)
	apiSrv := api.New(config.DefaultConfig(), gdb, peer.NewMap(), nil, "test")
	w := newWorld(t, setup{db: sdb, api: apiSrv.InternalHandler(), options: func(o *Options) { o.Roles = gdb }})
	apiSrv.SetFleetScope(w.s.FleetScope)
	apiSrv.SetFleetPermission(w.s.FleetPermission)
	for device, sku := range map[string]string{"CMDDESK1": "neodesk-desktop", "CMDCOMP1": "neodesk-companion"} {
		if err := gdb.UpsertPeer(&db.Peer{ID: device, Hostname: device, OS: "Windows", Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		if err := gdb.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: device, Kind: "identity", Status: "ok",
			Payload: `{"product_sku":"` + sku + `"}`, CollectedAt: httpx.StoredTime("2026-12-01T00:00:00Z")}); err != nil {
			t.Fatal(err)
		}
	}
	return w, gdb
}

// sentCommand is the command of a 201 answer.
func sentCommand(t *testing.T, res answer) (id string, task int64) {
	t.Helper()
	if res.status != http.StatusCreated {
		t.Fatalf("send: %d %s, want 201", res.status, res.body)
	}
	command, _ := res.json(t)["command"].(map[string]any)
	n, _ := command["id"].(float64)
	fleet, _ := command["fleet_task_id"].(float64)
	if n == 0 || fleet == 0 {
		t.Fatalf("no command id or fleet task in %s", res.body)
	}
	return strconv.Itoa(int(n)), int64(fleet)
}

// finishRun answers the fleet run of a task as the device would have.
func finishRun(t *testing.T, gdb db.Database, task int64, status, output string) {
	t.Helper()
	runs, err := gdb.Fleet().ListFleetRuns(task, 0)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs of task %d: %v %d", task, err, len(runs))
	}
	run := runs[0]
	run.Status, run.Output = status, output
	run.StartedAt, run.FinishedAt = httpx.StoredTime("2026-12-09T10:00:00Z"), httpx.StoredTime("2026-12-09T10:00:05Z")
	if err := gdb.Fleet().UpdateFleetRun(run); err != nil {
		t.Fatal(err)
	}
}

// A command of Alerts and automation goes to its device as a fleet task,
// which NeoDesk clients fetch with their heartbeat: a script as a script
// task in the device's own shell, a restart as a restart task, each with
// a fleet.run command queued for the device. The tab then shows what the
// device answered: the output of a finished run, and the client's own
// words when its app can't run the task (#856).
func TestACommandGoesOutAsAFleetTask(t *testing.T) {
	w, gdb := commandsWorld(t)
	admin := w.agent().signIn("admin")

	id, task := sentCommand(t, admin.post("/api/automation/commands", `{"device_id":"CMDDESK1","command_type":"shell","payload":"  hostname  "}`))
	saved, err := gdb.Fleet().GetFleetTask(task)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Type != "script" || saved.Script != "hostname" || saved.Targets != "CMDDESK1" || saved.CreatedBy != "e2e_admin" {
		t.Errorf("the fleet task: type %q script %q targets %q by %q", saved.Type, saved.Script, saved.Targets, saved.CreatedBy)
	}
	queued, err := gdb.GetPendingTelemetryCommands("CMDDESK1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(queued) != 1 || queued[0].Command != "fleet.run" {
		t.Fatalf("queued for the device: %+v, want one fleet.run", queued)
	}
	var args struct {
		Type   string `json:"type"`
		Script string `json:"script"`
	}
	if err := json.Unmarshal([]byte(queued[0].Args), &args); err != nil || args.Type != "script" || args.Script != "hostname" {
		t.Errorf("fleet.run args %s: %v", queued[0].Args, err)
	}
	if got := admin.get("/api/automation/commands/" + id); got.status != 200 || !strings.Contains(got.body, `"status":"pending"`) {
		t.Errorf("before the device answers: %d %s", got.status, got.body)
	}

	finishRun(t, gdb, task, db.FleetRunSuccess, "CMDDESK1\n")
	// Nobody read the command since it finished: the filter finds it all the same
	if got := admin.get("/api/automation/commands?status=completed"); got.status != 200 || !strings.Contains(got.body, `"total":1`) {
		t.Errorf("the finished commands: %d %s", got.status, got.body)
	}
	got := admin.get("/api/automation/commands/" + id)
	if got.status != 200 || !strings.Contains(got.body, `"status":"completed"`) || !strings.Contains(got.body, `"result":"CMDDESK1\n"`) {
		t.Errorf("after the device answered: %d %s", got.status, got.body)
	}
	list := admin.get("/api/automation/commands")
	if list.status != 200 || !strings.Contains(list.body, `"status":"completed"`) || !strings.Contains(list.body, `"has_result":true`) {
		t.Errorf("the list: %d %s", list.status, list.body)
	}

	// A restart is the fleet's restart task, without a script
	reboot, rebootTask := sentCommand(t, admin.post("/api/automation/commands", `{"device_id":"CMDDESK1","command_type":"reboot"}`))
	if saved, err := gdb.Fleet().GetFleetTask(rebootTask); err != nil || saved.Type != "restart" || saved.Script != "" {
		t.Errorf("the restart's task: %+v %v", saved, err)
	}
	// A device whose app can't run it answers unsupported, in its words
	finishRun(t, gdb, rebootTask, db.FleetRunUnsupported, "The client has no task type \"restart\".")
	if got := admin.get("/api/automation/commands/" + reboot); !strings.Contains(got.body, `"status":"unsupported"`) || !strings.Contains(got.body, `The client has no task type`) {
		t.Errorf("an unsupported restart: %d %s", got.status, got.body)
	}

	// The types no client runs are refused by the console itself, before
	// anything reaches the fleet
	const refused = `{"error":"Invalid command_type. Valid: shell, reboot"}`
	for _, kind := range []string{"powershell", "script", "restart_service"} {
		if got := admin.post("/api/automation/commands", `{"device_id":"CMDDESK1","command_type":"`+kind+`","payload":"x"}`); got.status != 400 || got.body != refused {
			t.Errorf("%s: %d %s, want 400 %s", kind, got.status, got.body, refused)
		}
	}
}

// A command that is answered with a failure doesn't run: when it can't be
// stored no task is made, and when its task can't be noted the task is
// cancelled.
func TestACommandThatIsNotStoredDoesNotRun(t *testing.T) {
	for name, breaks := range map[string]string{
		"the command": "ALTER TABLE remote_commands RENAME TO remote_commands_gone",
		"its task":    "ALTER TABLE remote_commands RENAME COLUMN fleet_task_id TO fleet_task_gone",
	} {
		w, gdb := commandsWorld(t)
		admin := w.agent().signIn("admin")
		if _, err := w.db.Exec(context.Background(), breaks); err != nil {
			t.Fatal(err)
		}
		if got := admin.post("/api/automation/commands", `{"device_id":"CMDDESK1","payload":"hostname"}`); got.status != http.StatusInternalServerError {
			t.Errorf("%s can't be stored: %d %s, want 500", name, got.status, got.body)
		}
		if queued, err := gdb.GetPendingTelemetryCommands("CMDDESK1", 10); err != nil || len(queued) != 0 {
			t.Errorf("%s can't be stored: the device still gets %+v (%v)", name, queued, err)
		}
	}
}

// A command that can never finish ends as not delivered: its fleet task
// was deleted, its device was deleted for good, or it is older than eight
// days. A list settles only the commands it shows, and a command follows
// its device when the device's id changes.
func TestACommandThatCannotFinishIsNotDelivered(t *testing.T) {
	w, gdb := commandsWorld(t)
	admin := w.agent().signIn("admin")
	if err := gdb.UpsertPeer(&db.Peer{ID: "CMDGONE1", Hostname: "CMDGONE1", OS: "Windows", Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	status := func(id string) string {
		t.Helper()
		got := admin.get("/api/automation/commands/" + id)
		s, _ := got.json(t)["status"].(string)
		return s
	}

	deletedTask, task := sentCommand(t, admin.post("/api/automation/commands", `{"device_id":"CMDDESK1","payload":"a"}`))
	if err := gdb.Fleet().DeleteFleetTask(task); err != nil {
		t.Fatal(err)
	}
	gone, _ := sentCommand(t, admin.post("/api/automation/commands", `{"device_id":"CMDGONE1","payload":"b"}`))
	old, _ := sentCommand(t, admin.post("/api/automation/commands", `{"device_id":"CMDDESK1","payload":"c"}`))
	waiting, _ := sentCommand(t, admin.post("/api/automation/commands", `{"device_id":"CMDDESK1","payload":"d"}`))
	if _, err := w.db.Exec(context.Background(), "UPDATE remote_commands SET created_at = ? WHERE id = ?",
		w.db.Pick("2026-11-01 10:00:00", "2026-11-01T10:00:00Z"), old); err != nil {
		t.Fatal(err)
	}
	if err := gdb.HardDeletePeer("CMDGONE1"); err != nil {
		t.Fatal(err)
	}

	// A list of another device's commands leaves these alone
	if got := admin.get("/api/automation/commands?device_id=CMDCOMP1"); got.status != 200 {
		t.Fatalf("the Companion's list: %d %s", got.status, got.body)
	}
	if n := w.number("SELECT COUNT(*) FROM remote_commands WHERE status = 'pending'"); n != 4 {
		t.Errorf("%d commands pending after a list of another device, want all 4", n)
	}
	for id, want := range map[string]string{deletedTask: "not_delivered", gone: "not_delivered", old: "not_delivered", waiting: "pending"} {
		if got := status(id); got != want {
			t.Errorf("command %s: %s, want %s", id, got, want)
		}
	}

	// The device's id changes: its waiting command goes with it
	if got := admin.post("/api/devices/CMDDESK1/change-id", `{"new_id":"CMDDESK2"}`); got.status != 200 {
		t.Fatalf("change the id: %d %s", got.status, got.body)
	}
	if got := admin.get("/api/automation/commands?device_id=CMDDESK2"); !strings.Contains(got.body, `"payload":"d"`) {
		t.Errorf("the commands of the new id: %d %s", got.status, got.body)
	}
}

// An old Companion takes no fleet work, and a command to it is refused
// with the fleet's own reason and leaves nothing behind.
func TestACommandToADeviceWithoutFleetIsRefused(t *testing.T) {
	w, gdb := commandsWorld(t)
	got := w.agent().signIn("admin").post("/api/automation/commands", `{"device_id":"CMDCOMP1","payload":"hostname"}`)
	if got.status != http.StatusForbidden || !strings.Contains(got.body, "Update NeoDesk Companion to run fleet tasks") {
		t.Errorf("a command to an old Companion: %d %s", got.status, got.body)
	}
	if n := w.number("SELECT COUNT(*) FROM remote_commands"); n != 0 {
		t.Errorf("%d commands stored", n)
	}
	if queued, _ := gdb.GetPendingTelemetryCommands("CMDCOMP1", 10); len(queued) != 0 {
		t.Errorf("queued for the Companion: %+v", queued)
	}
}

// Whoever sends a command holds what the fleet asks for a task: an
// account or an API token with the tab's permissions but without
// org.manage_devices is refused, and so is an account whose panel access
// keeps it out of the fleet. Nothing reaches the device.
func TestACommandNeedsWhatTheFleetAsks(t *testing.T) {
	w, gdb := commandsWorld(t)
	ctx := context.Background()
	// The viewer gets the tab's permissions, the operator the fleet's too
	for role, perms := range map[string][]string{
		"viewer":   {"server.config", "device.connect"},
		"operator": {"server.config", "device.connect", "org.manage_devices"},
	} {
		for _, perm := range perms {
			if err := gdb.SetRolePermission(role, perm, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	body := `{"device_id":"CMDDESK1","payload":"hostname"}`
	viewer := w.agent().signIn("viewer")
	for _, path := range []string{"/api/automation/commands", "/api/automation/commands/1"} {
		if got := viewer.get(path); got.status != http.StatusForbidden || !strings.Contains(got.body, "org.manage_devices") {
			t.Errorf("GET %s without org.manage_devices: %d %s", path, got.status, got.body)
		}
	}
	if got := viewer.post("/api/automation/commands", body); got.status != http.StatusForbidden || !strings.Contains(got.body, "org.manage_devices") {
		t.Errorf("an account without org.manage_devices: %d %s", got.status, got.body)
	}

	// A token reaches these routes only as a full token (server.config
	// asks for one), so it holds org.manage_devices when its account does
	if err := gdb.SetRolePermission("server_admin", "device.connect", true); err != nil {
		t.Fatal(err)
	}
	serverAdminToken, _ := w.makeToken("server_admin", `{"name":"sa","full":true,"read_only":false,"expires_in_days":1}`)
	if got := w.bearer(serverAdminToken).postJSON("/api/automation/commands", body); got.status != http.StatusForbidden || !strings.Contains(got.body, "org.manage_devices") {
		t.Errorf("the full token of a server admin without org.manage_devices: %d %s", got.status, got.body)
	}
	adminToken, _ := w.makeToken("super_admin", `{"name":"admin","full":true,"read_only":false,"expires_in_days":1}`)
	if got := w.bearer(adminToken).postJSON("/api/automation/commands", body); got.status != http.StatusCreated {
		t.Errorf("a full token with org.manage_devices: %d %s", got.status, got.body)
	}

	// With the fleet's permission but a policy that gives the fleet section
	// read only, the operator reads the commands and sends none
	w.setSection("operator", "automation", "write")
	w.setSection("operator", "fleet", "read")
	operator := w.agent().signIn("operator")
	if got := operator.get("/api/automation/commands"); got.status != http.StatusOK {
		t.Errorf("reading with fleet at read: %d %s", got.status, got.body)
	}
	if got := operator.post("/api/automation/commands", body); got.status != http.StatusForbidden || !strings.Contains(got.body, "fleet") {
		t.Errorf("sending with fleet at read: %d %s", got.status, got.body)
	}
	if _, err := w.db.Exec(ctx, "UPDATE panel_access_policies SET access_level = 'write' WHERE resource_key = 'fleet'"); err != nil {
		t.Fatal(err)
	}
	if got := w.agent().signIn("operator").post("/api/automation/commands", body); got.status != http.StatusCreated {
		t.Errorf("sending with fleet at write: %d %s", got.status, got.body)
	}
	if n := w.number("SELECT COUNT(*) FROM remote_commands"); n != 2 {
		t.Errorf("%d commands stored, want the full token's and the operator's", n)
	}
}

// A command from before the fleet, which waited for a route no client
// calls, ends as not delivered when the console starts.
func TestOldPendingCommandsEndAsNotDelivered(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		if _, err := sdb.Exec(ctx, `INSERT INTO remote_commands (device_id, command_type, payload, status, created_by) VALUES
			('D1', 'shell', 'a', 'pending', 'x'), ('D1', 'shell', 'b', 'running', 'x'), ('D1', 'shell', 'c', 'completed', 'x')`); err != nil {
			t.Fatal(err)
		}
		if _, err := sdb.Exec(ctx, `INSERT INTO remote_commands (device_id, command_type, payload, status, created_by, fleet_task_id) VALUES
			('D1', 'shell', 'd', 'pending', 'x', 7)`); err != nil {
			t.Fatal(err)
		}
		if err := sdb.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := sdb.Query(ctx, "SELECT payload, status FROM remote_commands ORDER BY id")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var payload, status string
			if err := rows.Scan(&payload, &status); err != nil {
				t.Fatal(err)
			}
			got = append(got, payload+"="+status)
		}
		if want := "a=not_delivered b=not_delivered c=completed d=pending"; strings.Join(got, " ") != want {
			t.Errorf("after the start: %v, want %s", got, want)
		}
	})
}

func TestAutomationCommandKeepsItsOwnRunAfterTaskRetarget(t *testing.T) {
	w, gdb := commandsWorld(t)
	if err := gdb.UpsertPeer(&db.Peer{ID: "CMDDESK2", Hostname: "CMDDESK2", OS: "Windows", Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	if err := gdb.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: "CMDDESK2", Kind: "identity", Status: "ok",
		Payload: `{"product_sku":"neodesk-desktop"}`, CollectedAt: httpx.StoredTime("2026-12-01T00:00:00Z")}); err != nil {
		t.Fatal(err)
	}
	admin := w.agent().signIn("admin")

	id, taskID := sentCommand(t, admin.post("/api/automation/commands", `{"device_id":"CMDDESK1","command_type":"shell","payload":"hostname"}`))
	finishRun(t, gdb, taskID, db.FleetRunSuccess, "output-from-A\n")

	// Retarget the underlying fleet task to CMDDESK2 and run a second batch before Automation reads.
	if got := admin.do(http.MethodPut, "/api/panel/fleet/tasks/"+strconv.FormatInt(taskID, 10),
		`{"name":"Edited","type":"script","targets":"CMDDESK2","script":"whoami","schedule_type":"immediate"}`,
		"Content-Type", "application/json", "X-CSRF-Token", admin.csrf()); got.status != http.StatusOK {
		t.Fatalf("edit fleet task: %d %s", got.status, got.body)
	}
	if got := admin.post("/api/panel/fleet/tasks/"+strconv.FormatInt(taskID, 10)+"/run", `{}`); got.status != http.StatusOK {
		t.Fatalf("run second batch: %d %s", got.status, got.body)
	}
	finishRun(t, gdb, taskID, db.FleetRunFailed, "output-from-B\n")

	got := admin.get("/api/automation/commands/" + id)
	if got.status != http.StatusOK || !strings.Contains(got.body, `"status":"completed"`) || !strings.Contains(got.body, `"result":"output-from-A\n"`) {
		t.Fatalf("automation command picked another device's later run: %d %s", got.status, got.body)
	}
}
