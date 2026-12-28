package recordings_test

import (
	"context"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestRulesBelongToWhoOwnsTheirScope: an account with recording.manage and a
// limited device scope sees, saves and removes the rules of its organization,
// its device groups and its devices. The server's rule it only sees; those of
// others it neither sees nor changes. Without a limit it has them all.
func TestRulesBelongToWhoOwnsTheirScope(t *testing.T) {
	w := newWorld(t, routetest.Overrides{"operator": {"recording.manage": true}})
	storetest.GoServer(t, w.DB) // the organizations' tables
	admin, op := w.As("super_admin"), w.As("operator")
	if got := op.Do("PUT", "/api/recordings/rules", `{"scope":"server","mode":"off"}`); got.Status != 200 {
		t.Errorf("an account without a device limit saves the server's rule: %d %s", got.Status, got.Body)
	}
	for _, q := range []string{
		`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`,
		`INSERT INTO org_users (id, org_id, username, password_hash, role, server_user_id) SELECT 'm1', 'acme', username, 'x', 'user', id FROM users WHERE username = 'e2e_operator'`,
		`INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-ours', 'Ours', '', '', 'manual', ''), ('g-theirs', 'Theirs', '', '', 'manual', '')`,
		`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT g.id, u.id FROM device_groups g, users u WHERE g.guid = 'g-ours' AND u.username = 'e2e_operator'`,
		`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT g.id, u.id FROM device_groups g, users u WHERE g.guid = 'g-theirs' AND u.username = 'e2e_viewer'`,
		`INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'PC1' FROM device_groups WHERE guid = 'g-ours'`,
		`INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'PC2' FROM device_groups WHERE guid = 'g-theirs'`,
	} {
		if _, err := w.DB.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	own := map[string][2]string{"org": {"acme", "globex"}, "group": {"g-ours", "g-theirs"}, "device": {"PC1", "PC2"}}

	for scope, ids := range own {
		for i, id := range ids {
			body := `{"scope":"` + scope + `","scope_id":"` + id + `","mode":"always"}`
			if got := admin.Do("PUT", "/api/recordings/rules", body); got.Status != 200 {
				t.Fatalf("an administrator saves the rule of %s: %d %s", id, got.Status, got.Body)
			}
			want := 200
			if i == 1 {
				want = 403
			}
			if got := op.Do("PUT", "/api/recordings/rules", strings.Replace(body, "always", "off", 1)); got.Status != want {
				t.Errorf("save the rule of %s %s: %d %s, want %d", scope, id, got.Status, got.Body, want)
			}
		}
	}
	if got := admin.Do("PUT", "/api/recordings/rules", `{"scope":"server","mode":"on_request"}`); got.Status != 200 {
		t.Fatalf("an administrator saves the server's rule: %d %s", got.Status, got.Body)
	}
	for what, got := range map[string]routetest.Answer{
		"save the server's rule":             op.Do("PUT", "/api/recordings/rules", `{"scope":"server","mode":"off"}`),
		"remove the server's rule":           op.Do("DELETE", "/api/recordings/rules/server", ""),
		"save the rule of an unknown device": op.Do("PUT", "/api/recordings/rules", `{"scope":"device","scope_id":"PC99","mode":"off"}`),
	} {
		if got.Status != 403 {
			t.Errorf("%s: %d %s, want 403", what, got.Status, got.Body)
		}
	}

	list := op.Do("GET", "/api/recordings/rules", "")
	for scope, ids := range own {
		if !strings.Contains(list.Body, `"scope_id":"`+ids[0]+`"`) || strings.Contains(list.Body, ids[1]) {
			t.Errorf("the rules of each %s in the list: %s, want %s and not %s", scope, list.Body, ids[0], ids[1])
		}
	}
	if !strings.Contains(list.Body, `"scope":"server"`) {
		t.Errorf("the server's rule isn't in the list: %s", list.Body)
	}
	for scope, ids := range own {
		if got := op.Do("DELETE", "/api/recordings/rules/"+scope+"?scope_id="+ids[1], ""); got.Status != 403 {
			t.Errorf("remove the rule of %s: %d %s, want 403", ids[1], got.Status, got.Body)
		}
		if got := op.Do("DELETE", "/api/recordings/rules/"+scope+"?scope_id="+ids[0], ""); got.Status != 200 {
			t.Errorf("remove the rule of %s: %d %s, want 200", ids[0], got.Status, got.Body)
		}
	}
}
