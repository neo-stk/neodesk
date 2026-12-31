package onboard_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// An account with Approve devices and a device limit sees, opens and revokes
// the invites it could make itself: those into the folders open to it, and of
// those without a folder its own. The admin, whose scope is the whole
// server, still has them all.
func TestInvitesKeepToTheAccountsFolders(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		if err := w.gdb.SetRolePermission("operator", "enrollment.approve", true); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		for _, stmt := range []string{
			"INSERT INTO folders (id, name) VALUES (1, 'Closed'), (2, 'Open')",
			// Folder 1 is open to the admin (user 1) alone
			"INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('folder_1', 'Closed', 'NeoDesk folder access scope', '', 'manual', '')",
			"INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 1 FROM device_groups WHERE guid = 'folder_1'",
		} {
			if _, err := db.Exec(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
		admin, operator := w.browser("admin"), w.browser("operator")
		createAs := func(who *browser, body string) string {
			t.Helper()
			res := who.do(http.MethodPost, "/api/onboard/invites", body)
			var out struct {
				Invite struct{ ID string } `json:"invite"`
			}
			if res.status != http.StatusCreated || json.Unmarshal([]byte(res.body), &out) != nil || out.Invite.ID == "" {
				t.Fatalf("create %s: %d %s", body, res.status, res.body)
			}
			return out.Invite.ID
		}
		create := func(body string) string { t.Helper(); return createAs(admin, body) }
		closed := create(`{"name":"Closed invite","folder_id":1}`)
		open := create(`{"name":"Open invite","folder_id":2}`)
		none := create(`{"name":"No folder"}`)
		own := createAs(operator, `{"name":"No folder, the operator's"}`)
		if res := operator.do(http.MethodPost, "/api/onboard/invites", `{"folder_id":1}`); res.status != http.StatusForbidden {
			t.Fatalf("the operator made an invite into the closed folder: %d %s", res.status, res.body)
		}

		ids := func(a *browser) map[string]bool {
			t.Helper()
			res := a.do(http.MethodGet, "/api/onboard/invites", "")
			var out struct {
				Invites []struct{ ID string } `json:"invites"`
			}
			if res.status != http.StatusOK || json.Unmarshal([]byte(res.body), &out) != nil {
				t.Fatalf("list: %d %s", res.status, res.body)
			}
			got := map[string]bool{}
			for _, inv := range out.Invites {
				got[inv.ID] = true
			}
			return got
		}
		if got := ids(operator); !got[own] || !got[open] || len(got) != 2 {
			t.Errorf("the operator's list: %v, want %s and %s", got, open, own)
		}
		if got := ids(admin); len(got) != 4 {
			t.Errorf("the admin's list: %v, want all four", got)
		}
		for what, id := range map[string]string{"closed": closed, "admin's": none} {
			if res := operator.do(http.MethodGet, "/api/onboard/invites/"+id, ""); res.status != http.StatusNotFound {
				t.Errorf("the operator opens the %s invite: %d %s, want 404", what, res.status, res.body)
			}
			if res := operator.do(http.MethodDelete, "/api/onboard/invites/"+id, ""); res.status != http.StatusNotFound {
				t.Errorf("the operator revokes the %s invite: %d %s, want 404", what, res.status, res.body)
			}
			if got := ids(admin); !got[id] {
				t.Errorf("the admin's list without the %s invite: %v", what, got)
			}
		}
		for _, id := range []string{open, own} {
			if res := operator.do(http.MethodGet, "/api/onboard/invites/"+id, ""); res.status != http.StatusOK {
				t.Errorf("the operator's invite %s: %d %s", id, res.status, res.body)
			}
			if res := operator.do(http.MethodDelete, "/api/onboard/invites/"+id, ""); res.status != http.StatusOK {
				t.Errorf("the operator's revoke of %s: %d %s", id, res.status, res.body)
			}
		}
		if res := admin.do(http.MethodDelete, "/api/onboard/invites/"+closed, ""); res.status != http.StatusOK {
			t.Errorf("the admin's revoke of the closed invite: %d %s", res.status, res.body)
		}
	})
}
