package settings_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/detections"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func TestTheThresholdsOfTheDetections(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := chainedSite(t, db, routetest.Overrides{"global_admin": {"server.config": false, "audit.view": true}})
		admin, reader := s.As("super_admin"), s.As("global_admin")
		const path = "/api/settings/security/detections"
		thresholds := `"raised_role_minutes":15,"sweep_device_count":20,"sweep_minutes":15,"first_fleet_task_device_count":25,"audit_chain":true`
		if res := reader.Do(http.MethodGet, path, ""); res.Status != http.StatusOK ||
			res.Body != `{"success":true,"data":{`+thresholds+`,"defaults":{`+thresholds+`},"max_minutes":1440,"max_devices":10000}}` {
			t.Fatalf("default: %d %s", res.Status, res.Body)
		}
		for _, bad := range []string{`{"raised_role_minutes":1441}`, `{"sweep_minutes":0}`, `{"sweep_device_count":-1}`,
			`{"first_fleet_task_device_count":"many"}`, `{"audit_chain":1}`} {
			if res := admin.Do(http.MethodPut, path, bad); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "invalid_threshold") {
				t.Errorf("%s: %d %s", bad, res.Status, res.Body)
			}
		}
		if got := detections.SettingsOf(context.Background(), db); got != detections.Defaults {
			t.Fatalf("a refused change was saved: %+v", got)
		}
		if res := reader.Do(http.MethodPut, path, `{"sweep_device_count":0}`); res.Status != http.StatusForbidden {
			t.Fatalf("change without server.config: %d %s", res.Status, res.Body)
		}
		if res := admin.Do(http.MethodPut, path, `{"sweep_device_count":40,"audit_chain":false}`); res.Status != http.StatusOK {
			t.Fatalf("change: %d %s", res.Status, res.Body)
		}
		want := detections.Defaults
		want.SweepDevices, want.AuditChain = 40, false
		if got := detections.SettingsOf(context.Background(), db); got != want {
			t.Fatalf("saved %+v, want %+v", got, want)
		}
		if got := lastAudit(t, s.World); !strings.HasPrefix(got, "security_detections_changed|Security detections were raised role 15 min, sweep 20 devices in 15 min, "+
			"first fleet task 25 devices, audit chain on, now raised role 15 min, sweep 40 devices in 15 min, first fleet task 25 devices, audit chain off|") {
			t.Fatalf("audit entry %q", got)
		}
	})
}
