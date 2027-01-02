package tenants_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
)

// TestChangesAreAudited: every change of a tenant writes an audit entry
// with the tenant and what changed; a refused change writes none.
func TestChangesAreAudited(t *testing.T) {
	api := routetest.NewAPI()
	api.On("GET /api/peers/D1", 200, `{"id":"D1"}`)
	api.On("GET /api/peers/D2", 200, `{"id":"D2"}`)
	w := routetest.New(t, routetest.Options{API: api})
	admin := w.As("admin")
	uid := strconv.FormatInt(routetest.RoleIDs["operator"], 10)
	created := admin.Do("POST", "/api/tenants", `{"name":" Acme ","contact_email":"ops@example.invalid"}`)
	if created.Status != 201 || !strings.Contains(created.Body, `"id":1,`) {
		t.Fatalf("create: %d %s", created.Status, created.Body)
	}
	for _, c := range []struct{ method, target, body string }{
		{"PATCH", "/api/tenants/1", `{"name":"Acme Ltd","max_devices":5}`},
		{"POST", "/api/tenants/1/devices", `{"device_ids":["D1","D2"]}`},
		{"DELETE", "/api/tenants/1/devices/D1", ``},
		{"POST", "/api/tenants/1/users", `{"user_id":` + uid + `}`},
		{"DELETE", "/api/tenants/1/users/" + uid, ``},
		{"DELETE", "/api/tenants/1", ``},
	} {
		if got := admin.Do(c.method, c.target, c.body); got.Status != 200 {
			t.Errorf("%s %s: %d %s", c.method, c.target, got.Status, got.Body)
		}
	}
	var got []string
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, "tenant_") {
			parts := strings.SplitN(row, "|", 3)
			got = append(got, parts[0]+"|"+parts[1])
		}
	}
	want := []string{
		"tenant_created|Tenant Acme (1) created",
		"tenant_changed|Tenant Acme Ltd (1) saved: name, max_devices",
		"tenant_devices_assigned|Tenant Acme Ltd (1): devices D1, D2 assigned",
		"tenant_device_removed|Tenant 1: device D1 removed",
		"tenant_user_assigned|Tenant Acme Ltd (1): account " + uid + " assigned",
		"tenant_user_removed|Tenant 1: account " + uid + " removed",
		"tenant_deleted|Tenant Acme Ltd (1) deleted",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit entries:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	before := len(w.AuditRows())
	for _, c := range []struct{ method, target, body string }{
		{"POST", "/api/tenants", `{"name":""}`},
		{"PATCH", "/api/tenants/1", `{"name":"Gone"}`},
		{"DELETE", "/api/tenants/1", ``},
		{"POST", "/api/tenants/1/devices", `{"device_id":"D1"}`},
		{"DELETE", "/api/tenants/1/devices/D1", ``},
	} {
		if got := admin.Do(c.method, c.target, c.body); got.Status < 400 {
			t.Errorf("%s %s was taken: %d %s", c.method, c.target, got.Status, got.Body)
		}
	}
	if rows := w.AuditRows()[before:]; len(rows) != 0 {
		t.Errorf("refused changes were audited: %q", rows)
	}
}
