package rustdeskapi_test

import (
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The client API makes no field group and changes none: only the console
// checks a field filter against the fields the account sees.
func TestClientAPIRefusesFieldGroups(t *testing.T) {
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	w := routetest.New(t, routetest.Options{DB: db})
	mustExec(t, db, `INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('fg-1', 'Big', '', '', 'field', 'price:min:100')`)
	admin := clientToken(t, w, "super_admin")
	for _, body := range []string{
		`{"name":"New","source_type":"field","field_filter":["price:min:100"]}`,
		`{"guid":"fg-1","name":"Big","source_type":"manual"}`,
		`{"guid":"fg-1","name":"Big","source_type":"tag","tag_filter":"lab"}`,
	} {
		if got := w.SignedOut().Do("POST", "/api/device-group", body, admin...); got.Status != 400 || !strings.Contains(got.Body, "Field groups are made and changed in the console") {
			t.Errorf("%s: %d %s", body, got.Status, got.Body)
		}
	}
	var kind, filter string
	if err := db.QueryRow(t.Context(), `SELECT source_type, tag_filter FROM device_groups WHERE guid = 'fg-1'`).Scan(&kind, &filter); err != nil || kind != "field" || filter != "price:min:100" {
		t.Fatalf("the group is now %q %q %v", kind, filter, err)
	}
}
