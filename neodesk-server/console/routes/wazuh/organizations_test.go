package wazuh_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// The organizations of the proof and their devices: each has one, and
// one device is in no organization.
const (
	acmeDevice   = "111111111"
	globexDevice = "222222222"
	looseDevice  = "333333333"
)

// fakeAgent is an agent of a fake manager.
type fakeAgent struct {
	ID, Name, Group string
}

// Every fake manager is a manager of its own: it answers GET / with a
// host name of its own. They all show httptest's one certificate, so a
// test makes two of them one manager by identity (one manager under two
// addresses) with sameManager.
var (
	fakeHostCount atomic.Int64
	fakeHosts     sync.Map // the fake's URL: its *atomic.Value host name
)

// sameManager makes the fake managers of these connections answer GET /
// with the first one's host name.
func sameManager(t *testing.T, o *orgWorld, conns ...string) {
	t.Helper()
	var name string
	for i, conn := range conns {
		var api string
		if err := o.w.DB.QueryRow(context.Background(), `SELECT api_url FROM wazuh_connections WHERE id = ?`, conn).Scan(&api); err != nil {
			t.Fatal(err)
		}
		found := false
		fakeHosts.Range(func(k, v any) bool {
			if strings.HasPrefix(api, k.(string)) {
				host := v.(*atomic.Value)
				if i == 0 {
					name = host.Load().(string)
				} else {
					host.Store(name)
				}
				found = true
				return false
			}
			return true
		})
		if !found {
			t.Fatalf("no fake manager at %s", api)
		}
	}
}

// fakeManager is a Wazuh API that answers the recorded answers of
// testdata/v4 and lists its own agents, by group when asked.
func fakeManager(t *testing.T, agents []fakeAgent) *httptest.Server {
	t.Helper()
	recorded := map[string]string{
		"POST /security/user/authenticate": "authenticate",
		"GET /":                            "root",
		"GET /cluster/status":              "cluster_status",
		"GET /security/users/me/policies":  "me_policies",
	}
	host := &atomic.Value{}
	host.Store(fmt.Sprintf("manager-%d.example", fakeHostCount.Add(1)))
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/agents" {
			group := r.URL.Query().Get("group")
			items := []map[string]any{}
			for _, a := range agents {
				if group != "" && a.Group != group {
					continue
				}
				item := map[string]any{"id": a.ID, "name": a.Name, "status": "active", "version": "Wazuh v4.14.11", "ip": "10.0.0." + a.ID[2:],
					"registerIP": "any", "node_name": "node01", "dateAdd": "2026-12-06T05:49:44+00:00", "lastKeepAlive": "2026-12-08T05:56:27+00:00",
					"group_config_status": "synced", "os": map[string]string{"name": "Ubuntu", "platform": "ubuntu", "version": "24.04", "arch": "x86_64"}}
				if a.Group != "" {
					item["group"] = []string{a.Group}
				}
				items = append(items, item)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"affected_items": items, "total_affected_items": len(items),
				"total_failed_items": 0, "failed_items": []any{}}, "message": "ok", "error": 0})
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/config/agent/labels") {
			_, _ = w.Write([]byte(`{"data":{"labels":[]},"error":0}`))
			return
		}
		name := recorded[r.Method+" "+r.URL.Path]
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
		w.WriteHeader(rec.Status)
		body := rec.Body
		var text string
		if json.Unmarshal(rec.Body, &text) == nil {
			body = []byte(text)
		}
		_, _ = w.Write(bytes.ReplaceAll(body, []byte("wazuh.manager"), []byte(host.Load().(string))))
	}))
	t.Cleanup(srv.Close)
	fakeHosts.Store(srv.URL, host)
	t.Cleanup(func() { fakeHosts.Delete(srv.URL) })
	return srv
}

// orgWorld is the proof's console: two organizations, a connection of
// each, a device of each linked to its agent, and the stored rows of
// every kind this build keeps. Acme's admin is e2e_operator, Globex's
// e2e_viewer; both roles get every permission a Wazuh route asks for.
type orgWorld struct {
	w         *routetest.World
	a, b      string // the connections of Acme and Globex
	server    string // a connection of the server
	sharedURL string // the shared manager's API address
	sharedCA  string // and its certificate
	// sharedAgents are the shared manager's agents; a test may move one
	// to another group
	sharedAgents []fakeAgent
	deliveryB    string
	shared       bool
	adminA       *routetest.Agent
	adminB       *routetest.Agent
	superAdmin   *routetest.Agent
}

// orgPermissions are the permissions the organizations' admins get.
// They manage their connections with wazuh.manage and hold no
// server.config, which would open every server setting.
var orgPermissions = map[string]bool{auth.PermWazuhManage: true, auth.PermDeviceSecurityView: true, auth.PermOrgManageDevices: true,
	// the active response's run (W102: its device routes follow the device
	// scope, what goes through a connection follows the connection)
	auth.PermDeviceIsolate: true}

func newOrgWorld(t *testing.T, shared bool) *orgWorld {
	t.Helper()
	return newOrgWorldWith(t, shared, orgPermissions)
}

// newOrgWorldWith is newOrgWorld with other permissions for the
// organizations' admins.
func newOrgWorldWith(t *testing.T, shared bool, perms map[string]bool) *orgWorld {
	t.Helper()
	return newOrgWorldRoles(t, shared, routetest.Overrides{"operator": perms, "viewer": perms})
}

// newOrgWorldRoles is newOrgWorld with these roles' permissions; the
// organizations' admins are operator (Acme) and viewer (Globex).
func newOrgWorldRoles(t *testing.T, shared bool, roles routetest.Overrides) *orgWorld {
	t.Helper()
	api := routetest.NewAPI()
	hosts := map[string]string{acmeDevice: "acme-pc", globexDevice: "globex-pc", looseDevice: "loose-pc"}
	api.Fallback = func(c routetest.Call) routetest.Reply {
		// The API server's response actions of any device
		if strings.HasPrefix(c.Target, "/api/peers/") && strings.Contains(c.Target, "/response") {
			return routetest.Reply{Status: 200, Body: `{"actions":[],"capabilities":{}}`}
		}
		if c.Target == "/api/peers" || strings.HasPrefix(c.Target, "/api/peers?") {
			var peers []string
			for _, id := range []string{acmeDevice, globexDevice, looseDevice} {
				peers = append(peers, `{"id":"`+id+`","hostname":"`+hosts[id]+`"}`)
			}
			return routetest.Reply{Status: 200, Body: `{"peers":[` + strings.Join(peers, ",") + `]}`}
		}
		if id, ok := strings.CutPrefix(c.Target, "/api/peers/"); ok {
			if host, known := hosts[id]; known {
				return routetest.Reply{Status: 200, Body: `{"id":"` + id + `","hostname":"` + host + `"}`}
			}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	w := routetest.New(t, routetest.Options{DB: db, API: api, Roles: roles})
	w.Server.Deps().Integrations.UseGuard(&integrations.Guard{AllowLoopback: true})
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(context.Background(), q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`)
	for id, host := range hosts {
		exec(`INSERT INTO peers (id, hostname, ip, uuid) VALUES (?, ?, '', ?)`, id, host, "uuid-"+id)
	}
	exec(`INSERT INTO org_devices (org_id, device_id) VALUES ('acme', ?), ('globex', ?)`, acmeDevice, globexDevice)
	exec(`INSERT INTO org_users (id, org_id, username, password_hash, role, server_user_id) VALUES
		('u1', 'acme', 'e2e_operator', 'x', 'admin', 5), ('u2', 'globex', 'e2e_viewer', 'x', 'admin', 6)`)

	o := &orgWorld{w: w, shared: shared, adminA: w.As("operator"), adminB: w.As("viewer"), superAdmin: w.As("super_admin")}
	make := func(srv *httptest.Server, body map[string]any) string {
		t.Helper()
		body["api_url"], body["ca_certs"], body["api_user"], body["api_password"] = srv.URL, caOf(srv), "neodesk", "Api-Passw0rd."
		body["sync"] = map[string]bool{"agents": true}
		raw, _ := json.Marshal(body)
		var made view
		data(t, o.superAdmin.Do("POST", base, string(raw)), &made)
		return made.ID
	}
	if shared {
		// One manager for both, a group per organization, and an agent in
		// neither group
		o.sharedAgents = []fakeAgent{{"000", "wazuh.manager", ""}, {"001", "acme-pc", "neodesk-acme"},
			{"002", "globex-pc", "neodesk-globex"}, {"003", "loose-pc", "default"}}
		srv := fakeManager(t, o.sharedAgents)
		o.sharedURL, o.sharedCA = srv.URL, caOf(srv)
		o.a = make(srv, map[string]any{"name": "Acme Wazuh", "scope": "organization", "org_id": "acme", "agent_group": "neodesk-acme"})
		o.b = make(srv, map[string]any{"name": "Globex Wazuh", "scope": "organization", "org_id": "globex", "agent_group": "neodesk-globex"})
	} else {
		// Two managers whose agent ids are the same; each connection
		// reads its organization's group, neodesk-<organization id>, by
		// default
		o.a = make(fakeManager(t, []fakeAgent{{"000", "wazuh.manager", ""}, {"001", "acme-pc", "neodesk-acme"}, {"002", "acme-old", "default"}}),
			map[string]any{"name": "Acme Wazuh", "scope": "organization", "org_id": "acme"})
		o.b = make(fakeManager(t, []fakeAgent{{"000", "wazuh.manager", ""}, {"001", "globex-pc", "neodesk-globex"}}),
			map[string]any{"name": "Globex Wazuh", "scope": "organization", "org_id": "globex"})
	}
	o.server = make(fakeManager(t, []fakeAgent{{"000", "wazuh.manager", ""}, {"005", "loose-pc", ""}}), map[string]any{"name": "Server Wazuh"})

	link := func(conn, agent, device string) {
		data(t, o.superAdmin.Do("POST", base+"/"+conn+"/sync", "{}"), nil)
		data(t, o.superAdmin.Do("PUT", base+"/"+conn+"/agents/"+agent+"/link", `{"device_id":"`+device+`"}`), nil)
	}
	agentB := "001"
	if shared {
		agentB = "002"
	}
	link(o.a, "001", acmeDevice)
	link(o.b, agentB, globexDevice)
	link(o.server, "005", looseDevice)

	// Imported alerts: one on each linked device and one unlinked each
	now := time.Now().Add(-time.Hour).UnixMilli()
	for i, row := range []struct{ conn, agent, device string }{
		{o.a, "001", acmeDevice}, {o.a, "001", ""}, {o.b, agentB, globexDevice}, {o.b, agentB, ""}, {o.server, "005", looseDevice},
	} {
		exec(`INSERT INTO wazuh_alerts (connection_id, manager, alert_id, time_ms, first_ms, last_ms, imported_ms, agent_id, device_id,
			level, rule_id, alert_count, description) VALUES (?, 'wazuh-manager', ?, ?, ?, ?, ?, ?, ?, 12, '5710', 1, ?)`,
			row.conn, fmt.Sprintf("1765000000.%d", i), now, now, now, now, row.agent, row.device, "alert of "+row.conn)
	}
	// Vulnerability counts of every linked agent
	exec(`INSERT INTO wazuh_device_state (connection_id, agent_id, kind, row_key, device_id, device_key, org_id, inventory_gen,
		attempt_ms, observed_ms, payload, critical_count, high_count)
		SELECT a.connection_id, a.agent_id, 'vulnerabilities', a.row_key, a.device_id,
			COALESCE(p.uuid, '') || '|' || COALESCE(CAST(p.created_at AS TEXT), ''), a.org_id, c.inventory_gen, 1, 1, '{}', 3, 1
		FROM wazuh_agents a JOIN wazuh_connections c ON c.id = a.connection_id JOIN peers p ON p.id = a.device_id
		WHERE a.device_id <> '' AND a.gone_ms = 0`)
	exec(`UPDATE wazuh_connections SET sync_vulnerabilities = 1`)
	// A rollout of each connection and a delivery of Globex's event target
	for _, conn := range []string{o.a, o.b} {
		data(t, o.superAdmin.Do("PATCH", base+"/"+conn+"/rollout", `{"version":"4.14.11"}`), nil)
	}
	exec(`UPDATE wazuh_rollouts SET state = 'running'`)
	exec(`INSERT INTO wazuh_rollout_devices (connection_id, device_id, org_id, state) VALUES (?, ?, 'acme', 'missing'), (?, ?, 'globex', 'failed')`,
		o.a, acmeDevice, o.b, globexDevice)
	o.deliveryB = "dlv_globex"
	exec(`INSERT INTO integration_deliveries (id, sink, target_id, event_id, event_type, status, created_ms, updated_ms)
		VALUES (?, ?, ?, 'evt_globex', 'session.started', 'delivered', 1, 1)`, o.deliveryB, core.EventSinkName, o.b)
	return o
}

// wazuhRoutes reads the console's Wazuh routes from the ownership
// inventory, so a new route without a case here fails the proof.
func wazuhRoutes(t *testing.T) []string {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "..", "..", "internal", "ownershipinventory", "surfaces.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		cols := strings.Split(scan.Text(), "\t")
		if len(cols) == 4 && cols[0] == "console-http" && strings.Contains(cols[1], "/wazuh") {
			out = append(out, cols[1])
		}
	}
	if len(out) < 40 {
		t.Fatalf("the inventory names %d Wazuh routes", len(out))
	}
	return out
}

// fill puts the ids of the world into a route of the inventory: conn
// for {id} of a connection's route, device for {id} of a device's.
func fill(route, conn, device, agent, delivery string) (method, path string) {
	method, path, _ = strings.Cut(route, " ")
	id := conn
	if strings.HasPrefix(path, "/api/devices/") {
		id = device
	}
	path = strings.NewReplacer("{id}", id, "{agent}", agent, "{deliveryId}", delivery, "{kind}", "packages", "{policy}", "cis").Replace(path)
	return method, path
}

// bodyOf is what a write of the proof sends: enough to get past the
// route's own checks of the body.
func bodyOf(method, path, conn string) string {
	switch {
	case method == http.MethodGet || method == http.MethodDelete:
		return ""
	case strings.HasSuffix(path, "/active-response"):
		return `{"connection_id":"` + conn + `","command":"firewall-drop","fields":{"srcip":"203.0.113.9"},"confirm":true}`
	case strings.HasPrefix(path, "/api/devices/"):
		return `{"connection_id":"` + conn + `"}`
	case strings.HasSuffix(path, "/link"):
		return `{"device_id":"` + acmeDevice + `"}`
	case strings.HasSuffix(path, "/confirm"), strings.HasSuffix(path, "/reject"):
		return `{"pairs":[{"agent_id":"001","device_id":"` + globexDevice + `"}]}`
	case strings.HasSuffix(path, "/fields"):
		return `{"keys":["wazuh_agent"]}`
	case strings.HasSuffix(path, "/rollout"):
		return `{"version":"4.10.5"}`
	case strings.HasSuffix(path, "/alert-import"):
		return `{"min_level":9}`
	case strings.HasSuffix(path, "/events"):
		return `{"enabled":false}`
	}
	return "{}"
}

// routeCases names how the proof checks each Wazuh route of the
// inventory: a connection's route (404 for another's connection), a
// device's route (no row of another organization's connection), or a
// list (checkLists). A route of the inventory missing here fails the
// proof, whatever it answers.
var routeCases = map[string]string{
	"DELETE /api/integrations/wazuh/connections/{id}":                             "connection",
	"DELETE /api/integrations/wazuh/connections/{id}/agents/{agent}/link":         "connection",
	"DELETE /api/integrations/wazuh/connections/{id}/fields":                      "connection",
	"GET /api/devices/{id}/wazuh":                                                 "device",
	"GET /api/devices/{id}/wazuh/active-response":                                 "device",
	"GET /api/devices/{id}/wazuh/alerts":                                          "device",
	"GET /api/devices/{id}/wazuh/inventory/{kind}":                                "device",
	"GET /api/devices/{id}/wazuh/sca/{policy}/checks":                             "device",
	"GET /api/devices/{id}/wazuh/vulnerabilities":                                 "device",
	"GET /api/integrations/wazuh/alert-levels":                                    "list",
	"GET /api/integrations/wazuh/alerts":                                          "list",
	"GET /api/integrations/wazuh/connections":                                     "list",
	"GET /api/integrations/wazuh/connections/{id}":                                "connection",
	"GET /api/integrations/wazuh/connections/{id}/agents":                         "connection",
	"GET /api/integrations/wazuh/connections/{id}/agents/{agent}":                 "connection",
	"GET /api/integrations/wazuh/connections/{id}/alert-import":                   "connection",
	"GET /api/integrations/wazuh/connections/{id}/coverage":                       "connection",
	"GET /api/integrations/wazuh/connections/{id}/devices-without-agent":          "connection",
	"GET /api/integrations/wazuh/coverage":                                        "list",
	"GET /api/integrations/wazuh/connections/{id}/events":                         "connection",
	"GET /api/integrations/wazuh/connections/{id}/events/deliveries":              "connection",
	"GET /api/integrations/wazuh/connections/{id}/events/deliveries/{deliveryId}": "connection",
	"GET /api/integrations/wazuh/connections/{id}/fields":                         "connection",
	"GET /api/integrations/wazuh/connections/{id}/pack":                           "connection",
	"GET /api/integrations/wazuh/connections/{id}/rollout":                        "connection",
	"GET /api/integrations/wazuh/connections/{id}/rollout/devices":                "connection",
	"GET /api/integrations/wazuh/connections/{id}/sca-policy":                     "connection",
	"GET /api/integrations/wazuh/connections/{id}/suggestions":                    "connection",
	"GET /api/integrations/wazuh/most-vulnerable":                                 "list",
	"GET /api/integrations/wazuh/roles":                                           "list",
	"PATCH /api/integrations/wazuh/connections/{id}":                              "connection",
	"PATCH /api/integrations/wazuh/connections/{id}/alert-import":                 "connection",
	"PATCH /api/integrations/wazuh/connections/{id}/events":                       "connection",
	"PATCH /api/integrations/wazuh/connections/{id}/rollout":                      "connection",
	"POST /api/devices/{id}/wazuh/active-response":                                "device",
	"POST /api/devices/{id}/wazuh/agent":                                          "device",
	"POST /api/devices/{id}/wazuh/agent/manage":                                   "device",
	"POST /api/devices/{id}/wazuh/agent/remove":                                   "device",
	"POST /api/devices/{id}/wazuh/agent/upgrade":                                  "device",
	"POST /api/integrations/wazuh/connections":                                    "list",
	"POST /api/integrations/wazuh/connections/{id}/alert-import/poll":             "connection",
	"POST /api/integrations/wazuh/connections/{id}/events/test":                   "connection",
	"POST /api/integrations/wazuh/connections/{id}/fields":                        "connection",
	"POST /api/integrations/wazuh/connections/{id}/pack/install":                  "connection",
	"POST /api/integrations/wazuh/connections/{id}/pack/loaded":                   "connection",
	"POST /api/integrations/wazuh/connections/{id}/pack/uninstall":                "connection",
	"POST /api/integrations/wazuh/connections/{id}/rollout/dry-run":               "connection",
	"POST /api/integrations/wazuh/connections/{id}/rollout/resume":                "connection",
	"POST /api/integrations/wazuh/connections/{id}/sca/read":                      "connection",
	"POST /api/integrations/wazuh/connections/{id}/setup":                         "connection",
	"POST /api/integrations/wazuh/connections/{id}/suggestions/confirm":           "connection",
	"POST /api/integrations/wazuh/connections/{id}/suggestions/reject":            "connection",
	"POST /api/integrations/wazuh/connections/{id}/sync":                          "connection",
	"POST /api/integrations/wazuh/connections/{id}/test":                          "connection",
	"PUT /api/integrations/wazuh/connections/{id}/agents/{agent}/link":            "connection",
}

// globalRoutes are the routes of no connection and no device; the proof
// checks what they list.
var globalRoutes = []string{
	"GET /api/integrations/wazuh/connections", "POST /api/integrations/wazuh/connections",
	"GET /api/integrations/wazuh/alerts", "GET /api/integrations/wazuh/alert-levels",
	"GET /api/integrations/wazuh/coverage",
	"GET /api/integrations/wazuh/most-vulnerable", "GET /api/integrations/wazuh/roles",
}

// The phase's proof: two organizations, each with its own Wazuh (and,
// in the shared variant, one manager with a group each), see only their
// own in every Wazuh route of the inventory. Acme's admin gets nothing of
// Globex's connection, agents, alerts, state, rollout, logs or
// deliveries, by list or by id, and changes nothing of it; the server
// admin sees both.
func TestOrganizationsSeeOnlyTheirOwnWazuh(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "two managers", true: "one shared manager"}[shared], func(t *testing.T) {
			o := newOrgWorld(t, shared)
			agentB := "001"
			if shared {
				agentB = "002"
			}
			revisionB := o.revision(t, o.b)
			routes := wazuhRoutes(t)
			// Reads go first and deleting the connection last, so every
			// route meets Globex's rows as they were made, even when a
			// write before it got through
			const deletion = "DELETE /api/integrations/wazuh/connections/{id}"
			slices.SortStableFunc(routes, func(x, y string) int {
				rank := func(r string) int {
					switch {
					case r == deletion:
						return 2
					case strings.HasPrefix(r, "GET "):
						return 0
					}
					return 1
				}
				return rank(x) - rank(y)
			})
			for _, route := range routes {
				if routeCases[route] == "" {
					t.Errorf("%s: a Wazuh route without a case in routeCases", route)
					continue
				}
				if routeCases[route] == "list" {
					if !slices.Contains(globalRoutes, route) {
						t.Errorf("%s: a list route checkLists doesn't check", route)
					}
					continue
				}
				method, path := fill(route, o.b, globexDevice, agentB, o.deliveryB)
				res := o.adminA.Do(method, path, bodyOf(method, path, o.b))
				if strings.HasPrefix(path, "/api/devices/") {
					o.checkForeignDevice(t, route, res)
					continue
				}
				if res.Status != http.StatusNotFound {
					t.Errorf("%s: Acme's admin on Globex's connection: %d %s", route, res.Status, res.Body)
				}
				if strings.Contains(res.Body, "Globex") || strings.Contains(res.Body, o.b) {
					t.Errorf("%s: the refusal names Globex's connection: %s", route, res.Body)
				}
			}
			// The client policy's switch and minimum version are settings of
			// the connection like the others
			if res := o.adminA.Do("PATCH", base+"/"+o.b, `{"sca_policy":true,"client_min_version":"1.6.0"}`); res.Status != http.StatusNotFound {
				t.Errorf("Acme's admin switches Globex's client policy: %d %s", res.Status, res.Body)
			}
			if got := o.revision(t, o.b); got != revisionB {
				t.Errorf("Acme's admin changed Globex's connection: revision %d, was %d", got, revisionB)
			}
			// and Acme's admin gets past the connection check on its own
			// (this world knows no ID server, so no policy is made: 400)
			if res := o.adminA.Do("GET", base+"/"+o.a+"/sca-policy", ""); res.Status == http.StatusNotFound || !strings.Contains(res.Body, "no_policy") {
				t.Errorf("Acme's admin reads its own client policy: %d %s", res.Status, res.Body)
			}
			o.checkLists(t)

			// The server admin reads both connections and Globex's rows
			for _, path := range []string{base + "/" + o.b, base + "/" + o.b + "/agents/" + agentB, base + "/" + o.b + "/rollout",
				base + "/" + o.b + "/events/deliveries/" + o.deliveryB, "/api/devices/" + globexDevice + "/wazuh"} {
				if res := o.superAdmin.Do("GET", path, ""); res.Status != http.StatusOK {
					t.Errorf("the server admin reads %s: %d %s", path, res.Status, res.Body)
				}
			}
			// Each connection lists the agents of its group only: an agent
			// in neither group is no organization's, listed and suggested
			// nowhere
			for conn, want := range map[string]string{o.a: "acme-pc", o.b: "globex-pc"} {
				var agents struct {
					Agents []core.AgentView `json:"agents"`
				}
				data(t, o.superAdmin.Do("GET", base+"/"+conn+"/agents?gone=all", ""), &agents)
				if len(agents.Agents) != 1 || agents.Agents[0].Name != want {
					t.Errorf("%s lists %+v, want %s only", conn, agents.Agents, want)
				}
				var suggestions struct {
					Suggestions []map[string]any `json:"suggestions"`
				}
				data(t, o.superAdmin.Do("GET", base+"/"+conn+"/suggestions?state=all", ""), &suggestions)
				if len(suggestions.Suggestions) != 0 {
					t.Errorf("%s suggests %+v", conn, suggestions.Suggestions)
				}
			}
			// What Acme's admin does on Acme's connection is Acme's in the
			// audit log
			data(t, o.adminA.Do("PATCH", base+"/"+o.a, `{"min_level":8}`), nil)
			var org string
			if err := o.w.DB.QueryRow(context.Background(), `SELECT COALESCE(r.org_id, '') FROM audit_log l LEFT JOIN audit_refs r ON r.seq = l.chain_seq
				WHERE l.action = 'wazuh_connection_changed' ORDER BY l.id DESC LIMIT 1`).Scan(&org); err != nil || org != "acme" {
				t.Errorf("Acme's change is in the audit log for %q (%v)", org, err)
			}
			// Globex's admin reads its own, by id
			for _, path := range []string{base + "/" + o.b, base + "/" + o.b + "/agents/" + agentB, base + "/" + o.b + "/rollout"} {
				if res := o.adminB.Do("GET", path, ""); res.Status != http.StatusOK {
					t.Errorf("Globex's admin reads %s: %d %s", path, res.Status, res.Body)
				}
			}
		})
	}
}

// revision reads a connection's revision, which every change raises.
func (o *orgWorld) revision(t *testing.T, id string) int64 {
	t.Helper()
	var rev int64
	if err := o.w.DB.QueryRow(context.Background(), `SELECT revision FROM wazuh_connections WHERE id = ?`, id).Scan(&rev); err != nil {
		t.Errorf("the connection %s: %v", id, err)
	}
	return rev
}

// checkForeignDevice checks Acme's admin's answer on Globex's device:
// reads hold no row of Globex's connection, writes through it are
// refused as for a connection that isn't there.
func (o *orgWorld) checkForeignDevice(t *testing.T, route string, res routetest.Answer) {
	t.Helper()
	if strings.Contains(res.Body, o.b) || strings.Contains(res.Body, "Globex") || strings.Contains(res.Body, "alert of") {
		t.Errorf("%s: Acme's admin reads Globex's rows: %s", route, res.Body)
	}
	method, _, _ := strings.Cut(route, " ")
	if method != http.MethodGet && res.Status != http.StatusNotFound {
		t.Errorf("%s: Acme's admin acts through Globex's connection: %d %s", route, res.Status, res.Body)
	}
	if method == http.MethodGet && res.Status != http.StatusOK {
		t.Errorf("%s: %d %s", route, res.Status, res.Body)
	}
}

// checkLists checks the routes of no connection: each lists the
// account's own only.
func (o *orgWorld) checkLists(t *testing.T) {
	t.Helper()
	var listed struct {
		Connections   []view `json:"connections"`
		Organizations []struct {
			ID string `json:"id"`
		} `json:"organizations"`
	}
	data(t, o.adminA.Do("GET", base, ""), &listed)
	if len(listed.Connections) != 1 || listed.Connections[0].ID != o.a || len(listed.Organizations) != 1 || listed.Organizations[0].ID != "acme" {
		t.Errorf("Acme's admin lists: %+v", listed)
	}
	data(t, o.superAdmin.Do("GET", base, ""), &listed)
	if len(listed.Connections) != 3 || len(listed.Organizations) != 2 {
		t.Errorf("the server admin lists: %+v", listed)
	}

	// Making a connection: only of its own organization
	made := `{"name":"x","api_url":"https://wazuh.example:55000","api_user":"u","api_password":"p"`
	if res := o.adminA.Do("POST", base, made+`}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "invalid_scope") {
		t.Errorf("Acme's admin makes a connection of the server: %d %s", res.Status, res.Body)
	}
	if res := o.adminA.Do("POST", base, made+`,"scope":"organization","org_id":"globex"}`); res.Status != http.StatusBadRequest ||
		!strings.Contains(res.Body, "invalid_org_id") {
		t.Errorf("Acme's admin makes a connection of Globex: %d %s", res.Status, res.Body)
	}
	if res := o.adminA.Do("POST", base, made+`,"scope":"organization","org_id":"acme"}`); res.Status != http.StatusOK {
		t.Errorf("Acme's admin makes a connection of Acme: %d %s", res.Status, res.Body)
	}

	var alerts core.AlertList
	data(t, o.adminA.Do("GET", "/api/integrations/wazuh/alerts", ""), &alerts)
	if alerts.Total != 2 {
		t.Errorf("Acme's admin lists %d imported alerts, want Acme's 2: %+v", alerts.Total, alerts.Alerts)
	}
	for _, a := range alerts.Alerts {
		if a.ConnectionID != o.a {
			t.Errorf("Acme's admin lists an alert of %s", a.ConnectionID)
		}
	}
	data(t, o.adminA.Do("GET", "/api/integrations/wazuh/alerts?connection_id="+o.b, ""), &alerts)
	if alerts.Total != 0 {
		t.Errorf("Acme's admin lists Globex's alerts by its connection: %d", alerts.Total)
	}
	data(t, o.superAdmin.Do("GET", "/api/integrations/wazuh/alerts", ""), &alerts)
	if alerts.Total != 5 {
		t.Errorf("the server admin lists %d imported alerts, want 5", alerts.Total)
	}

	var levels core.AlertLevels
	data(t, o.adminA.Do("GET", "/api/integrations/wazuh/alert-levels", ""), &levels)
	if levels.LastDay.High != 1 {
		t.Errorf("Acme's admin counts %+v, want Acme's one linked alert", levels.LastDay)
	}
	data(t, o.superAdmin.Do("GET", "/api/integrations/wazuh/alert-levels", ""), &levels)
	if levels.LastDay.High != 3 {
		t.Errorf("the server admin counts %+v, want the three linked alerts", levels.LastDay)
	}

	// Each device once, over the connections the account reads
	var coverage core.DeviceCoverage
	data(t, o.adminA.Do("GET", "/api/integrations/wazuh/coverage", ""), &coverage)
	var all core.DeviceCoverage
	data(t, o.superAdmin.Do("GET", "/api/integrations/wazuh/coverage", ""), &all)
	if coverage != (core.DeviceCoverage{Devices: 1, Linked: 1}) || all != (core.DeviceCoverage{Devices: 3, Linked: 3}) {
		t.Errorf("coverage of Acme's admin %+v, of the server admin %+v", coverage, all)
	}

	var vulnerable struct {
		Devices []core.VulnerableDevice `json:"devices"`
	}
	data(t, o.adminA.Do("GET", "/api/integrations/wazuh/most-vulnerable", ""), &vulnerable)
	if len(vulnerable.Devices) != 1 || vulnerable.Devices[0].DeviceID != acmeDevice || vulnerable.Devices[0].ConnectionID != o.a {
		t.Errorf("Acme's admin's most vulnerable devices: %+v", vulnerable.Devices)
	}
	data(t, o.superAdmin.Do("GET", "/api/integrations/wazuh/most-vulnerable", ""), &vulnerable)
	if len(vulnerable.Devices) != 3 {
		t.Errorf("the server admin's most vulnerable devices: %+v", vulnerable.Devices)
	}

	// The devices list shows a device's rollout state only on the
	// account's own devices
	var devices struct {
		Devices []map[string]any `json:"devices"`
	}
	data(t, o.adminA.Do("GET", "/api/devices", ""), &devices)
	states := map[string]any{}
	for _, d := range devices.Devices {
		states[fmt.Sprint(d["id"])] = d["wazuh_rollout_state"]
	}
	if states[acmeDevice] != "missing" || states[globexDevice] != nil {
		t.Errorf("Acme's admin's devices list shows rollout states %v", states)
	}

	// wazuh.manage opens the Wazuh connections only: no server setting, no
	// alert rule, no alert history
	for _, path := range []string{"/api/panel/role-permissions", "/api/integrations/targets", "/api/automation/alerts", "/api/automation/rules"} {
		if res := o.adminA.Do("GET", path, ""); res.Status != http.StatusForbidden {
			t.Errorf("Acme's admin with wazuh.manage reads %s: %d", path, res.Status)
		}
	}

	if res := o.adminA.Do("GET", "/api/integrations/wazuh/roles", ""); res.Status != http.StatusOK {
		t.Errorf("Acme's admin reads the roles: %d", res.Status)
	}

	// Acme's own device: its rows, named
	var device struct {
		Agents []struct {
			ConnectionName string `json:"connection_name"`
		} `json:"agents"`
	}
	data(t, o.adminA.Do("GET", "/api/devices/"+acmeDevice+"/wazuh", ""), &device)
	if len(device.Agents) != 1 || device.Agents[0].ConnectionName != "Acme Wazuh" {
		t.Errorf("Acme's admin on Acme's device: %+v", device.Agents)
	}
	// The server's connection: the device of no organization is no
	// organization admin's
	data(t, o.adminA.Do("GET", "/api/devices/"+looseDevice+"/wazuh", ""), &device)
	if len(device.Agents) != 0 {
		t.Errorf("Acme's admin reads the server connection's agent of a device of no organization: %+v", device.Agents)
	}
	if res := o.adminA.Do("GET", base+"/"+o.server, ""); res.Status != http.StatusNotFound {
		t.Errorf("Acme's admin reads the server's connection: %d", res.Status)
	}

	// A real API token of Acme's admin is held the same way
	token := func(username string, id int64) string {
		value, _, err := o.w.Server.Deps().AdminTokens.Create(context.Background(),
			admintoken.Creator{ID: id, Username: username, Holds: func(p string) bool { return orgPermissions[p] }},
			admintoken.Input{Name: "script", Full: true, ExpiresAt: time.Now().Add(time.Hour)}, auth.AllPermissions)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	acme := token("e2e_operator", routetest.RoleIDs["operator"])
	if res := withToken(o.w, acme, "GET", base+"/"+o.a, ""); res.Status != http.StatusOK {
		t.Errorf("Acme's token on Acme's connection: %d %s", res.Status, res.Body)
	}
	for _, path := range []string{base + "/" + o.b, base + "/" + o.b + "/agents", base + "/" + o.server} {
		if res := withToken(o.w, acme, "GET", path, ""); res.Status != http.StatusNotFound {
			t.Errorf("Acme's token on %s: %d %s", path, res.Status, res.Body)
		}
	}
	data(t, withToken(o.w, acme, "GET", base, ""), &listed)
	for _, c := range listed.Connections {
		if c.ID == o.b || c.ID == o.server {
			t.Errorf("Acme's token lists %s", c.Name)
		}
	}
}

// A device of two organizations is held to each: Globex's device, put
// into Acme as well, shows Acme's admin nothing of what came through
// Globex's connection (agent, its state, alerts, rollout state), and a
// state list through Globex's connection is a connection that isn't
// there.
func TestADeviceOfTwoOrganizationsShowsEachOnlyItsOwn(t *testing.T) {
	o := newOrgWorld(t, false)
	if _, err := o.w.DB.Exec(context.Background(), `INSERT INTO org_devices (org_id, device_id) VALUES ('acme', ?)`, globexDevice); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/devices/" + globexDevice + "/wazuh", "/api/devices/" + globexDevice + "/wazuh/alerts"} {
		res := o.adminA.Do("GET", path, "")
		if res.Status != http.StatusOK || strings.Contains(res.Body, o.b) || strings.Contains(res.Body, "globex-pc") || strings.Contains(res.Body, "alert of") {
			t.Errorf("Acme's admin on a device Globex shares: %s: %d %s", path, res.Status, res.Body)
		}
	}
	if res := o.adminA.Do("GET", "/api/devices/"+globexDevice+"/wazuh/vulnerabilities?connection_id="+o.b, ""); res.Status != http.StatusNotFound {
		t.Errorf("the device's vulnerabilities through Globex's connection: %d %s", res.Status, res.Body)
	}
	var devices struct {
		Devices []map[string]any `json:"devices"`
	}
	data(t, o.adminA.Do("GET", "/api/devices", ""), &devices)
	for _, d := range devices.Devices {
		if d["id"] == globexDevice && d["wazuh_rollout_state"] != nil {
			t.Errorf("Acme's admin sees Globex's rollout state on the shared device: %v", d["wazuh_rollout_state"])
		}
	}
	// Globex's admin still reads its own rows there
	var device struct {
		Agents []struct {
			ConnectionName string `json:"connection_name"`
		} `json:"agents"`
	}
	data(t, o.adminB.Do("GET", "/api/devices/"+globexDevice+"/wazuh", ""), &device)
	if len(device.Agents) != 1 || device.Agents[0].ConnectionName != "Globex Wazuh" {
		t.Errorf("Globex's admin on its device: %+v", device.Agents)
	}
}

// A read that fails refuses: memberships that can't be read, or a
// device's organizations that can't be read, end the request with an
// error and never count as "in no organization".
func TestAFailedReadRefuses(t *testing.T) {
	o := newOrgWorld(t, false)
	if _, err := o.w.DB.Exec(context.Background(), `ALTER TABLE org_devices RENAME COLUMN org_id TO org_moved`); err != nil {
		t.Fatal(err)
	}
	if res := o.adminA.Do("GET", "/api/devices/"+looseDevice+"/wazuh", ""); res.Status != http.StatusInternalServerError || strings.Contains(res.Body, "loose-pc") {
		t.Errorf("a device whose organizations can't be read: %d %s", res.Status, res.Body)
	}
	// The state list asks the device's organizations first: ignoring that
	// error would answer "not linked" instead of refusing
	if res := o.adminA.Do("GET", "/api/devices/"+acmeDevice+"/wazuh/vulnerabilities", ""); res.Status != http.StatusInternalServerError {
		t.Errorf("a device's state list whose organizations can't be read: %d %s", res.Status, res.Body)
	}
	if _, err := o.w.DB.Exec(context.Background(), `ALTER TABLE org_users RENAME COLUMN org_id TO org_moved`); err != nil {
		t.Fatal(err)
	}
	if res := o.adminA.Do("GET", base, ""); res.Status != http.StatusInternalServerError || strings.Contains(res.Body, o.a) {
		t.Errorf("memberships that can't be read: %d %s", res.Status, res.Body)
	}
}

// An API token that isn't full never acts server-wide, also one of the
// super admin: it reads no connection, and on an organization's device
// no row of the server's connection.
func TestACappedTokenOfTheSuperAdminIsNotServerWide(t *testing.T) {
	o := newOrgWorld(t, false)
	capped := apiToken(t, o.w, false, auth.PermDeviceSecurityView, auth.PermDeviceView)
	for _, path := range []string{base + "/" + o.a, base + "/" + o.server, base} {
		if res := withToken(o.w, capped, "GET", path, ""); res.Status == http.StatusOK {
			t.Errorf("a capped token of the super admin reads %s: %s", path, res.Body)
		}
	}
	// The server connection's agent linked to Acme's device
	if _, err := o.w.DB.Exec(context.Background(), `UPDATE wazuh_agents SET device_id = ?, org_id = 'acme' WHERE connection_id = ? AND agent_id = '005'`, acmeDevice, o.server); err != nil {
		t.Fatal(err)
	}
	res := withToken(o.w, capped, "GET", "/api/devices/"+acmeDevice+"/wazuh", "")
	if res.Status != http.StatusOK || strings.Contains(res.Body, o.server) || strings.Contains(res.Body, "Acme Wazuh") || strings.Contains(res.Body, `"agent_id":"005"`) {
		t.Errorf("a capped token of the super admin on Acme's device: %d %s", res.Status, res.Body)
	}
	full := apiToken(t, o.w, true)
	if res := withToken(o.w, full, "GET", base+"/"+o.server, ""); res.Status != http.StatusOK {
		t.Errorf("a full token of the super admin reads the server's connection: %d", res.Status)
	}
}

// An organization's connection reads one agent group, neodesk-<org id>
// by default, and its role is narrowed to that group: the roles route
// answers it for the setup sheet, and only to accounts that see the
// connection.
func TestAnOrganizationsRoleIsNarrowedToItsGroup(t *testing.T) {
	o := newOrgWorld(t, false)
	var c view
	data(t, o.adminA.Do("GET", base+"/"+o.a, ""), &c)
	var group struct {
		AgentGroup string `json:"agent_group"`
	}
	data(t, o.adminA.Do("GET", base+"/"+o.a, ""), &group)
	if group.AgentGroup != "neodesk-acme" {
		t.Errorf("Acme's connection reads the group %q, want neodesk-acme", group.AgentGroup)
	}
	if res := o.adminA.Do("PATCH", base+"/"+o.a, `{"agent_group":""}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "invalid_agent_group") {
		t.Errorf("Acme's connection without a group: %d %s", res.Status, res.Body)
	}

	resources := func(roles core.Roles) map[string]bool {
		out := map[string]bool{}
		for _, p := range roles.API.Permissions {
			out[p.Action+" on "+p.Resource] = true
		}
		return out
	}
	var roles core.Roles
	data(t, o.adminA.Do("GET", "/api/integrations/wazuh/roles?connection_id="+o.a, ""), &roles)
	got := resources(roles)
	for _, want := range []string{"agent:read on agent:group:neodesk-acme", "agent:delete on agent:group:neodesk-acme",
		"agent:upgrade on agent:group:neodesk-acme", "sca:read on agent:group:neodesk-acme", "active-response:command on agent:group:neodesk-acme",
		"group:read on group:id:neodesk-acme", "group:modify_assignments on group:id:neodesk-acme"} {
		if !got[want] {
			t.Errorf("Acme's role lacks %s", want)
		}
	}
	for p := range got {
		if strings.HasSuffix(p, " on agent:id:*") || strings.HasSuffix(p, " on group:id:*") {
			t.Errorf("Acme's role acts on every agent or group: %s", p)
		}
		// Nothing that changes the manager for the others on it
		for _, action := range []string{"rules:", "decoders:", "lists:", "logtest:", "manager:restart", "event:ingest", "manager:read", "cluster:read"} {
			if strings.HasPrefix(p, action) {
				t.Errorf("Acme's one-group role changes the manager: %s", p)
			}
		}
	}
	for _, pol := range roles.API.Policies {
		for _, res := range pol.Resources {
			if res == "agent:id:*" || res == "group:id:*" {
				t.Errorf("Acme's policy %s names %s", pol.Name, res)
			}
		}
	}
	// The server's role stays whole
	data(t, o.superAdmin.Do("GET", "/api/integrations/wazuh/roles?connection_id="+o.server, ""), &roles)
	if got := resources(roles); !got["agent:read on agent:id:*"] || got["agent:read on agent:group:neodesk-acme"] {
		t.Errorf("the server connection's role: %v", got)
	}
	for _, id := range []string{o.b, o.server, "wzc_none"} {
		if res := o.adminA.Do("GET", "/api/integrations/wazuh/roles?connection_id="+id, ""); res.Status != http.StatusNotFound {
			t.Errorf("Acme's admin reads the role of %s: %d", id, res.Status)
		}
	}
}

// Two organizations' connections on one manager: no two read the same
// group, a connection of the server doesn't read the manager beside
// them, and one connection installs the content pack, which only a
// server admin may do there.
func TestOneManagerForTwoOrganizations(t *testing.T) {
	o := newOrgWorld(t, true)
	sync := func(conn string) core.SyncResult {
		t.Helper()
		var res core.SyncResult
		data(t, o.superAdmin.Do("POST", base+"/"+conn+"/sync", "{}"), &res)
		return res
	}
	if res := sync(o.a); res.Error != "" {
		t.Fatalf("Acme's sync: %s", res.Error)
	}
	// Globex's connection asks for Acme's group: refused at the sync,
	// whose words name no other connection
	data(t, o.superAdmin.Do("PATCH", base+"/"+o.b, `{"agent_group":"neodesk-acme"}`), nil)
	if res := sync(o.b); !strings.Contains(res.Error, "Another connection reads the agent group neodesk-acme") || strings.Contains(res.Error, "Acme Wazuh") {
		t.Errorf("two connections read one group: %+v", res)
	}
	if res := sync(o.a); res.Error != "" {
		t.Errorf("the older connection of the group stops: %s", res.Error)
	}
	data(t, o.superAdmin.Do("PATCH", base+"/"+o.b, `{"agent_group":"neodesk-globex"}`), nil)
	if res := sync(o.b); res.Error != "" {
		t.Errorf("Globex's own group again: %s", res.Error)
	}

	// The content pack: Acme's is installed; Globex's connection may not
	// install another, and Globex's admin may not change the shared
	// manager at all
	if _, err := o.w.DB.Exec(context.Background(), `UPDATE wazuh_connections SET pack_state = ? WHERE id = ?`,
		`{"installed":{"version":1,"sha256":"x","base":117000,"files":[],"installed_ms":1,"installed_by":"e2e_super_admin"}}`, o.a); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"install", "uninstall"} {
		if res := o.superAdmin.Do("POST", base+"/"+o.b+"/pack/"+op, "{}"); res.Status != http.StatusConflict || !strings.Contains(res.Body, "pack_elsewhere") {
			t.Errorf("a second pack %s on one manager: %d %s", op, res.Status, res.Body)
		}
		if res := o.adminB.Do("POST", base+"/"+o.b+"/pack/"+op, "{}"); res.Status != http.StatusForbidden || !strings.Contains(res.Body, "pack_server_only") {
			t.Errorf("Globex's admin changes the shared manager (%s): %d %s", op, res.Status, res.Body)
		}
	}

	// A connection of the server beside them: the newer one stops, the
	// older ones go on
	body, _ := json.Marshal(map[string]any{"name": "Everything", "api_url": o.sharedURL, "ca_certs": o.sharedCA, "api_user": "neodesk", "api_password": "Api-Passw0rd.",
		"sync": map[string]bool{"agents": true}})
	var server view
	data(t, o.superAdmin.Do("POST", base, string(body)), &server)
	if res := sync(server.ID); !strings.Contains(res.Error, "An organization's connection reads this Wazuh manager") {
		t.Errorf("the server's connection beside the organizations': %+v", res)
	}
	if res := sync(o.a); res.Error != "" {
		t.Errorf("Acme's older connection stopped beside the server's: %+v", res)
	}
}

// Nobody stops another's Wazuh (W94, the review's probes): a connection
// counts on a manager only once it signed in there under its own login
// and is switched on, and only the newer of two stops. Acme's admin
// names the server connection's API address, or only its indexer, or
// Globex's address, on a connection that is off and has a made-up
// password: the server's and Globex's connections sync and install as
// before, and nothing tells Acme's admin about them.
func TestNobodyStopsAnothersWazuh(t *testing.T) {
	o := newOrgWorld(t, false)
	var server, globex view
	data(t, o.superAdmin.Do("GET", base+"/"+o.server, ""), &server)
	data(t, o.superAdmin.Do("GET", base+"/"+o.b, ""), &globex)
	if _, err := o.w.DB.Exec(context.Background(), `UPDATE wazuh_connections SET indexer_url = 'https://idx.example.org:9200', state_manager = 'wazuh.manager' WHERE id = ?`, o.server); err != nil {
		t.Fatal(err)
	}
	made := 0
	make := func(api, indexer string) string {
		made++
		body := map[string]any{"name": fmt.Sprintf("probe %d", made), "scope": "organization", "org_id": "acme", "enabled": false,
			"api_url": api, "api_user": "nobody", "api_password": "Made-up-1!", "sync": map[string]bool{"agents": true}}
		raw, _ := json.Marshal(body)
		var v view
		data(t, o.adminA.Do("POST", base, string(raw)), &v)
		if indexer != "" {
			if _, err := o.w.DB.Exec(context.Background(), `UPDATE wazuh_connections SET indexer_url = ? WHERE id = ?`, indexer, v.ID); err != nil {
				t.Fatal(err)
			}
		}
		return v.ID
	}
	probes := []string{make(server.APIURL, ""), make("https://other.example.org:55000", "https://idx.example.org:9200"), make(globex.APIURL, "")}
	// Switched on as well, still with a made-up password: never signed in
	for _, id := range probes {
		if _, err := o.w.DB.Exec(context.Background(), `UPDATE wazuh_connections SET enabled = 1 WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, conn := range []string{o.server, o.b} {
		var res core.SyncResult
		data(t, o.superAdmin.Do("POST", base+"/"+conn+"/sync", "{}"), &res)
		if res.Error != "" {
			t.Errorf("%s stopped by a probe: %s", conn, res.Error)
		}
		if res := o.superAdmin.Do("POST", base+"/"+conn+"/pack/install", "{}"); res.Status == http.StatusConflict && strings.Contains(res.Body, "pack_elsewhere") {
			t.Errorf("%s's pack refused because of a probe: %s", conn, res.Body)
		}
	}
	// A probe made before the connection it names counts for nothing
	// either: it never signed in there
	srv := fakeManager(t, []fakeAgent{{"000", "wazuh.manager", ""}, {"001", "new-pc", ""}})
	early := make(srv.URL, "")
	if _, err := o.w.DB.Exec(context.Background(), `UPDATE wazuh_connections SET enabled = 1 WHERE id = ?`, early); err != nil {
		t.Fatal(err)
	}
	probes = append(probes, early)
	raw, _ := json.Marshal(map[string]any{"name": "Later", "api_url": srv.URL, "ca_certs": caOf(srv), "api_user": "neodesk",
		"api_password": "Api-Passw0rd.", "sync": map[string]bool{"agents": true}})
	var later view
	data(t, o.superAdmin.Do("POST", base, string(raw)), &later)
	var res core.SyncResult
	data(t, o.superAdmin.Do("POST", base+"/"+later.ID+"/sync", "{}"), &res)
	if res.Error != "" {
		t.Errorf("a connection made after a probe of its address stopped: %s", res.Error)
	}
	for _, id := range probes {
		var res core.SyncResult
		data(t, o.adminA.Do("POST", base+"/"+id+"/sync", "{}"), &res)
		if strings.Contains(res.Error, "connection") && strings.Contains(res.Error, "manager") {
			t.Errorf("a probe that never signed in hears about the others: %s", res.Error)
		}
	}
}

// An organization's connection reads one group, or, when a server-wide
// account says this Wazuh serves only that organization, every agent of
// the manager (a customer's own Wazuh has its agents in default). An
// organization's admin makes neither choice, and names no other group.
func TestOneGroupOrTheWholeManager(t *testing.T) {
	o := newOrgWorld(t, false)
	conn := base + "/" + o.a
	for _, body := range []string{`{"whole_manager":true}`, `{"agent_group":"neodesk-globex"}`, `{"agent_group":"default"}`} {
		if res := o.adminA.Do("PATCH", conn, body); res.Status != http.StatusForbidden {
			t.Errorf("Acme's admin sets %s: %d %s", body, res.Status, res.Body)
		}
	}
	// On its one-group connection the indexer login, the API event mode and
	// the content pack are a server-wide account's, each refused in its
	// own words
	for _, c := range []struct{ method, path, body, code string }{
		{"PATCH", conn, `{"indexer_url":"https://idx.example.org:9200","indexer_user":"x","indexer_password":"y"}`, "indexer_server_only"},
		{"PATCH", conn + "/events", `{"mode":"api"}`, "event_mode_server_only"},
		{"POST", conn + "/pack/install", `{}`, "pack_server_only"},
	} {
		if res := o.adminA.Do(c.method, c.path, c.body); res.Status != http.StatusForbidden || !strings.Contains(res.Body, c.code) ||
			strings.Contains(res.Body, "access to this device") {
			t.Errorf("Acme's admin: %s %s: %d %s", c.method, c.path, res.Status, res.Body)
		}
	}
	made := `{"name":"x","api_url":"https://wazuh.example:55000","api_user":"u","api_password":"p","scope":"organization","org_id":"acme"`
	for _, extra := range []string{`,"whole_manager":true}`, `,"agent_group":"neodesk-globex"}`, `,"indexer_url":"https://idx.example.org:9200","indexer_user":"x"}`} {
		if res := o.adminA.Do("POST", base, made+extra); res.Status != http.StatusForbidden {
			t.Errorf("Acme's admin makes a connection with %s: %d %s", extra, res.Status, res.Body)
		}
	}
	list := func() []string {
		var agents struct {
			Agents []core.AgentView `json:"agents"`
		}
		data(t, o.superAdmin.Do("GET", conn+"/agents", ""), &agents)
		var names []string
		for _, a := range agents.Agents {
			names = append(names, a.Name)
		}
		sort.Strings(names)
		return names
	}
	if got := strings.Join(list(), ","); got != "acme-pc" {
		t.Fatalf("Acme's group: %s", got)
	}
	var v struct {
		AgentGroup   string `json:"agent_group"`
		WholeManager bool   `json:"whole_manager"`
	}
	data(t, o.superAdmin.Do("PATCH", conn, `{"whole_manager":true}`), &v)
	if !v.WholeManager || v.AgentGroup != "" {
		t.Fatalf("the whole manager: %+v", v)
	}
	var sync core.SyncResult
	data(t, o.superAdmin.Do("POST", conn+"/sync", "{}"), &sync)
	if got := strings.Join(list(), ","); sync.Error != "" || got != "acme-old,acme-pc,wazuh.manager" {
		t.Errorf("the whole manager lists %s (%s)", got, sync.Error)
	}
	var roles core.Roles
	data(t, o.superAdmin.Do("GET", "/api/integrations/wazuh/roles?connection_id="+o.a, ""), &roles)
	full := false
	for _, p := range roles.API.Permissions {
		full = full || p.Resource == "agent:id:*"
	}
	if !full {
		t.Error("a whole manager's connection gets the narrowed role")
	}
	// On a one-group connection the indexer login and the API event mode
	// are a server-wide account's
	if res := o.adminA.Do("PATCH", base+"/"+o.b, `{"indexer_url":"https://idx.example.org:9200"}`); res.Status != http.StatusNotFound {
		t.Errorf("Acme's admin on Globex's connection: %d", res.Status)
	}
	// Back to one group: the default again
	data(t, o.superAdmin.Do("PATCH", conn, `{"whole_manager":false}`), &v)
	if v.WholeManager || v.AgentGroup != "neodesk-acme" {
		t.Errorf("back to one group: %+v", v)
	}
	// A whole manager chosen when the connection is made is stored, not
	// only answered: read back, it names no group and reads every agent
	var made2 struct {
		ID string `json:"id"`
	}
	data(t, o.superAdmin.Do("POST", base, made+`,"whole_manager":true}`), &made2)
	var stored struct {
		AgentGroup   string `json:"agent_group"`
		WholeManager bool   `json:"whole_manager"`
	}
	data(t, o.superAdmin.Do("GET", base+"/"+made2.ID, ""), &stored)
	if !stored.WholeManager || stored.AgentGroup != "" {
		t.Errorf("a connection made with the whole manager reads back as %+v", stored)
	}
}

// A whole manager is no other connection's: on the shared manager,
// Globex's connection stops once Acme's reads the whole of it.
func TestAWholeManagerSharesWithNoOne(t *testing.T) {
	o := newOrgWorld(t, true)
	data(t, o.superAdmin.Do("PATCH", base+"/"+o.a, `{"whole_manager":true}`), nil)
	var res core.SyncResult
	data(t, o.superAdmin.Do("POST", base+"/"+o.b+"/sync", "{}"), &res)
	if !strings.Contains(res.Error, "serves only one organization") || strings.Contains(res.Error, "Acme") {
		t.Errorf("Globex beside a whole manager: %+v", res)
	}
	data(t, o.superAdmin.Do("POST", base+"/"+o.a+"/sync", "{}"), &res)
	if res.Error != "" {
		t.Errorf("the whole manager's own sync: %s", res.Error)
	}
}

// One manager reached under two addresses is one manager once both
// connections heard what it says of itself, in the sync that proves each:
// its host name and its API certificate. Two managers on one group name
// stay two.
func TestOneManagerUnderTwoNames(t *testing.T) {
	o := newOrgWorld(t, false)
	data(t, o.superAdmin.Do("PATCH", base+"/"+o.b, `{"agent_group":"neodesk-acme"}`), nil)
	sync := func(conn string) string {
		var res core.SyncResult
		data(t, o.superAdmin.Do("POST", base+"/"+conn+"/sync", "{}"), &res)
		return res.Error
	}
	if msg := sync(o.b); msg != "" {
		t.Fatalf("two managers, one group name: %s", msg)
	}
	// Globex's address now answers as Acme's manager does
	sameManager(t, o, o.a, o.b)
	if msg := sync(o.a); msg != "" {
		t.Fatalf("Acme's (the older) sync: %s", msg)
	}
	msg := sync(o.b)
	var host, cert string
	if err := o.w.DB.QueryRow(context.Background(), `SELECT manager_host, api_cert_sha256 FROM wazuh_connections WHERE id = ?`, o.b).Scan(&host, &cert); err != nil || host == "" || len(cert) != 64 {
		t.Fatalf("what the manager said of itself: %q %q (%v)", host, cert, err)
	}
	if !strings.Contains(msg, "Another connection reads the agent group neodesk-acme") {
		t.Errorf("one manager under two names: %q", msg)
	}
}

// What a connection's manager said of itself goes with its proof (W98): a
// connection that moved to another manager no longer ties itself to the
// old one, also after a sync proved its new address without reading the
// manager's name and certificate.
func TestAMovedConnectionLeavesItsOldManager(t *testing.T) {
	o := newOrgWorld(t, false)
	sync := func(conn string) string {
		var res core.SyncResult
		data(t, o.superAdmin.Do("POST", base+"/"+conn+"/sync", "{}"), &res)
		return res.Error
	}
	// Both on one manager by what the fakes say of themselves, Globex's
	// on Acme's group: Globex's (the newer) stops
	data(t, o.superAdmin.Do("PATCH", base+"/"+o.b, `{"agent_group":"neodesk-acme"}`), nil)
	sameManager(t, o, o.a, o.b)
	for _, conn := range []string{o.a, o.b} {
		data(t, o.superAdmin.Do("POST", base+"/"+conn+"/test", "{}"), nil)
	}
	if msg := sync(o.b); msg == "" {
		t.Fatal("two connections on one group of one manager both read")
	}
	// Acme's moves to another manager and proves it there by a sync
	other := fakeManager(t, []fakeAgent{{"000", "wazuh.manager", ""}, {"001", "acme-pc", "neodesk-acme"}})
	raw, _ := json.Marshal(map[string]any{"api_url": other.URL, "ca_certs": caOf(other), "api_user": "neodesk", "api_password": "Api-Passw0rd-2."})
	data(t, o.superAdmin.Do("PATCH", base+"/"+o.a, string(raw)), nil)
	if msg := sync(o.a); msg != "" {
		t.Fatalf("Acme's sync on its new manager: %s", msg)
	}
	if msg := sync(o.b); msg != "" {
		t.Errorf("Acme's connection still stops Globex's on the manager it left: %s", msg)
	}
}

// An agent that left its organization's group is not used from the first
// sync that misses it (W94): its device shows it no more, before the
// link ends at the second miss.
func TestAnAgentThatLeftTheGroupIsNotUsed(t *testing.T) {
	o := newOrgWorld(t, true)
	var device struct {
		Agents []struct {
			AgentID string `json:"agent_id"`
		} `json:"agents"`
	}
	data(t, o.superAdmin.Do("GET", "/api/devices/"+acmeDevice+"/wazuh", ""), &device)
	if len(device.Agents) != 1 {
		t.Fatalf("Acme's device before: %+v", device.Agents)
	}
	o.sharedAgents[1].Group = "neodesk-globex"
	var res core.SyncResult
	data(t, o.superAdmin.Do("POST", base+"/"+o.a+"/sync", "{}"), &res)
	data(t, o.superAdmin.Do("GET", "/api/devices/"+acmeDevice+"/wazuh", ""), &device)
	if len(device.Agents) != 0 {
		t.Errorf("an agent that left Acme's group still shows on Acme's device: %+v", device.Agents)
	}
}

// On a one-group connection with an indexer login the API's address is a
// server-wide account's, like the login itself. The organization's admin
// changes the API's user and password there, and the address while no
// indexer is read or the Wazuh is the organization's alone.
func TestTheAPIAddressBesideAnIndexerLogin(t *testing.T) {
	o := newOrgWorld(t, false)
	conn := base + "/" + o.a
	const other = `{"api_url":"https://wazuh-2.example.org:55000","api_user":"u","api_password":"Made-up-1!"}`
	const login = `"indexer_url":"https://idx.example.org:9200","indexer_user":"x","indexer_password":"Made-up-1!"`
	var v struct {
		APIURL string `json:"api_url"`
	}
	data(t, o.adminA.Do("GET", conn, ""), &v)
	mine := v.APIURL

	if res := o.superAdmin.Do("PATCH", conn, `{`+login+`}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "api_url") {
		t.Errorf("an indexer login without the API's address: %d %s", res.Status, res.Body)
	}
	data(t, o.superAdmin.Do("PATCH", conn, `{"api_url":"`+mine+`",`+login+`}`), nil)
	if res := o.adminA.Do("PATCH", conn, other); res.Status != http.StatusForbidden || !strings.Contains(res.Body, "indexer_server_only") {
		t.Errorf("the API's address as Acme's admin: %d %s", res.Status, res.Body)
	}
	data(t, o.adminA.Do("PATCH", conn, `{"api_url":"`+mine+`","api_user":"u2","api_password":"Made-up-2!"}`), nil)

	// A Wazuh of its own is the organization's to move
	data(t, o.superAdmin.Do("PATCH", conn, `{"whole_manager":true}`), nil)
	data(t, o.adminA.Do("PATCH", conn, other), nil)
	if res := o.superAdmin.Do("PATCH", conn, `{"whole_manager":false}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "api_url") {
		t.Errorf("back to one group without the API's address: %d %s", res.Status, res.Body)
	}
	data(t, o.superAdmin.Do("PATCH", conn, `{"whole_manager":false,"api_url":"https://wazuh-2.example.org:55000"}`), nil)

	// Without an indexer the address is the organization's too
	data(t, o.superAdmin.Do("PATCH", conn, `{"indexer_url":""}`), nil)
	data(t, o.adminA.Do("PATCH", conn, `{"api_url":"https://wazuh-3.example.org:55000","api_user":"u","api_password":"Made-up-1!"}`), nil)
}

// Each address proves itself (W98): Acme's older connection, a whole
// manager, names the server connection's (and then Globex's) indexer with
// a made-up login and proves itself again through its own API. The
// victim's sync and pack go on, and Acme's admin hears nothing of it.
func TestAMadeUpIndexerLoginTiesNothing(t *testing.T) {
	// Three managers, each its own
	o := newOrgWorld(t, false)
	data(t, o.superAdmin.Do("PATCH", base+"/"+o.a, `{"whole_manager":true}`), nil)
	for _, victim := range []string{o.server, o.b} {
		// The victim reads its indexer for real (its login worked there)
		if _, err := o.w.DB.Exec(context.Background(), `UPDATE wazuh_connections SET indexer_url = 'https://idx-victim.example.org:9200',
			indexer_proven_ms = 1, state_manager = 'wazuh.manager' WHERE id = ?`, victim); err != nil {
			t.Fatal(err)
		}
		data(t, o.adminA.Do("PATCH", base+"/"+o.a, `{"indexer_url":"https://idx-victim.example.org:9200","indexer_user":"x","indexer_password":"Made-up-1!"}`), nil)
		var res core.SyncResult
		data(t, o.adminA.Do("POST", base+"/"+o.a+"/sync", "{}"), &res)
		if res.Error != "" {
			t.Errorf("Acme's own sync hears about %s: %s", victim, res.Error)
		}
		data(t, o.superAdmin.Do("POST", base+"/"+victim+"/sync", "{}"), &res)
		if res.Error != "" {
			t.Errorf("%s stopped by a made-up indexer login: %s", victim, res.Error)
		}
		if res := o.superAdmin.Do("POST", base+"/"+victim+"/pack/install", "{}"); strings.Contains(res.Body, "pack_elsewhere") || strings.Contains(res.Body, "manager_shared") {
			t.Errorf("%s's pack refused: %s", victim, res.Body)
		}
	}
}

// What is written, not which helper is called: every Wazuh audit entry of
// the proof's world names its connection's organization in audit_refs
// (Acme's or Globex's), and an entry of the server's connection is
// server-wide, also when it acts on an organization's device (W94).
func TestWazuhAuditEntriesNameTheirOrganization(t *testing.T) {
	o := newOrgWorld(t, false)
	conn := base + "/" + o.a
	for _, c := range []struct{ method, path, body string }{
		{"PATCH", conn, `{"min_level":8}`},
		{"POST", conn + "/test", `{}`},
		{"POST", conn + "/sync", `{}`},
		{"PATCH", conn + "/events", `{"enabled":true,"mode":"file"}`},
		{"PATCH", conn + "/alert-import", `{"min_level":9}`},
		{"PATCH", conn + "/rollout", `{"version":"4.10.5"}`},
		{"POST", conn + "/sca/read", `{}`},
		{"POST", conn + "/fields", `{"keys":["wazuh_agent"]}`},
		{"DELETE", conn + "/fields", ``},
		{"DELETE", conn + "/agents/001/link", ``},
		{"PUT", conn + "/agents/001/link", `{"device_id":"` + acmeDevice + `"}`},
	} {
		if res := o.adminA.Do(c.method, c.path, c.body); res.Status >= 500 {
			t.Fatalf("%s %s: %d %s", c.method, c.path, res.Status, res.Body)
		}
	}
	// The server's connection links its agent to Acme's device
	data(t, o.superAdmin.Do("DELETE", base+"/"+o.server+"/agents/005/link", ""), nil)
	data(t, o.superAdmin.Do("PUT", base+"/"+o.server+"/agents/005/link", `{"device_id":"`+acmeDevice+`"}`), nil)

	rows, err := o.w.DB.Query(context.Background(), `SELECT l.action, l.details, COALESCE(r.org_id, ''), COALESCE(r.device_id, '')
		FROM audit_log l LEFT JOIN audit_refs r ON r.seq = l.chain_seq WHERE l.action LIKE 'wazuh_%' ORDER BY l.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var action, details, org, device string
		if err := rows.Scan(&action, &details, &org, &device); err != nil {
			t.Fatal(err)
		}
		want := ""
		switch {
		case strings.Contains(details, o.a):
			want = "acme"
		case strings.Contains(details, o.b):
			want = "globex"
		case strings.Contains(details, o.server):
			want = ""
		default:
			continue
		}
		seen[action] = true
		if org != want || (want == "" && device != "") {
			t.Errorf("%s names organization %q, device %q, want %q: %s", action, org, device, want, details)
		}
	}
	for _, action := range []string{"wazuh_connection_created", "wazuh_connection_changed", "wazuh_connection_tested", "wazuh_agents_synced",
		"wazuh_events_changed", "wazuh_alert_import_changed", "wazuh_rollout_changed", "wazuh_sca_read", "wazuh_fields_kept",
		"wazuh_fields_released", "wazuh_agent_linked", "wazuh_agent_unlinked"} {
		if !seen[action] {
			t.Errorf("the proof wrote no %s", action)
		}
	}
}

// wazuh.manage stands in for server.config only within organizations: a
// server-wide account that holds wazuh.manage and not server.config
// manages every organization's connections and none of the server's.
func TestWazuhManageOpensNoConnectionOfTheServer(t *testing.T) {
	o := newOrgWorldRoles(t, false, routetest.Overrides{"operator": orgPermissions, "viewer": orgPermissions,
		"server_admin": {auth.PermWazuhManage: true, auth.PermDeviceSecurityView: true, auth.PermServerConfig: false}})
	x := o.w.As("server_admin")
	if res := x.Do("GET", base+"/"+o.b, ""); res.Status != http.StatusOK {
		t.Errorf("an organization's connection: %d %s", res.Status, res.Body)
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", base + "/" + o.server, ""},
		{"PATCH", base + "/" + o.server, `{"min_level":9}`},
		{"POST", base + "/" + o.server + "/sync", `{}`},
	} {
		if res := x.Do(c.method, c.path, c.body); res.Status != http.StatusNotFound {
			t.Errorf("%s %s: %d %s", c.method, c.path, res.Status, res.Body)
		}
	}
	made := `{"name":"x","api_url":"https://wazuh.example:55000","api_user":"u","api_password":"p"}`
	if res := x.Do("POST", base, made); res.Status < 400 {
		t.Errorf("makes a connection of the server: %d %s", res.Status, res.Body)
	}
	var list struct {
		Connections []struct {
			ID string `json:"id"`
		} `json:"connections"`
	}
	data(t, x.Do("GET", base, ""), &list)
	for _, c := range list.Connections {
		if c.ID == o.server {
			t.Errorf("the list shows the server's connection")
		}
	}
}

// A rollout runs as the account that last changed it: once that account
// no longer reaches the connection's organization, nothing runs (the
// dry run says why; a run stops with the same code).
func TestARolloutStopsWhenItsAccountLeavesTheOrganization(t *testing.T) {
	o := newOrgWorld(t, false)
	rollout := base + "/" + o.a + "/rollout"
	data(t, o.adminA.Do("PATCH", rollout, `{"version":"4.10.5"}`), nil)
	dry := func() string {
		res := o.superAdmin.Do("POST", rollout+"/dry-run", "{}")
		if res.Status != http.StatusOK {
			t.Fatalf("dry run: %d %s", res.Status, res.Body)
		}
		return res.Body
	}
	if body := dry(); strings.Contains(body, "account_no_reach") {
		t.Fatalf("Acme's admin is still Acme's: %s", body)
	}
	// A membership that can't be read refuses the run and decides nothing
	rename := func(from, to string) {
		if _, err := o.w.DB.Exec(context.Background(), `ALTER TABLE `+from+` RENAME TO `+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("org_users", "org_users_away")
	res := o.superAdmin.Do("POST", rollout+"/dry-run", "{}")
	rename("org_users_away", "org_users")
	if res.Status == http.StatusOK || strings.Contains(res.Body, "account_no_reach") {
		t.Errorf("a failed membership read: %d %s", res.Status, res.Body)
	}
	if _, err := o.w.DB.Exec(context.Background(), `DELETE FROM org_users WHERE username = 'e2e_operator'`); err != nil {
		t.Fatal(err)
	}
	if body := dry(); !strings.Contains(body, "account_no_reach") {
		t.Errorf("the rollout of an account that left Acme: %s", body)
	}
}

// A "Wazuh alert" rule is made only on a connection its author reaches
// (W94): an organization's admin who holds server.config names its own
// organization's connection; another organization's, or none (every
// connection), is refused. The super admin makes a rule on any.
func TestAWazuhAlertRuleNamesAConnectionItsAuthorReaches(t *testing.T) {
	o := newOrgWorldWith(t, false, map[string]bool{auth.PermServerConfig: true, auth.PermDeviceSecurityView: true, auth.PermOrgManageDevices: true})
	rule := func(conn string) string {
		part := `{"min_level":10}`
		if conn != "" {
			part = `{"min_level":10,"connection_id":"` + conn + `"}`
		}
		return `{"name":"R","condition_type":"wazuh_alert","severity":"critical","wazuh":` + part + `}`
	}
	for conn, text := range map[string]string{o.b: "isn't one of your organizations'", o.server: "isn't one of your organizations'",
		"": "Choose one of your organizations' Wazuh connections"} {
		res := o.adminA.Do("POST", "/api/automation/rules", rule(conn))
		if res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"code":"invalid_wazuh_connection_id"`) || !strings.Contains(res.Body, text) {
			t.Errorf("Acme's admin makes a rule on %q: %d %s", conn, res.Status, res.Body)
		}
	}
	if res := o.adminA.Do("POST", "/api/automation/rules", rule(o.a)); res.Status >= 300 {
		t.Errorf("Acme's admin makes a rule on Acme's connection: %d %s", res.Status, res.Body)
	}
	if res := o.superAdmin.Do("POST", "/api/automation/rules", rule("")); res.Status >= 300 {
		t.Errorf("the super admin makes a rule on every connection: %d %s", res.Status, res.Body)
	}
	// The alert history: a Wazuh alert's external_id names its connection
	// and manager, for an account of the whole server only
	if _, err := o.w.DB.Exec(context.Background(), `INSERT INTO alert_history (rule_id, device_id, severity, message, triggered_at, source, external_id, org_id)
		VALUES (1, ?, 'critical', 'wazuh', '2026-12-01T00:00:01.000Z', 'wazuh', ?, 'acme')`, acmeDevice, "wazuh|"+o.server+"|005|#5710|1|wazuh.manager|1.1"); err != nil {
		t.Fatal(err)
	}
	if res := o.adminA.Do("GET", "/api/automation/alerts", ""); res.Status != http.StatusOK || strings.Contains(res.Body, o.server) || strings.Contains(res.Body, "external_id") {
		t.Errorf("Acme's admin reads the alert history: %d %s", res.Status, res.Body)
	}
	if res := o.superAdmin.Do("GET", "/api/automation/alerts", ""); !strings.Contains(res.Body, o.server) {
		t.Errorf("the super admin reads the alert history without its key: %s", res.Body)
	}
}

// The response actions of a device follow the console's device scope,
// like every other action on a device (W102): Acme's admin reads them on
// Globex's device, which its device scope holds. Holding device actions
// to organizations is the tenant plan's; what this build holds to them
// comes through a Wazuh connection.
func TestResponseActionsFollowTheDeviceScope(t *testing.T) {
	o := newOrgWorldWith(t, false, map[string]bool{auth.PermWazuhManage: true, auth.PermDeviceSecurityView: true,
		auth.PermOrgManageDevices: true, auth.PermDeviceRespond: true})
	for _, device := range []string{acmeDevice, globexDevice} {
		if res := o.adminA.Do("GET", "/api/devices/"+device+"/response", ""); res.Status != http.StatusOK {
			t.Errorf("Acme's admin on %s: %d %s", device, res.Status, res.Body)
		}
	}
	if res := o.superAdmin.Do("GET", "/api/devices/"+globexDevice+"/response", ""); res.Status != http.StatusOK {
		t.Errorf("the super admin on Globex's device: %d %s", res.Status, res.Body)
	}
}

// The console layer: the list says whether the account is server-wide,
// and the refusals of this stack answer in the request's language, also
// a one-manager refusal the sync stored.
func TestWazuhRefusalsAnswerInTheConsolesLanguage(t *testing.T) {
	o := newOrgWorld(t, false)
	for _, c := range []struct {
		who  *routetest.Agent
		want bool
	}{{o.superAdmin, true}, {o.adminA, false}} {
		var list struct {
			ServerWide bool `json:"server_wide"`
		}
		data(t, c.who.Do("GET", base, ""), &list)
		if list.ServerWide != c.want {
			t.Errorf("server_wide %v, want %v", list.ServerWide, c.want)
		}
	}
	res := o.superAdmin.Do("PATCH", base+"/"+o.a, `{"agent_group":""}`, "Accept-Language", "de")
	if res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "Die Verbindung einer Organisation liest die Agenten einer Wazuh-Gruppe") ||
		!strings.Contains(res.Body, "neodesk-acme") {
		t.Errorf("a cleared group in German: %d %s", res.Status, res.Body)
	}
	res = o.adminA.Do("POST", base, `{"name":"x","api_url":"https://wazuh.example:55000","api_user":"u","api_password":"p","scope":"server"}`,
		"Accept-Language", "de")
	if res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "legst du Verbindungen nur für deine eigenen Organisationen an") {
		t.Errorf("a connection of the server by Acme's admin in German: %d %s", res.Status, res.Body)
	}
	// Globex's connection on Acme's group of one manager: its sync stops,
	// and its coverage says why in German
	data(t, o.superAdmin.Do("PATCH", base+"/"+o.b, `{"agent_group":"neodesk-acme"}`), nil)
	sameManager(t, o, o.a, o.b)
	data(t, o.superAdmin.Do("POST", base+"/"+o.a+"/sync", "{}"), nil)
	data(t, o.superAdmin.Do("POST", base+"/"+o.b+"/sync", "{}"), nil)
	var cov struct {
		LastSyncError string `json:"last_sync_error"`
	}
	data(t, o.superAdmin.Do("GET", base+"/"+o.b+"/coverage", "", "Accept-Language", "de"), &cov)
	if cov.LastSyncError != "Eine andere Verbindung liest die Agentengruppe neodesk-acme auf diesem Wazuh-Manager: Gib dieser Verbindung die eigene Gruppe ihrer Organisation." {
		t.Errorf("the stored refusal in German: %q", cov.LastSyncError)
	}
}

// Wazuh's active response on a device goes only through a connection the
// account may use (W102): the device route follows the device scope, the
// command the connection. On Globex's device, which Acme's admin sees,
// the offer names no connection and a run without one is refused as one
// that isn't there; on Acme's own device a run gets past the check.
func TestActiveResponseGoesThroughTheAccountsConnection(t *testing.T) {
	o := newOrgWorld(t, false)
	path := "/api/devices/" + globexDevice + "/wazuh/active-response"
	res := o.adminA.Do("GET", path, "")
	if res.Status != http.StatusOK || !strings.Contains(res.Body, `"state":"not_linked"`) || strings.Contains(res.Body, o.b) {
		t.Errorf("Acme's admin reads Globex's device's offer: %d %s", res.Status, res.Body)
	}
	run := `{"command":"firewall-drop","fields":{"srcip":"203.0.113.9"},"confirm":true}`
	if res := o.adminA.Do("POST", path, run); res.Status != http.StatusNotFound || strings.Contains(res.Body, o.b) {
		t.Errorf("Acme's admin runs on Globex's device: %d %s", res.Status, res.Body)
	}
	own := `{"connection_id":"` + o.a + `","command":"firewall-drop","fields":{"srcip":"203.0.113.9"},"confirm":true}`
	if res := o.adminA.Do("POST", "/api/devices/"+acmeDevice+"/wazuh/active-response", own); res.Status == http.StatusNotFound || res.Status == http.StatusForbidden {
		t.Errorf("Acme's admin runs on its own device through its connection: %d %s", res.Status, res.Body)
	}
}
