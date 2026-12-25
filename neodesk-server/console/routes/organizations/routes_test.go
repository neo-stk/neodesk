package organizations_test

import (
	"context"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/rolegrant"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func want(t *testing.T, what string, got routetest.Answer, status int, body string) {
	t.Helper()
	if got.Status != status || got.Body != body {
		t.Errorf("%s:\n got %d %s\nwant %d %s", what, got.Status, got.Body, status, body)
	}
}

func calls(t *testing.T, what string, api *routetest.API, wanted ...string) {
	t.Helper()
	if got := strings.Join(api.Calls(), "\n"); got != strings.Join(wanted, "\n") {
		t.Errorf("%s: calls\n%s\nwant\n%s", what, got, strings.Join(wanted, "\n"))
	}
}

func exec(t *testing.T, db *store.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func TestPassingOn(t *testing.T) {
	// The operator here stands for an account that reads organizations and manages their devices, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "user.view", "org.manage_devices")
	api := routetest.NewAPI()
	w := routetest.New(t, routetest.Options{API: api})
	memberOf(t, w.DB, "o1")
	memberOf(t, w.DB, "org-42")
	admin, reader := w.As("admin"), w.As("operator")

	api.On("GET /api/org", 200, `{"organizations":[{"id":"o1","name":"One"}]}`)
	want(t, "list", admin.Do("GET", "/api/panel/org", ""), 200, `{"organizations":[{"id":"o1","name":"One"}]}`)
	api.On("GET /api/org/o1/settings", 200, `{"timezone":"UTC"}`)
	want(t, "settings, as an operator", reader.Do("GET", "/api/panel/org/o1/settings", ""), 200, `{"timezone":"UTC"}`)
	calls(t, "reads", api, "GET /api/org", "GET /api/org/o1/settings")

	// A write goes on with the body, every member of it (BUGS FL6); the API
	// server's refusal comes back
	api.On("PUT /api/org/o1", 409, `{"error":"slug taken"}`)
	want(t, "update", admin.Do("PUT", "/api/panel/org/o1", `{"name":"x","__proto__":{"a":1}}`), 409, `{"error":"slug taken"}`)
	calls(t, "update", api, `PUT /api/org/o1 {"name":"x","__proto__":{"a":1}}`)
	// No body from the API server, or no answer at all
	api.On("DELETE /api/org/o1", 503, ``)
	want(t, "delete", admin.Do("DELETE", "/api/panel/org/o1", ""), 503, `{"error":"Go server unreachable"}`)
	api.Calls()

	// Ids are checked before anything is sent
	want(t, "an odd org id", reader.Do("GET", "/api/panel/org/bad$id/devices", ""), 400, `{"error":"Invalid orgId"}`)
	want(t, "an odd user id", admin.Do("PUT", "/api/panel/org/o1/users/a%20b", `{}`), 400, `{"error":"Invalid userId"}`)
	want(t, "an odd device id", admin.Do("DELETE", "/api/panel/org/o1/devices/x$", ""), 400, `{"error":"Invalid deviceId"}`)
	calls(t, "refused ids", api)

	// The peer id of the credential vault is checked like the other ids
	// (BUGS.md OR1) and escaped
	api.On("PUT /api/org/o%3A1/peer-credentials/a%3Ab%40c", 400, `{"error":"invalid peer id"}`)
	want(t, "credential", admin.Do("PUT", "/api/panel/org/o:1/peer-credentials/a:b@c", `{"password":"x"}`), 400, `{"error":"invalid peer id"}`)
	calls(t, "credential", api, `PUT /api/org/o%3A1/peer-credentials/a%3Ab%40c {"password":"x"}`)
	for _, id := range []string{"%2E", "%2E%2E", "a..b", "a$b"} {
		want(t, "credential "+id, admin.Do("DELETE", "/api/panel/org/o1/peer-credentials/"+id, ""), 400, `{"error":"Invalid peerId"}`)
	}
	calls(t, "odd peer ids", api)

	// A failure of the API server goes back as it came; an id with a
	// slash in it is refused
	api.On("GET /api/org/org-42", 502, `{"error":"Upstream failure"}`)
	want(t, "detail", reader.Do("GET", "/api/panel/org/org-42", ""), 502, `{"error":"Upstream failure"}`)
	calls(t, "detail", api, "GET /api/org/org-42")
	want(t, "a slash in the id", reader.Do("GET", "/api/panel/org/foo%2Fbar", ""), 400, `{"error":"Invalid orgId"}`)
	calls(t, "a slash in the id", api)

	// Permissions
	if got := reader.Do("PUT", "/api/panel/org/o1/settings", `{}`); got.Status != 403 || !strings.Contains(got.Body, "org.edit") {
		t.Errorf("an operator writes settings: %d %s", got.Status, got.Body)
	}
	want(t, "an operator creates", w.As("operator").Do("POST", "/api/panel/org", `{"name":"Ops","slug":"ops"}`), 403, `{"success":false,"error":"Permission denied: org.create"}`)
	if got := w.SignedOut().Do("GET", "/api/panel/org", ""); got.Status != 401 {
		t.Errorf("signed out: %d %s", got.Status, got.Body)
	}
	calls(t, "refused", api)
}

func TestCreate(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI()
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		admin := w.As("admin")
		exec(t, db, `DELETE FROM device_groups`)

		api.On("POST /api/org", 201, `{"id":"org-1","name":"  Acme  ","slug":"acme"}`)
		want(t, "create", admin.Do("POST", "/api/panel/org", `{"name":"  Acme  ","slug":"acme"}`), 201, `{"id":"org-1","name":"  Acme  ","slug":"acme"}`)
		api.On("POST /api/org", 201, `{"id":"org-2","name":"   "}`)
		admin.Do("POST", "/api/panel/org", `{"name":"x"}`)
		api.On("POST /api/org", 201, `{"name":"no id"}`)
		admin.Do("POST", "/api/panel/org", `{"name":"x"}`)
		api.On("POST /api/org", 400, `{"error":"name is required"}`)
		want(t, "refused", admin.Do("POST", "/api/panel/org", `{}`), 400, `{"error":"name is required"}`)
		api.On("POST /api/org", 500, `null`)
		want(t, "no answer", admin.Do("POST", "/api/panel/org", `{}`), 500, `{"error":"Go server unreachable"}`)

		rows, err := db.Query(context.Background(), `SELECT name, note, team_id, source_type, tag_filter, guid FROM device_groups ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		guid := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
		for rows.Next() {
			var name, note, team, kind, filter, id string
			if err := rows.Scan(&name, &note, &team, &kind, &filter, &id); err != nil {
				t.Fatal(err)
			}
			if !guid.MatchString(id) {
				t.Errorf("guid %q", id)
			}
			got = append(got, strings.Join([]string{name, note, team, kind, filter}, "|"))
		}
		if strings.Join(got, "\n") != "Acme|Default group created with organization (commercialization)|org-1|manual|\n"+
			"Organization|Default group created with organization (commercialization)|org-2|manual|" {
			t.Errorf("device groups made with organizations:\n%s", strings.Join(got, "\n"))
		}
	})
}

func TestRemoveMember(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI()
		api.Fallback = func(routetest.Call) routetest.Reply { return routetest.Reply{Status: 204} }
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		admin := w.As("admin")
		// An account's id goes on as that id, everything else as it came
		for _, id := range []string{"0x1", "1e0", "%201", "+5", "0005", "99", "someone", "-1", "1.5", "0"} {
			admin.Do("DELETE", "/api/panel/org/o1/members/"+id, "")
		}
		// Each removal also reads the organization's name for its audit entry
		var unlinks []string
		for _, call := range api.Calls() {
			if call != "GET /api/org/o1" {
				unlinks = append(unlinks, call)
			}
		}
		if got, wanted := strings.Join(unlinks, " "), strings.Join([]string{
			"DELETE /api/org/o1/members/1", "DELETE /api/org/o1/members/1", "DELETE /api/org/o1/members/1",
			"DELETE /api/org/o1/members/5", "DELETE /api/org/o1/members/5", "DELETE /api/org/o1/members/99",
			"DELETE /api/org/o1/members/someone", "DELETE /api/org/o1/members/-1", "DELETE /api/org/o1/members/1.5",
			"DELETE /api/org/o1/members/0"}, " "); got != wanted {
			t.Errorf("unlink: calls %s, want %s", got, wanted)
		}
		want(t, "an odd user id", admin.Do("DELETE", "/api/panel/org/o1/members/a$", ""), 400, `{"error":"Invalid userId"}`)
		want(t, "an odd org id", admin.Do("DELETE", "/api/panel/org/o$/members/1", ""), 400, `{"error":"Invalid orgId"}`)
		calls(t, "refused", api)
	})
}

func TestLinkedGroups(t *testing.T) {
	// The operator here stands for an account that reads organizations and manages their devices, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "user.view", "org.manage_devices")
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI()
		api.On("GET /api/peers", 200, `{"peers":[{"id":"A","tags":"lab"},{"id":"B","tags":"office"}]}`)
		api.Fallback = func(routetest.Call) routetest.Reply { return routetest.Reply{Status: 200, Body: `{"targets":[]}`} }
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		memberOf(t, w.DB, "o1")
		exec(t, db, `DELETE FROM device_groups`)
		exec(t, db, `DELETE FROM user_groups`)
		exec(t, db, `INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES
			('g-tag', 'Lab', 'n', ' o1 ', 'tag', 'LAB'), ('folder_3', 'Folder', '', 'o1', 'manual', ''),
			('g-other', 'Other', '', 'o2', 'manual', ''), ('g-manual', 'Manual', NULL, 'o1', 'manual', '')`)
		exec(t, db, `INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'X' FROM device_groups WHERE guid = 'g-manual'`)
		exec(t, db, `INSERT INTO user_groups (guid, name, note, team_id) VALUES ('u1', 'Team', NULL, 'o1'), ('u2', 'Else', 'x', 'o3')`)
		exec(t, db, `INSERT INTO user_group_members (user_group_id, user_id) SELECT id, 1 FROM user_groups WHERE guid = 'u1'`)

		got := w.As("operator").Do("GET", "/api/panel/org/%20o1%20/device-groups", "")
		body := regexp.MustCompile(`"created_at":"[^"]+"`).ReplaceAllString(got.Body, `"created_at":"T"`)
		body = regexp.MustCompile(`"id":\d+`).ReplaceAllString(body, `"id":0`)
		want(t, "linked groups", routetest.Answer{Status: got.Status, Body: body}, 200, `{"org_id":"o1","device_groups":[`+
			`{"id":0,"guid":"g-tag","name":"Lab","note":"n","team_id":" o1 ","source_type":"tag","tag_filter":"LAB","created_at":"T","member_count":1,"allowed_users":[],"allowed_groups":[],"allowed_user_groups":[]},`+
			`{"id":0,"guid":"g-manual","name":"Manual","note":null,"team_id":"o1","source_type":"manual","tag_filter":"","created_at":"T","member_count":1,"allowed_users":[],"allowed_groups":[],"allowed_user_groups":[]}],`+
			`"user_groups":[{"guid":"u1","name":"Team","note":"","member_count":1}]}`)
		want(t, "an odd org id", w.As("operator").Do("GET", "/api/panel/org/o$/device-groups", ""), 400, `{"error":"Invalid orgId"}`)

		exec(t, db, `DROP TABLE device_group_members`)
		want(t, "a table that fails", w.As("operator").Do("GET", "/api/panel/org/o1/device-groups", ""), 500, `{"error":"Failed to load organization groups"}`)
	})
}

// The roster of an organization's users needs user.view on top of
// org.manage_users.
func TestRosterNeedsUserView(t *testing.T) {
	// The operator here stands for an account that reads organizations and manages their devices, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "user.view", "org.manage_devices")
	api := routetest.NewAPI()
	api.On("GET /api/org/org-1/users", 200, `[]`)
	w := routetest.New(t, routetest.Options{API: api, Roles: routetest.Overrides{"operator": {"org.manage_users": true, "user.view": false}}})
	if got := w.As("operator").Do("GET", "/api/panel/org/org-1/users", ""); got.Status != 403 || !strings.Contains(got.Body, "user.view") {
		t.Errorf("roster without user.view: %d %s", got.Status, got.Body)
	}
	calls(t, "roster without user.view", api)
	want(t, "roster as admin", w.As("admin").Do("GET", "/api/panel/org/org-1/users", ""), 200, `[]`)
}

// TestDeleteKeepsTheDeviceGroupWithoutItsTeam: deleting an organization
// keeps the device group made with it, members included, and clears its
// team id; a delete the API server refuses changes nothing.
func TestDeleteKeepsTheDeviceGroupWithoutItsTeam(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI()
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		admin := w.As("admin")
		exec(t, db, `DELETE FROM device_groups`)
		api.On("POST /api/org", 201, `{"id":"org-1","name":"Acme"}`)
		admin.Do("POST", "/api/panel/org", `{"name":"Acme"}`)
		exec(t, db, `INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('other', 'Other', '', 'org-2', 'manual', '')`)
		exec(t, db, `INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, '900100001' FROM device_groups WHERE team_id = 'org-1'`)
		groups := func() string {
			res, err := db.Query(context.Background(), `SELECT g.name || '|' || g.team_id || '|' || COUNT(m.peer_id) FROM device_groups g
				LEFT JOIN device_group_members m ON m.device_group_id = g.id GROUP BY g.id, g.name, g.team_id ORDER BY g.name`)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Close()
			var out []string
			for res.Next() {
				var row string
				if err := res.Scan(&row); err != nil {
					t.Fatal(err)
				}
				out = append(out, row)
			}
			return strings.Join(out, ",")
		}

		api.On("DELETE /api/org/org-1", 409, `{"error":"organization has devices"}`)
		want(t, "a refused delete", admin.Do("DELETE", "/api/panel/org/org-1", ""), 409, `{"error":"organization has devices"}`)
		if got := groups(); got != "Acme|org-1|1,Other|org-2|0" {
			t.Errorf("groups after a refused delete: %s", got)
		}
		api.On("DELETE /api/org/org-1", 200, `{"success":true}`)
		want(t, "delete", admin.Do("DELETE", "/api/panel/org/org-1", ""), 200, `{"success":true}`)
		if got := groups(); got != "Acme||1,Other|org-2|0" {
			t.Errorf("groups after the delete: %s", got)
		}
		api.On("GET /api/peers", 200, `[]`)
		want(t, "groups of the deleted organization", admin.Do("GET", "/api/panel/org/org-1/device-groups", ""), 200,
			`{"org_id":"org-1","device_groups":[],"user_groups":[]}`)
	})
}

// G16 (DECISIONS A39): reading organizations needs user.view, so viewer and
// guest_issuer get 403 (the organizations section of the panel access guard
// refuses them first); the devices with a stored password need
// org.manage_devices, which server_admin lacks. Nothing reaches the API
// server for a refused read.
func TestReadingNeedsUserView(t *testing.T) {
	// The operator here stands for an account that reads organizations and manages their devices, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "user.view", "org.manage_devices")
	api := routetest.NewAPI()
	api.On("GET /api/org", 200, `{"organizations":[]}`)
	api.On("GET /api/org/o1/peer-credentials", 200, `{"credentials":[]}`)
	w := routetest.New(t, routetest.Options{API: api})
	memberOf(t, w.DB, "o1")
	refused := `{"success":false,"error":"Panel access denied: organizations","code":"panel_access_denied"}`
	for _, role := range []string{"viewer", "guest_issuer"} {
		for _, path := range []string{"/api/panel/org", "/api/panel/org/o1", "/api/panel/org/o1/devices", "/api/panel/org/o1/settings",
			"/api/panel/org/o1/address-book", "/api/panel/org/o1/device-groups"} {
			want(t, role+" reads "+path, w.As(role).Do("GET", path, ""), 403, refused)
		}
		want(t, role+" reads the stored passwords", w.As(role).Do("GET", "/api/panel/org/o1/peer-credentials", ""), 403, refused)
	}
	want(t, "server_admin reads the stored passwords", w.As("server_admin").Do("GET", "/api/panel/org/o1/peer-credentials", ""), 403,
		`{"success":false,"error":"Permission denied: org.manage_devices"}`)
	calls(t, "refused reads", api)
	want(t, "server_admin lists", w.As("server_admin").Do("GET", "/api/panel/org", ""), 200, `{"organizations":[]}`)
	want(t, "an operator reads the stored passwords", w.As("operator").Do("GET", "/api/panel/org/o1/peer-credentials", ""), 200, `{"credentials":[]}`)
	calls(t, "allowed reads", api, "GET /api/org", "GET /api/org/o1/peer-credentials")
}

// RV14: an account with a limited device scope puts into an organization,
// and takes out of one, only a device it may see, and the list of an
// organization's devices shows it only those. A is in a group closed to
// the operator, B is open to all; an id no device has passes, as for the
// device routes.
func TestOrganizationDevicesFollowTheDeviceScope(t *testing.T) {
	// The operator here stands for an account that reads organizations and manages their devices, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "user.view", "org.manage_devices")
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI()
		lookupFails := false
		api.Fallback = func(c routetest.Call) routetest.Reply {
			switch {
			case lookupFails && strings.HasPrefix(c.Target, "/api/peers"):
				return routetest.Reply{Status: 503, Body: `{"error":"unavailable"}`}
			case c.Target == "/api/peers" || c.Target == "/api/peers?include_deleted=true":
				return routetest.Reply{Status: 200, Body: `{"peers":[{"id":"A","hostname":"a"},{"id":"B","hostname":"b"}]}`}
			case c.Target == "/api/peers/A" || c.Target == "/api/peers/B":
				id := strings.TrimPrefix(c.Target, "/api/peers/")
				return routetest.Reply{Status: 200, Body: `{"id":"` + id + `"}`}
			case strings.HasPrefix(c.Target, "/api/remote-targets"):
				return routetest.Reply{Status: 200, Body: `{"targets":[]}`}
			case c.Method == "POST" && c.Target == "/api/org/o1/devices":
				return routetest.Reply{Status: 201, Body: `{"org_id":"o1"}`}
			case c.Method == "DELETE" && strings.HasPrefix(c.Target, "/api/org/o1/devices/"):
				return routetest.Reply{Status: 204}
			case c.Target == "/api/org/o1/devices":
				return routetest.Reply{Status: 200, Body: `{"devices":[{"org_id":"o1","device_id":"A","department":"lab"},{"org_id":"o1","device_id":"B"},{"org_id":"o1","device_id":"Z"}]}`}
			}
			return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
		}
		langs := func(cfg *config.Config) { cfg.LangDir = filepath.Join("..", "..", "static", "files", "lang") }
		w := routetest.New(t, routetest.Options{DB: db, API: api, Config: langs})
		memberOf(t, w.DB, "o1")
		exec(t, db, `INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-admin', 'Admin only', '', '', 'manual', '')`)
		exec(t, db, `INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 1 FROM device_groups WHERE guid = 'g-admin'`)
		exec(t, db, `INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'A' FROM device_groups WHERE guid = 'g-admin'`)
		admin, operator := w.As("admin"), w.As("operator")
		refused := `{"success":false,"error":"You don't have access to this device."}`

		want(t, "put a closed device in", operator.Do("POST", "/api/panel/org/o1/devices", `{"device_id":"A","department":"rv"}`), 403, refused)
		want(t, "take a closed device out", operator.Do("DELETE", "/api/panel/org/o1/devices/A", ""), 403, refused)
		want(t, "put it in with spaces around its id", operator.Do("POST", "/api/panel/org/o1/devices", `{"device_id":" A "}`), 403, refused)
		want(t, "put it in under another member name", operator.Do("POST", "/api/panel/org/o1/devices", `{"DEVICE_ID":"A"}`), 400, `{"error":"device_id is required"}`)
		want(t, "take it out with a space in front of its id", operator.Do("DELETE", "/api/panel/org/o1/devices/%20A", ""), 403, refused)
		lookupFails = true
		want(t, "put a device in that can't be looked up", operator.Do("POST", "/api/panel/org/o1/devices", `{"device_id":"A"}`), 500, `{"success":false,"error":"Server error"}`)
		lookupFails = false
		for _, call := range api.Calls() {
			if strings.Contains(call, "/api/org/") {
				t.Errorf("a refused change reached the API server: %s", call)
			}
		}
		want(t, "put an open device in", operator.Do("POST", "/api/panel/org/o1/devices", `{"device_id":" B","DEVICE_ID":"A"}`), 201, `{"org_id":"o1"}`)
		if calls := strings.Join(api.Calls(), "\n"); !strings.Contains(calls, `POST /api/org/o1/devices {"device_id":"B"}`) {
			t.Errorf("the API server got another device than the one checked: %s", calls)
		}
		want(t, "put an unknown device in", operator.Do("POST", "/api/panel/org/o1/devices", `{"device_id":"Z"}`), 201, `{"org_id":"o1"}`)
		if got := operator.Do("DELETE", "/api/panel/org/o1/devices/B", ""); got.Status != 204 {
			t.Errorf("take an open device out: %d %s", got.Status, got.Body)
		}
		want(t, "the operator's list", operator.Do("GET", "/api/panel/org/o1/devices", ""), 200, `{"devices":[{"org_id":"o1","device_id":"B"}]}`)
		want(t, "the admin's list", admin.Do("GET", "/api/panel/org/o1/devices", ""), 200,
			`{"devices":[{"org_id":"o1","device_id":"A","department":"lab"},{"org_id":"o1","device_id":"B"},{"org_id":"o1","device_id":"Z"}]}`)
		want(t, "the admin puts the closed device in", admin.Do("POST", "/api/panel/org/o1/devices", `{"device_id":"A"}`), 201, `{"org_id":"o1"}`)
	})
}

// RV224: the stored-password flags of an organization's devices list only
// the devices the account may see, and an account with a limited scope
// sets or clears the stored password only of a device it may see. A is in
// a group closed to the operator, B is open to all.
func TestPeerCredentialsFollowTheDeviceScope(t *testing.T) {
	// The operator here stands for an account that reads organizations and manages their devices, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "user.view", "org.manage_devices")
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI()
		api.Fallback = func(c routetest.Call) routetest.Reply {
			switch {
			case c.Target == "/api/peers" || c.Target == "/api/peers?include_deleted=true":
				return routetest.Reply{Status: 200, Body: `{"peers":[{"id":"A","hostname":"a"},{"id":"B","hostname":"b"}]}`}
			case c.Target == "/api/peers/A" || c.Target == "/api/peers/B":
				return routetest.Reply{Status: 200, Body: `{"id":"` + strings.TrimPrefix(c.Target, "/api/peers/") + `"}`}
			case strings.HasPrefix(c.Target, "/api/remote-targets"):
				return routetest.Reply{Status: 200, Body: `{"targets":[]}`}
			case c.Target == "/api/org/o1/peer-credentials":
				return routetest.Reply{Status: 200, Body: `{"credentials":[{"org_id":"o1","peer_id":"A","password_set":true},{"org_id":"o1","peer_id":"B","password_set":true}]}`}
			case strings.HasPrefix(c.Target, "/api/org/o1/peer-credentials/"):
				return routetest.Reply{Status: 200, Body: `{"status":"ok"}`}
			}
			return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
		}
		langs := func(cfg *config.Config) { cfg.LangDir = filepath.Join("..", "..", "static", "files", "lang") }
		// org.edit by an override, as no role with a limited scope has it
		w := routetest.New(t, routetest.Options{DB: db, API: api, Config: langs, Roles: routetest.Overrides{"operator": {"org.edit": true}}})
		memberOf(t, w.DB, "o1")
		exec(t, db, `INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-admin', 'Admin only', '', '', 'manual', '')`)
		exec(t, db, `INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 1 FROM device_groups WHERE guid = 'g-admin'`)
		exec(t, db, `INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'A' FROM device_groups WHERE guid = 'g-admin'`)
		admin, operator := w.As("admin"), w.As("operator")
		refused := `{"success":false,"error":"You don't have access to this device."}`

		want(t, "the operator's list", operator.Do("GET", "/api/panel/org/o1/peer-credentials", ""), 200,
			`{"credentials":[{"org_id":"o1","peer_id":"B","password_set":true}]}`)
		want(t, "the admin's list", admin.Do("GET", "/api/panel/org/o1/peer-credentials", ""), 200,
			`{"credentials":[{"org_id":"o1","peer_id":"A","password_set":true},{"org_id":"o1","peer_id":"B","password_set":true}]}`)
		want(t, "set a closed device's password", operator.Do("PUT", "/api/panel/org/o1/peer-credentials/A", `{"password":"x"}`), 403, refused)
		want(t, "clear a closed device's password", operator.Do("DELETE", "/api/panel/org/o1/peer-credentials/A", ""), 403, refused)
		want(t, "clear it with a space in front of its id", operator.Do("DELETE", "/api/panel/org/o1/peer-credentials/%20A", ""), 403, refused)
		for _, call := range api.Calls() {
			if strings.Contains(call, "/peer-credentials/") {
				t.Errorf("a refused change reached the API server: %s", call)
			}
		}
		want(t, "set an open device's password", operator.Do("PUT", "/api/panel/org/o1/peer-credentials/B", `{"password":"x"}`), 200, `{"status":"ok"}`)
		want(t, "clear an open device's password", operator.Do("DELETE", "/api/panel/org/o1/peer-credentials/B", ""), 200, `{"status":"ok"}`)
		want(t, "the admin sets the closed device's password", admin.Do("PUT", "/api/panel/org/o1/peer-credentials/A", `{"password":"x"}`), 200, `{"status":"ok"}`)
	})
}

// The console sees every organization, so the list keeps to the ones the
// signed-in account may reach, as the API server would: an operator its
// memberships (none after it leaves), the server-level roles all of them
// (#523).
func TestListKeepsToTheAccountsOrganizations(t *testing.T) {
	// The operator here stands for an account that reads organizations and manages their devices, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "user.view", "org.manage_devices")
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		api := routetest.NewAPI()
		w := routetest.New(t, routetest.Options{API: api, DB: db})
		exec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('o1', 'One', 'one'), ('o2', 'Two', 'two')`)
		exec(t, db, `INSERT INTO org_users (id, org_id, username, password_hash, role, server_user_id) VALUES ('ou-1', 'o1', 'e2e_operator', '', 'user', 5)`)
		api.On("GET /api/org", 200, `{"organizations":[{"id":"o1","name":"One"},{"id":"o2","name":"Two"}]}`)
		want(t, "the operator's list", w.As("operator").Do("GET", "/api/panel/org", ""), 200, `{"organizations":[{"id":"o1","name":"One"}]}`)
		exec(t, db, `DELETE FROM org_users WHERE id = 'ou-1'`)
		want(t, "the operator's list with no membership", w.As("operator").Do("GET", "/api/panel/org", ""), 200, `{"organizations":[]}`)
		for _, role := range []string{"admin", "super_admin", "server_admin", "global_admin"} {
			want(t, role+"'s list", w.As(role).Do("GET", "/api/panel/org", ""), 200, `{"organizations":[{"id":"o1","name":"One"},{"id":"o2","name":"Two"}]}`)
		}
	})
}

// An organization's owner or admin who defines its device fields reads its
// name for the page they are on, without user.view (#983): no other
// organization, also not one it is a plain member of, no stored settings,
// and nothing else of its own.
func TestOrganizationManagersReadTheirOwnName(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		api := routetest.NewAPI()
		w := routetest.New(t, routetest.Options{API: api, DB: db})
		exec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('o1', 'One', 'one'), ('o2', 'Two', 'two')`)
		exec(t, db, `INSERT INTO org_users (id, org_id, username, password_hash, role, server_user_id) VALUES ('ou-1', 'o1', 'e2e_operator', '', 'admin', 5), ('ou-2', 'o2', 'e2e_operator', '', 'user', 5)`)
		api.On("GET /api/org", 200, `{"organizations":[{"id":"o1","name":"One","settings":"{}"},{"id":"o2","name":"Two"}]}`)
		api.On("GET /api/org/o1", 200, `{"id":"o1","name":"One","settings":"{}"}`)
		api.On("GET /api/org/o2", 200, `{"id":"o2","name":"Two"}`)
		operator := w.As("operator")
		want(t, "the admin's list", operator.Do("GET", "/api/panel/org", ""), 200, `{"organizations":[{"id":"o1","name":"One"}]}`)
		want(t, "the admin's organization", operator.Do("GET", "/api/panel/org/o1", ""), 200, `{"id":"o1","name":"One"}`)
		want(t, "one it is a member of", operator.Do("GET", "/api/panel/org/o2", ""), 404, `{"error":"not found"}`)
		for _, path := range []string{"/users", "/devices", "/settings", "/address-book", "/invitations", "/peer-credentials"} {
			if got := operator.Do("GET", "/api/panel/org/o1"+path, ""); got.Status != 403 {
				t.Errorf("GET %s: %d %s", path, got.Status, got.Body)
			}
		}
		if got := operator.Do("PUT", "/api/panel/org/o1", `{"name":"X"}`); got.Status != 403 {
			t.Errorf("rename: %d %s", got.Status, got.Body)
		}
		exec(t, db, `UPDATE org_users SET role = 'user' WHERE id = 'ou-1'`)
		if got := operator.Do("GET", "/api/panel/org", ""); got.Status != 403 {
			t.Errorf("list as a plain member: %d %s", got.Status, got.Body)
		}
	})
}

// Making a member an organization's admin needs org.manage_users and an
// organization of the caller's: without the permission 403, in another
// organization 404, and nothing reaches the API server (#983).
func TestMemberRoleKeepsToTheAccountsOrganizations(t *testing.T) {
	put := func(w *routetest.World, org string) routetest.Answer {
		return w.As("operator").Do("PUT", "/api/panel/org/"+org+"/members/7/role", `{"role":"admin"}`)
	}
	api := routetest.NewAPI()
	w := routetest.New(t, routetest.Options{API: api})
	memberOf(t, w.DB, "o1")
	if got := put(w, "o1"); got.Status != 403 {
		t.Errorf("without org.manage_users: %d %s", got.Status, got.Body)
	}
	calls(t, "without org.manage_users", api)

	// org.manage_devices is the section's write level, as for every change here
	rolegrant.Grant(t, "operator", "user.view", "org.manage_devices")
	api = routetest.NewAPI()
	w = routetest.New(t, routetest.Options{API: api, Roles: routetest.Overrides{"operator": {"org.manage_users": true}}})
	memberOf(t, w.DB, "o1")
	api.On("PUT /api/org/o1/members/7/role", 200, `{"username":"bob","role":"admin","changed":true}`)
	api.On("GET /api/org/o1", 200, `{"id":"o1","name":"One"}`)
	if got := put(w, "o1"); got.Status != 200 {
		t.Errorf("in its own organization: %d %s", got.Status, got.Body)
	}
	api.Calls()
	want(t, "in another organization", put(w, "o2"), 404, `{"error":"not found"}`)
	calls(t, "in another organization", api)
}

// memberOf makes the operator (account 5) a member of org, as the
// single-organization routes need (#529): org_users where the database
// lacks it, and the organization where the table is there.
func memberOf(t *testing.T, db *store.DB, org string) {
	t.Helper()
	ctx := context.Background()
	exec(t, db, `CREATE TABLE IF NOT EXISTS org_users (id TEXT PRIMARY KEY, org_id TEXT NOT NULL, username TEXT NOT NULL,
		password_hash TEXT NOT NULL DEFAULT '', role TEXT DEFAULT 'user', server_user_id INTEGER DEFAULT 0)`)
	if db.Shape().Table("organizations").Has("id") {
		exec(t, db, `INSERT INTO organizations (id, name, slug) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, org, org, org)
	}
	if _, err := db.Exec(ctx, `INSERT INTO org_users (id, org_id, username, password_hash, role, server_user_id) VALUES (?, ?, 'e2e_operator', '', 'user', 5)`, "member-"+org, org); err != nil {
		t.Fatalf("membership in %s: %v", org, err)
	}
}

// The routes of one organization reach only what the list shows: an
// operator gets 404 for an organization it is not a member of, and
// nothing reaches the API server; the server-level roles reach every
// organization (#529).
func TestOrganizationRoutesKeepToTheAccountsOrganizations(t *testing.T) {
	// The operator here stands for an account that reads organizations and manages their devices, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "user.view", "org.manage_devices")
	api := routetest.NewAPI()
	w := routetest.New(t, routetest.Options{API: api, Roles: routetest.Overrides{"operator": {"org.manage_users": true, "org.edit": true}}})
	memberOf(t, w.DB, "o1")
	operator := w.As("operator")
	api.On("GET /api/org/o1", 200, `{"id":"o1"}`)
	api.On("GET /api/org/o2", 200, `{"id":"o2"}`)
	api.On("GET /api/org/o2/settings", 200, `{"timezone":"UTC"}`)
	want(t, "the operator's own", operator.Do("GET", "/api/panel/org/o1", ""), 200, `{"id":"o1"}`)
	api.Calls()
	notFound := `{"error":"not found"}`
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/panel/org/o2", ""},
		{"GET", "/api/panel/org/o2/settings", ""},
		{"GET", "/api/panel/org/o2/users", ""},
		{"GET", "/api/panel/org/o2/address-book", ""},
		{"GET", "/api/panel/org/o2/invitations", ""},
		{"PUT", "/api/panel/org/o2/settings", `{"key":"timezone","value":"UTC"}`},
		{"POST", "/api/panel/org/o2/invite", `{"email":"x@example.test"}`},
		{"DELETE", "/api/panel/org/o2/members/7", ""},
	} {
		want(t, c.method+" "+c.path+" as a non-member", operator.Do(c.method, c.path, c.body), 404, notFound)
	}
	calls(t, "non-member calls", api)
	for _, role := range []string{"admin", "super_admin", "server_admin", "global_admin"} {
		if got := w.As(role).Do("GET", "/api/panel/org/o2", ""); got.Status != 200 {
			t.Errorf("%s reads o2: %d %s", role, got.Status, got.Body)
		}
	}
}
