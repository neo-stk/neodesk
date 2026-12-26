package devicefields_test

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"modernc.org/sqlite"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// Three computers with tags: PC1 and PC2 name their customer and room,
// PC3 has two customers.
func tagWorld(t *testing.T) (*routetest.World, *routetest.API) {
	t.Helper()
	api := routetest.NewAPI()
	peers := []string{
		`{"id":"PC1","hostname":"pc-one","tags":["Customer:Acme","room:1.14","vip"]}`,
		`{"id":"PC2","hostname":"pc-two","tags":["customer:Globex","Room:2.01"]}`,
		`{"id":"PC3","hostname":"pc-three","tags":["owner:Lea","site:Berlin","site:Hamburg"]}`,
	}
	api.Fallback = func(c routetest.Call) routetest.Reply {
		if c.Target == "/api/peers" || strings.HasPrefix(c.Target, "/api/peers?") {
			return routetest.Reply{Status: 200, Body: `{"peers":[` + strings.Join(peers, ",") + `]}`}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	w := routetest.New(t, routetest.Options{
		DB: db, API: api,
		Config: func(cfg *config.Config) { cfg.LangDir = langDir },
	})
	return w, api
}

type tagGroupOut struct {
	Name        string `json:"name"`
	Key         string `json:"key"`
	Label       string `json:"label"`
	Type        string `json:"type"`
	ExistingKey string `json:"existing_key"`
	Devices     []struct {
		DeviceID string   `json:"device_id"`
		Values   []string `json:"values"`
	} `json:"devices"`
	Conflicts []struct {
		DeviceID string `json:"device_id"`
	} `json:"conflicts"`
}

func preview(t *testing.T, a *routetest.Agent) map[string]tagGroupOut {
	t.Helper()
	got := mustDo(t, a, 200, "GET", "/api/device-fields/tag-conversion", "")
	var d struct {
		Groups []tagGroupOut `json:"groups"`
	}
	if err := json.Unmarshal(got.Data, &d); err != nil {
		t.Fatal(err)
	}
	out := map[string]tagGroupOut{}
	for _, g := range d.Groups {
		out[g.Name] = g
	}
	return out
}

// The preview groups the tags name:value by name in any letter case, with
// a proposed key that no field has, and names the devices with two
// values. Tags without a value are left out.
func TestTagConversionPreview(t *testing.T) {
	w, _ := tagWorld(t)
	admin := w.As("super_admin")
	createField(t, admin, `{"key":"owner","label":"Owner","type":"text"}`)

	groups := preview(t, admin)
	if len(groups) != 4 {
		t.Fatalf("groups %v", groups)
	}
	customer := groups["Customer"]
	if customer.Name == "" {
		customer = groups["customer"]
	}
	if customer.Key != "customer" || customer.Type != "text" || len(customer.Devices) != 2 || len(customer.Conflicts) != 0 {
		t.Fatalf("customer %+v", customer)
	}
	if owner := groups["owner"]; owner.Key != "owner_2" || owner.ExistingKey != "owner" {
		t.Fatalf("owner %+v", owner)
	}
	site := groups["site"]
	if len(site.Conflicts) != 1 || site.Conflicts[0].DeviceID != "PC3" {
		t.Fatalf("site %+v", site)
	}
	if _, ok := groups["vip"]; ok {
		t.Fatal("a tag without a value is a group")
	}

	// Only server-level roles with device.fields_edit
	for _, role := range []string{"operator", "viewer"} {
		if got := w.As(role).Do("GET", "/api/device-fields/tag-conversion", ""); got.Status != 403 {
			t.Errorf("%s: %d %s", role, got.Status, got.Body)
		}
	}
}

// The conversion creates the chosen fields with the values of the tags,
// writes an audit entry per value, leaves the tags alone, and refuses a
// group with a device that has two values without creating anything.
func TestTagConversion(t *testing.T) {
	w, api := tagWorld(t)
	admin := w.As("super_admin")

	got := admin.Do("POST", "/api/device-fields/tag-conversion", `{"fields":[{"name":"customer"},{"name":"site"}]}`)
	if a := read(t, got); got.Status != 409 || a.Code != "device_field_tag_conflict" || a.Count != 1 {
		t.Fatalf("conflict: %d %s", got.Status, got.Body)
	}
	if ks := keys(t, mustDo(t, admin, 200, "GET", "/api/device-fields", "").Data); len(ks) != 0 {
		t.Fatalf("fields after the refused conversion: %v", ks)
	}
	if got := admin.Do("POST", "/api/device-fields/tag-conversion", `{"fields":[{"name":"nosuch"}]}`); got.Status != 400 || read(t, got).Code != "device_field_tag_not_found" {
		t.Fatalf("unknown name: %d %s", got.Status, got.Body)
	}
	if got := admin.Do("POST", "/api/device-fields/tag-conversion", `{"fields":[{"name":"room","key":"Room!"}]}`); got.Status != 400 || read(t, got).Code != "device_field_bad_key" {
		t.Fatalf("bad key: %d %s", got.Status, got.Body)
	}
	if got := w.As("operator").Do("POST", "/api/device-fields/tag-conversion", `{"fields":[{"name":"room"}]}`); got.Status != 403 {
		t.Fatalf("operator converts: %d %s", got.Status, got.Body)
	}

	done := mustDo(t, admin, 200, "POST", "/api/device-fields/tag-conversion", `{"fields":[{"name":"customer"},{"name":"room","key":"room_number","label":"Room number"}]}`)
	if !strings.Contains(string(done.Data), `"values":4`) {
		t.Fatalf("conversion: %s", done.Data)
	}
	if ks := keys(t, mustDo(t, admin, 200, "GET", "/api/device-fields", "").Data); strings.Join(ks, ",") != "customer,room_number" {
		t.Fatalf("fields %v", ks)
	}
	v := mustDo(t, admin, 200, "GET", "/api/device-fields/values", "")
	for _, want := range []string{`"customer":"Acme"`, `"customer":"Globex"`, `"room_number":"1.14"`, `"room_number":"2.01"`} {
		if !strings.Contains(string(v.Data), want) {
			t.Errorf("values lack %s: %s", want, v.Data)
		}
	}
	var created, values int
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, "device_field_created|") && strings.Contains(row, "from the tags") {
			created++
		}
		if strings.HasPrefix(row, "device_field_value_changed|") {
			values++
		}
	}
	if created != 2 || values != 4 {
		t.Errorf("audit: %d fields, %d values: %v", created, values, w.AuditRows())
	}
	// Converted again: the keys are taken now
	if got := admin.Do("POST", "/api/device-fields/tag-conversion", `{"fields":[{"name":"customer","key":"customer"}]}`); got.Status != 409 || read(t, got).Code != "device_field_key_taken" {
		t.Fatalf("again: %d %s", got.Status, got.Body)
	}
	var n int
	if err := w.DB.QueryRow(context.Background(), `SELECT COUNT(*) FROM device_field_defs`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d fields (%v)", n, err)
	}
	// The tags were never written
	for _, c := range api.Calls() {
		if !strings.HasPrefix(c, "GET ") {
			t.Errorf("the conversion called the server: %s", c)
		}
	}
}

// hangUp is called by the SQL function test_hang_up.
var hangUp = func() {}

func init() {
	sqlite.MustRegisterScalarFunction("test_hang_up", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
		hangUp()
		return int64(0), nil
	})
}

// A conversion whose caller hangs up while the values are written leaves no
// field behind, so the next one can use the same key.
func TestTagConversionBrokenOffLeavesNoField(t *testing.T) {
	w, _ := tagWorld(t)
	admin := w.As("super_admin")
	var token map[string]string
	if err := json.Unmarshal([]byte(admin.Do("GET", "/__test/token", "").Body), &token); err != nil {
		t.Fatal(err)
	}
	if _, err := w.DB.Exec(context.Background(), `CREATE TRIGGER hang_up BEFORE INSERT ON device_field_values BEGIN SELECT test_hang_up(); END`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	hangUp = cancel
	defer func() { hangUp = func() {} }()
	r := httptest.NewRequest("POST", "/api/device-fields/tag-conversion", strings.NewReader(`{"fields":[{"name":"customer"},{"name":"room"}]}`)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", token["token"])
	for _, name := range []string{"nd.sid", "__csrf_h"} {
		r.AddCookie(&http.Cookie{Name: name, Value: admin.Cookie(name)})
	}
	rec := httptest.NewRecorder()
	w.Server.ServeHTTP(rec, r)
	if ctx.Err() == nil {
		t.Fatalf("the conversion wrote no value: %d %s", rec.Code, rec.Body)
	}
	if ks := keys(t, mustDo(t, admin, 200, "GET", "/api/device-fields", "").Data); len(ks) != 0 {
		t.Errorf("fields after the broken off conversion: %v", ks)
	}
}
