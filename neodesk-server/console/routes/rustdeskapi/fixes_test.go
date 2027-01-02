package rustdeskapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/addressbooks"
	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// clientToken stores a live access token of a test account and returns
// the Authorization header that carries it.
func clientToken(t *testing.T, w *routetest.World, role string) []string {
	t.Helper()
	seed := sha256.Sum256([]byte("token of " + role))
	token := string(hexOf(seed[:]))
	sum := sha256.Sum256([]byte(token))
	revoked := any(0)
	if w.DB.IsPostgres() {
		revoked = false
	}
	if _, err := w.DB.Exec(context.Background(), `INSERT INTO access_tokens (token, token_hash, user_id, client_id, client_uuid, expires_at, revoked)
		VALUES (?, ?, ?, 'c', 'u', '2999-01-01 00:00:00', ?)`, token, string(hexOf(sum[:])), routetest.RoleIDs[role], revoked); err != nil {
		t.Fatal(err)
	}
	return []string{"Authorization", "Bearer " + token}
}

func mustExec(t *testing.T, db *store.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// The four audit reads ask the token's account for audit.view, with the
// overrides of its role: guest_issuer has no audit.view, viewer has it
// until an override takes it away (BUGS RV4).
func TestAuditReadsAskForAuditView(t *testing.T) {
	paths := []string{"/api/audit", "/api/audit/conn", "/api/audit/file", "/api/audit/alarm"}
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		guest, viewer := clientToken(t, w, "guest_issuer"), clientToken(t, w, "viewer")
		for _, path := range paths {
			if got := w.SignedOut().Do("GET", path, "", guest...); got.Status != 403 || got.Body != `{"error":"Permission denied: audit.view"}` {
				t.Errorf("guest_issuer %s: %d %s", path, got.Status, got.Body)
			}
			if got := w.SignedOut().Do("GET", path, "", viewer...); got.Status != 200 {
				t.Errorf("viewer %s: %d %s", path, got.Status, got.Body)
			}
		}
	})
	w := routetest.New(t, routetest.Options{Roles: routetest.Overrides{"viewer": {"audit.view": false}}})
	viewer := clientToken(t, w, "viewer")
	for _, path := range paths {
		if got := w.SignedOut().Do("GET", path, "", viewer...); got.Status != 403 {
			t.Errorf("viewer without audit.view %s: %d %s", path, got.Status, got.Body)
		}
	}
}

// The user groups are listed to a token whose account has user.view, with
// the overrides of its role; any other account gets the empty list, as a
// pro account does (L52).
func TestUserGroupsAskForUserView(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		mustExec(t, db, `INSERT INTO user_groups (guid, name, note, team_id) VALUES ('ug-support', 'Support', '', '')`)
		// The technician gets the empty list too: its role has no
		// user.view since it got the support pages only
		for _, role := range []string{"viewer", "guest_issuer", "pro", "operator"} {
			if got := w.SignedOut().Do("GET", "/api/user-groups", "", clientToken(t, w, role)...); got.Status != 200 || got.Body != `{"data":[],"total":0}` {
				t.Errorf("%s: %d %s, want the empty list", role, got.Status, got.Body)
			}
		}
		if got := w.SignedOut().Do("GET", "/api/user-groups", "", clientToken(t, w, "global_admin")...); got.Status != 200 || !strings.Contains(got.Body, `"name":"Support"`) {
			t.Errorf("global_admin: %d %s, want the groups", got.Status, got.Body)
		}
	})
	w := routetest.New(t, routetest.Options{Roles: routetest.Overrides{"viewer": {"user.view": true}}})
	if got := w.SignedOut().Do("GET", "/api/user-groups", "", clientToken(t, w, "viewer")...); got.Status != 200 || got.Body == `{"data":[],"total":0}` {
		t.Errorf("viewer with user.view: %d %s, want the groups", got.Status, got.Body)
	}
}

// scopedWorld is a console whose devices nobody was given are hidden, with
// the devices D1 and D2 in folder 1 and in the device group dg-both, and
// the operator granted D1 alone; D3 is a removed device. The
// signal server set up the database, so it has its table peers.
func scopedWorld(t *testing.T, db *store.DB) *routetest.World {
	t.Helper()
	return scopedWorldIn(t, db, "restricted", routetest.NewAPI())
}

// scopedWorldIn is scopedWorld with the device scope option in the mode
// and api as its API server.
func scopedWorldIn(t *testing.T, db *store.DB, mode string, api *routetest.API) *routetest.World {
	t.Helper()
	db = storetest.Prepare(t, db, storetest.GoServerFirst)
	api.On("GET /api/peers", http.StatusOK, `{"peers":[{"id":"D1"},{"id":"D2"}]}`).
		On("GET /api/remote-targets?org_id=&include_disabled=true", http.StatusOK, `{"targets":[]}`).
		On("GET /api/peers?include_deleted=true", http.StatusOK, `{"peers":[{"id":"D1"},{"id":"D2"},{"id":"D3","soft_deleted":true}]}`)
	w := routetest.New(t, routetest.Options{DB: db, API: api, Config: func(cfg *config.Config) { cfg.DeviceScopeDefault = mode }})
	mustExec(t, db, `INSERT INTO peer (id, uuid, info) VALUES ('D1', 'u-1', '{}'), ('D2', 'u-2', '{}')`)
	mustExec(t, db, `INSERT INTO peers (id, uuid) VALUES ('D1', 'u-1'), ('D2', 'u-2')`)
	mustExec(t, db, `INSERT INTO folders (id, name) VALUES (1, 'Lab')`)
	mustExec(t, db, `INSERT INTO device_folder_assignments (device_id, folder_id) VALUES ('D1', 1), ('D2', 1)`)
	mustExec(t, db, `INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('dg-both', 'Both', '', '', 'manual', '')`)
	mustExec(t, db, `INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'D1' FROM device_groups WHERE guid = 'dg-both'`)
	mustExec(t, db, `INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'D2' FROM device_groups WHERE guid = 'dg-both'`)
	mustExec(t, db, `INSERT INTO user_peer_grants (user_id, peer_id) VALUES (?, 'D1')`, routetest.RoleIDs["operator"])
	return w
}

// TestTheDeviceListFollowsTheServer: a device the server knows under a new
// id is listed under that one, without another list having been read first.
func TestTheDeviceListFollowsTheServer(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := scopedWorld(t, db)
		mustExec(t, db, `UPDATE peers SET id = 'D1-NEW' WHERE id = 'D1'`)
		mustExec(t, db, `INSERT INTO id_change_history (old_id, new_id) VALUES ('D1', 'D1-NEW')`)
		got := w.SignedOut().Do("GET", "/api/devices", "", clientToken(t, w, "super_admin")...)
		if have := strings.Join(ids(t, got.Body, "data"), " "); have != "D1-NEW D2" {
			t.Errorf("the devices are %q: %d %s", have, got.Status, got.Body)
		}
	})
}

// ids lists the "id" members of a JSON list at a path of members.
func ids(t *testing.T, body string, path ...string) []string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	for _, name := range path {
		m, _ := v.(map[string]any)
		v = m[name]
	}
	var out []string
	list, _ := v.([]any)
	for _, item := range list {
		m, _ := item.(map[string]any)
		id, _ := m["id"].(string)
		out = append(out, id)
	}
	return out
}

// /api/devices lists the devices of the account's scope, none to a pro
// account; the folders and device groups of /api/group list their devices
// of the scope (BUGS RV4).
func TestDeviceListsFollowTheScope(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		w := scopedWorld(t, db)
		admin, operator, pro := clientToken(t, w, "admin"), clientToken(t, w, "operator"), clientToken(t, w, "pro")

		for _, c := range []struct {
			name string
			auth []string
			want string
		}{{"admin", admin, "D1,D2"}, {"operator", operator, "D1"}, {"pro", pro, ""}} {
			got := w.SignedOut().Do("GET", "/api/devices", "", c.auth...)
			if found := strings.Join(ids(t, got.Body, "data"), ","); got.Status != 200 || found != c.want {
				t.Errorf("%s /api/devices: %d %s, want the devices %q", c.name, got.Status, got.Body, c.want)
			}
		}

		for _, c := range []struct {
			name string
			auth []string
			want string
		}{{"admin", admin, "D1,D2"}, {"operator", operator, "D1"}} {
			got := w.SignedOut().Do("GET", "/api/group", "", c.auth...)
			var answer struct {
				Data []struct {
					GUID string `json:"guid"`
					Team struct {
						Peers []struct {
							ID string `json:"id"`
						} `json:"peers"`
					} `json:"team"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(got.Body), &answer); err != nil {
				t.Fatalf("%s /api/group: %v %s", c.name, err, got.Body)
			}
			found := map[string]string{"folder_1": "missing", "dg-both": "missing"}
			for _, g := range answer.Data {
				if _, wanted := found[g.GUID]; wanted {
					var peers []string
					for _, p := range g.Team.Peers {
						peers = append(peers, p.ID)
					}
					found[g.GUID] = strings.Join(peers, ",")
				}
			}
			for guid, peers := range found {
				if peers != c.want {
					t.Errorf("%s /api/group %s: %q, want %q (%s)", c.name, guid, peers, c.want, got.Body)
				}
			}
		}
	})
}

// While the account's scope can't be read, or what the access lists of the
// folders say, a limited account gets no device, no folder and no address
// book of the server, and the stored book stays as it is.
func TestDeviceListsWithoutAReadableScope(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		w := scopedWorld(t, db)
		mustExec(t, db, `INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('folder_1', 'Lab', '', '', 'manual', '')`)
		admin, operator := clientToken(t, w, "admin"), clientToken(t, w, "operator")
		book := `{"data":"{\"peers\":[{\"id\":\"D2\"}]}"}`
		if got := w.SignedOut().Do("POST", "/api/ab", book, operator...); got.Status != 200 {
			t.Fatalf("save the book: %d %s", got.Status, got.Body)
		}
		mustExec(t, db, `ALTER TABLE user_peer_grants RENAME TO grants_away`)
		mustExec(t, db, `ALTER TABLE device_group_user_access RENAME TO access_away`)
		for path, status := range map[string]int{"/api/peers": 200, "/api/devices": 200, "/api/ab": 500, "/api/ab/personal": 500, "/api/ab/tags": 500} {
			got := w.SignedOut().Do("GET", path, "", operator...)
			if got.Status != status || strings.Contains(got.Body, "D2") || strings.Contains(got.Body, "D1") {
				t.Errorf("operator %s: %d %s, want %d without a device", path, got.Status, got.Body, status)
			}
		}
		if got := w.SignedOut().Do("GET", "/api/group", "", operator...); strings.Contains(got.Body, "Lab") {
			t.Errorf("operator /api/group: %d %s, want no folder", got.Status, got.Body)
		}
		if got := w.SignedOut().Do("GET", "/api/peers", "", admin...); !strings.Contains(got.Body, "D2") {
			t.Errorf("admin /api/peers: %d %s, want every device", got.Status, got.Body)
		}
	})
}

// The stored default decides, not the server's option, also while the
// setting can't be read.
func TestDeviceListsWithoutAReadableDefault(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		w := scopedWorldIn(t, db, "open", routetest.NewAPI())
		mustExec(t, db, `DELETE FROM user_peer_grants`)
		mustExec(t, db, `INSERT INTO settings (key, value) VALUES ('device_scope_default', 'restricted')`)
		operator := clientToken(t, w, "operator")
		mustExec(t, db, `ALTER TABLE settings RENAME TO settings_away`)
		w.Server.Deps().Access.InvalidateDeviceScopeDefault()
		for _, path := range []string{"/api/peers", "/api/devices", "/api/ab"} {
			if got := w.SignedOut().Do("GET", path, "", operator...); strings.Contains(got.Body, "D1") || strings.Contains(got.Body, "D2") {
				t.Errorf("operator %s: %d %s, want no device", path, got.Status, got.Body)
			}
		}
	})
}

// The address book leaves out the entry of a removed device outside the
// account's scope, like those of the others, and keeps an id the server
// never knew.
func TestAddressBookLeavesOutRemovedDevicesOutsideTheScope(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		w := scopedWorld(t, db)
		operator := clientToken(t, w, "operator")
		book := `{"peers":[{"id":"D1"},{"id":"D2"},{"id":"D3"},{"id":"TYPED"}],"tags":[]}`
		mustExec(t, w.DB, `INSERT INTO address_books (username, ab_type, data) VALUES ('e2e_operator', 'legacy', ?)`, book)

		got := w.SignedOut().Do("GET", "/api/ab", "", operator...)
		var answer struct {
			Data string `json:"data"`
		}
		if err := json.Unmarshal([]byte(got.Body), &answer); err != nil {
			t.Fatalf("/api/ab: %v %s", err, got.Body)
		}
		if found := strings.Join(ids(t, answer.Data, "peers"), ","); found != "D1,TYPED" {
			t.Errorf("/api/ab: %s, want D1 and TYPED", found)
		}
	})
}

// The tags of an address book go to the devices of the account's scope only,
// and not to one that would leave a tag group closed to the account.
func TestAddressBookTagsFollowTheScope(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		api := routetest.NewAPI().On("GET /api/peers", http.StatusOK, `{"peers":[{"id":"DEV001","tags":["a"]},{"id":"DEV002","tags":["boss"]},{"id":"DEV003","tags":["boss"]}]}`)
		for _, id := range []string{"DEV001", "DEV002", "DEV003", "DEV009"} {
			api.On("PUT /api/peers/"+id+"/tags", http.StatusOK, `{"status":"updated"}`)
		}
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		mustExec(t, db, `INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-boss', 'Boss', '', '', 'tag', 'boss')`)
		mustExec(t, db, `INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 1 FROM device_groups WHERE guid = 'g-boss'`)
		mustExec(t, db, `INSERT INTO user_peer_grants (user_id, peer_id) VALUES (?, 'DEV003')`, routetest.RoleIDs["operator"])
		for _, c := range []struct{ role, want string }{
			{"operator", "DEV001"},
			{"admin", "DEV001,DEV002,DEV003,DEV009"},
		} {
			token := clientToken(t, w, c.role)
			api.Calls()
			body := `{"data":"{\"peers\":[{\"id\":\"DEV001\",\"tags\":[\"x\"]},{\"id\":\"DEV002\",\"tags\":[\"x\"]},{\"id\":\"DEV003\",\"tags\":[\"x\"]},{\"id\":\"DEV009\",\"tags\":[\"x\"]}]}"}`
			if got := w.SignedOut().Do("POST", "/api/ab", body, token...); got.Status != http.StatusOK {
				t.Fatalf("save as %s: %d %s", c.role, got.Status, got.Body)
			}
			var tagged []string
			for _, call := range api.Calls() {
				if id, ok := strings.CutPrefix(call, "PUT /api/peers/"); ok {
					id, _, _ = strings.Cut(id, "/")
					tagged = append(tagged, id)
				}
			}
			if got := strings.Join(tagged, ","); got != c.want {
				t.Errorf("devices tagged by the %s's book: %s, want %s", c.role, got, c.want)
			}
		}
	})
}

// Saving an address book, whole or entry by entry, passes the tags on for
// the devices the account may see and change, and stores every entry as it
// was sent. While the scope can't be read, no device gets them.
func TestAddressBookTagsKeepToTheAccountsDevices(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI()
		for _, id := range []string{"D1", "D2"} {
			api.On("PUT /api/peers/"+id+"/tags", http.StatusOK, `{"success":true}`)
		}
		w := scopedWorldIn(t, db, "restricted", api)
		operator := clientToken(t, w, "operator")
		own := addressbooks.PersonalGUID("e2e_operator")
		written := func() string {
			var out []string
			for _, call := range api.Calls() {
				if strings.HasPrefix(call, "PUT ") {
					out = append(out, call)
				}
			}
			return strings.Join(out, "\n")
		}
		save := func(name, method, path, body string) {
			t.Helper()
			if got := w.SignedOut().Do(method, path, body, append([]string{"Content-Type", "application/json"}, operator...)...); got.Status != 200 {
				t.Fatalf("%s: %d %s, want 200", name, got.Status, got.Body)
			}
		}
		book := `{"data":"{\"tags\":[\"lab\"],\"peers\":[{\"id\":\"D2\",\"tags\":[\"lab\"]},{\"id\":\"D1\",\"tags\":[\"lab\"]}]}"}`
		steps := []struct{ name, method, path, body string }{
			{"whole book", "POST", "/api/ab", book},
			{"personal book", "POST", "/api/ab/personal", book},
			{"changed entry", "PUT", "/api/ab/peer/update/" + own, `{"id":"D2","tags":[]}`},
			{"renamed tag", "PUT", "/api/ab/tag/rename/" + own, `{"old":"lab","new":"office"}`},
		}
		for _, step := range steps {
			api.Calls()
			save(step.name, step.method, step.path, step.body)
			if got := written(); !strings.Contains(got, "/D1/tags") || strings.Contains(got, "/D2/tags") {
				t.Errorf("%s: %q, want the tags of D1 alone", step.name, got)
			}
		}
		var stored string
		if err := w.DB.QueryRow(context.Background(), `SELECT data FROM address_books WHERE username = 'e2e_operator' AND ab_type = 'personal'`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if found := strings.Join(ids(t, stored, "peers"), ","); found != "D2,D1" {
			t.Errorf("the stored book: %s, want both entries", stored)
		}

		mustExec(t, w.DB, `ALTER TABLE user_peer_grants RENAME TO grants_away`)
		api.Calls()
		save("without a readable scope", "POST", "/api/ab", book)
		if got := written(); got != "" {
			t.Errorf("without a readable scope: %q, want no tags written", got)
		}
	})
}

// The tags go to the devices when the account's role, with its overrides, may
// change devices.
func TestAddressBookTagsAskForDeviceEdit(t *testing.T) {
	for _, c := range []struct {
		name  string
		roles routetest.Overrides
		want  bool
	}{{"operator", nil, true}, {"operator without device.edit", routetest.Overrides{"operator": {"device.edit": false}}, false}} {
		api := routetest.NewAPI().On("GET /api/peers", http.StatusOK, `{"peers":[{"id":"D1"}]}`).
			On("PUT /api/peers/D1/tags", http.StatusOK, `{"success":true}`)
		w := routetest.New(t, routetest.Options{API: api, Roles: c.roles})
		got := w.SignedOut().Do("POST", "/api/ab", `{"data":"{\"peers\":[{\"id\":\"D1\",\"tags\":[\"lab\"]}]}"}`, clientToken(t, w, "operator")...)
		if written := strings.Contains(strings.Join(api.Calls(), "\n"), "PUT /api/peers/D1/tags"); got.Status != 200 || written != c.want {
			t.Errorf("%s: %d, tags written %v, want 200 and %v", c.name, got.Status, written, c.want)
		}
	}
}

// The device list goes by device.view with the role's overrides: with it an
// account gets the devices of its scope, without it those of its address
// books.
func TestDeviceListAsksForDeviceView(t *testing.T) {
	for _, c := range []struct {
		name  string
		roles routetest.Overrides
		want  string
	}{
		{"operator", nil, "D1 D2"},
		{"operator without device.view", routetest.Overrides{"operator": {"device.view": false}}, "D2"},
	} {
		api := routetest.NewAPI()
		api.Fallback = func(call routetest.Call) routetest.Reply {
			if strings.HasPrefix(call.Target, "/api/peers") {
				return routetest.Reply{Status: http.StatusOK, Body: `[{"id":"D1"},{"id":"D2"}]`}
			}
			return routetest.Reply{Status: http.StatusOK, Body: `{"success":true}`}
		}
		w := routetest.New(t, routetest.Options{API: api, Roles: c.roles})
		token := clientToken(t, w, "operator")
		if got := w.SignedOut().Do("POST", "/api/ab", `{"data":"{\"peers\":[{\"id\":\"D2\"}]}"}`, token...); got.Status != 200 {
			t.Fatalf("%s: save the address book: %d %s", c.name, got.Status, got.Body)
		}
		got := w.SignedOut().Do("GET", "/api/peers?current=1&pageSize=100", "", token...)
		var list struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(got.Body), &list); err != nil || got.Status != 200 {
			t.Fatalf("%s: %d %s", c.name, got.Status, got.Body)
		}
		var ids []string
		for _, d := range list.Data {
			ids = append(ids, d.ID)
		}
		if have := strings.Join(ids, " "); have != c.want {
			t.Errorf("%s: %s, want %s", c.name, have, c.want)
		}
	}
}

// The strategies are read with device.view, so never by a pro account,
// and a strategy's devices are those of the account's scope (BUGS RV4).
func TestStrategiesFollowTheScopeAndTheProRule(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		w := scopedWorld(t, db)
		admin, operator, pro := clientToken(t, w, "admin"), clientToken(t, w, "operator"), clientToken(t, w, "pro")
		created := w.SignedOut().Do("POST", "/api/strategies", `{"name":"contract"}`, admin...)
		var strategy struct {
			GUID string `json:"guid"`
		}
		if err := json.Unmarshal([]byte(created.Body), &strategy); err != nil || strategy.GUID == "" {
			t.Fatalf("create: %d %s", created.Status, created.Body)
		}
		if got := w.SignedOut().Do("POST", "/api/strategies/assign", `{"strategy":"`+strategy.GUID+`","peers":["D1","D2"]}`, admin...); got.Status != 200 {
			t.Fatalf("assign: %d %s", got.Status, got.Body)
		}
		if got := w.SignedOut().Do("POST", "/api/strategies/assign", `{"strategy":"","users":["e2e_operator"]}`, admin...); got.Status != 200 {
			t.Fatalf("unassign: %d %s", got.Status, got.Body)
		}
		if got := w.SignedOut().Do("POST", "/api/devices/u-2/assign", `{"type":"strategy_name","value":""}`, admin...); got.Status != 200 {
			t.Fatalf("take the strategy off D2: %d %s", got.Status, got.Body)
		}
		if got := w.SignedOut().Do("POST", "/api/devices/D2/assign", `{"type":"strategy_name","value":"contract"}`, admin...); got.Status != 200 {
			t.Fatalf("give D2 the strategy again: %d %s", got.Status, got.Body)
		}
		var entries int
		if err := w.DB.QueryRow(context.Background(), `SELECT COUNT(*) FROM audit_log l LEFT JOIN audit_refs r ON r.seq = l.chain_seq
			WHERE l.action = 'strategy_unassigned' AND l.user_id = 1 AND (l.details = 'Removed the strategy from account e2e_operator'
				OR l.details = 'Removed the strategy from device D2' AND r.device_id = 'D2')`).Scan(&entries); err != nil || entries != 2 {
			t.Errorf("audit entries of the two removals: %d, %v", entries, err)
		}

		peers := func(auth []string) (int, []string, float64) {
			got := w.SignedOut().Do("GET", "/api/strategies/"+strategy.GUID, "", auth...)
			var detail struct {
				Peers     []string `json:"peers"`
				PeerCount float64  `json:"peer_count"`
			}
			_ = json.Unmarshal([]byte(got.Body), &detail)
			return got.Status, detail.Peers, detail.PeerCount
		}
		status, all, count := peers(admin)
		if status != 200 || len(all) != 2 || count != 2 {
			t.Fatalf("admin's strategy: %d %v %v", status, all, count)
		}
		var d1 string
		if err := w.DB.QueryRow(context.Background(), `SELECT guid FROM peers WHERE id = 'D1'`).Scan(&d1); err != nil {
			t.Fatal(err)
		}
		if status, mine, count := peers(operator); status != 200 || len(mine) != 1 || mine[0] != d1 || count != 1 {
			t.Errorf("operator's strategy: %d %v %v, want only %s", status, mine, count, d1)
		}

		if got := w.SignedOut().Do("GET", "/api/strategies", "", pro...); got.Status != 200 || got.Body != `{"data":[],"total":0}` {
			t.Errorf("pro list: %d %s", got.Status, got.Body)
		}
		if got := w.SignedOut().Do("GET", "/api/strategies/"+strategy.GUID, "", pro...); got.Status != 404 {
			t.Errorf("pro strategy: %d %s", got.Status, got.Body)
		}
		if got := w.SignedOut().Do("GET", "/api/strategies", "", operator...); got.Status != 200 || !strings.Contains(got.Body, strategy.GUID) {
			t.Errorf("operator list: %d %s", got.Status, got.Body)
		}
	})
}

// What a client reports without a credential is bounded: an alarm's
// details longer than 4,096 UTF-16 units are stored as {}, and so are the
// system information's platform_additions, as its features are; and the heartbeats of one device store at
// most six rows of load figures a minute while each still marks the
// device online (BUGS RV3).
func TestClientReportsAreBounded(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		long := strings.Repeat("y", 5000)
		// The devices with the uuid they registered with (BUGS RV2, RV7)
		mustExec(t, db, `INSERT INTO peers (id, uuid) VALUES ('big-object', 'u-1'), ('big-list', 'u-1'), ('small-object', 'u-1'), ('900300001', 'u-1')`)
		for _, body := range []string{
			`{"alarm_type":1,"host_id":"big-object","uuid":"u-1","details":{"k":"` + long + `"}}`,
			`{"alarm_type":1,"host_id":"big-list","uuid":"u-1","details":["` + long + `"]}`,
			`{"alarm_type":1,"host_id":"small-object","uuid":"u-1","details":{"k":"v"}}`,
		} {
			if got := w.SignedOut().Do("POST", "/api/audit/alarm", body); got.Status != 200 {
				t.Fatalf("alarm: %d %s", got.Status, got.Body)
			}
		}
		for host, want := range map[string]string{"big-object": "{}", "big-list": "{}", "small-object": `{"k":"v"}`} {
			var details string
			if err := db.QueryRow(ctx, `SELECT CAST(details AS TEXT) FROM audit_alarms WHERE host_id = ?`, host).Scan(&details); err != nil || strings.ReplaceAll(details, " ", "") != want {
				t.Errorf("%s: details of %d characters (%v), want %d", host, len(details), err, len(want))
			}
		}

		mustExec(t, db, `INSERT INTO peer (id, uuid, info) VALUES ('900300001', 'u-1', '{}')`)
		sysinfo := `{"id":"900300001","uuid":"u-1","hostname":"h","platform_additions":{"k":"` + long + `"}}`
		if got := w.SignedOut().Do("POST", "/api/sysinfo", sysinfo); got.Status != 200 || got.Body != "SYSINFO_UPDATED" {
			t.Fatalf("sysinfo: %d %s", got.Status, got.Body)
		}
		var additions string
		if err := db.QueryRow(ctx, `SELECT CAST(platform_additions AS TEXT) FROM peer_sysinfo WHERE peer_id = '900300001'`).Scan(&additions); err != nil || additions != "{}" {
			t.Errorf("platform_additions of %d characters (%v), want {}", len(additions), err)
		}

		for i := 0; i < 8; i++ {
			if got := w.SignedOut().Do("POST", "/api/heartbeat", `{"id":"900300001","uuid":"u-1","cpu":10}`); got.Status != 200 {
				t.Fatalf("heartbeat %d: %d %s", i, got.Status, got.Body)
			}
		}
		var rows int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM peer_metrics WHERE peer_id = '900300001'`).Scan(&rows); err != nil || rows != 6 {
			t.Errorf("%d rows of load figures after eight heartbeats (%v), want 6", rows, err)
		}
	})
}

// TestSysinfoReportOfSealedSignin: system information whose
// platform_additions name "nd_signin": 1 marks the device as one whose
// NeoDesk opens sealed sign-ins (the server then hands out no readable
// saved sign-in for it); another value, or an upload with another uuid,
// marks nothing (L469).
func TestSysinfoReportOfSealedSignin(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		mustExec(t, db, `INSERT INTO peers (id, uuid) VALUES ('900300011', 'u-1'), ('900300012', 'u-1'), ('900300013', 'u-1')`)
		mustExec(t, db, `INSERT INTO peer (id, uuid, info) VALUES ('900300011', 'u-1', '{}'), ('900300012', 'u-1', '{}'), ('900300013', 'u-1', '{}')`)
		for _, body := range []string{
			`{"id":"900300011","uuid":"u-1","hostname":"h","platform_additions":{"nd_signin":1}}`,
			`{"id":"900300011","uuid":"u-1","hostname":"h","platform_additions":{"nd_signin":1}}`,
			`{"id":"900300012","uuid":"u-1","hostname":"h","platform_additions":{"nd_signin":"1"}}`,
			`{"id":"900300012","uuid":"u-1","hostname":"h","platform_additions":{"nd_signin":true}}`,
			`{"id":"900300013","uuid":"u-2","hostname":"h","platform_additions":{"nd_signin":1}}`,
		} {
			w.SignedOut().Do("POST", "/api/sysinfo", body)
		}
		for id, want := range map[string]int{"900300011": 1, "900300012": 0, "900300013": 0} {
			var n int
			if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM device_sealed_signin WHERE device_id = ?`, id).Scan(&n); err != nil || n != want {
				t.Errorf("%s: %d marks (%v), want %d", id, n, err, want)
			}
		}
	})
}

// The sign-in tells whether a device is banned only after the password:
// a wrong password with a banned device's id is the plain refusal, counts
// as a failed attempt and writes no entry about the device; the right
// password is refused for the banned device (BUGS RV9).
func TestSignInChecksTheBanAfterThePassword(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000", "LOGIN_RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		hash, err := w.Server.Deps().Authn.HashPassword(ctx, "Rv9-Test-1!x")
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `UPDATE users SET password_hash = ? WHERE id = 6`, hash)
		mustExec(t, db, `INSERT INTO peer (id, uuid, info, is_banned) VALUES ('900400001', 'u', '{}', `+db.Pick("1", "TRUE")+`)`)

		got := w.SignedOut().Do("POST", "/api/login", `{"username":"e2e_viewer","password":"wrong","id":"900400001"}`)
		if got.Status != 401 || got.Body != `{"error":"Invalid credentials"}` {
			t.Errorf("a wrong password: %d %s", got.Status, got.Body)
		}
		for _, row := range w.AuditRows() {
			if strings.HasPrefix(row, "api_login_banned_device|") {
				t.Errorf("audit entry before the password was checked: %s", row)
			}
		}
		var failed int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM login_attempts WHERE username = 'e2e_viewer' AND success = `+db.Pick("0", "FALSE")).Scan(&failed); err != nil || failed != 1 {
			t.Errorf("%d failed attempts (%v), want 1", failed, err)
		}

		got = w.SignedOut().Do("POST", "/api/login", `{"username":"e2e_viewer","password":"Rv9-Test-1!x","id":"900400001"}`)
		if got.Status != 403 || got.Body != `{"error":"Device is banned"}` {
			t.Errorf("the right password: %d %s", got.Status, got.Body)
		}
	})
}

// The id of a sign-in is stored as the token's client id only when it has
// the form of a device id: 3 to 64 letters, digits, "_" and "-". Any other
// text, also a longer one, counts as missing (BUGS RV1).
func TestSignInTakesOnlyADeviceIDAsClientID(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000", "LOGIN_RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		hash, err := w.Server.Deps().Authn.HashPassword(ctx, "Rv1-Test-1!x")
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `UPDATE users SET password_hash = ? WHERE id = 6`, hash)
		for id, want := range map[string]string{
			"900100001":             "900100001",
			"dev_1-a":               "dev_1-a",
			strings.Repeat("9", 64): strings.Repeat("9", 64),
			strings.Repeat("9", 65): "",
			"ab":                    "",
			"a b":                   "",
			"a.b":                   "",
			"<script>":              "",
		} {
			body, _ := json.Marshal(map[string]string{"username": "e2e_viewer", "password": "Rv1-Test-1!x", "id": id, "uuid": "u-" + id})
			got := w.SignedOut().Do("POST", "/api/login", string(body))
			if got.Status != 200 {
				t.Fatalf("sign-in with id %q: %d %s", id, got.Status, got.Body)
			}
			var stored string
			if err := db.QueryRow(ctx, `SELECT client_id FROM access_tokens WHERE user_id = 6 ORDER BY id DESC LIMIT 1`).Scan(&stored); err != nil || stored != want {
				t.Errorf("sign-in with id %q stored client id %q (%v), want %q", id, stored, err, want)
			}
		}
	})
}

// A client's sign-in gives an account's token, whatever id the client
// names: it signs the client in, and the device routes refuse it for the
// device it names. A token the console issued for the device passes them
// and signs no account in (BUGS RV1).
func TestASignInTokenProvesNoDevice(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		storetest.GoServerMigrate(t, db)
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000", "LOGIN_RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		authn := w.Server.Deps().Authn
		hash, err := authn.HashPassword(ctx, "Rv1-Test-2!x")
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `UPDATE users SET password_hash = ? WHERE id = 6`, hash)
		got := w.SignedOut().Do("POST", "/api/login", `{"username":"e2e_viewer","password":"Rv1-Test-2!x","id":"900100001","uuid":"u-rv1"}`)
		var signedIn struct {
			Token string `json:"access_token"`
		}
		if err := json.Unmarshal([]byte(got.Body), &signedIn); err != nil || got.Status != 200 || signedIn.Token == "" {
			t.Fatalf("sign-in: %d %s", got.Status, got.Body)
		}
		account := []string{"Authorization", "Bearer " + signedIn.Token}
		device, err := authn.IssueDeviceToken(ctx, "900100001", "test")
		if err != nil {
			t.Fatal(err)
		}
		bound := []string{"Authorization", "Bearer " + device}
		agent := w.SignedOut()

		if got := agent.Do("GET", "/api/currentUser", "", account...); got.Status != 200 {
			t.Errorf("current user with the sign-in's token: %d %s", got.Status, got.Body)
		}
		for _, target := range []string{"/api/nd/heartbeat", "/api/nd/remote-agent-token", "/api/nd/help-request"} {
			got := agent.Do("POST", target, `{"device_id":"900100001"}`, account...)
			if got.Status != 401 || got.Body != `{"error":"Invalid or unbound access token"}` {
				t.Errorf("%s with the sign-in's token: %d %s", target, got.Status, got.Body)
			}
		}

		if got := agent.Do("GET", "/api/currentUser", "", bound...); got.Status != 401 || got.Body != `{"error":"Invalid or expired token"}` {
			t.Errorf("current user with the device token: %d %s", got.Status, got.Body)
		}
		if got := agent.Do("POST", "/api/nd/heartbeat", `{"device_id":"900100001"}`, bound...); got.Status == 401 || got.Status == 403 {
			t.Errorf("heartbeat with the device token: %d %s", got.Status, got.Body)
		}
	})
}

// A write the database refuses is the general server error at every
// strategy route, without the database's text; a strategy that isn't there
// is a 404.
func TestStrategyWritesHideTheDatabasesText(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		admin := clientToken(t, w, "admin")
		mustExec(t, db, `INSERT INTO strategies (guid, name) VALUES ('s-1', 'One')`)
		if got := w.SignedOut().Do("PUT", "/api/strategies/s-2/status", `{"enabled":true}`, admin...); got.Status != 404 {
			t.Errorf("an unknown strategy: %d %s, want 404", got.Status, got.Body)
		}
		mustExec(t, db, `ALTER TABLE strategies RENAME TO strategies_away`)
		if got := w.SignedOut().Do("PUT", "/api/strategies/s-1/status", `{"enabled":true}`, admin...); got.Status != 500 || got.Body != `{"error":"Server error"}` {
			t.Errorf("a failed write: %d %s, want the general error", got.Status, got.Body)
		}
	})
}

// An address book that can't be stored is an error for the app, which
// then keeps its own entries. The stored book stays as it was.
func TestAnAddressBookThatCantBeStoredIsAnError(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		account := clientToken(t, w, "operator")
		save := func(path, id string) routetest.Answer {
			return w.SignedOut().Do("POST", path, `{"data":"{\"tags\":[],\"peers\":[{\"id\":\"`+id+`\"}]}"}`, account...)
		}
		for _, path := range []string{"/api/ab", "/api/ab/personal"} {
			if got := save(path, "900100001"); got.Status != http.StatusOK {
				t.Fatalf("%s: %d %s, want 200", path, got.Status, got.Body)
			}
			mustExec(t, db, `ALTER TABLE address_books RENAME TO address_books_away`)
			if got := save(path, "900100002"); got.Status != http.StatusInternalServerError || got.Body != `{"error":"Server error"}` {
				t.Errorf("%s with a failed write: %d %s, want the general error", path, got.Status, got.Body)
			}
			mustExec(t, db, `ALTER TABLE address_books_away RENAME TO address_books`)
			if got := w.SignedOut().Do("GET", path, "", account...); !strings.Contains(got.Body, "900100001") || strings.Contains(got.Body, "900100002") {
				t.Errorf("%s afterwards: %d %s, want the stored book", path, got.Status, got.Body)
			}
		}
	})
}
