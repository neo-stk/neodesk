package wazuh_test

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
	core "github.com/neo-stk/neodesk/neodesk-server/console/wazuh"
)

func data(t *testing.T, res routetest.Answer, into any) {
	t.Helper()
	if res.Status != http.StatusOK {
		t.Fatalf("status %d: %s", res.Status, res.Body)
	}
	var out struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil || !out.Success {
		t.Fatalf("answer %s (%v)", res.Body, err)
	}
	if into != nil {
		if err := json.Unmarshal(out.Data, into); err != nil {
			t.Fatalf("data %s: %v", out.Data, err)
		}
	}
}

type view struct {
	ID              string `json:"id"`
	Scope           string `json:"scope"`
	Name            string `json:"name"`
	APIURL          string `json:"api_url"`
	APIUser         string `json:"api_user"`
	APIPassword     string `json:"api_password"`
	IndexerPassword string `json:"indexer_password"`
	MinLevel        int    `json:"min_level"`
	Budget          int    `json:"request_budget_count"`
	Version         string `json:"version"`
	LastTestOK      bool   `json:"last_test_ok"`
	LastTest        *struct {
		OK     bool `json:"ok"`
		Stored bool `json:"stored"`
	} `json:"last_test"`
	StateSync map[string]struct {
		State             string `json:"state"`
		StateAgentCount   *int   `json:"state_agent_count"`
		WaitingAgentCount *int   `json:"waiting_agent_count"`
	} `json:"state_sync"`
}

const base = "/api/integrations/wazuh/connections"

// recordedWazuh is a Wazuh API and indexer that replays the answers of
// console/wazuh/testdata/v4, recorded from Wazuh 4.14.11.
func recordedWazuh(t *testing.T, override map[string]string) *httptest.Server {
	routes := map[string]string{
		"POST /security/user/authenticate": "authenticate",
		"GET /":                            "root",
		"GET /cluster/status":              "cluster_status",
		"GET /security/users/me/policies":  "me_policies",
		"GET /_plugins/_security/authinfo": "indexer_authinfo",
		"GET /_cluster/health":             "indexer_health",
	}
	for k, v := range override {
		routes[k] = v
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := routes[r.Method+" "+r.URL.Path]
		if name == "" && strings.HasSuffix(r.URL.Path, "/_search") {
			name = "indexer_search"
		}
		raw, err := os.ReadFile(filepath.Join("..", "..", "wazuh", "testdata", "v4", name+".json"))
		if name == "" || err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var rec struct {
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body"`
		}
		_ = json.Unmarshal(raw, &rec)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rec.Status)
		var text string
		if json.Unmarshal(rec.Body, &text) == nil {
			_, _ = w.Write([]byte(text))
			return
		}
		_, _ = w.Write(rec.Body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func caOf(srv *httptest.Server) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
}

// Connections are server settings: only an account with server.config
// sees or changes them. Passwords come back masked and the mask sent back
// keeps them; no audit entry holds one.
func TestConnectionsNeedServerConfigAndKeepPasswordsMasked(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		w.Server.Deps().Integrations.UseGuard(&integrations.Guard{AllowLoopback: true})
		for _, role := range []string{"viewer", "operator"} {
			for _, req := range [][2]string{{"GET", base}, {"POST", base}, {"GET", "/api/integrations/wazuh/roles"}, {"POST", base + "/wzc_x/test"}, {"POST", base + "/wzc_x/setup"}} {
				if res := w.As(role).Do(req[0], req[1], "{}"); res.Status != http.StatusForbidden {
					t.Errorf("%s %s %s: %d", role, req[0], req[1], res.Status)
				}
			}
		}
		if res := w.SignedOut().Do("GET", base, ""); res.Status != http.StatusUnauthorized && res.Status != http.StatusForbidden {
			t.Errorf("nobody lists connections: %d", res.Status)
		}

		srv := recordedWazuh(t, nil)
		a := w.As("admin")
		const password = "Wazuh-Api-s3cr3t."
		body, _ := json.Marshal(map[string]any{"name": "Fernhill", "api_url": srv.URL, "indexer_url": srv.URL, "ca_certs": caOf(srv),
			"api_user": "neodesk", "indexer_user": "neodesk", "api_password": password, "indexer_password": password,
			"sync": map[string]bool{"agents": true}})
		var made view
		data(t, a.Do("POST", base, string(body)), &made)
		if !strings.HasPrefix(made.ID, "wzc_") || made.APIPassword != integrations.Mask || made.IndexerPassword != integrations.Mask ||
			made.Scope != "server" || made.APIUser != "neodesk" || made.MinLevel != 7 || made.Budget != 30 {
			t.Fatalf("created: %+v", made)
		}
		var listed struct{ Connections []view }
		data(t, a.Do("GET", base, ""), &listed)
		if len(listed.Connections) != 1 || listed.Connections[0].APIPassword != integrations.Mask {
			t.Fatalf("listed: %+v", listed)
		}
		var got view
		data(t, a.Do("PATCH", base+"/"+made.ID, `{"name":"Fernhill IT","api_password":"********","min_level":10}`), &got)
		if got.Name != "Fernhill IT" || got.MinLevel != 10 || got.APIPassword != integrations.Mask {
			t.Fatalf("changed: %+v", got)
		}
		c, err := w.Server.Deps().Wazuh.Connection(t.Context(), made.ID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(c.APIPasswordSealed, password) {
			t.Error("the password is stored in plain text")
		}
		opened, err := w.Server.Deps().Integrations.Box().Open("wazuh", made.ID, "api_password", c.APIPasswordSealed)
		if err != nil || opened != password {
			t.Errorf("the mask did not keep the password: %v", err)
		}

		// The test reads the recorded server: every stage green
		var tested struct {
			OK                 bool   `json:"ok"`
			Version            string `json:"version"`
			Stages             []struct{ ID, Subject, State, Message string }
			MissingPermissions []any `json:"missing_permissions"`
		}
		data(t, a.Do("POST", base+"/"+made.ID+"/test", "{}"), &tested)
		if !tested.OK || tested.Version != "4.14.11" || len(tested.Stages) < 30 || tested.MissingPermissions == nil {
			t.Errorf("test: %+v", tested)
		}
		// The details the first real server showed wrong: "1 nodes" and a
		// purpose ending in two periods
		for _, s := range tested.Stages {
			if strings.Contains(s.Message, "..") || strings.Contains(s.Message, " 1 nodes") {
				t.Errorf("stage %s %s: %q", s.ID, s.Subject, s.Message)
			}
			switch {
			case s.ID == "indexer.health" && s.Message != "The indexer cluster is green, 1 node.":
				t.Errorf("indexer health: %q", s.Message)
			case s.Subject == "manager:restart on *:*:*" && !strings.HasSuffix(s.Message, "NeoDesk never restarts a manager."):
				t.Errorf("restart purpose: %q", s.Message)
			}
		}
		data(t, a.Do("GET", base+"/"+made.ID, ""), &got)
		if got.Version != "4.14.11" || !got.LastTestOK || got.LastTest == nil || !got.LastTest.OK || !got.LastTest.Stored {
			t.Errorf("after the test: %+v", got)
		}
		// This fixture has the console schema without the signal server's
		// peers table. A tested connection still reports its sync coverage.
		for _, kind := range []string{core.SyncVulnerabilities, core.SyncSCA, core.SyncInventory} {
			stage := got.StateSync[kind]
			if stage.State != "awaiting_sync" || stage.StateAgentCount == nil || *stage.StateAgentCount != 0 ||
				stage.WaitingAgentCount == nil || *stage.WaitingAgentCount != 0 {
				t.Errorf("%s coverage without peers: %+v", kind, stage)
			}
		}
		c, err = w.Server.Deps().Wazuh.Connection(t.Context(), made.ID)
		if err != nil || !strings.Contains(c.LastTest, `"stored":true`) {
			t.Fatalf("the stored test needs its Stored flag: %v", err)
		}
		legacy := strings.Replace(c.LastTest, `"stored":true`, `"stored":false`, 1)
		if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET last_test = ? WHERE id = ?`, legacy, made.ID); err != nil {
			t.Fatal(err)
		}
		got.LastTest = nil
		data(t, a.Do("GET", base+"/"+made.ID, ""), &got)
		if got.LastTest == nil || !got.LastTest.Stored {
			t.Errorf("an earlier report loaded from storage: %+v", got.LastTest)
		}

		var roles struct {
			API struct {
				Name        string `json:"name"`
				Permissions []struct{ Action, Resource string }
				Policies    []struct{ Name string }
			} `json:"api"`
			Indexer struct {
				Name    string `json:"name"`
				Indices []struct {
					Pattern string `json:"pattern"`
				} `json:"index_patterns"`
			} `json:"indexer"`
		}
		data(t, a.Do("GET", "/api/integrations/wazuh/roles", ""), &roles)
		if roles.API.Name != "neodesk-<suffix>" || len(roles.API.Permissions) < 20 || len(roles.API.Policies) == 0 ||
			roles.Indexer.Name != "neodesk-<suffix>" || len(roles.Indexer.Indices) != 3 {
			t.Errorf("roles: %+v", roles)
		}

		// Scope and organization are fixed; a running setup blocks changes
		if res := a.Do("PATCH", base+"/"+made.ID, `{"scope":"organization","org_id":"org1"}`); res.Status != http.StatusBadRequest ||
			!strings.Contains(res.Body, "make a new connection") {
			t.Errorf("moving the connection: %d %s", res.Status, res.Body)
		}
		if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET setup_claim_token = 'other', setup_claim_until_ms = ? WHERE id = ?`, int64(1)<<50, made.ID); err != nil {
			t.Fatal(err)
		}
		for _, req := range [][2]string{{"PATCH", `{"name":"x"}`}, {"DELETE", ""}} {
			if res := a.Do(req[0], base+"/"+made.ID, req[1]); res.Status != http.StatusConflict || !strings.Contains(res.Body, `"busy"`) {
				t.Errorf("%s during a setup: %d %s", req[0], res.Status, res.Body)
			}
		}
		if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET setup_claim_token = '', setup_claim_until_ms = 0 WHERE id = ?`, made.ID); err != nil {
			t.Fatal(err)
		}

		var deleted struct {
			Deleted     string   `json:"deleted"`
			LeftInWazuh []string `json:"left_in_wazuh"`
		}
		data(t, a.Do("DELETE", base+"/"+made.ID, ""), &deleted)
		if deleted.Deleted != made.ID || deleted.LeftInWazuh == nil || len(deleted.LeftInWazuh) != 0 {
			t.Errorf("deleted: %+v", deleted)
		}
		if res := a.Do("GET", base+"/"+made.ID, ""); res.Status != http.StatusNotFound {
			t.Errorf("deleted connection: %d", res.Status)
		}

		rows := strings.Join(w.AuditRows(), "\n")
		for _, action := range []string{"wazuh_connection_created|", "wazuh_connection_changed|", "wazuh_connection_tested|", "wazuh_connection_deleted|"} {
			if !strings.Contains(rows, action) {
				t.Errorf("no %s entry in:\n%s", action, rows)
			}
		}
		if strings.Contains(rows, password) {
			t.Errorf("a password is in the audit log:\n%s", rows)
		}
	})
}

// The setup uses the admin login once: a wrong one fails with what
// Wazuh said, the entry names the admin but never a password, and the
// connection keeps its own users. A setup without a login is refused.
func TestTheSetupKeepsNoAdminLogin(t *testing.T) {
	w := routetest.New(t, routetest.Options{DB: storetest.Migrated(t)})
	w.Server.Deps().Integrations.UseGuard(&integrations.Guard{AllowLoopback: true})
	srv := recordedWazuh(t, map[string]string{"POST /security/user/authenticate": "invalid_credentials"})
	a := w.As("admin")
	body, _ := json.Marshal(map[string]any{"name": "Fernhill", "api_url": srv.URL, "ca_certs": caOf(srv)})
	var made view
	data(t, a.Do("POST", base, string(body)), &made)

	if res := a.Do("POST", base+"/"+made.ID+"/setup", `{}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"invalid_api_user"`) {
		t.Errorf("no login: %d %s", res.Status, res.Body)
	}
	const adminPassword = "Admin-Passw0rd.secret"
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Steps []struct {
			What  string `json:"what"`
			Error string `json:"error"`
		} `json:"steps"`
	}
	data(t, a.Do("POST", base+"/"+made.ID+"/setup", `{"api_user":"wazuh-wui","api_password":"`+adminPassword+`"}`), &res)
	if res.OK || !strings.Contains(res.Error, "401: Wrong user or password") || len(res.Steps) != 1 || res.Steps[0].What != "admin sign-in" {
		t.Errorf("setup with a wrong login: %+v", res)
	}
	var got view
	data(t, a.Do("GET", base+"/"+made.ID, ""), &got)
	if got.APIUser != "" || got.APIPassword != "" {
		t.Errorf("after a failed setup: %+v", got)
	}
	rows := strings.Join(w.AuditRows(), "\n")
	if !strings.Contains(rows, "wazuh_connection_set_up|") || !strings.Contains(rows, "with an administrator login for the API: failed") {
		t.Errorf("no setup entry in:\n%s", rows)
	}
	// Neither the admin's password nor its name: the login is kept nowhere
	if strings.Contains(rows, adminPassword) || strings.Contains(rows, "wazuh-wui") {
		t.Errorf("the admin login is in the audit log:\n%s", rows)
	}
}

// What a connection takes, with the field each refusal names.
func TestConnectionSettingsAreRefusedByField(t *testing.T) {
	a := routetest.New(t, routetest.Options{DB: storetest.Migrated(t)}).As("admin")
	for body, code := range map[string]string{
		`{"api_url":"https://wazuh.example.org:55000"}`: "invalid_name",
		`{"name":"x"}`: "invalid_api_url",
		`{"name":"x","api_url":"http://wazuh.example.org:55000"}`:                    "invalid_api_url",
		`{"name":"x","api_url":"https://127.0.0.1:55000"}`:                           "invalid_api_url",
		`{"name":"x","api_url":"https://169.254.169.254"}`:                           "invalid_api_url",
		`{"name":"x","api_url":"https://w.example.org","ca_certs":"nope"}`:           "invalid_ca_certs",
		`{"name":"x","api_url":"https://w.example.org","request_budget_count":1000}`: "invalid_request_budget_count",
		`{"name":"x","api_url":"https://w.example.org","scope":"organization"}`:      "invalid_org_id",
	} {
		if res := a.Do("POST", base, body); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"`+code+`"`) {
			t.Errorf("%s: %d %s", body, res.Status, res.Body)
		}
	}
	if res := a.Do("POST", base, `[1]`); res.Status != http.StatusBadRequest {
		t.Errorf("a body that is no connection: %d", res.Status)
	}
	if res := a.Do("POST", base+"/wzc_gone/test", `{}`); res.Status != http.StatusNotFound {
		t.Errorf("a connection that is not there: %d", res.Status)
	}
}

func TestEventTargetRoutes(t *testing.T) {
	w := routetest.New(t, routetest.Options{})
	admin := w.As("admin")
	var c core.View
	data(t, admin.Do("POST", base, `{"name":"Target","api_url":"https://wazuh.example.org"}`), &c)
	path := base + "/" + c.ID + "/events"
	var target core.EventTarget
	data(t, admin.Do("GET", path, ""), &target)
	if target.Mode != core.ModeFile || target.Enabled || target.ServerInstance == "" {
		t.Fatalf("default target: %+v", target)
	}
	instance := target.ServerInstance
	target = core.EventTarget{}
	data(t, admin.Do("PATCH", path, `{"enabled":true,"events":["device.online"],"server_instance":"override"}`), &target)
	if !target.Enabled || len(target.Events) != 1 || target.Events[0] != integrations.DeviceOnline || target.ServerInstance != instance {
		t.Fatalf("updated target: %+v", target)
	}
	if bad := admin.Do("PATCH", path, `{"mode":"syslog","syslog_address":"tls://wazuh.example.org:514"}`); bad.Status != http.StatusBadRequest {
		t.Fatalf("TLS syslog setting: HTTP %d", bad.Status)
	}
	q := w.Server.Deps().Integrations
	q.Emit(t.Context(), integrations.Event{Type: integrations.DeviceOnline, Subject: "Test event"})
	q.Step(t.Context(), nil, nil)
	var log struct {
		Deliveries []integrations.Delivery `json:"deliveries"`
	}
	data(t, admin.Do("GET", path+"/deliveries?limit=1", ""), &log)
	if len(log.Deliveries) != 1 || log.Deliveries[0].Status != integrations.StatusSucceeded {
		t.Fatalf("delivery log: %+v", log)
	}
	if replay := admin.Do("POST", "/api/integrations/deliveries/"+log.Deliveries[0].ID+"/redeliver", "{}"); replay.Status != http.StatusNotFound {
		t.Fatalf("manual replay of a Wazuh delivery returned HTTP %d", replay.Status)
	}
	var detail struct {
		Event integrations.Event `json:"event"`
	}
	data(t, admin.Do("GET", path+"/deliveries/"+log.Deliveries[0].ID, ""), &detail)
	if detail.Event.Subject != "Test event" {
		t.Fatalf("delivery event: %+v", detail.Event)
	}
	if denied := w.As("viewer").Do("GET", path, ""); denied.Status != http.StatusForbidden {
		t.Fatalf("viewer got HTTP %d", denied.Status)
	}
}

func TestEventLoopbackRouteStoresTheResult(t *testing.T) {
	w := routetest.New(t, routetest.Options{})
	admin := w.As("admin")
	var c core.View
	data(t, admin.Do("POST", base, `{"name":"Target","api_url":"https://wazuh.example.org"}`), &c)
	path := base + "/" + c.ID + "/events"
	if denied := w.As("viewer").Do("POST", path+"/test", "{}"); denied.Status != http.StatusForbidden {
		t.Fatalf("viewer got HTTP %d", denied.Status)
	}
	var result core.LoopbackResult
	data(t, admin.Do("POST", path+"/test", "{}"), &result)
	if result.State != "pending" || result.Stage != "queued" || result.CheckedAt == 0 {
		t.Fatalf("queued target check: %+v", result)
	}
	var target core.EventTarget
	data(t, admin.Do("GET", path, ""), &target)
	if target.LastLoopback == nil || target.LastLoopback.CheckedAt != result.CheckedAt {
		t.Fatalf("stored check: %+v", target.LastLoopback)
	}
}

func TestConnectionListIncludesScopesAndEventState(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		ctx := t.Context()
		if _, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS organizations (id TEXT PRIMARY KEY, name TEXT NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO organizations (id, name) VALUES (?, ?)`, "e2e-wazuh-org", "Wazuh branch office"); err != nil {
			t.Fatal(err)
		}
		a := w.As("admin")
		var made view
		data(t, a.Do("POST", base, `{"name":"Branch","scope":"organization","org_id":"e2e-wazuh-org","api_url":"https://wazuh.example.com:55000"}`), &made)
		events := base + "/" + made.ID + "/events"
		data(t, a.Do("PATCH", events, `{"enabled":true,"mode":"syslog","syslog_address":"tcp://wazuh.example.com:514"}`), nil)
		data(t, a.Do("POST", events+"/test", "{}"), nil)

		var listed struct {
			Connections []struct {
				ID     string `json:"id"`
				Events struct {
					Enabled      bool                 `json:"enabled"`
					Mode         string               `json:"mode"`
					State        string               `json:"state"`
					LastLoopback *core.LoopbackResult `json:"last_loopback"`
				} `json:"events"`
			} `json:"connections"`
			Organizations []core.OrganizationScope `json:"organizations"`
		}
		data(t, a.Do("GET", base, ""), &listed)
		if len(listed.Organizations) != 1 || listed.Organizations[0] != (core.OrganizationScope{ID: "e2e-wazuh-org", Name: "Wazuh branch office"}) {
			t.Fatalf("organization scopes = %+v", listed.Organizations)
		}
		if len(listed.Connections) != 1 || listed.Connections[0].ID != made.ID {
			t.Fatalf("connections = %+v", listed.Connections)
		}
		status := listed.Connections[0].Events
		if !status.Enabled || status.Mode != "syslog" || status.State != "ready" || status.LastLoopback == nil || status.LastLoopback.State != "pending" {
			t.Fatalf("event status = %+v", status)
		}
	})
}
