package api

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

func fleetDevices(t *testing.T, out map[string]any) string {
	t.Helper()
	var got []string
	for _, d := range out["devices"].([]any) {
		got = append(got, d.(string))
	}
	sort.Strings(got)
	return strings.Join(got, ",")
}

// Fleet tasks name field groups and field conditions; a condition on a
// field the caller doesn't see is refused, and the task's targets show it
// to nobody who doesn't see the field, the audit log included.
func TestFleetTargetsByDeviceFields(t *testing.T) {
	srv, database := fieldServer(t)
	// Fleet tasks need org.manage_devices, which technicians don't hold by
	// default: this one is given it
	if err := database.SetRolePermission(auth.RoleOperator, auth.PermOrgManageDevices, true); err != nil {
		t.Fatal(err)
	}
	if status, body := callAs(t, srv, fieldAdmin, http.MethodPost, "/api/panel/device-groups", `{"name":"Big","source_type":"field","field_filter":["price:min:100"]}`); status != http.StatusCreated {
		t.Fatalf("group: %d %s", status, body)
	}
	task := func(id Identity, targets string) (int, map[string]any) {
		raw, _ := json.Marshal(map[string]any{"name": "Who", "type": "script", "script": "whoami", "schedule_type": "once",
			"schedule_value": time.Now().Add(24 * time.Hour).Format("2006-01-02T15:04"), "targets": targets})
		status, body := callAs(t, srv, id, http.MethodPost, "/api/fleet/tasks", string(raw))
		return status, decode(t, body)
	}
	for targets, want := range map[string]string{
		"group:Big":                           "PEERAAA1",
		"Big":                                 "PEERAAA1",
		"field:customer:eq:acme":              "PEERAAA1,PEERBBB2",
		"field:customer:eq:Globex, group:Big": "PEERAAA1,PEERCCC3",
	} {
		status, out := task(fieldOperator, targets)
		if status != http.StatusCreated || fleetDevices(t, out) != want {
			t.Errorf("%q as the operator: %d %v, want %s", targets, status, out, want)
		}
	}
	status, out := task(fieldOperator, "field:price:min:100")
	if status != http.StatusBadRequest || out["code"] != "device_field_unknown_field" {
		t.Fatalf("the operator targets by the restricted field: %d %v", status, out)
	}

	status, out = task(fieldAdmin, "PEERCCC3, field:price:min:100")
	if status != http.StatusCreated || fleetDevices(t, out) != "PEERAAA1,PEERCCC3" {
		t.Fatalf("the admin targets by the restricted field: %d %v", status, out)
	}
	id := int64(out["id"].(float64))
	_, list := callAs(t, srv, fieldOperator, http.MethodGet, "/api/fleet/tasks", "")
	_, one := callAs(t, srv, fieldOperator, http.MethodGet, "/api/fleet/tasks/"+jsonID(id), "")
	for _, body := range []string{list, one} {
		if strings.Contains(body, "price") || !strings.Contains(body, "PEERCCC3, field:(hidden)") {
			t.Errorf("the operator reads the task's targets: %s", body)
		}
	}
	if _, one := callAs(t, srv, fieldAdmin, http.MethodGet, "/api/fleet/tasks/"+jsonID(id), ""); !strings.Contains(one, "field:price:min:100") {
		t.Errorf("the admin reads the task's targets: %s", one)
	}
	if status, body := callAs(t, srv, fieldOperator, http.MethodPut, "/api/fleet/tasks/"+jsonID(id), `{"name":"Renamed"}`); status != http.StatusForbidden || decode(t, body)["code"] != "device_field_targets_locked" {
		t.Errorf("the operator changes the task: %d %s", status, body)
	}
	for _, e := range srv.auditLog.RecentByAction(audit.ActionFleetTaskCreated, 10) {
		if strings.Contains(e.Details["targets"], "price") {
			t.Errorf("the audit log holds the restricted condition: %+v", e.Details)
		}
	}
}

// While the device fields can't be read, a task's field targets are hidden
// from everybody, the audit log included, and the task takes no change.
func TestFleetTargetsHideFieldsThatCannotBeRead(t *testing.T) {
	srv, database := fieldServer(t)
	if err := database.SetRolePermission(auth.RoleOperator, auth.PermOrgManageDevices, true); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"name": "Who", "type": "script", "script": "whoami", "schedule_type": "once",
		"schedule_value": time.Now().Add(24 * time.Hour).Format("2006-01-02T15:04"), "targets": "PEERCCC3, field:price:min:100"})
	status, body := callAs(t, srv, fieldAdmin, http.MethodPost, "/api/fleet/tasks", string(raw))
	if status != http.StatusCreated {
		t.Fatalf("create: %d %s", status, body)
	}
	path := "/api/fleet/tasks/" + jsonID(int64(decode(t, body)["id"].(float64)))
	if err := srv.fields().DB().Close(); err != nil {
		t.Fatal(err)
	}
	if status, body := callAs(t, srv, fieldOperator, http.MethodGet, path, ""); status != http.StatusOK || strings.Contains(body, "price") || !strings.Contains(body, "PEERCCC3, field:(hidden)") {
		t.Errorf("the operator reads the task: %d %s", status, body)
	}
	if status, body := callAs(t, srv, fieldOperator, http.MethodPut, path, `{"name":"Renamed"}`); status != http.StatusInternalServerError {
		t.Errorf("the operator changes the task: %d %s, want 500", status, body)
	}
	if _, body := callAs(t, srv, fieldAdmin, http.MethodGet, path, ""); strings.Contains(body, "Renamed") {
		t.Errorf("the refused change was saved: %s", body)
	}
	task := &db.FleetTask{Targets: "field:price:min:100"}
	if got := srv.fleetTaskMasked(nil, task).Targets; got != hiddenFieldTarget {
		t.Errorf("the targets for the audit log: %q", got)
	}
}

func jsonID(id int64) string {
	raw, _ := json.Marshal(id)
	return string(raw)
}
