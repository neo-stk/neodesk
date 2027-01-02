package automation_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// fieldDevices stands in for the API server: the devices D1 and D2.
var fieldDevices = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/api/peers" {
		_, _ = w.Write([]byte(`[{"id":"D1","hostname":"pc-1"},{"id":"D2","hostname":"pc-2"}]`))
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"not found"}`))
})

// dateFields defines the fields of the tests: warranty_end (date),
// lease_end (date, restricted), note (text) and renewal (a date of the
// organization acme), and gives D1 a warranty that ends tomorrow.
func dateFields(t *testing.T, db *store.DB) {
	t.Helper()
	on := db.Pick("1", "TRUE")
	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	for _, q := range []string{
		`INSERT INTO device_field_defs (org_id, field_key, label, type) VALUES ('', 'warranty_end', 'Warranty end', 'date')`,
		`INSERT INTO device_field_defs (org_id, field_key, label, type, restricted) VALUES ('', 'lease_end', 'Lease end', 'date', ` + on + `)`,
		`INSERT INTO device_field_defs (org_id, field_key, label, type) VALUES ('', 'note', 'Note', 'text')`,
		`INSERT INTO device_field_defs (org_id, field_key, label, type) VALUES ('acme', 'renewal', 'Renewal', 'date')`,
		`INSERT INTO device_field_values (field_id, device_id, value, value_num) SELECT id, 'D1', '` + tomorrow + `', 0 FROM device_field_defs WHERE field_key = 'warranty_end'`,
	} {
		if _, err := db.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// A date field rule takes the key of a date field the account sees and a
// whole number of days from 0 to 3650; its answers carry the key as
// condition_field, its comparison is lte, and a new rule is checked at
// once. Other rules take no condition_field.
func TestDateFieldRuleRoutes(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		dateFields(t, db)
		w := replay.NewWorldWithAPI(t, db, nil, nil, fieldDevices)
		do := func(role, method, path, body string) replay.Answer {
			req := replay.Request{Role: role, Method: method, Path: path}
			if body != "" {
				req.Body = replay.Text(body)
			}
			return w.Do(req)
		}

		got := do("admin", "POST", "/api/automation/rules", `{"name":"Warranty","condition_type":"date_field_within","condition_field":"warranty_end","condition_value":30,"condition_op":"gt","notify_emails":""}`)
		if got.Status != 201 || !strings.Contains(got.Body, `"condition_op":"lte"`) || !strings.HasSuffix(got.Body, `"condition_field":"warranty_end"}}`) {
			t.Fatalf("new rule: %d %s", got.Status, got.Body)
		}
		w.Server.Deps().Alerts.Wait()
		if rows := w.Rows("SELECT rule_id, device_id FROM alert_history", nil); rows != `[{"rule_id":1,"device_id":"D1"}]` {
			t.Errorf("alerts right after the rule was saved: %s", rows)
		}
		if got := do("admin", "GET", "/api/automation/rules", ""); !strings.Contains(got.Body, `"condition_field":"warranty_end"`) {
			t.Errorf("rule list: %s", got.Body)
		}
		if got := do("admin", "GET", "/api/automation/rules/1", ""); !strings.HasSuffix(got.Body, `"condition_field":"warranty_end"}`) {
			t.Errorf("one rule: %s", got.Body)
		}

		fieldRefused := `"code":"device_field_alert_field"`
		daysRefused := `"code":"device_field_alert_days"`
		for _, c := range []struct{ body, want string }{
			{`{"name":"R","condition_type":"date_field_within","condition_value":5}`, fieldRefused},
			{`{"name":"R","condition_type":"date_field_within","condition_field":"note","condition_value":5}`, fieldRefused},
			{`{"name":"R","condition_type":"date_field_within","condition_field":"nope","condition_value":5}`, fieldRefused},
			{`{"name":"R","condition_type":"date_field_within","condition_field":5,"condition_value":5}`, fieldRefused},
			{`{"name":"R","condition_type":"date_field_within","condition_field":"warranty_end","condition_value":3651}`, daysRefused},
			{`{"name":"R","condition_type":"date_field_within","condition_field":"warranty_end","condition_value":1.5}`, daysRefused},
			{`{"name":"R","condition_type":"date_field_within","condition_field":"warranty_end","condition_value":-1}`, daysRefused},
			{`{"name":"R","condition_type":"cpu_usage","condition_field":"warranty_end","condition_value":5}`, `{"error":"Invalid condition_field"}`},
		} {
			if got := do("admin", "POST", "/api/automation/rules", c.body); got.Status != 400 || !strings.Contains(got.Body, c.want) {
				t.Errorf("POST %s: %d %s, want 400 with %s", c.body, got.Status, got.Body, c.want)
			}
		}
		if got := do("admin", "POST", "/api/automation/rules", `{"name":"R","condition_type":"date_field_within","condition_field":"warranty_end","condition_value":3650}`); got.Status != 201 {
			t.Errorf("3650 days: %d %s", got.Status, got.Body)
		}

		// A change into a date field rule needs the field and whole days,
		// and its comparison becomes lte; a change out of it forgets the key
		if got := do("admin", "POST", "/api/automation/rules", `{"name":"CPU","condition_type":"cpu_usage","condition_op":"gt","condition_value":90.5}`); got.Status != 201 {
			t.Fatalf("cpu rule: %d %s", got.Status, got.Body)
		}
		cpu := "/api/automation/rules/3"
		if got := do("admin", "PATCH", cpu, `{"condition_type":"date_field_within"}`); got.Status != 400 || !strings.Contains(got.Body, fieldRefused) {
			t.Errorf("into a date rule without a field: %d %s", got.Status, got.Body)
		}
		if got := do("admin", "PATCH", cpu, `{"condition_type":"date_field_within","condition_field":"warranty_end"}`); got.Status != 400 || !strings.Contains(got.Body, daysRefused) {
			t.Errorf("into a date rule with 90.5 days: %d %s", got.Status, got.Body)
		}
		if got := do("admin", "PATCH", cpu, `{"condition_type":"date_field_within","condition_field":"warranty_end","condition_value":14}`); got.Status != 200 {
			t.Errorf("into a date rule: %d %s", got.Status, got.Body)
		}
		if got := w.Rows("SELECT condition_op FROM alert_rules WHERE id = 3", nil); got != `[{"condition_op":"lte"}]` {
			t.Errorf("the comparison of the changed rule: %s", got)
		}
		if got := do("admin", "PATCH", cpu, `{"condition_op":"gt"}`); got.Status != 200 || w.Rows("SELECT condition_op FROM alert_rules WHERE id = 3", nil) != `[{"condition_op":"lte"}]` {
			t.Errorf("another comparison for a date rule: %d %s", got.Status, w.Rows("SELECT condition_op FROM alert_rules WHERE id = 3", nil))
		}
		if got := do("admin", "PATCH", cpu, `{"condition_type":"cpu_usage","condition_op":"gt","condition_value":90}`); got.Status != 200 {
			t.Errorf("out of a date rule: %d %s", got.Status, got.Body)
		}
		if got := w.Rows("SELECT field_key FROM alert_rule_fields WHERE rule_id = 3", nil); got != `[]` {
			t.Errorf("the key stays after the change out of a date rule: %s", got)
		}
		if got := do("admin", "PATCH", cpu, `{"condition_field":"warranty_end"}`); got.Status != 400 || got.Body != `{"error":"Invalid condition_field"}` {
			t.Errorf("a key for a cpu rule: %d %s", got.Status, got.Body)
		}
	})
}

// Only an account that sees every date field with the key writes a rule
// about it: a restricted field needs device.fields_restricted, an
// organization's field its membership or a server-level role. A key it
// doesn't see is refused like a key no field has, also in a change of a
// rule someone else made about it.
func TestDateFieldRulesNeedTheFieldInSight(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		dateFields(t, db)
		w := replay.NewWorldWithAPI(t, db, nil, replay.RoleOverrides{
			"server_admin": {"device.fields_restricted": false},
			"operator":     {"server.config": true, "device.fields_restricted": true},
		}, fieldDevices)
		post := func(role, key string) replay.Answer {
			return w.Do(replay.Request{Role: role, Method: "POST", Path: "/api/automation/rules",
				Body: replay.Text(`{"name":"R","condition_type":"date_field_within","condition_field":"` + key + `","condition_value":30}`)})
		}
		const refused = `"code":"device_field_alert_field"`

		if got := post("server_admin", "lease_end"); got.Status != 400 || !strings.Contains(got.Body, refused) {
			t.Errorf("restricted field without the permission: %d %s", got.Status, got.Body)
		}
		if got := post("admin", "lease_end"); got.Status != 201 {
			t.Fatalf("restricted field as admin: %d %s", got.Status, got.Body)
		}
		patch := replay.Request{Role: "server_admin", Method: "PATCH", Path: "/api/automation/rules/1", Body: replay.Text(`{"condition_value":3650}`)}
		if got := w.Do(patch); got.Status != 400 || !strings.Contains(got.Body, refused) {
			t.Errorf("server_admin changes the rule about a restricted field: %d %s", got.Status, got.Body)
		}
		patch.Role = "admin"
		if got := w.Do(patch); got.Status != 200 {
			t.Errorf("admin changes it: %d %s", got.Status, got.Body)
		}

		if got := post("operator", "renewal"); got.Status != 400 || !strings.Contains(got.Body, refused) {
			t.Errorf("another organization's field: %d %s", got.Status, got.Body)
		}
		if got := post("operator", "warranty_end"); got.Status != 201 {
			t.Errorf("a server field as the operator: %d %s", got.Status, got.Body)
		}
		if got := post("server_admin", "renewal"); got.Status != 201 {
			t.Errorf("an organization's field as server_admin: %d %s", got.Status, got.Body)
		}
	})
}
