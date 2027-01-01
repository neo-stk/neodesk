package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// fakeFleetScope is the console's answer for three accounts: alice sees
// PEERAAA1 only, bob every device, and every other name is no account.
func fakeFleetScope(asked *[]string) FleetScope {
	return func(_ context.Context, account string) (func(string) bool, error) {
		*asked = append(*asked, account)
		switch account {
		case "alice":
			return func(id string) bool { return id == "PEERAAA1" }, nil
		case "bob":
			return nil, nil
		case "dave":
			return nil, ErrFleetAccountDisabled
		case "erin":
			return nil, ErrFleetAccountNoFleet
		}
		return nil, ErrFleetAccountGone
	}
}

// A scheduled task whose tag takes in a device outside its account's
// device scope runs only on the others; the device outside gets a
// skipped run that says why. The account is the one that changed the
// task last, else its creator (#382).
func TestFleetScheduleKeepsToTheAccountsScope(t *testing.T) {
	srv, database := fleetServer(t)
	for _, device := range []string{"PEERAAA1", "PEERBBB2"} {
		if err := database.UpdatePeerTags(device, "lab"); err != nil {
			t.Fatal(err)
		}
	}
	var asked []string
	srv.SetFleetScope(fakeFleetScope(&asked))

	status, out := createTask(t, srv, map[string]any{"name": "Nightly", "type": "script", "script": "id", "targets": "tag:lab",
		"schedule_type": "cron", "schedule_value": "* * * * *", "created_by": "alice"})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	taskID := int64(out["id"].(float64))
	due := func() time.Time {
		t.Helper()
		task, err := database.Fleet().GetFleetTask(taskID)
		if err != nil {
			t.Fatal(err)
		}
		next, err := time.Parse(time.RFC3339, task.NextRun)
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	srv.fleetTick(due())
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 1 {
		t.Errorf("alice's device got %d commands, want 1", len(got))
	}
	if got := commandsNamed(t, database, "PEERBBB2", fleetRunCommand); len(got) != 0 {
		t.Errorf("the device outside alice's scope got %d commands", len(got))
	}
	runs, _ := database.Fleet().ListFleetRuns(taskID, 0)
	var skipped *db.FleetRun
	for _, run := range runs {
		if run.DeviceID == "PEERBBB2" {
			skipped = run
		}
	}
	if skipped == nil || skipped.Status != db.FleetRunSkipped || !strings.Contains(skipped.Output, `outside the device scope of "alice"`) {
		t.Errorf("the run does not say the device was left out: %+v", skipped)
	}
	// The device in the scope succeeds; the run still did not reach all
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) == 1 {
		deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": got[0].ID, "status": "ok", "result": map[string]any{"exit_code": 0}})
	}
	if task, _ := database.Fleet().GetFleetTask(taskID); task.Status != db.FleetRunFailed {
		t.Errorf("a run that left a device out is %q, want failed", task.Status)
	}
	if len(asked) == 0 || asked[len(asked)-1] != "alice" {
		t.Errorf("the scope was asked for %v, want alice", asked)
	}

	// bob changes it: from now on it runs within bob's scope
	bob := Identity{Username: consoleBridge.Username, Role: auth.RoleAdmin, Actor: "bob"}
	if status, text := callAs(t, srv, bob, http.MethodPut, "/api/fleet/tasks/"+strconv.FormatInt(taskID, 10), `{"name":"Nightly, bob"}`); status != http.StatusOK {
		t.Fatalf("change: %d %s", status, text)
	}
	srv.fleetTick(due())
	if got := commandsNamed(t, database, "PEERBBB2", fleetRunCommand); len(got) != 1 {
		t.Errorf("after bob's change the device got %d commands, want 1", len(got))
	}

	// An account that no longer exists reaches nothing
	carol := Identity{Username: consoleBridge.Username, Role: auth.RoleAdmin, Actor: "carol"}
	if status, text := callAs(t, srv, carol, http.MethodPut, "/api/fleet/tasks/"+strconv.FormatInt(taskID, 10), `{"name":"Nightly, carol"}`); status != http.StatusOK {
		t.Fatalf("change: %d %s", status, text)
	}
	srv.fleetTick(due())
	runs, _ = database.Fleet().ListFleetRuns(taskID, 0)
	if len(runs) != 2 {
		t.Fatalf("carol's run: %+v", runs)
	}
	for _, run := range runs {
		if run.Status != db.FleetRunSkipped || !strings.Contains(run.Output, `the account "carol" it runs for no longer exists`) {
			t.Errorf("a run of an account that is gone: %+v", run)
		}
	}
	for _, device := range []string{"PEERAAA1", "PEERBBB2"} {
		if got := commandsNamed(t, database, device, fleetRunCommand); len(got) != 1 {
			t.Errorf("%s got %d commands, want still 1", device, len(got))
		}
	}
}

// A failed run goes again, by hand or by the task's retries, only on
// devices the task's account and the caller may still reach.
func TestFleetRetryKeepsToTheScope(t *testing.T) {
	srv, database := fleetServer(t)
	allowed := map[string]map[string]bool{
		"alice": {"PEERAAA1": true, "PEERBBB2": true},
		"bob":   {"PEERAAA1": true},
	}
	srv.SetFleetScope(func(_ context.Context, account string) (func(string) bool, error) {
		devices, ok := allowed[account]
		if !ok {
			return nil, errors.New("the scope can't be read")
		}
		return func(id string) bool { return devices[id] }, nil
	})
	// start makes a task of alice's on both devices, which fail it
	start := func(retries int) (path string, id int64) {
		t.Helper()
		status, out := createTask(t, srv, map[string]any{"name": "Fails", "type": "script", "script": "exit 1",
			"targets": "PEERAAA1,PEERBBB2", "retries": retries, "created_by": "alice"})
		if status != http.StatusCreated {
			t.Fatalf("create: %d %v", status, out)
		}
		id = int64(out["id"].(float64))
		return "/api/fleet/tasks/" + strconv.FormatInt(id, 10) + "/retry", id
	}
	fail := func(device string) {
		t.Helper()
		commands := commandsNamed(t, database, device, fleetRunCommand)
		deviceAnswers(t, srv, device, map[string]any{"id": commands[len(commands)-1].ID, "status": "ok", "result": map[string]any{"exit_code": 1}})
	}
	retry := func(path, actor string) int {
		t.Helper()
		status, _ := callAs(t, srv, Identity{Username: consoleBridge.Username, Role: auth.RoleAdmin, Actor: actor}, http.MethodPost, path, "{}")
		return status
	}
	// state is the runs of a task: device, status and attempt
	state := func(id int64) string {
		t.Helper()
		runs, err := database.Fleet().ListFleetRuns(id, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, run := range runs {
			out = append(out, fmt.Sprintf("%s %s %d", run.DeviceID, run.Status, run.Attempt))
		}
		sort.Strings(out)
		return strings.Join(out, ", ")
	}
	want := func(what string, id int64, want string) {
		t.Helper()
		if got := state(id); got != want {
			t.Errorf("%s: %s, want %s", what, got, want)
		}
	}

	path, id := start(0)
	fail("PEERAAA1")
	fail("PEERBBB2")
	if status := retry(path, "nobody"); status != http.StatusInternalServerError {
		t.Errorf("a retry while the caller's scope can't be read: %d", status)
	}
	want("then", id, "PEERAAA1 failed 1, PEERBBB2 failed 1")
	if status := retry(path, "bob"); status != http.StatusOK {
		t.Errorf("bob's retry: %d", status)
	}
	want("bob's retry", id, "PEERAAA1 pending 2, PEERBBB2 failed 1")
	allowed["alice"]["PEERBBB2"] = false
	if status := retry(path, "alice"); status != http.StatusForbidden {
		t.Errorf("alice's retry on a device that left the scope: %d, want 403", status)
	}
	want("alice's retry", id, "PEERAAA1 pending 2, PEERBBB2 failed 1")
	fail("PEERAAA1")

	allowed["alice"]["PEERBBB2"] = true
	_, id = start(3)
	allowed["alice"]["PEERBBB2"] = false
	fail("PEERAAA1")
	fail("PEERBBB2")
	want("the task's own retries", id, "PEERAAA1 pending 2, PEERBBB2 failed 1")
}

// A workflow's schedule keeps to the device scope of its account too, and
// its output names the devices it left out.
func TestFleetWorkflowScheduleKeepsToTheAccountsScope(t *testing.T) {
	srv, database := fleetServer(t)
	for _, device := range []string{"PEERAAA1", "PEERBBB2"} {
		if err := database.UpdatePeerTags(device, "lab"); err != nil {
			t.Fatal(err)
		}
	}
	var asked []string
	srv.SetFleetScope(fakeFleetScope(&asked))
	wf := `{"name":"Nightly","created_by":"alice","nodes":[
		{"id":"n1","type":"trigger_schedule","config":{"targets":"tag:lab","cron":"* * * * *"}},
		{"id":"n2","type":"action_script","config":{"script":"hostname","shell":"bash"}}
	],"connections":[{"id":"c1","from":"n1","to":"n2"}]}`
	status, text := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows", wf)
	if status != http.StatusCreated {
		t.Fatalf("save: %d %s", status, text)
	}
	id := strconv.FormatInt(int64(decode(t, text)["id"].(float64)), 10)
	now := time.Now()
	srv.runScheduledWorkflows(now)
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 1 {
		t.Errorf("alice's device got %d commands, want 1", len(got))
	}
	if got := commandsNamed(t, database, "PEERBBB2", fleetRunCommand); len(got) != 0 {
		t.Errorf("the device outside alice's scope got %d commands", len(got))
	}
	_, text = asConsole(t, srv, http.MethodGet, "/api/fleet/workflows/"+id+"/history", "")
	var history struct {
		History []struct {
			Output    string `json:"output"`
			StartedBy string `json:"started_by"`
		} `json:"history"`
	}
	if err := json.Unmarshal([]byte(text), &history); err != nil || len(history.History) != 1 {
		t.Fatalf("history: %s", text)
	}
	if run := history.History[0]; !strings.Contains(run.Output, `Left out, outside the device scope of "alice": PEERBBB2`) || run.StartedBy != "schedule:alice" {
		t.Errorf("the run does not say what it left out: %+v", run)
	}

	// bob changes it: the next minute's run reaches both devices
	bob := Identity{Username: consoleBridge.Username, Role: auth.RoleAdmin, Actor: "bob"}
	if status, text := callAs(t, srv, bob, http.MethodPut, "/api/fleet/workflows/"+id, `{"name":"Nightly, bob"}`); status != http.StatusOK {
		t.Fatalf("change: %d %s", status, text)
	}
	srv.runScheduledWorkflows(now.Add(time.Minute))
	if got := commandsNamed(t, database, "PEERBBB2", fleetRunCommand); len(got) != 1 {
		t.Errorf("after bob's change the device got %d commands, want 1", len(got))
	}
}

// Until the console gives its scopes, the scheduler runs nothing
// scheduled; a due task runs in the first round after.
func TestFleetSchedulerWaitsForTheConsole(t *testing.T) {
	srv, database := fleetServer(t)
	srv.HoldFleetSchedules()
	if _, err := srv.FleetAccountScope("alice"); err == nil {
		t.Error("before the console's scopes an account reaches every device")
	}
	status, out := createTask(t, srv, map[string]any{"name": "Every minute", "type": "update", "targets": "PEERAAA1",
		"schedule_type": "cron", "schedule_value": "* * * * *", "created_by": "alice"})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	task, _ := database.Fleet().GetFleetTask(int64(out["id"].(float64)))
	next, _ := time.Parse(time.RFC3339, task.NextRun)
	srv.fleetTick(next)
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 0 {
		t.Fatalf("before the console's scopes the round queued %d commands", len(got))
	}
	var asked []string
	srv.SetFleetScope(fakeFleetScope(&asked))
	srv.fleetTick(next)
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 1 {
		t.Errorf("with the scopes the round queued %d commands, want 1", len(got))
	}
}

// A disabled account, and one that may no longer manage devices, reach
// no device: the task's runs and the workflow's history say why (#522).
func TestFleetScheduleStopsForAnAccountWithoutFleet(t *testing.T) {
	srv, database := fleetServer(t)
	var asked []string
	srv.SetFleetScope(fakeFleetScope(&asked))
	for account, why := range map[string]string{
		"dave": `the account "dave" it runs for is disabled`,
		"erin": `the account "erin" it runs for may no longer manage devices`,
	} {
		status, out := createTask(t, srv, map[string]any{"name": "Nightly " + account, "type": "script", "script": "id", "targets": "PEERAAA1",
			"schedule_type": "cron", "schedule_value": "* * * * *", "created_by": account})
		if status != http.StatusCreated {
			t.Fatalf("create: %d %v", status, out)
		}
		taskID := int64(out["id"].(float64))
		task, _ := database.Fleet().GetFleetTask(taskID)
		next, _ := time.Parse(time.RFC3339, task.NextRun)
		srv.runDueFleetTasks(next)
		runs, _ := database.Fleet().ListFleetRuns(taskID, 0)
		if len(runs) != 1 || runs[0].Status != db.FleetRunSkipped || !strings.Contains(runs[0].Output, why) {
			t.Errorf("%s's task: %+v, want a skipped run saying %q", account, runs, why)
		}

		wf := `{"name":"Nightly ` + account + `","created_by":"` + account + `","nodes":[
			{"id":"n1","type":"trigger_schedule","config":{"targets":"PEERAAA1","cron":"* * * * *"}},
			{"id":"n2","type":"action_script","config":{"script":"hostname","shell":"bash"}}
		],"connections":[{"id":"c1","from":"n1","to":"n2"}]}`
		status, text := asConsole(t, srv, http.MethodPost, "/api/fleet/workflows", wf)
		if status != http.StatusCreated {
			t.Fatalf("save: %d %s", status, text)
		}
		id := strconv.FormatInt(int64(decode(t, text)["id"].(float64)), 10)
		srv.runScheduledWorkflows(time.Now())
		_, text = asConsole(t, srv, http.MethodGet, "/api/fleet/workflows/"+id+"/history", "")
		if !strings.Contains(text, "Left out, "+strings.ReplaceAll(why, `"`, `\"`)) {
			t.Errorf("%s's workflow history: %s", account, text)
		}
	}
	if got := commandsNamed(t, database, "PEERAAA1", fleetRunCommand); len(got) != 0 {
		t.Errorf("the device got %d commands from accounts without Fleet", len(got))
	}
}

// resourceCall sends a call about org-a's resources as the console does for
// an account.
func resourceCall(t *testing.T, srv *Server, account, method, id, body string) (int, string) {
	t.Helper()
	return callAs(t, srv, Identity{Username: consoleBridge.Username, Role: auth.RoleAdmin, Actor: account}, method, "/api/fleet/resources/org-a"+id, body)
}

// An account with a device scope gives resources to devices of its scope that
// it names, and changes or deletes only resources no other device gets. The
// list stays whole, resources without an account go on applying, and an
// account that sees every device manages all of them.
func TestFleetResourcesKeepToTheAccountsScope(t *testing.T) {
	srv, database := fleetServer(t)
	lab := &db.DeviceGroup{Name: "Lab", SourceType: "manual"}
	if err := database.CreateDeviceGroup(lab); err != nil {
		t.Fatal(err)
	}
	if err := database.(db.PanelGroupStore).SetDeviceGroupPeers(lab.GUID, []string{"PEERAAA1"}); err != nil {
		t.Fatal(err)
	}
	var stored []string
	for _, scope := range []string{`"scope":"org"`, `"scope":"device","scope_value":"PEERBBB2"`} {
		status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a", `{"name":"Office","type":"dns","address":"192.0.2.1",`+scope+`}`)
		if status != http.StatusCreated {
			t.Fatalf("store a resource: %d %s", status, body)
		}
		stored = append(stored, "/"+strconv.FormatInt(int64(decode(t, body)["id"].(float64)), 10))
	}
	var asked []string
	srv.SetFleetScope(fakeFleetScope(&asked))
	lists := func(device string) int { return len(commandsNamed(t, database, device, fleetResourcesCommand)) }
	count := func() int {
		t.Helper()
		list, err := database.Fleet().ListFleetResources("org-a")
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	others := lists("PEERBBB2")

	for _, scope := range []string{`"scope":"org"`, `"scope":""`, `"scope":"group","scope_value":"Lab"`, `"scope":"device","scope_value":"PEERBBB2"`, `"scope":"device","scope_value":"PEERAAA1, PEERBBB2"`} {
		if status, body := resourceCall(t, srv, "alice", http.MethodPost, "", `{"name":"DNS","type":"dns","address":"192.0.2.2",`+scope+`}`); status != http.StatusForbidden {
			t.Errorf("alice adds one with %s: %d %s, want 403", scope, status, body)
		}
	}
	status, body := resourceCall(t, srv, "alice", http.MethodPost, "", `{"name":"DNS","type":"dns","address":"192.0.2.2","scope":"device","scope_value":"PEERAAA1"}`)
	if status != http.StatusCreated {
		t.Fatalf("alice adds one for a device of the scope: %d %s", status, body)
	}
	own := "/" + strconv.FormatInt(int64(decode(t, body)["id"].(float64)), 10)
	for _, change := range []string{`{"scope":"org"}`, `{"scope":"group","scope_value":"Lab"}`, `{"scope_value":"PEERBBB2"}`} {
		if status, body := resourceCall(t, srv, "alice", http.MethodPut, own, change); status != http.StatusForbidden {
			t.Errorf("alice changes the own one to %s: %d %s, want 403", change, status, body)
		}
	}
	if status, body := resourceCall(t, srv, "alice", http.MethodPut, own, `{"address":"192.0.2.3"}`); status != http.StatusOK {
		t.Errorf("alice changes the own one: %d %s", status, body)
	}
	for _, id := range stored {
		if status, body := resourceCall(t, srv, "alice", http.MethodPut, id, `{"scope":"device","scope_value":"PEERAAA1"}`); status != http.StatusForbidden {
			t.Errorf("alice changes one of other devices: %d %s, want 403", status, body)
		}
		if status, body := resourceCall(t, srv, "alice", http.MethodDelete, id, ""); status != http.StatusForbidden {
			t.Errorf("alice deletes one of other devices: %d %s, want 403", status, body)
		}
	}
	if got := lists("PEERBBB2"); got != others {
		t.Errorf("the device outside the scope got %d lists, want still %d", got, others)
	}
	// The list is whole for everybody and says what the account may change
	list := func(account, limited, want string) {
		t.Helper()
		status, body := resourceCall(t, srv, account, http.MethodGet, "", "")
		out, got := decode(t, body), ""
		for _, entry := range out["resources"].([]any) {
			got += strconv.FormatBool(entry.(map[string]any)["can_edit"].(bool)) + " "
		}
		if status != http.StatusOK || got != want || strconv.FormatBool(out["limited"].(bool)) != limited {
			t.Errorf("%s reads the list: %d %s, want limited %s and can_edit %s", account, status, body, limited, want)
		}
	}
	list("alice", "true", "false false true ")
	list("bob", "false", "true true true ")

	srv.SetFleetScope(func(context.Context, string) (func(string) bool, error) { return nil, errUnreadable })
	list("alice", "true", "false false false ")
	for method, id := range map[string]string{http.MethodPost: "", http.MethodPut: own, http.MethodDelete: own} {
		if status, body := resourceCall(t, srv, "alice", method, id, `{"name":"DNS","type":"dns","address":"192.0.2.4","scope":"device","scope_value":"PEERAAA1"}`); status != http.StatusInternalServerError {
			t.Errorf("%s without a readable scope: %d %s, want 500", method, status, body)
		}
	}
	if got := count(); got != 3 {
		t.Errorf("%d resources are stored, want 3", got)
	}

	srv.SetFleetScope(fakeFleetScope(&asked))
	if status, body := resourceCall(t, srv, "alice", http.MethodDelete, own, ""); status != http.StatusOK {
		t.Errorf("alice deletes the own one: %d %s", status, body)
	}
	for _, id := range stored {
		if status, body := resourceCall(t, srv, "bob", http.MethodDelete, id, ""); status != http.StatusOK {
			t.Errorf("bob deletes one: %d %s", status, body)
		}
	}
}

// At the API port the caller's own device scope holds for resources.
func TestFleetResourcesKeepToTheCallersScope(t *testing.T) {
	srv := scopedFixture(t)
	database := srv.db
	if err := database.CreateOrganization(&db.Organization{ID: "org-a", Name: "Acme", Slug: "acme", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	user := &db.User{Username: "rv_op", PasswordHash: "x", Role: auth.RoleOperator}
	if err := database.CreateUser(user); err != nil {
		t.Fatal(err)
	}
	if _, err := database.LinkUserToOrg("org-a", user.ID, db.OrgRoleUser); err != nil {
		t.Fatal(err)
	}
	if err := database.SetRolePermission(auth.RoleOperator, auth.PermOrgManageDevices, true); err != nil {
		t.Fatal(err)
	}
	for _, device := range []string{"PEERAAA1", "PEERBBB2"} {
		if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-a", DeviceID: device}); err != nil {
			t.Fatal(err)
		}
	}
	add := func(id Identity, scope string) (int, string) {
		t.Helper()
		return callAs(t, srv, id, http.MethodPost, "/api/fleet/resources/org-a", `{"name":"DNS","type":"dns","address":"192.0.2.1",`+scope+`}`)
	}
	operator := Identity{Username: "rv_op", Role: auth.RoleOperator}
	for scope, want := range map[string]int{
		`"scope":"org"`: http.StatusForbidden,
		`"scope":"device","scope_value":"PEERAAA1"`: http.StatusForbidden,
		`"scope":"device","scope_value":"PEERBBB2"`: http.StatusCreated,
	} {
		if status, body := add(operator, scope); status != want {
			t.Errorf("operator, %s: %d %s, want %d", scope, status, body, want)
		}
	}
	if status, body := add(Identity{Username: "root", Role: auth.RoleSuperAdmin}, `"scope":"org"`); status != http.StatusCreated {
		t.Errorf("super admin, the organization: %d %s, want 201", status, body)
	}
}

// Names and addresses are taken with every character their type has a use
// for. A stored text stays until it is changed, and devices get a name with
// plain apostrophes.
func TestFleetResourceTexts(t *testing.T) {
	srv, database := fleetServer(t)
	add := func(kind, name, address string) (int, string) {
		t.Helper()
		raw, err := json.Marshal(map[string]string{"name": name, "type": kind, "address": address, "scope": "device", "scope_value": "PEERAAA1"})
		if err != nil {
			t.Fatal(err)
		}
		return asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a", string(raw))
	}
	for _, c := range []struct {
		kind, name, address string
		want                int
	}{
		{"network_drive", "Z:", `\\srv\daten$`, 201},
		{"network_drive", "Büro & Lager (2. OG)", `\\srv.example.com\Müller's files\O'Neill`, 201},
		{"network_drive", "Web", `\\srv@SSL@8443\DavWWWRoot`, 201},
		{"network_drive", "Slashes", `//srv/share`, 201},
		{"printer", "Chef\u2019s printer", `\\srv\HP LaserJet, 1st floor`, 201},
		{"printer", "Host", "print_srv-1.example.com", 201},
		{"dns", "DNS", "192.0.2.1, 2001:db8::1;192.0.2.2", 201},
		{"vpn", "VPN", "vpn.büro.example", 201},
		{"proxy", "Proxy", "http://proxy.example.com:3128/", 201},
		{"proxy", "Proxy 6", "[2001:db8::1]:3128", 201},
		{"network_drive", "Pipe", `\\srv\share|x`, 400},
		{"printer", "Quote", `\\srv\a"b`, 400},
		{"printer", "Host", "print srv", 400},
		{"dns", "DNS", "a'b", 400},
		{"vpn", "VPN", "a;b", 400},
		{"proxy", "Proxy", "a b", 400},
		{"vpn", "Two\nlines", "vpn.example.com", 400},
		{"vpn", "Two\u2028lines", "vpn.example.com", 400},
	} {
		if status, body := add(c.kind, c.name, c.address); status != c.want {
			t.Errorf("%s %q at %q: %d %s, want %d", c.kind, c.name, c.address, status, body, c.want)
		}
	}
	lists := commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand)
	if last := lists[len(lists)-1].Args; !strings.Contains(last, "Chef's printer") && !strings.Contains(last, `Chef\u0027s printer`) {
		t.Errorf("the device's list: %s, want Chef's printer", last)
	}

	old := &db.FleetResource{OrgID: "org-a", Name: "Old\tname", Type: "printer", Address: "old printer", Scope: "org", Active: true}
	if err := database.Fleet().CreateFleetResource(old); err != nil {
		t.Fatal(err)
	}
	path := "/api/fleet/resources/org-a/" + strconv.FormatInt(old.ID, 10)
	if status, body := asConsole(t, srv, http.MethodPut, path, `{"name":"Old\tname","type":"printer","address":"old printer","active":false}`); status != http.StatusOK {
		t.Errorf("switch a stored resource off: %d %s, want 200", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, path, `{"address":"new printer"}`); status != http.StatusBadRequest {
		t.Errorf("change its address: %d %s, want 400", status, body)
	}
}

// At the API port a caller with a device scope has the workflows whose
// triggers name its devices alone, and of those that name none the ones it
// made. Its own steps name its devices, also in the workflows they start.
func TestFleetWorkflowsKeepToTheCallersScope(t *testing.T) {
	srv := scopedFixture(t)
	if err := srv.db.SetRolePermission(auth.RoleOperator, auth.PermOrgManageDevices, true); err != nil {
		t.Fatal(err)
	}
	const alert = `{"id":"n1","type":"trigger_event","config":{"min_severity":"info"}}`
	manual := func(targets string) string {
		return `{"id":"n1","type":"trigger_manual","config":{"targets":"` + targets + `"}}`
	}
	saved := func(nodes string) string {
		t.Helper()
		wf := &db.FleetWorkflow{Name: "saved", Nodes: "[" + nodes + "]", Connections: "[]", CreatedBy: "alice"}
		if err := srv.db.Fleet().CreateFleetWorkflow(wf); err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(wf.ID, 10)
	}
	call := func(method, path, body string) (int, string) {
		t.Helper()
		return listenerCall(t, srv, method, path, body, map[string]string{"X-API-Key": testOperatorKey})
	}
	starts := func(id string) string {
		return `,{"id":"n2","type":"result_chain","config":{"workflow_id":"` + id + `"}}`
	}
	onAlert, theirs, both := saved(alert), saved(manual("PEERAAA1")), saved(manual("tag:rv"))
	mine := saved(manual("PEERBBB2"))
	chained := saved(manual("PEERBBB2") + starts(onAlert))
	status, body := call(http.MethodPost, "/api/fleet/workflows", `{"name":"own","nodes":[`+alert+`],"connections":[]}`)
	if status != http.StatusCreated {
		t.Fatalf("a workflow of the caller's own: %d %s", status, body)
	}
	own := strconv.FormatInt(int64(decode(t, body)["id"].(float64)), 10)

	_, list := call(http.MethodGet, "/api/fleet/workflows", "")
	for id, want := range map[string]bool{onAlert: false, theirs: false, both: false, chained: false, mine: true, own: true} {
		if got := strings.Contains(list, `"id":`+id+`,`); got != want {
			t.Errorf("the list holds %s: %v, want %v (%s)", id, got, want, list)
		}
		for _, c := range [][3]string{{http.MethodGet, "", ""}, {http.MethodGet, "/history", ""}, {http.MethodPost, "/execute", `{"dry_run":true}`},
			{http.MethodPut, "", `{"name":"renamed"}`}, {http.MethodDelete, "", ""}} {
			status, body := call(c[0], "/api/fleet/workflows/"+id+c[1], c[2])
			if (status == http.StatusNotFound) == want {
				t.Errorf("%s %s%s: %d %s, want it there %v", c[0], id, c[1], status, body, want)
			}
		}
		if wf, err := srv.db.Fleet().GetFleetWorkflow(func() int64 { n, _ := strconv.ParseInt(id, 10, 64); return n }()); (err == nil) == want {
			t.Errorf("after the calls %s is %+v (%v)", id, wf, err)
		}
	}
	for steps, want := range map[string]int{manual("PEERBBB2"): http.StatusOK, manual("PEERAAA1"): http.StatusForbidden, manual("tag:rv"): http.StatusForbidden, manual("tag:none"): http.StatusForbidden,
		alert + starts(onAlert): http.StatusForbidden} {
		if status, body := call(http.MethodPost, "/api/fleet/workflows/draft/execute", `{"dry_run":true,"nodes":[`+steps+`],"connections":[]}`); status != want {
			t.Errorf("run %s: %d %s, want %d", steps, status, body, want)
		}
		if want != http.StatusOK {
			if status, body := call(http.MethodPost, "/api/fleet/workflows", `{"name":"x","nodes":[`+steps+`],"connections":[]}`); status != want {
				t.Errorf("save %s: %d %s, want %d", steps, status, body, want)
			}
		}
	}
	if _, list := asConsole(t, srv, http.MethodGet, "/api/fleet/workflows", ""); strings.Count(list, `"saved"`) != 4 {
		t.Errorf("the console's list: %s, want the four others", list)
	}
}

// At the API port a caller with a device scope has the fleet tasks that go
// to its devices alone, now and in their last run, and makes tasks for
// those. One whose tag no device has goes to none of them.
func TestFleetTasksKeepToTheCallersScope(t *testing.T) {
	srv := scopedFixture(t)
	if err := srv.db.SetRolePermission(auth.RoleOperator, auth.PermOrgManageDevices, true); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) (int, string) {
		t.Helper()
		return listenerCall(t, srv, method, path, body, map[string]string{"X-API-Key": testOperatorKey})
	}
	ids := map[string]string{}
	for _, targets := range []string{"PEERAAA1", "PEERBBB2", "tag:rv", "PEERAAA1,PEERBBB2", "tag:none"} {
		task := &db.FleetTask{Name: "Restart " + targets, Type: "script", Targets: targets, Script: "hostname", ScheduleType: "cron", ScheduleValue: "0 3 * * *", CreatedBy: "alice"}
		if err := srv.db.Fleet().CreateFleetTask(task); err != nil {
			t.Fatal(err)
		}
		ids[targets] = strconv.FormatInt(task.ID, 10)
	}
	_, list := call(http.MethodGet, "/api/fleet/tasks", "")
	for targets, id := range ids {
		want := targets == "PEERBBB2"
		if got := strings.Contains(list, `"Restart `+targets+`"`); got != want {
			t.Errorf("the list holds the task for %s: %v, want %v", targets, got, want)
		}
		for _, c := range [][2]string{{http.MethodGet, ""}, {http.MethodGet, "/output"}, {http.MethodPost, "/run"}, {http.MethodPost, "/cancel"}, {http.MethodDelete, ""}} {
			if status, body := call(c[0], "/api/fleet/tasks/"+id+c[1], "{}"); (status == http.StatusNotFound) == want {
				t.Errorf("%s of the task for %s%s: %d %s, want it there %v", c[0], targets, c[1], status, body, want)
			}
		}
	}
	// This one goes to the caller's device now and went to another one last
	moved := &db.FleetTask{Name: "Moved", Type: "script", Targets: "PEERBBB2", Script: "hostname", ScheduleType: "cron", ScheduleValue: "0 3 * * *", CreatedBy: "alice"}
	if err := srv.db.Fleet().CreateFleetTask(moved); err != nil {
		t.Fatal(err)
	}
	for i, device := range []string{"PEERBBB2", "PEERAAA1"} {
		if err := srv.db.Fleet().StartFleetRuns(moved.ID, i+1, "", []*db.FleetRun{{TaskID: moved.ID, Batch: i + 1, DeviceID: device, Attempt: 1, Status: db.FleetRunFailed}}, nil); err != nil {
			t.Fatal(err)
		}
		want := http.StatusOK
		if device != "PEERBBB2" {
			want = http.StatusNotFound
		}
		if status, body := call(http.MethodGet, "/api/fleet/tasks/"+strconv.FormatInt(moved.ID, 10)+"/output", ""); status != want {
			t.Errorf("the output of a run on %s: %d %s, want %d", device, status, body, want)
		}
	}
	for targets, want := range map[string]int{"PEERBBB2": http.StatusCreated, "PEERAAA1": http.StatusBadRequest, "tag:rv": http.StatusForbidden} {
		if status, body := call(http.MethodPost, "/api/fleet/tasks", `{"name":"x","type":"script","script":"hostname","schedule_type":"cron","schedule_value":"0 3 * * *","targets":"`+targets+`"}`); status != want {
			t.Errorf("a task for %s: %d %s, want %d", targets, status, body, want)
		}
	}
	if _, list := asConsole(t, srv, http.MethodGet, "/api/fleet/tasks", ""); strings.Count(list, `"Restart `) != 4 {
		t.Errorf("the console's list: %s, want the four others", list)
	}
}
