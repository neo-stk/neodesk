package devices_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestShellUserThroughTheConsole (A283): every account that sees a device
// without a desktop reads who its shell runs as, and may_shell says
// whether it may open one; changing the account needs Edit devices and
// Open a shell on devices, is refused for root on a device that wasn't
// joined to take root, and is audited. On SQLite and PostgreSQL.
func TestShellUserThroughTheConsole(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w, gdb := signinWorld(t, sdb, nil)
		identity := `{"product_sku":"neodesk-headless","conn_mode":"","capabilities":null,"schema":0,"shell_user":"ops"}`
		if err := gdb.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: "SIGNC1", Kind: db.VerifiedIdentityKind, Status: "ok",
			CollectedAt: httpx.TimeOf(time.Now()), Payload: identity}); err != nil {
			t.Fatalf("identity: %v", err)
		}
		admin, operator := w.As("admin"), w.As("operator")

		got := operator.Do(http.MethodGet, "/api/devices/SIGNC1/shell", "")
		if got.Status != http.StatusOK || !strings.Contains(got.Body, `"headless":true`) || !strings.Contains(got.Body, `"shell_user":"ops"`) ||
			!strings.Contains(got.Body, `"may_shell":false`) {
			t.Fatalf("operator reads: %d %s", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodGet, "/api/devices/SIGNC1/shell", ""); got.Status != http.StatusOK || !strings.Contains(got.Body, `"may_shell":true`) {
			t.Fatalf("admin reads: %d %s", got.Status, got.Body)
		}
		if got = operator.Do(http.MethodPut, "/api/devices/SIGNC1/shell-user", `{"shell_user":"deploy"}`); got.Status != http.StatusForbidden {
			t.Errorf("operator sets: %d %s, want 403", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodPut, "/api/devices/SIGNC1/shell-user", `{"shell_user":"root"}`); got.Status != http.StatusConflict || !strings.Contains(got.Body, "root_not_allowed") {
			t.Errorf("admin sets root: %d %s, want 409 root_not_allowed", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodPut, "/api/devices/SIGNC1/shell-user", `{"shell_user":"deploy"}`); got.Status != http.StatusOK ||
			!strings.Contains(got.Body, `"shell_user":"deploy"`) || !strings.Contains(got.Body, `"source":"console"`) {
			t.Fatalf("admin sets: %d %s", got.Status, got.Body)
		}
		if got = admin.Do(http.MethodPut, "/api/devices/SIGNC1/shell-user", `{"shell_user":""}`); got.Status != http.StatusOK || !strings.Contains(got.Body, `"source":"device"`) {
			t.Fatalf("admin resets: %d %s", got.Status, got.Body)
		}
		rows := w.AuditRows()
		if !auditHas(rows, "shell_user_changed", "Shell user of device SIGNC1 changed; run_as=deploy") ||
			!auditHas(rows, "shell_user_changed", "Shell user of device SIGNC1 reset") {
			t.Errorf("audit entries: %v", rows)
		}
		if auditHas(rows, "shell_user_changed", "run_as=root") {
			t.Errorf("the refused change is audited as a change: %v", rows)
		}
	})
}

// TestShellNeedsOnlyItsOwnPermission: Open a shell on devices is enough, as
// for the browser bridge (#1514). Terminal on NeoDesk agents is another
// permission and gives no shell. On SQLite and PostgreSQL.
func TestShellNeedsOnlyItsOwnPermission(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w, gdb := signinWorld(t, sdb, routetest.Overrides{
			"operator": {"device.shell": true, "agent.terminal": false},
			"viewer":   {"device.shell": false, "agent.terminal": true},
		})
		if err := gdb.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: "SIGNC1", Kind: db.VerifiedIdentityKind, Status: "ok",
			CollectedAt: httpx.TimeOf(time.Now()), Payload: `{"product_sku":"neodesk-headless","shell_user":"ops"}`}); err != nil {
			t.Fatal(err)
		}
		for role, may := range map[string]string{"operator": `"may_shell":true`, "viewer": `"may_shell":false`} {
			if got := w.As(role).Do(http.MethodGet, "/api/devices/SIGNC1/shell", ""); got.Status != http.StatusOK || !strings.Contains(got.Body, may) {
				t.Errorf("%s reads: %d %s, want %s", role, got.Status, got.Body, may)
			}
		}
	})
}
