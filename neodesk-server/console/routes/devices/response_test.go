package devices_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The console passes the response actions to the API server as the
// signed-in account: an account without the action's permission is
// refused, a refusal keeps its members for the panel, and the view comes
// through. On SQLite and PostgreSQL.
func TestResponseThroughTheConsole(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w, _ := signinWorld(t, sdb, nil)
		admin, operator := w.As("admin"), w.As("operator")

		if got := operator.Do(http.MethodPost, "/api/devices/SIGNC1/response", `{"action":"lock_screen"}`); got.Status != http.StatusForbidden {
			t.Fatalf("operator lock: %d %s, want 403", got.Status, got.Body)
		}
		got := admin.Do(http.MethodPost, "/api/devices/SIGNC1/response", `{"action":"isolate"}`)
		if got.Status != http.StatusConflict || !strings.Contains(got.Body, `"capability":"response_isolate_v1"`) {
			t.Fatalf("admin isolate of a device that can't: %d %s", got.Status, got.Body)
		}
		// The action the console checked is the one the API server takes
		if got = admin.Do(http.MethodPost, "/api/devices/SIGNC1/response", `{"action":"none","Action":"isolate"}`); got.Status != http.StatusBadRequest {
			t.Fatalf("an unknown action: %d %s, want 400", got.Status, got.Body)
		}
		got = admin.Do(http.MethodGet, "/api/devices/SIGNC1/response", "")
		if got.Status != http.StatusOK || !strings.Contains(got.Body, `"capabilities"`) || !strings.Contains(got.Body, `"isolation":"none"`) {
			t.Fatalf("admin view: %d %s", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodPost, "/api/devices/SIGNC1/response/"+strings.Repeat("0", 32)+"/cancel", "{}"); got.Status != http.StatusNotFound {
			t.Fatalf("cancel of an unknown action: %d %s", got.Status, got.Body)
		}
	})
}
