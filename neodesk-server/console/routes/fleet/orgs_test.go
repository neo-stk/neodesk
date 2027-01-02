package fleet_test

import (
	"context"
	"encoding/json"
	"github.com/neo-stk/neodesk/neodesk-server/internal/rolegrant"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// resourcesAPI stands in for the API server's resource routes and
// records every call that reaches it.
type resourcesAPI struct {
	mu    sync.Mutex
	calls []string
}

func (a *resourcesAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.calls = append(a.calls, r.Method+" "+r.URL.Path)
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/api/org" {
		_, _ = io.WriteString(w, `{"organizations":[{"id":"acme","name":"Acme"},{"id":"other","name":"Other"}]}`)
		return
	}
	_, _ = io.WriteString(w, `{"success":true,"resources":[]}`)
}

func (a *resourcesAPI) take() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := strings.Join(a.calls, ", ")
	a.calls = nil
	return out
}

// The console calls the API server as itself, which is a member of every
// organization, so it holds the signed-in account to its organizations
// on the resource routes: the operator, a member of acme, reaches acme's
// resources and not other's. Admins and global admins reach both, and a
// path the API server would not be called with still answers 400 (#383).
func TestFleetResourcesKeepToTheAccountsOrganizations(t *testing.T) {
	// The operator here stands for an account that runs fleet tasks, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "org.manage_devices")
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		api := &resourcesAPI{}
		w := replay.NewWorldWithAPI(t, db, nil, nil, api)
		ctx := context.Background()
		for _, q := range []string{
			`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('other', 'Other', 'other')`,
			`INSERT INTO org_users (id, org_id, username, password_hash, role, server_user_id) VALUES ('ou-1', 'acme', 'e2e_operator', '', 'user', 5)`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		do := func(role, method, path, body string) replay.Answer {
			req := replay.Request{Role: role, Method: method, Path: path}
			if body != "" {
				req.Body = replay.Text(body)
			}
			return w.Do(req)
		}
		const notMember = `{"error":"Not a member of this organization"}`
		calls := []struct{ method, path, body string }{
			{"GET", "/api/panel/fleet/resources/%s", ""},
			{"POST", "/api/panel/fleet/resources/%s", `{"name":"Printer","type":"printer","address":"ipp://p"}`},
			{"PUT", "/api/panel/fleet/resources/%s/1", `{"name":"Printer"}`},
			{"DELETE", "/api/panel/fleet/resources/%s/1", ""},
		}
		for _, c := range calls {
			path := strings.Replace(c.path, "%s", "other", 1)
			if got := do("operator", c.method, path, c.body); got.Status != 403 || got.Body != notMember {
				t.Errorf("%s %s as the operator: %d %s, want 403", c.method, path, got.Status, got.Body)
			}
		}
		if got := api.take(); got != "" {
			t.Errorf("the operator's calls on other reached the API server: %s", got)
		}
		for _, c := range calls {
			path := strings.Replace(c.path, "%s", "acme", 1)
			if got := do("operator", c.method, path, c.body); got.Status != 200 {
				t.Errorf("%s %s as the operator: %d %s, want 200", c.method, path, got.Status, got.Body)
			}
		}
		for _, role := range []string{"admin", "global_admin"} {
			if got := do(role, "GET", "/api/panel/fleet/resources/other", ""); got.Status != 200 {
				t.Errorf("other's resources as %s: %d %s, want 200", role, got.Status, got.Body)
			}
		}
		if got := do("operator", "GET", "/api/panel/fleet/resources/bad%20id", ""); got.Status != 400 {
			t.Errorf("a bad organization id as the operator: %d %s, want 400", got.Status, got.Body)
		}
		if got := api.take(); strings.Count(got, "/fleet/resources/acme") != 4 || strings.Count(got, "/fleet/resources/other") != 2 || strings.Contains(got, "bad") {
			t.Errorf("calls at the API server: %s", got)
		}

		// The fleet page offers the organizations the account may reach
		for role, want := range map[string]string{"operator": `["acme"] limited`, "admin": `["acme","other"]`, "global_admin": `["acme","other"]`} {
			got := do(role, "GET", "/api/panel/fleet/organizations", "")
			var out struct {
				Organizations []struct{ ID string } `json:"organizations"`
				Limited       bool                  `json:"limited"`
			}
			_ = json.Unmarshal([]byte(got.Body), &out)
			ids := make([]string, len(out.Organizations))
			for i, o := range out.Organizations {
				ids[i] = `"` + o.ID + `"`
			}
			text := "[" + strings.Join(ids, ",") + "]"
			if out.Limited {
				text += " limited"
			}
			if got.Status != 200 || text != want {
				t.Errorf("organizations as %s: %d %s, want %s", role, got.Status, got.Body, want)
			}
		}
	})
}
