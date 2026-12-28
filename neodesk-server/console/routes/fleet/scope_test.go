package fleet_test

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/rolegrant"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// scopeAPI stands in for the API server: devices D1 and D2, the tag lab
// on both, task 1 on D1 and task 2 on tag:lab, workflow 7 started on D2,
// and the compliance rows of both devices. It records the fleet calls
// that change something.
type scopeAPI struct {
	mu      sync.Mutex
	changes []string
}

func (a *scopeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	write := func(status int, body string) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	path := strings.TrimPrefix(r.URL.Path, "/api")
	if r.Method != http.MethodGet && path != "/fleet/targets/resolve" {
		change := r.Method + " " + path
		if raw, _ := io.ReadAll(r.Body); strings.Contains(string(raw), "D2") {
			change += " about D2"
		}
		a.mu.Lock()
		a.changes = append(a.changes, change)
		a.mu.Unlock()
	}
	switch {
	case path == "/peers":
		write(200, `[{"id":"D1"},{"id":"D2"}]`)
	case path == "/remote-targets":
		write(200, `[]`)
	case path == "/fleet/targets/resolve":
		var body struct{ Targets string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		devices := map[string]string{"D1": `["D1"]`, "D2": `["D2"]`, "tag:lab": `["D1","D2"]`, "tag:empty": `[]`}[body.Targets]
		if devices == "" {
			write(400, `{"error":"Unknown devices or groups: `+body.Targets+`","code":"unknown_targets"}`)
			return
		}
		write(200, `{"success":true,"devices":`+devices+`}`)
	case path == "/fleet/tasks" && r.Method == http.MethodGet:
		// Long enough for the console to compress a whole list
		write(200, `{"success":true,"tasks":[{"id":1,"name":"Mine","targets":"D1"},{"id":2,"name":"Lab","targets":"tag:lab","script":"`+strings.Repeat("x", 2000)+`"}]}`)
	case path == "/fleet/tasks" && r.Method == http.MethodPost:
		write(201, `{"success":true,"id":3}`)
	case strings.HasPrefix(path, "/fleet/tasks/1"):
		write(200, `{"success":true,"task":{"id":1,"targets":"D1"},"runs":[],"output":"[D1] pending"}`)
	case strings.HasPrefix(path, "/fleet/tasks/4"):
		// on D1 now, its last run was on D2 too
		write(200, `{"success":true,"task":{"id":4,"targets":"D1"},"runs":[{"device_id":"D1"},{"device_id":"D2"}],"output":"[D2] secret output"}`)
	case strings.HasPrefix(path, "/fleet/tasks/5"):
		write(200, `{"success":true,"task":{"id":5,"targets":"tag:empty"},"runs":[]}`)
	case strings.HasPrefix(path, "/fleet/tasks/2"):
		write(200, `{"success":true,"task":{"id":2,"targets":"tag:lab"},"runs":[],"output":"[D2] secret output"}`)
	case path == "/fleet/workflows" && r.Method == http.MethodGet:
		write(200, `{"success":true,"workflows":[{"id":7,"name":"Other"},{"id":80,"name":"Foreign alert"},{"id":81,"name":"Own alert"},{"id":82,"name":"Changed alert"},{"id":83,"name":"Own on D2"},{"id":84,"name":"Foreign on D1"},{"id":85,"name":"Foreign manual"}]}`)
	case strings.HasPrefix(path, "/fleet/workflows/8"):
		// Workflows by who made them, who changed them last and their steps
		const alert = `{"id":"n1","type":"trigger_event","config":{"event":"alert.raised"}}`
		id := strings.Split(path, "/")[3]
		by := map[string][3]string{
			"80": {"e2e_admin", "", alert},
			"81": {"e2e_operator", "", alert},
			"82": {"e2e_admin", "e2e_operator", alert},
			"83": {"e2e_operator", "", alert + `,{"id":"n2","type":"trigger_manual","config":{"targets":"D2"}}`},
			"84": {"e2e_admin", "", `{"id":"n1","type":"trigger_manual","config":{"targets":"D1"}}`},
			"85": {"e2e_admin", "", `{"id":"n1","type":"action_script","config":{"script":"id"}}`},
		}[id]
		write(200, `{"success":true,"data":{"id":`+id+`,"created_by":"`+by[0]+`","updated_by":"`+by[1]+`","nodes":[`+by[2]+`],"connections":[]}}`)
	case strings.HasPrefix(path, "/fleet/workflows/7"):
		write(200, `{"success":true,"data":{"id":7,"nodes":[{"id":"n1","type":"trigger_manual","config":{"targets":"D2"}}],"connections":[]}}`)
	case strings.HasPrefix(path, "/fleet/workflows"):
		write(200, `{"success":true,"output":"ran"}`)
	case path == "/fleet/software":
		write(200, `{"success":true}`)
	case path == "/fleet/compliance":
		write(200, `{"success":true,"devices":[{"id":"D1","device_id":"D1"},{"id":"D2","device_id":"D2"}]}`)
	case strings.HasPrefix(path, "/fleet/compliance/"):
		write(202, `{"success":true}`)
	default:
		write(404, `{"error":"not found"}`)
	}
}

// TestAWorkflowWithoutDevicesIsItsAuthors: a workflow whose trigger names no
// devices, as one that starts on an alert, is in a limited account's list
// and open to it only when the account made it or changed it last. One that
// names devices is its account's by them, whoever made it.
func TestAWorkflowWithoutDevicesIsItsAuthors(t *testing.T) {
	rolegrant.Grant(t, "operator", "org.manage_devices")
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := &scopeAPI{}
		w := replay.NewWorldWithAPI(t, db, func(cfg *config.Config) { cfg.DeviceScopeDefault = "restricted" }, nil, api)
		if _, err := db.Exec(context.Background(), "INSERT INTO user_peer_grants (user_id, peer_id) VALUES (?, 'D1')", replay.Users["operator"].ID); err != nil {
			t.Fatal(err)
		}
		do := func(role, method, path, body string) replay.Answer {
			req := replay.Request{Role: role, Method: method, Path: path}
			if body != "" {
				req.Body = replay.Text(body)
			}
			return w.Do(req)
		}
		open := map[string]bool{"Foreign alert": false, "Own alert": true, "Changed alert": true, "Own on D2": false, "Foreign on D1": true, "Foreign manual": false}
		list, all := do("operator", "GET", "/api/panel/fleet/workflows", ""), do("admin", "GET", "/api/panel/fleet/workflows", "")
		for name, want := range open {
			if got := strings.Contains(list.Body, `"`+name+`"`); got != want {
				t.Errorf("the operator's list holds %s: %v, want %v", name, got, want)
			}
			if !strings.Contains(all.Body, `"`+name+`"`) {
				t.Errorf("the admin's list lacks %s", name)
			}
		}
		const alert = `{"name":"x","nodes":[{"id":"n1","type":"trigger_event","config":{"event":"alert.raised"}}]}`
		for id, want := range map[string]int{"80": 404, "81": 200, "82": 200, "83": 404, "84": 200, "85": 404} {
			at := "/api/panel/fleet/workflows/" + id
			for _, c := range []struct{ method, path, body string }{{"GET", at, ""}, {"GET", at + "/history", ""}, {"PUT", at, alert}, {"POST", at + "/execute", "{}"}, {"DELETE", at, ""}} {
				if got := do("operator", c.method, c.path, c.body); got.Status != want {
					t.Errorf("%s %s as the operator: %d %s, want %d", c.method, c.path, got.Status, got.Body, want)
				}
			}
		}
		// A new one that starts on an alert is the account's to make, one
		// that goes on with somebody else's isn't
		if got := do("operator", "POST", "/api/panel/fleet/workflows", alert); got.Status != 200 {
			t.Errorf("a workflow of the operator's own: %d %s", got.Status, got.Body)
		}
		for id, want := range map[string]int{"80": 403, "81": 200} {
			chain := `{"name":"x","nodes":[{"id":"n1","type":"trigger_manual","config":{"targets":"D1"}},{"id":"n2","type":"result_chain","config":{"workflow_id":"` + id + `"}}]}`
			if got := do("operator", "POST", "/api/panel/fleet/workflows", chain); got.Status != want {
				t.Errorf("a workflow that starts workflow %s: %d %s, want %d", id, got.Status, got.Body, want)
			}
		}
	})
}

// TestFleetKeepsToTheDeviceScope: the console calls the API server as
// itself, which sees every device, so an account with a limited device
// scope is held to it here. The operator below was given D1 only: it
// sees the task on D1 and not the one whose tag also takes in D2, makes
// no task, workflow run or scan on D2, and reads nothing of D2. The admin
// sees and does everything.
func TestFleetKeepsToTheDeviceScope(t *testing.T) {
	// The operator here stands for an account that runs fleet tasks, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "org.manage_devices")
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := &scopeAPI{}
		restricted := func(cfg *config.Config) { cfg.DeviceScopeDefault = "restricted" }
		w := replay.NewWorldWithAPI(t, db, restricted, nil, api)
		if _, err := db.Exec(context.Background(), "INSERT INTO user_peer_grants (user_id, peer_id) VALUES (?, 'D1')", replay.Users["operator"].ID); err != nil {
			t.Fatal(err)
		}
		do := func(role, method, path, body string) replay.Answer {
			req := replay.Request{Role: role, Method: method, Path: path}
			if body != "" {
				req.Body = replay.Text(body)
			}
			return w.Do(req)
		}
		const outside = `{"error":"Device is outside your device scope"}`

		if got := do("operator", "GET", "/api/panel/fleet/tasks", ""); got.Status != 200 || !strings.Contains(got.Body, `"Mine"`) || strings.Contains(got.Body, `"Lab"`) {
			t.Errorf("the operator's task list: %d %s, want task 1 only", got.Status, got.Body)
		}
		// Also when the browser takes gzip, as every browser does
		got := w.Do(replay.Request{Role: "operator", Path: "/api/panel/fleet/tasks", Headers: map[string]string{"Accept-Encoding": "gzip"}})
		body := got.Body
		if got.Header.Get("Content-Encoding") == "gzip" {
			if zr, err := gzip.NewReader(strings.NewReader(body)); err == nil {
				raw, _ := io.ReadAll(zr)
				body = string(raw)
			}
		}
		if got.Status != 200 || !strings.Contains(body, `"Mine"`) || strings.Contains(body, `"Lab"`) {
			t.Errorf("the operator's task list with gzip: %d %.300s, want task 1 only", got.Status, body)
		}
		if got := do("admin", "GET", "/api/panel/fleet/tasks", ""); !strings.Contains(got.Body, `"Lab"`) {
			t.Errorf("the admin's task list: %d %s, want both tasks", got.Status, got.Body)
		}
		for _, c := range []struct{ method, path, body string }{
			{"GET", "/api/panel/fleet/tasks/2", ""},
			{"GET", "/api/panel/fleet/tasks/2/output", ""},
			{"PUT", "/api/panel/fleet/tasks/2", `{"name":"x"}`},
			{"DELETE", "/api/panel/fleet/tasks/2", ""},
			{"POST", "/api/panel/fleet/tasks/2/retry", "{}"},
			{"POST", "/api/panel/fleet/tasks/2/run", "{}"},
			{"POST", "/api/panel/fleet/tasks/2/cancel", "{}"},
			{"GET", "/api/panel/fleet/tasks/4/output", ""},
			{"POST", "/api/panel/fleet/tasks/4/retry", "{}"},
			{"PUT", "/api/panel/fleet/tasks/5", `{"name":"x"}`},
		} {
			if got := do("operator", c.method, c.path, c.body); got.Status != 404 || got.Body != `{"error":"Task not found"}` {
				t.Errorf("%s %s as the operator: %d %s, want 404", c.method, c.path, got.Status, got.Body)
			}
		}
		if got := do("operator", "GET", "/api/panel/fleet/tasks/1/output", ""); got.Status != 200 {
			t.Errorf("the output of the operator's own task: %d %s", got.Status, got.Body)
		}
		for _, targets := range []string{"D2", "tag:lab", "tag:empty"} {
			if got := do("operator", "POST", "/api/panel/fleet/tasks", `{"name":"x","type":"script","script":"id","targets":"`+targets+`"}`); got.Status != 403 || got.Body != outside {
				t.Errorf("the operator's task on %s: %d %s, want 403", targets, got.Status, got.Body)
			}
		}
		if got := do("operator", "PUT", "/api/panel/fleet/tasks/1", `{"targets":"D2"}`); got.Status != 403 || got.Body != outside {
			t.Errorf("the operator moves its task to D2: %d %s, want 403", got.Status, got.Body)
		}
		// The API server takes a number for the ID it writes
		if got := do("operator", "POST", "/api/panel/fleet/tasks", `{"name":"x","type":"script","script":"id","targets":123456789}`); got.Status != 403 || got.Body != outside {
			t.Errorf("the operator's task on a device given as a number: %d %s, want 403", got.Status, got.Body)
		}
		if got := do("operator", "POST", "/api/panel/fleet/tasks", `{"name":"x","type":"script","script":"id","targets":"D1"}`); got.Status != 201 {
			t.Errorf("the operator's task on D1: %d %s", got.Status, got.Body)
		}

		if got := do("operator", "GET", "/api/panel/fleet/workflows", ""); got.Status != 200 || strings.Contains(got.Body, `"Other"`) {
			t.Errorf("the operator's workflows: %d %s, want none", got.Status, got.Body)
		}
		for _, c := range []struct{ method, path string }{
			{"GET", "/api/panel/fleet/workflows/7"}, {"POST", "/api/panel/fleet/workflows/7/execute"}, {"GET", "/api/panel/fleet/workflows/7/history"}, {"DELETE", "/api/panel/fleet/workflows/7"},
		} {
			body := ""
			if c.method == "POST" {
				body = "{}"
			}
			if got := do("operator", c.method, c.path, body); got.Status != 404 {
				t.Errorf("%s %s as the operator: %d %s, want 404", c.method, c.path, got.Status, got.Body)
			}
		}
		draft := `{"dry_run":false,"nodes":[{"id":"n1","type":"trigger_manual","config":{"targets":"D2"}},{"id":"n2","type":"action_script","config":{"script":"id"}}],"connections":[{"from":"n1","to":"n2"}]}`
		for _, path := range []string{"/api/panel/fleet/workflows/draft/execute", "/api/panel/fleet/workflows"} {
			if got := do("operator", "POST", path, draft); got.Status != 403 || got.Body != outside {
				t.Errorf("POST %s on D2 as the operator: %d %s, want 403", path, got.Status, got.Body)
			}
		}

		// What was checked is what the API server gets
		onD1 := `[{"id":"n1","type":"trigger_manual","config":{"targets":"D1"}}]`
		if got := do("operator", "POST", "/api/panel/fleet/workflows", `{"name":"x","nodes":`+onD1+`,"Nodes":`+strings.Replace(onD1, "D1", "D2", 1)+`}`); got.Status != 200 {
			t.Errorf("the operator's workflow on D1: %d %s", got.Status, got.Body)
		}

		// A step that starts workflow 7 would run it on D2
		chain := `{"dry_run":false,"nodes":[{"id":"n1","type":"trigger_manual","config":{"targets":"D1"}},{"id":"n2","type":"result_chain","config":{"workflow_id":"7"}}],"connections":[{"from":"n1","to":"n2"}]}`
		for _, path := range []string{"/api/panel/fleet/workflows/draft/execute", "/api/panel/fleet/workflows"} {
			if got := do("operator", "POST", path, chain); got.Status != 403 || got.Body != outside {
				t.Errorf("POST %s starting workflow 7 as the operator: %d %s, want 403", path, got.Status, got.Body)
			}
		}

		if got := do("operator", "GET", "/api/panel/fleet/compliance", ""); got.Status != 200 || !strings.Contains(got.Body, `"D1"`) || strings.Contains(got.Body, `"D2"`) {
			t.Errorf("the operator's compliance list: %d %s, want D1 only", got.Status, got.Body)
		}
		for _, path := range []string{"/api/panel/fleet/compliance/D2/scan", "/api/panel/fleet/compliance/D2/remediate"} {
			if got := do("operator", "POST", path, "{}"); got.Status != 403 || got.Body != outside {
				t.Errorf("POST %s as the operator: %d %s, want 403", path, got.Status, got.Body)
			}
		}

		api.mu.Lock()
		changes := strings.Join(api.changes, ", ")
		api.changes = nil
		api.mu.Unlock()
		if changes != "POST /fleet/tasks, POST /fleet/workflows" {
			t.Errorf("the operator's calls changed %q at the API server, want only its task and its workflow on D1", changes)
		}

		// An agent reports for the device of its token
		if _, err := db.Exec(context.Background(), "INSERT INTO access_tokens (token, token_hash, user_id, client_id, client_uuid, expires_at, token_kind) VALUES ('tok-device-d1', ?, ?, 'DEV1', '', '2999-01-01 00:00:00', 'device')",
			authn.HashAccessToken("tok-device-d1"), replay.Users["operator"].ID); err != nil {
			t.Fatal(err)
		}
		if got := w.Do(replay.Request{Method: "POST", Path: "/api/nd/fleet/software", Body: replay.Text(`{"DEVICE_ID":"D2","software":[]}`),
			Headers: map[string]string{"Authorization": "Bearer tok-device-d1"}}); got.Status != 200 {
			t.Errorf("the software DEV1 reports: %d %s", got.Status, got.Body)
		}
		api.mu.Lock()
		if changes := strings.Join(api.changes, ", "); changes != "POST /fleet/software" {
			t.Errorf("the API server got %q, want the software of DEV1", changes)
		}
		api.mu.Unlock()

		// The admin goes straight on
		for _, c := range []struct{ method, path, body string }{
			{"DELETE", "/api/panel/fleet/tasks/2", ""},
			{"POST", "/api/panel/fleet/workflows/draft/execute", draft},
			{"POST", "/api/panel/fleet/compliance/D2/scan", "{}"},
		} {
			if got := do("admin", c.method, c.path, c.body); got.Status >= 300 {
				t.Errorf("%s %s as the admin: %d %s", c.method, c.path, got.Status, got.Body)
			}
		}
	})
}
