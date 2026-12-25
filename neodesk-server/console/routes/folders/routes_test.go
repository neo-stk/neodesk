package folders_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// devices is what the made-up API server lists: A, B and C. Z is no
// device.
const devices = `{"peers":[{"id":"A","hostname":"a","online":true},{"id":"B","hostname":"b"},{"id":"C","hostname":"c","tags":"lab"}]}`

func newWorld(t *testing.T, db *store.DB) *routetest.World {
	t.Helper()
	api := routetest.NewAPI()
	api.Fallback = func(c routetest.Call) routetest.Reply {
		switch {
		case c.Target == "/api/peers":
			return routetest.Reply{Status: 200, Body: devices}
		case strings.HasPrefix(c.Target, "/api/peers/"):
			id := strings.TrimPrefix(c.Target, "/api/peers/")
			if strings.Contains("ABC", id) && len(id) == 1 {
				return routetest.Reply{Status: 200, Body: `{"id":"` + id + `","hostname":"` + strings.ToLower(id) + `"}`}
			}
		case strings.HasPrefix(c.Target, "/api/remote-targets"):
			return routetest.Reply{Status: 200, Body: `{"targets":[]}`}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	return routetest.New(t, routetest.Options{DB: db, API: api, Config: realLanguages})
}

// langDir holds the console's language files.
var langDir = filepath.Join("..", "..", "static", "files", "lang")

// realLanguages gives the console its own language files.
func realLanguages(cfg *config.Config) { cfg.LangDir = langDir }

func want(t *testing.T, what string, got routetest.Answer, status int, body string) {
	t.Helper()
	if got.Status != status || got.Body != body {
		t.Errorf("%s:\n got %d %s\nwant %d %s", what, got.Status, got.Body, status, body)
	}
}

// rows reads one text column per row.
func rows(t *testing.T, db *store.DB, query string) string {
	t.Helper()
	res, err := db.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer res.Close()
	var out []string
	for res.Next() {
		var s string
		if err := res.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

const (
	required    = `{"success":false,"error":"Folder name is required"}`
	tooLong     = `{"success":false,"error":"Folder name is too long (max 50 characters)"}`
	serverError = `{"success":false,"error":"Server error"}`
	noFolder    = `{"success":false,"error":"Folder not found"}`
	noDevice    = `{"success":false,"error":"Device not found"}`
	forbidden   = `{"success":false,"error":"You don't have access to this device."}`
	invalidID   = `{"success":false,"error":"Invalid folder id"}`
	ok          = `{"success":true}`
)

func TestFolderRoutes(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		admin, operator, viewer := w.As("admin"), w.As("operator"), w.As("viewer")

		// Who may
		if got := w.SignedOut().Do("GET", "/api/folders", ""); got.Status != http.StatusUnauthorized {
			t.Errorf("signed out: %d %s", got.Status, got.Body)
		}
		if got := viewer.Do("POST", "/api/folders", `{"name":"x"}`); got.Status != http.StatusForbidden {
			t.Errorf("a viewer creates: %d %s", got.Status, got.Body)
		}

		// Creating, and what a name must be
		want(t, "no name", admin.Do("POST", "/api/folders", `{"color":"#fff"}`), 400, required)
		want(t, "blank name", admin.Do("POST", "/api/folders", `{"name":" \t "}`), 400, required)
		want(t, "long name", admin.Do("POST", "/api/folders", `{"name":" `+strings.Repeat("x", 50)+`"}`), 400, tooLong)
		want(t, "name that is a number", admin.Do("POST", "/api/folders", `{"name":5}`), 400, required)
		want(t, "name that is a list", admin.Do("POST", "/api/folders", `{"name":["x"]}`), 400, required)
		want(t, "create", admin.Do("POST", "/api/folders", `{"name":"  Lab ","color":"#123","allowed_users":["e2e_viewer","ghost"," e2e_viewer"]}`),
			200, `{"success":true,"data":{"id":1,"name":"Lab","color":"#123","icon":"folder","allowed_users":["e2e_viewer"],"allowed_groups":[]}}`)
		want(t, "create with a color that is a number", admin.Do("POST", "/api/folders", `{"name":"Odd","color":5,"icon":""}`),
			400, `{"success":false,"error":"Invalid folder color"}`)
		want(t, "create with an empty icon", admin.Do("POST", "/api/folders", `{"name":"Odd","color":"#555","icon":""}`),
			200, `{"success":true,"data":{"id":2,"name":"Odd","color":"#555","icon":"folder","allowed_users":[],"allowed_groups":[]}}`)
		if got := rows(t, db, `SELECT guid FROM device_groups WHERE guid LIKE 'folder_%' ORDER BY guid`); got != "folder_1" {
			t.Errorf("folder groups after creating: %q", got)
		}
		if got := rows(t, db, `SELECT color FROM folders WHERE id = 2`); got != "#555" {
			t.Errorf("stored color: %q", got)
		}

		// Devices into the folder only e2e_viewer may see
		want(t, "assign nothing", admin.Do("POST", "/api/folders/1/devices", `{"device_ids":[]}`), 400, `{"success":false,"error":"No devices selected"}`)
		want(t, "assign to no folder", admin.Do("POST", "/api/folders/99/devices", `{"device_ids":["A"]}`), 404, noFolder)
		want(t, "assign an unknown device", admin.Do("POST", "/api/folders/1/devices", `{"device_ids":["A","Z"]}`), 404, `{"success":false,"error":"Device not found","id":"Z"}`)
		want(t, "assign", admin.Do("POST", "/api/folders/1/devices", `{"device_ids":["A","B"]}`), 200, `{"success":true,"data":{"count":2}}`)
		want(t, "assign what the operator may not see", operator.Do("POST", "/api/folders/2/devices", `{"device_ids":["C","A"]}`), 403, forbidden)

		// The counts follow the scope of the account
		count := func(a *routetest.Agent) string {
			body := a.Do("GET", "/api/folders", "").Body
			start := strings.Index(body, `"device_count":`)
			if start < 0 {
				return body
			}
			return body[start : start+len(`"device_count":`)+1]
		}
		for who, a := range map[string]*routetest.Agent{"admin": admin, "viewer": viewer, "operator": operator} {
			wanted := map[string]string{"admin": `"device_count":2`, "viewer": `"device_count":2`, "operator": `"device_count":0`}[who]
			if got := count(a); got != wanted {
				t.Errorf("count of the first folder for %s: %s, want %s", who, got, wanted)
			}
		}
		list := admin.Do("GET", "/api/folders", "").Body
		if !strings.HasPrefix(list, `{"success":true,"data":{"folders":[{"id":1,"name":"Lab","color":"#123","icon":"folder","sort_order":0,"created_at":"`) ||
			!strings.HasSuffix(list, `"device_count":0,"allowed_users":[],"allowed_groups":[]}],"total":2}}`) {
			t.Errorf("list: %s", list)
		}

		// One device
		want(t, "move an unknown device", admin.Do("PATCH", "/api/devices/Z/folder", `{"folder_id":1}`), 404, noDevice)
		want(t, "move what the operator may not see", operator.Do("PATCH", "/api/devices/A/folder", `{"folder_id":null}`), 403, forbidden)
		want(t, "move into a folder that is text", admin.Do("PATCH", "/api/devices/C/folder", `{"folder_id":"abc"}`), 400, invalidID)
		want(t, "move into no folder", admin.Do("PATCH", "/api/devices/C/folder", `{"folder_id":99}`), 404, noFolder)
		want(t, "move", operator.Do("PATCH", "/api/devices/C/folder", `{"folder_id":2}`), 200, ok)
		// the names before 4.0.0 are refused, and nothing moves
		want(t, "move with the old name", admin.Do("PATCH", "/api/devices/C/folder", `{"folderId":1}`), 400,
			`{"success":false,"error":"folderId is now named folder_id; send folder_id"}`)
		want(t, "assign with the old name", admin.Do("POST", "/api/folders/1/devices", `{"deviceIds":["C"]}`), 400,
			`{"success":false,"error":"deviceIds is now named device_ids; send device_ids"}`)
		want(t, "move out", admin.Do("PATCH", "/api/devices/A/folder", `{}`), 200, ok)
		want(t, "out with folder 0", admin.Do("POST", "/api/folders/0/devices", `{"device_ids":["B"]}`), 200, `{"success":true,"data":{"count":1}}`)
		if got := rows(t, db, `SELECT device_id FROM device_folder_assignments ORDER BY device_id`); got != "C" {
			t.Errorf("assignments: %q", got)
		}

		// Changing
		want(t, "change an unknown folder", admin.Do("PATCH", "/api/folders/99", `{"name":"x"}`), 404, noFolder)
		want(t, "change folder abc", admin.Do("PATCH", "/api/folders/abc", `{"name":"x"}`), 400, invalidID)
		want(t, "a null name", admin.Do("PATCH", "/api/folders/1", `{"name":null}`), 400, required)
		want(t, "a blank name", admin.Do("PATCH", "/api/folders/1", `{"name":"  "}`), 400, required)
		want(t, "change", admin.Do("PATCH", "/api/folders/1", `{"name":" Lab 2 ","icon":"box","allowed_users":[]}`), 200, ok)
		want(t, "change the second", admin.Do("PATCH", "/api/folders/2", `{}`), 200, ok)
		if got := rows(t, db, `SELECT name || '|' || note FROM device_groups WHERE guid LIKE 'folder_%' ORDER BY guid`); got != "Lab 2|NeoDesk folder access scope,Odd|NeoDesk folder access scope" {
			t.Errorf("folder groups after changing: %q", got)
		}

		// Deleting
		want(t, "delete an unknown folder", admin.Do("DELETE", "/api/folders/99", ""), 404, noFolder)
		want(t, "delete", admin.Do("DELETE", "/api/folders/2", ""), 200, ok)
		if got := rows(t, db, `SELECT guid FROM device_groups WHERE guid LIKE 'folder_%'`) + "|" + rows(t, db, `SELECT device_id FROM device_folder_assignments`); got != "folder_1|" {
			t.Errorf("after deleting: %q", got)
		}

		var audit []string
		for _, row := range w.AuditRows() {
			if strings.HasPrefix(row, "folder_") || strings.HasPrefix(row, "devices_") {
				audit = append(audit, row)
			}
		}
		if got := strings.Join(audit, "\n"); got != strings.Join([]string{
			"folder_created|Created folder:   Lab |127.0.0.1|1",
			"folder_created|Created folder: Odd|127.0.0.1|1",
			"devices_moved|Moved devices to folder Lab; devices=2|127.0.0.1|1",
			"devices_moved|Moved device C to folder Odd|127.0.0.1|5",
			"devices_moved|Moved device A out of its folder|127.0.0.1|1",
			"devices_moved|Moved devices out of their folder; devices=1|127.0.0.1|1",
			"folder_updated|Updated folder:  Lab 2 |127.0.0.1|1",
			"folder_updated|Updated folder: Odd|127.0.0.1|1",
			"folder_deleted|Deleted folder: Odd|127.0.0.1|1",
		}, "\n") {
			t.Errorf("audit:\n%s", got)
		}
	})
}

// RV11: an account the device scope limits may not change or delete a
// folder that is closed to it, nor change who may see a folder's devices.
// The web app sends both lists with every save, so a save that keeps them
// as they are passes.
func TestLimitedScopeKeepsToItsFolders(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		admin, operator := w.As("admin"), w.As("operator")
		want(t, "create a folder for the admin", admin.Do("POST", "/api/folders", `{"name":"Closed","allowed_users":["e2e_admin"]}`),
			200, `{"success":true,"data":{"id":1,"name":"Closed","color":"#6366f1","icon":"folder","allowed_users":["e2e_admin"],"allowed_groups":[]}}`)
		want(t, "create a folder for the operator", admin.Do("POST", "/api/folders", `{"name":"Open","allowed_users":["e2e_operator"]}`),
			200, `{"success":true,"data":{"id":2,"name":"Open","color":"#6366f1","icon":"folder","allowed_users":["e2e_operator"],"allowed_groups":[]}}`)
		want(t, "assign", admin.Do("POST", "/api/folders/1/devices", `{"device_ids":["A"]}`), 200, `{"success":true,"data":{"count":1}}`)

		const refused = `{"success":false,"error":"You don't have permission to do this. Ask an administrator."}`
		want(t, "put itself on a closed folder", operator.Do("PATCH", "/api/folders/1", `{"allowed_users":["e2e_admin","e2e_operator"]}`), 403, refused)
		want(t, "open a closed folder to all", operator.Do("PATCH", "/api/folders/1", `{"allowed_users":[],"allowed_groups":[]}`), 403, refused)
		want(t, "rename a closed folder", operator.Do("PATCH", "/api/folders/1", `{"name":"Mine"}`), 403, refused)
		want(t, "delete a closed folder", operator.Do("DELETE", "/api/folders/1", ""), 403, refused)
		want(t, "change the list of its own folder", operator.Do("PATCH", "/api/folders/2", `{"allowed_users":"e2e_operator, e2e_viewer"}`), 403, refused)
		want(t, "create a folder with a list", operator.Do("POST", "/api/folders", `{"name":"New","allowed_users":["e2e_operator"]}`), 403, refused)
		want(t, "create a folder for a user group", operator.Do("POST", "/api/folders", `{"name":"New","allowed_groups":["g-1"]}`), 403, refused)
		if got := rows(t, db, `SELECT name FROM folders ORDER BY id`); got != "Closed,Open" {
			t.Errorf("folders after the refusals: %q", got)
		}
		want(t, "the device stays closed", operator.Do("PATCH", "/api/devices/A/folder", `{"folder_id":null}`), 403, forbidden)

		want(t, "save its own folder as the web app does", operator.Do("PATCH", "/api/folders/2", `{"name":"Mine","color":"#123","allowed_users":"e2e_operator","allowed_groups":[]}`), 200, ok)
		want(t, "create a folder without lists as the web app does", operator.Do("POST", "/api/folders", `{"name":"New","allowed_users":"","allowed_groups":[]}`),
			200, `{"success":true,"data":{"id":3,"name":"New","color":"#6366f1","icon":"folder","allowed_users":[],"allowed_groups":[]}}`)
		// A folder with an access list goes only with user.edit (L47)
		want(t, "delete its own folder, which has a list", operator.Do("DELETE", "/api/folders/2", ""), 403, refused)
		want(t, "delete its own folder without a list", operator.Do("DELETE", "/api/folders/3", ""), 200, ok)
		want(t, "the admin changes the closed folder", admin.Do("PATCH", "/api/folders/1", `{"name":"Lab","allowed_users":["e2e_operator"]}`), 200, ok)
		want(t, "the operator may now change it", operator.Do("PATCH", "/api/folders/1", `{"name":"Lab 2"}`), 200, ok)
	})
}

// A folder whose access lists can't be read is not listed as an open one:
// the list is an error, and works again afterwards.
func TestFoldersAreNotListedWithoutTheirAccessLists(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		admin := newWorld(t, db).As("admin")
		if got := admin.Do("POST", "/api/folders", `{"name":"Lab","allowed_users":"e2e_operator"}`); got.Status != 200 {
			t.Fatalf("create: %d %s", got.Status, got.Body)
		}
		for _, c := range []struct {
			rename string
			status int
		}{{"device_group_user_access RENAME TO away", 500}, {"away RENAME TO device_group_user_access", 200}} {
			if _, err := db.Exec(context.Background(), "ALTER TABLE "+c.rename); err != nil {
				t.Fatal(err)
			}
			got := admin.Do("GET", "/api/folders", "")
			if got.Status != c.status || strings.Contains(got.Body, `"allowed_users":["e2e_operator"]`) != (c.status == 200) {
				t.Errorf("after %s: %d %s, want %d", c.rename, got.Status, got.Body, c.status)
			}
		}
	})
}

// TestFolderAccessListsNeedUserEdit: an operator who sees every device
// (device.edit, no user.edit) creates, renames and deletes folders and
// saves one with its lists as they are, but sets, changes and clears no
// access list; a global admin, who has user.edit, does (BUGS RV11, A91).
func TestFolderAccessListsNeedUserEdit(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		operator, globalAdmin := w.As("operator"), w.As("global_admin")
		const refused = `{"success":false,"error":"You don't have permission to do this. Ask an administrator."}`
		want(t, "create a folder with a list", operator.Do("POST", "/api/folders", `{"name":"Mine","allowed_users":["e2e_operator"]}`), 403, refused)
		want(t, "create a folder for a user group", operator.Do("POST", "/api/folders", `{"name":"Mine","allowed_groups":["g-1"]}`), 403, refused)
		want(t, "create a folder without lists", operator.Do("POST", "/api/folders", `{"name":"Lab","allowed_users":"","allowed_groups":[]}`),
			200, `{"success":true,"data":{"id":1,"name":"Lab","color":"#6366f1","icon":"folder","allowed_users":[],"allowed_groups":[]}}`)
		want(t, "set a list", operator.Do("PATCH", "/api/folders/1", `{"allowed_users":"e2e_viewer"}`), 403, refused)
		want(t, "rename with the lists as they are", operator.Do("PATCH", "/api/folders/1", `{"name":"Laboratory","allowed_users":"","allowed_groups":[]}`), 200, ok)
		want(t, "the global admin sets a list", globalAdmin.Do("PATCH", "/api/folders/1", `{"allowed_users":"e2e_operator"}`), 200, ok)
		// The list names the operator, so its scope is limited now; it still
		// may rename the folder, which is open to it, and keeps off the list
		want(t, "clear the list", operator.Do("PATCH", "/api/folders/1", `{"allowed_users":[]}`), 403, refused)
		want(t, "rename the folder open to it", operator.Do("PATCH", "/api/folders/1", `{"name":"Lab"}`), 200, ok)
		want(t, "the global admin clears the list", globalAdmin.Do("PATCH", "/api/folders/1", `{"allowed_users":[]}`), 200, ok)
		want(t, "delete the folder", operator.Do("DELETE", "/api/folders/1", ""), 200, ok)
	})
}

// L47: deleting a folder whose device group has an access list opens its
// devices to everyone, so it needs user.edit like changing the list; a
// folder without a list stays with device.edit. Nothing goes on a refusal.
func TestDeletingAFolderWithAnAccessListNeedsUserEdit(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		operator, globalAdmin := w.As("operator"), w.As("global_admin")
		const refused = `{"success":false,"error":"You don't have permission to do this. Ask an administrator."}`
		if _, err := db.Exec(context.Background(), `INSERT INTO user_groups (guid, name, note, team_id) VALUES ('g-1', 'Support', '', '')`); err != nil {
			t.Fatal(err)
		}
		for _, folder := range []string{`{"name":"Office","allowed_users":["e2e_operator"]}`, `{"name":"Team","allowed_groups":["g-1"]}`, `{"name":"Lab"}`} {
			if got := globalAdmin.Do("POST", "/api/folders", folder); got.Status != http.StatusOK {
				t.Fatalf("create %s: %d %s", folder, got.Status, got.Body)
			}
		}
		want(t, "the operator deletes the folder whose list names it", operator.Do("DELETE", "/api/folders/1", ""), 403, refused)
		want(t, "the operator deletes the folder with a user group list", operator.Do("DELETE", "/api/folders/2", ""), 403, refused)
		if got := rows(t, db, `SELECT name FROM folders ORDER BY id`); got != "Office,Team,Lab" {
			t.Errorf("folders after the refusals: %q", got)
		}
		if got := rows(t, db, `SELECT guid FROM device_groups WHERE guid LIKE 'folder%' ORDER BY guid`); got != "folder_1,folder_2" {
			t.Errorf("device groups after the refusals: %q", got)
		}
		want(t, "the operator deletes the folder without a list", operator.Do("DELETE", "/api/folders/3", ""), 200, ok)
		want(t, "the global admin deletes the folder with a list", globalAdmin.Do("DELETE", "/api/folders/1", ""), 200, ok)
		if got := rows(t, db, `SELECT name FROM folders ORDER BY id`); got != "Team" {
			t.Errorf("folders at the end: %q", got)
		}
	})
}

// RV11: an account the device scope limits puts devices only into a
// folder that is open to it, so it cannot hide a device it may see in a
// folder closed to it. Taking a device out of its own folder stays allowed.
func TestLimitedScopeMovesOnlyIntoItsFolders(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		admin, operator := w.As("admin"), w.As("operator")
		for _, folder := range []string{`{"name":"Closed","allowed_users":["e2e_admin"]}`, `{"name":"Open","allowed_users":["e2e_operator"]}`} {
			if got := admin.Do("POST", "/api/folders", folder); got.Status != http.StatusOK {
				t.Fatalf("create %s: %d %s", folder, got.Status, got.Body)
			}
		}
		const refused = `{"success":false,"error":"You don't have permission to do this. Ask an administrator."}`
		want(t, "move B into the closed folder", operator.Do("POST", "/api/folders/1/devices", `{"device_ids":["B"]}`), 403, refused)
		want(t, "move B alone into the closed folder", operator.Do("PATCH", "/api/devices/B/folder", `{"folder_id":1}`), 403, refused)
		if got := rows(t, db, `SELECT device_id FROM device_folder_assignments`); got != "" {
			t.Errorf("assignments after the refusals: %q", got)
		}
		want(t, "move B into its own folder", operator.Do("POST", "/api/folders/2/devices", `{"device_ids":["B"]}`), 200, `{"success":true,"data":{"count":1}}`)
		want(t, "move C alone into its own folder", operator.Do("PATCH", "/api/devices/C/folder", `{"folder_id":"2"}`), 200, ok)
		want(t, "take B out", operator.Do("POST", "/api/folders/0/devices", `{"device_ids":["B"]}`), 200, `{"success":true,"data":{"count":1}}`)
		want(t, "take C out", operator.Do("PATCH", "/api/devices/C/folder", `{"folder_id":null}`), 200, ok)
		want(t, "the admin fills the closed folder", admin.Do("POST", "/api/folders/1/devices", `{"device_ids":["B"]}`), 200, `{"success":true,"data":{"count":1}}`)

		// Access to the device alone, not to its folder
		if _, err := db.Exec(context.Background(), `INSERT INTO user_peer_grants (user_id, peer_id) SELECT id, 'B' FROM users WHERE username = 'e2e_operator'`); err != nil {
			t.Fatal(err)
		}
		for _, body := range []string{`{}`, `{"folder_id":2}`} {
			want(t, "take B out of the closed folder with "+body, operator.Do("PATCH", "/api/devices/B/folder", body), 403, refused)
		}
		for _, folder := range []string{"0", "2"} {
			want(t, "move B with others to folder "+folder, operator.Do("POST", "/api/folders/"+folder+"/devices", `{"device_ids":["C","B"]}`), 403, refused)
		}
		if got := rows(t, db, `SELECT device_id || ':' || folder_id FROM device_folder_assignments`); got != "B:1" {
			t.Errorf("assignments after the refusals: %q", got)
		}
		want(t, "the admin takes B out", admin.Do("PATCH", "/api/devices/B/folder", `{}`), 200, ok)
	})
}

// TestTheDeviceScopeCheckComesFirst checks that PATCH /api/devices/{id}/folder
// is behind the device group's scope check, which looks for deleted
// devices too: for E, a deleted device in a group only e2e_viewer may see,
// the operator gets the check's 403 where the route alone, which finds no
// active E, would answer 404.
func TestTheDeviceScopeCheckComesFirst(t *testing.T) {
	db := storetest.Migrated(t)
	api := routetest.NewAPI()
	api.Fallback = func(c routetest.Call) routetest.Reply {
		switch c.Target {
		case "/api/peers?include_deleted=true":
			return routetest.Reply{Status: 200, Body: `{"peers":[{"id":"A","hostname":"a"},{"id":"E","hostname":"e","soft_deleted":true}]}`}
		case "/api/peers/A":
			return routetest.Reply{Status: 200, Body: `{"id":"A","hostname":"a"}`}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	w := routetest.New(t, routetest.Options{DB: db, API: api, Config: realLanguages})
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-viewer', 'Viewer only', '', '', 'manual', '')`,
		`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 6 FROM device_groups WHERE guid = 'g-viewer'`,
		`INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'E' FROM device_groups WHERE guid = 'g-viewer'`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	operator, admin := w.As("operator"), w.As("admin")
	api.Calls()
	want(t, "operator, deleted E", operator.Do("PATCH", "/api/devices/E/folder", `{"folder_id":null}`), http.StatusForbidden, forbidden)
	if calls := strings.Join(api.Calls(), ","); calls != "GET /api/peers/E,GET /api/peers?include_deleted=true" {
		t.Errorf("operator, deleted E: calls %s", calls)
	}
	want(t, "admin, deleted E", admin.Do("PATCH", "/api/devices/E/folder", `{"folder_id":null}`), http.StatusNotFound, `{"success":false,"error":"Device not found"}`)
	want(t, "operator, A", operator.Do("PATCH", "/api/devices/A/folder", `{"folder_id":null}`), http.StatusOK, `{"success":true}`)
}

// TestScopeRefusalInEveryLanguage: the refusal of a device outside the
// account's scope is a sentence in the language of the request, in every
// language the console has, never the name of a text.
func TestScopeRefusalInEveryLanguage(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t))
	admin, operator := w.As("admin"), w.As("operator")
	want(t, "create", admin.Do("POST", "/api/folders", `{"name":"Lab","allowed_users":["e2e_viewer"]}`),
		200, `{"success":true,"data":{"id":1,"name":"Lab","color":"#6366f1","icon":"folder","allowed_users":["e2e_viewer"],"allowed_groups":[]}}`)
	want(t, "assign", admin.Do("POST", "/api/folders/1/devices", `{"device_ids":["A"]}`), 200, `{"success":true,"data":{"count":1}}`)
	files, err := os.ReadDir(langDir)
	if err != nil {
		t.Fatal(err)
	}
	english := ""
	for _, f := range files {
		code, isJSON := strings.CutSuffix(f.Name(), ".json")
		if !isJSON {
			continue
		}
		got := operator.Do("POST", "/api/folders/0/devices", `{"device_ids":["A"]}`, "Accept-Language", code)
		var answer struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(got.Body), &answer); err != nil || got.Status != http.StatusForbidden {
			t.Fatalf("%s: %d %s", code, got.Status, got.Body)
		}
		switch {
		case answer.Error == "" || answer.Error == "errors.forbidden":
			t.Errorf("%s: the refusal is %q", code, answer.Error)
		case code == "en":
			english = answer.Error
		}
		if code != "en" && english != "" && answer.Error == english {
			t.Errorf("%s: the refusal is the English text", code)
		}
	}
	if english != "You don't have access to this device." {
		t.Errorf("the English refusal is %q", english)
	}
}

// TestAssignStoresTheDevicesID: a device id the body gives as a number is
// stored as the device's id, so the device is in the folder, on SQLite
// too, where the number was stored as 900100021.0.
func TestAssignStoresTheDevicesID(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI()
		api.Fallback = func(c routetest.Call) routetest.Reply {
			switch {
			case c.Target == "/api/peers":
				return routetest.Reply{Status: 200, Body: `{"peers":[{"id":"900100021","hostname":"n"}]}`}
			case c.Target == "/api/peers/900100021":
				return routetest.Reply{Status: 200, Body: `{"id":"900100021","hostname":"n"}`}
			case strings.HasPrefix(c.Target, "/api/remote-targets"):
				return routetest.Reply{Status: 200, Body: `{"targets":[]}`}
			}
			return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
		}
		admin := routetest.New(t, routetest.Options{DB: db, API: api, Config: realLanguages}).As("admin")
		want(t, "create", admin.Do("POST", "/api/folders", `{"name":"Lab"}`),
			200, `{"success":true,"data":{"id":1,"name":"Lab","color":"#6366f1","icon":"folder","allowed_users":[],"allowed_groups":[]}}`)
		want(t, "assign a number", admin.Do("POST", "/api/folders/1/devices", `{"device_ids":[900100021]}`), 200, `{"success":true,"data":{"count":1}}`)
		if got := rows(t, db, `SELECT device_id FROM device_folder_assignments`); got != "900100021" {
			t.Errorf("stored device ids: %q", got)
		}
	})
}

// TestNameThatIsNoText: a folder name of any JSON type but text is
// refused like a missing one, when a folder is made and when it is
// changed, and nothing is stored.
func TestNameThatIsNoText(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		admin := newWorld(t, db).As("admin")
		for _, name := range []string{`5`, `true`, `["x"]`, `{"a":"x"}`} {
			want(t, "create with "+name, admin.Do("POST", "/api/folders", `{"name":`+name+`}`), 400, required)
		}
		want(t, "create", admin.Do("POST", "/api/folders", `{"name":"Lab"}`),
			200, `{"success":true,"data":{"id":1,"name":"Lab","color":"#6366f1","icon":"folder","allowed_users":[],"allowed_groups":[]}}`)
		for _, name := range []string{`null`, `5`, `false`, `[]`, `{}`} {
			want(t, "change to "+name, admin.Do("PATCH", "/api/folders/1", `{"name":`+name+`}`), 400, required)
		}
		if got := rows(t, db, `SELECT name FROM folders`); got != "Lab" {
			t.Errorf("stored names: %q", got)
		}
	})
}

// TestFolderIDsAreWholeNumbers: a folder id in the address or the body
// that is no whole number from 0 to 2147483647 is refused with 400 on
// both databases, before any query; one in range that names no folder is
// not found.
func TestFolderIDsAreWholeNumbers(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		admin := newWorld(t, db).As("admin")
		want(t, "create", admin.Do("POST", "/api/folders", `{"name":"Lab"}`),
			200, `{"success":true,"data":{"id":1,"name":"Lab","color":"#6366f1","icon":"folder","allowed_users":[],"allowed_groups":[]}}`)
		for _, id := range []string{"abc", "1.5", "-1", "1e3", "%201", "2147483648", "99999999999"} {
			want(t, "change folder "+id, admin.Do("PATCH", "/api/folders/"+id, `{"name":"x"}`), 400, invalidID)
			want(t, "delete folder "+id, admin.Do("DELETE", "/api/folders/"+id, ""), 400, invalidID)
			want(t, "assign to folder "+id, admin.Do("POST", "/api/folders/"+id+"/devices", `{"device_ids":["A"]}`), 400, invalidID)
		}
		for _, id := range []string{`"abc"`, `1.5`, `-1`, `"1.0"`, `" 1"`, `2147483648`, `true`, `[1]`, `{}`} {
			want(t, "move into folder "+id, admin.Do("PATCH", "/api/devices/A/folder", `{"folder_id":`+id+`}`), 400, invalidID)
		}
		want(t, "change folder 2147483647", admin.Do("PATCH", "/api/folders/2147483647", `{"name":"x"}`), 404, noFolder)
		want(t, "move into folder 2147483647", admin.Do("PATCH", "/api/devices/A/folder", `{"folder_id":2147483647}`), 404, noFolder)
		want(t, "move into folder \"1\"", admin.Do("PATCH", "/api/devices/A/folder", `{"folder_id":"1"}`), 200, ok)
		want(t, "move into folder 1.0", admin.Do("PATCH", "/api/devices/B/folder", `{"folder_id":1.0}`), 200, ok)
		if got := rows(t, db, `SELECT device_id FROM device_folder_assignments ORDER BY device_id`); got != "A,B" {
			t.Errorf("assignments: %q", got)
		}
	})
}

// TestAccessListsOfMoreThan100: a folder whose access list names more than
// 100 different accounts or user groups is refused with 400 when it is
// made or changed, and nothing is written, where the first 100 were kept
// and the rest left out without a word; 100 are saved (BUGS PA10).
func TestAccessListsOfMoreThan100(t *testing.T) {
	list := func(n int, prefix string) string {
		items := make([]string, n)
		for i := range items {
			items[i] = `"` + prefix + strconv.Itoa(i) + `"`
		}
		return "[" + strings.Join(items, ",") + "]"
	}
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		admin := newWorld(t, db).As("admin")
		users := `{"success":false,"error":"allowed_users can hold at most 100 entries"}`
		groups := `{"success":false,"error":"allowed_groups can hold at most 100 entries"}`
		want(t, "create with 101 accounts", admin.Do("POST", "/api/folders", `{"name":"Lab","allowed_users":`+list(101, "user")+`}`), 400, users)
		want(t, "create with 101 user groups", admin.Do("POST", "/api/folders", `{"name":"Lab","allowed_groups":`+list(101, "ug-")+`}`), 400, groups)
		if got := rows(t, db, `SELECT name FROM folders`); got != "" {
			t.Errorf("folders after the refused creates: %q", got)
		}
		want(t, "create with 100 accounts", admin.Do("POST", "/api/folders", `{"name":"Lab","allowed_users":`+list(100, "user")+`}`),
			200, `{"success":true,"data":{"id":1,"name":"Lab","color":"#6366f1","icon":"folder","allowed_users":[],"allowed_groups":[]}}`)
		want(t, "change with 101 user groups", admin.Do("PATCH", "/api/folders/1", `{"name":"Renamed","allowed_groups":`+list(101, "ug-")+`}`), 400, groups)
		want(t, "change with 101 accounts", admin.Do("PATCH", "/api/folders/1", `{"name":"Renamed","allowed_users":`+list(101, "user")+`}`), 400, users)
		if got := rows(t, db, `SELECT name FROM folders`); got != "Lab" {
			t.Errorf("folders after the refused changes: %q", got)
		}
	})
}

// TestColorAndIconAreText: a folder color or icon that is no text is
// refused when a folder is made or changed, so what is stored is what the
// answer says on both databases.
func TestColorAndIconAreText(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		admin := newWorld(t, db).As("admin")
		color, icon := `{"success":false,"error":"Invalid folder color"}`, `{"success":false,"error":"Invalid folder icon"}`
		for _, body := range []string{`{"name":"x","color":5}`, `{"name":"x","color":["#fff"]}`, `{"name":"x","color":true}`, `{"name":"x","color":{}}`} {
			want(t, "create with "+body, admin.Do("POST", "/api/folders", body), 400, color)
		}
		for _, body := range []string{`{"name":"x","icon":5}`, `{"name":"x","icon":["box"]}`, `{"name":"x","color":"#fff","icon":false}`} {
			want(t, "create with "+body, admin.Do("POST", "/api/folders", body), 400, icon)
		}
		want(t, "create", admin.Do("POST", "/api/folders", `{"name":"Lab","color":null,"icon":"box"}`),
			200, `{"success":true,"data":{"id":1,"name":"Lab","color":"#6366f1","icon":"box","allowed_users":[],"allowed_groups":[]}}`)
		want(t, "change the color to a number", admin.Do("PATCH", "/api/folders/1", `{"color":7}`), 400, color)
		want(t, "change the icon to a list", admin.Do("PATCH", "/api/folders/1", `{"icon":["a"]}`), 400, icon)
		want(t, "change", admin.Do("PATCH", "/api/folders/1", `{"color":"#123"}`), 200, ok)
		if got := rows(t, db, `SELECT name || '|' || color || '|' || icon FROM folders`); got != "Lab|#123|box" {
			t.Errorf("stored folder: %q", got)
		}
	})
}
