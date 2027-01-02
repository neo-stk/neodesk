package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// A database that fails is a 500. Answered as "not found", the caller takes
// what is still there for gone.
func TestAFailingDatabaseIsNotANotFound(t *testing.T) {
	for _, c := range []struct {
		name               string
		breaks             string
		method, path, body string
	}{
		{"delete a remote target", `CREATE TRIGGER no_delete BEFORE DELETE ON remote_targets BEGIN SELECT RAISE(ABORT, 'broken'); END`,
			http.MethodDelete, "/api/remote-targets/rt-1", ""},
		{"change an organization", `ALTER TABLE organizations RENAME TO away`, http.MethodPut, "/api/org/acme", `{"name":"Acme"}`},
		{"add an account to an organization", `ALTER TABLE organizations RENAME TO away`, http.MethodPost, "/api/org/acme/users", `{"username":"ben"}`},
		{"add a member to an organization", `ALTER TABLE organizations RENAME TO away`, http.MethodPost, "/api/org/acme/members", `{"user_id":1}`},
		{"put an account into an organization", `ALTER TABLE organizations RENAME TO away`, http.MethodPost, "/api/users/1/organizations", `{"org_id":"acme"}`},
		{"a fleet run's result, by the task", `ALTER TABLE fleet_task_runs RENAME TO away`, http.MethodPost, "/api/fleet/task-result",
			`{"device_id":"900100005","task_id":1,"status":"success"}`},
		{"a fleet run's result, by the run", `ALTER TABLE fleet_tasks RENAME TO away`, http.MethodPost, "/api/fleet/task-result",
			`{"device_id":"900100005","run_id":1,"status":"success"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, raw := auditRetryServer(t)
			if err := srv.db.CreateRemoteTarget(&db.RemoteTarget{ID: "rt-1", Name: "Desk", Protocol: "rdp", Host: "192.0.2.5", Port: 3389, CredentialMode: "prompt", TLSMode: "required"}); err != nil {
				t.Fatal(err)
			}
			if _, err := raw.Exec(c.breaks); err != nil {
				t.Fatal(err)
			}
			if status, body := asConsole(t, srv, c.method, c.path, c.body); status != http.StatusInternalServerError {
				t.Errorf("%d %s, want 500", status, body)
			}
		})
	}
}

// What isn't there is still a 404.
func TestWhatIsNotThereIsNotFound(t *testing.T) {
	srv, _ := auditRetryServer(t)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodDelete, "/api/remote-targets/none", ""},
		{http.MethodPost, "/api/org/none/members", `{"user_id":1}`},
		{http.MethodPost, "/api/fleet/task-result", `{"device_id":"900100005","run_id":1,"status":"success"}`},
	} {
		if status, body := asConsole(t, srv, c.method, c.path, c.body); status != http.StatusNotFound {
			t.Errorf("%s %s: %d %s, want 404", c.method, c.path, status, body)
		}
	}
}

// The fleet's round comes every 30 seconds: while the due tasks can't be
// read it says so once, and once more when they can.
func TestUnreadFleetTasksAreLoggedOnce(t *testing.T) {
	srv, raw := auditRetryServer(t)
	said := captureLog(t, func() {
		if _, err := raw.Exec(`ALTER TABLE fleet_tasks RENAME TO away`); err != nil {
			t.Error(err)
		}
		for range 3 {
			srv.runDueFleetTasks(time.Now())
		}
		if _, err := raw.Exec(`ALTER TABLE away RENAME TO fleet_tasks`); err != nil {
			t.Error(err)
		}
		srv.runDueFleetTasks(time.Now())
	})
	if strings.Count(said, "[fleet] read the due tasks: ") != 2 || !strings.Contains(said, "works again after 3 failed tries") {
		t.Errorf("three failed rounds and a good one: %s", said)
	}
}
