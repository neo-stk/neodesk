package tokens_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/rolegrant"
)

// An account that may manage enrollment names only folders and
// organizations open to it, and sees and changes only tokens it could make.
// It binds them to the devices of its scope. A super admin is asked nothing.
func TestTokensKeepToTheFoldersAndOrganizationsOfTheAccount(t *testing.T) {
	rolegrant.Grant(t, "operator", "enrollment.manage")
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		storetest.GoServerMigrate(t, db)
		api := routetest.NewAPI()
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		ctx := context.Background()
		for _, q := range []string{
			`INSERT INTO folders (id, name) VALUES (1, 'Open'), (2, 'Closed')`,
			`INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('folder_2', 'Closed', '', '', 'manual', '')`,
			`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT g.id, u.id FROM device_groups g, users u WHERE g.guid = 'folder_2' AND u.username = 'e2e_viewer'`,
			`INSERT INTO device_folder_assignments (device_id, folder_id) VALUES ('900100002', 2)`,
			`INSERT INTO organizations (id, name, slug) VALUES ('mine', 'Mine', 'mine'), ('other', 'Other', 'other')`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		if _, err := db.Exec(ctx, `INSERT INTO org_users (id, org_id, username, password_hash, server_user_id) VALUES ('m', 'mine', 'op', 'x', ?)`, routetest.RoleIDs["operator"]); err != nil {
			t.Fatal(err)
		}
		api.On("GET /api/tokens", 200, `{"tokens":[{"id":1,"name":"plain"},{"id":2,"name":"closed","folder_id":2},{"id":3,"name":"other","org_id":"other"},{"id":4,"name":"mine","folder_id":1,"org_id":"mine"}],"count":4}`)
		api.On("GET /api/tokens/2", 200, `{"id":2,"folder_id":2}`)
		api.On("GET /api/tokens/3", 200, `{"id":3,"org_id":"other"}`)
		api.On("GET /api/tokens/4", 200, `{"id":4,"folder_id":1,"org_id":"mine"}`)
		api.On("GET /api/peers", 200, `{"peers":[{"id":"900100001"},{"id":"900100002"}]}`)
		api.On("GET /api/peers/900100001", 200, `{"id":"900100001"}`)
		api.On("GET /api/peers/900100002", 200, `{"id":"900100002"}`)
		api.On("POST /api/tokens", 201, `{"id":9}`)
		api.On("POST /api/tokens/generate-bulk", 201, `{"tokens":[],"count":0}`)
		for _, id := range []string{"2", "3", "4"} {
			api.On("PUT /api/tokens/"+id, 200, `{"id":`+id+`}`)
			api.On("DELETE /api/tokens/"+id, 200, `{"success":true}`)
			api.On("POST /api/tokens/"+id+"/bind", 200, `{"success":true}`)
		}
		operator, admin := w.As("operator"), w.As("admin")

		list := operator.Do("GET", "/api/panel/tokens", "")
		if !strings.Contains(list.Body, `"plain"`) || !strings.Contains(list.Body, `"mine"`) || strings.Contains(list.Body, `"closed"`) || strings.Contains(list.Body, `"other"`) || !strings.Contains(list.Body, `"count":2`) {
			t.Errorf("the operator's list: %d %s", list.Status, list.Body)
		}
		if all := admin.Do("GET", "/api/panel/tokens", ""); !strings.Contains(all.Body, `"closed"`) || !strings.Contains(all.Body, `"other"`) || !strings.Contains(all.Body, `"count":4`) {
			t.Errorf("the admin's list: %d %s", all.Status, all.Body)
		}
		for _, c := range []struct {
			method, path, body string
			want               int
		}{
			{"POST", "", `{"name":"x","folder_id":1,"org_id":"mine"}`, 200},
			{"POST", "", `{"name":"x","folder_id":2}`, 403},
			{"POST", "", `{"name":"x","org_id":"other"}`, 403},
			{"POST", "/generate-bulk", `{"count":2,"folder_id":2}`, 403},
			{"POST", "/generate-bulk", `{"count":2,"org_id":"other"}`, 403},
			{"PUT", "/4", `{"name":"y"}`, 200},
			{"PUT", "/4", `{"folder_id":2}`, 403},
			{"PUT", "/2", `{"folder_id":0}`, 404},
			{"DELETE", "/3", "", 404},
			{"DELETE", "/4", "", 200},
			{"POST", "/2/bind", `{"peer_id":"900100001"}`, 404},
			{"POST", "/4/bind", `{"peer_id":"900100001"}`, 200},
			{"POST", "/4/bind", `{"peer_id":"900100002"}`, 403},
		} {
			if got := operator.Do(c.method, "/api/panel/tokens"+c.path, c.body); got.Status != c.want {
				t.Errorf("%s %s %s as the operator: %d %s, want %d", c.method, c.path, c.body, got.Status, got.Body, c.want)
			}
			if got := admin.Do(c.method, "/api/panel/tokens"+c.path, c.body); got.Status != http.StatusOK {
				t.Errorf("%s %s %s as the admin: %d %s", c.method, c.path, c.body, got.Status, got.Body)
			}
		}
		// The API server gets the folder and the organization under the names
		// that were checked
		for _, c := range []struct{ method, path, body, want string }{
			{"POST", "", `{"name":"x","Folder_ID":2}`, `{"name":"x"}`},
			{"POST", "", `{"name":"x","folder_id":1,"ORG_ID":"other"}`, `{"name":"x","folder_id":1}`},
			{"POST", "/generate-bulk", `{"count":2,"FOLDER_ID":2}`, `{"count":2}`},
			{"PUT", "/4", `{"name":"y","Folder_ID":2}`, `{"name":"y"}`},
			{"PUT", "/4", `{"name":"y","Org_id":"other"}`, `{"name":"y"}`},
		} {
			got := operator.Do(c.method, "/api/panel/tokens"+c.path, c.body)
			calls := api.Calls()
			if sent := calls[len(calls)-1]; got.Status != 200 || !strings.HasSuffix(sent, c.want) {
				t.Errorf("%s %s %s: %d, sent %s, want %s", c.method, c.path, c.body, got.Status, sent, c.want)
			}
		}
	})
}
