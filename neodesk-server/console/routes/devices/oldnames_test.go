package devices_test

import (
	"net/http"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The list's query parameters and the members of a device's writes under
// their names before 4.0.0 are refused with the names they have now, and
// the write doesn't reach the API server.
func TestDeviceRequestsRefuseTheOldNames(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) { deviceRefusals(t, db) })
}

func deviceRefusals(t *testing.T, db *store.DB) {
	w, api := world(t, db, nil, nil)
	admin := w.As("admin")
	for _, c := range []struct{ method, path, body, want string }{
		{"GET", "/api/devices?sortBy=id&sortOrder=asc", "", "sortBy is now named sort_by; send sort_by"},
		{"GET", "/api/devices?includeDeleted=true", "", "includeDeleted is now named include_deleted; send include_deleted"},
		{"GET", "/api/devices?hasNotes[]=true", "", "hasNotes is now named has_notes; send has_notes"},
		{"POST", "/api/devices/A/change-id", `{"newId":"NEWID1"}`, "newId is now named new_id; send new_id"},
		{"PUT", "/api/devices/A/groups", `{"groupGuids":[]}`, "groupGuids is now named group_guids; send group_guids"},
	} {
		api.Calls()
		got := admin.Do(c.method, c.path, c.body)
		if got.Status != http.StatusBadRequest || got.Body != `{"success":false,"error":"`+c.want+`"}` {
			t.Errorf("%s %s %s: %d %s, want 400 %q", c.method, c.path, c.body, got.Status, got.Body, c.want)
		}
		for _, call := range api.Calls() {
			if call[:4] != "GET " {
				t.Errorf("%s %s made the call %s", c.method, c.path, call)
			}
		}
	}
}
