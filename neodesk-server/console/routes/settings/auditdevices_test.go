package settings_test

import (
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestDevicesOfAnAuditView: with device visibility on Restricted an account
// reads the entries of the devices it was granted, also under the IDs they
// had before, but not of one that is gone; and one that sees every device
// reads everything, with visibility on Open too.
func TestDevicesOfAnAuditView(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db, API: &limitedLog{events: audit.NewLogger("")}})
		d := w.Server.Deps()
		operator := &session.User{ID: 5, Username: "e2e_operator", Role: "operator"}
		if view, err := d.AuditViewOf(t.Context(), operator); err != nil || view.Limited() {
			t.Errorf("visibility Open: %+v, %v, want every entry", view, err)
		}
		exec(t, db, db.Pick(`INSERT OR REPLACE INTO settings (key, value) VALUES ('device_scope_default', 'restricted')`,
			`INSERT INTO settings (key, value) VALUES ('device_scope_default', 'restricted') ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`))
		d.Access.InvalidateDeviceScopeDefault()
		exec(t, db, `CREATE TABLE IF NOT EXISTS id_change_history (old_id TEXT, new_id TEXT)`)
		exec(t, db, `INSERT INTO id_change_history (old_id, new_id) VALUES ('OLDER', 'OLD'), ('OLD', 'SEEN'), ('HIDDEN', 'SEEN'), ('WAS_HIDDEN', 'HIDDEN')`)
		exec(t, db, `INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-op', 'Operator', '', '', 'manual', '')`)
		exec(t, db, `INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 5 FROM device_groups WHERE guid = 'g-op'`)
		exec(t, db, `INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'SEEN' FROM device_groups WHERE guid = 'g-op'`)
		exec(t, db, `INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'GONE' FROM device_groups WHERE guid = 'g-op'`)
		view, err := d.AuditViewOf(t.Context(), operator)
		slices.Sort(view.Devices)
		if err != nil || !view.Limited() || !slices.Equal(view.Devices, []string{"OLD", "OLDER", "SEEN"}) {
			t.Errorf("visibility Restricted: %+v, %v, want SEEN and its former IDs", view, err)
		}
		if view.Account != "e2e_operator" || view.Since.IsZero() {
			t.Errorf("the account is %q since %v", view.Account, view.Since)
		}
		admin := &session.User{ID: 1, Username: "e2e_admin", Role: "admin"}
		if view, err := d.AuditViewOf(t.Context(), admin); err != nil || view.Limited() {
			t.Errorf("an administrator: %+v, %v, want every entry", view, err)
		}
		if view, _ := d.AuditViewOf(t.Context(), nil); !view.Limited() {
			t.Error("nobody reads everything")
		}
	})
}
