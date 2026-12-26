package devicefields_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

var langDir = filepath.Join("..", "..", "static", "files", "lang")

// A made-up API server with three computers: PC1 in Acme, PC2 in no
// organization, PC3 in Globex. The operator (e2e_operator) is an admin of
// Acme; the viewer is a member of Globex.
func newWorld(t *testing.T, roles routetest.Overrides) *routetest.World {
	t.Helper()
	api := routetest.NewAPI()
	peers := map[string]string{
		"PC1": `{"id":"PC1","hostname":"pc-one"}`,
		"PC2": `{"id":"PC2","hostname":"pc-two"}`,
		"PC3": `{"id":"PC3","hostname":"pc-three"}`,
	}
	api.Fallback = func(c routetest.Call) routetest.Reply {
		if c.Target == "/api/peers" || strings.HasPrefix(c.Target, "/api/peers?") {
			return routetest.Reply{Status: 200, Body: `{"peers":[` + peers["PC1"] + `,` + peers["PC2"] + `,` + peers["PC3"] + `]}`}
		}
		for id, body := range peers {
			if strings.HasPrefix(c.Target, "/api/peers/"+id) {
				return routetest.Reply{Status: 200, Body: body}
			}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	w := routetest.New(t, routetest.Options{
		DB: db, API: api, Roles: roles,
		Config: func(cfg *config.Config) { cfg.LangDir = langDir },
	})
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`,
		`INSERT INTO org_devices (org_id, device_id) VALUES ('acme', 'PC1'), ('globex', 'PC3')`,
		`INSERT INTO org_users (id, org_id, username, password_hash, role, server_user_id) VALUES ('u1', 'acme', 'e2e_operator', 'x', 'admin', 5), ('u2', 'globex', 'e2e_viewer', 'x', 'user', 6)`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return w
}

type answer struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
	Code    string          `json:"code"`
	Count   int             `json:"count"`
}

func read(t *testing.T, a routetest.Answer) answer {
	t.Helper()
	var out answer
	if err := json.Unmarshal([]byte(a.Body), &out); err != nil {
		t.Fatalf("answer %d %q: %v", a.Status, a.Body, err)
	}
	return out
}

func mustDo(t *testing.T, a *routetest.Agent, status int, method, target, body string) answer {
	t.Helper()
	got := a.Do(method, target, body)
	if got.Status != status {
		t.Fatalf("%s %s: %d %s", method, target, got.Status, got.Body)
	}
	return read(t, got)
}

type fieldOut struct {
	ID         int64  `json:"id"`
	Key        string `json:"key"`
	OrgID      string `json:"org_id"`
	Restricted bool   `json:"restricted"`
	Value      any    `json:"value"`
}

func keys(t *testing.T, data json.RawMessage) []string {
	t.Helper()
	var d struct {
		Fields []fieldOut `json:"fields"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range d.Fields {
		out = append(out, f.Key)
	}
	return out
}

func createField(t *testing.T, a *routetest.Agent, body string) fieldOut {
	t.Helper()
	got := mustDo(t, a, 201, "POST", "/api/device-fields", body)
	var d struct {
		Field fieldOut `json:"field"`
	}
	_ = json.Unmarshal(got.Data, &d)
	return d.Field
}

// setup makes a public field, a restricted one and one of Acme, and gives
// PC1 and PC3 values of them.
func setup(t *testing.T, w *routetest.World) {
	admin := w.As("super_admin")
	createField(t, admin, `{"key":"customer","label":"Customer","type":"text"}`)
	createField(t, admin, `{"key":"price","label":"Contract price","type":"number","restricted":true}`)
	createField(t, admin, `{"key":"acme_site","label":"Acme site","type":"text","org_id":"acme"}`)
	mustDo(t, admin, 200, "PUT", "/api/devices/PC1/fields", `{"values":{"customer":"Acme","price":120,"acme_site":"Berlin"}}`)
	mustDo(t, admin, 200, "PUT", "/api/devices/PC3/fields", `{"values":{"customer":"Globex","price":80}}`)
}

// An account without "See restricted device fields" never gets a
// restricted value, and a filter by a restricted field is refused like a
// filter by a key that doesn't exist, so it can't tell which devices
// match.
func TestRestrictedValuesNeverLeave(t *testing.T) {
	w := newWorld(t, nil)
	setup(t, w)
	viewer := w.As("viewer") // no device.fields_restricted, member of Globex

	list := mustDo(t, viewer, 200, "GET", "/api/device-fields", "")
	if strings.Contains(string(list.Data), "price") {
		t.Fatalf("the field list names the restricted field: %s", list.Data)
	}
	for _, target := range []string{"/api/devices/PC3/fields", "/api/device-fields/values", "/api/device-fields/values?device=PC3"} {
		got := viewer.Do("GET", target, "")
		if got.Status != 200 || strings.Contains(got.Body, "price") || strings.Contains(got.Body, `:80`) {
			t.Fatalf("%s: %d %s", target, got.Status, got.Body)
		}
	}
	restricted := viewer.Do("GET", "/api/device-fields/values?f=price:min:100", "")
	unknown := viewer.Do("GET", "/api/device-fields/values?f=nosuch:min:100", "")
	if restricted.Status != 400 || read(t, restricted).Code != "device_field_unknown_field" {
		t.Fatalf("filter by the restricted field: %d %s", restricted.Status, restricted.Body)
	}
	if strings.ReplaceAll(restricted.Body, "price", "nosuch") != unknown.Body {
		t.Fatalf("the refusals differ:\n%s\n%s", restricted.Body, unknown.Body)
	}
	if got := viewer.Do("PUT", "/api/devices/PC3/fields", `{"values":{"price":1}}`); got.Status != 403 {
		t.Fatalf("viewer sets a value: %d %s", got.Status, got.Body)
	}

	// global_admin has the permission and sees it
	global := w.As("global_admin")
	got := mustDo(t, global, 200, "GET", "/api/device-fields/values?f=price:min:100", "")
	if !strings.Contains(string(got.Data), `"price":120`) || strings.Contains(string(got.Data), "PC3") {
		t.Fatalf("global admin filters by price: %s", got.Data)
	}

	// The audit log has that the restricted value changed, never the value
	var restrictedRows int
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, "device_field_value_changed|") && strings.Contains(row, `"price"`) {
			restrictedRows++
			if strings.Contains(row, `"120"`) || strings.Contains(row, `"80"`) {
				t.Errorf("the audit log holds a restricted value: %s", row)
			}
		}
	}
	if restrictedRows != 2 {
		t.Errorf("%d audit entries of the restricted field, want 2", restrictedRows)
	}
}

// An organization's fields are invisible to accounts of other
// organizations, and only apply to the organization's devices.
func TestOrganizationFields(t *testing.T) {
	w := newWorld(t, routetest.Overrides{"viewer": {"device.fields_restricted": true}})
	setup(t, w)
	viewer := w.As("viewer") // Globex member
	operator := w.As("operator")

	if ks := keys(t, mustDo(t, viewer, 200, "GET", "/api/device-fields", "").Data); strings.Join(ks, ",") != "customer,price" {
		t.Fatalf("Globex member lists %v", ks)
	}
	if got := viewer.Do("GET", "/api/devices/PC1/fields", ""); got.Status != 200 || strings.Contains(got.Body, "Berlin") || strings.Contains(got.Body, "acme_site") {
		t.Fatalf("Globex member reads PC1: %d %s", got.Status, got.Body)
	}
	if got := viewer.Do("GET", "/api/device-fields/values?f=acme_site:eq:Berlin", ""); got.Status != 400 {
		t.Fatalf("Globex member filters by Acme's field: %d %s", got.Status, got.Body)
	}
	if got := viewer.Do("GET", "/api/device-fields/values", ""); strings.Contains(got.Body, "Berlin") {
		t.Fatalf("Globex member reads Acme's value: %s", got.Body)
	}
	// The Acme admin sees it on PC1 and not on PC2, and can't set it there
	if got := operator.Do("GET", "/api/devices/PC1/fields", ""); !strings.Contains(got.Body, "Berlin") {
		t.Fatalf("Acme admin reads PC1: %s", got.Body)
	}
	if got := operator.Do("GET", "/api/devices/PC2/fields", ""); strings.Contains(got.Body, "acme_site") {
		t.Fatalf("Acme's field on PC2: %s", got.Body)
	}
	if got := operator.Do("PUT", "/api/devices/PC2/fields", `{"values":{"acme_site":"Hamburg"}}`); got.Status != 400 {
		t.Fatalf("Acme's field set on PC2: %d %s", got.Status, got.Body)
	}
	createField(t, w.As("super_admin"), `{"key":"acme_room","label":"Room","type":"text","org_id":"acme"}`)
	// Bulk on an Acme field skips devices outside Acme
	got := mustDo(t, operator, 200, "POST", "/api/device-fields/bulk", `{"devices":["PC1","PC2"],"key":"acme_room","value":"2.14"}`)
	if !strings.Contains(string(got.Data), `"changed":1`) || !strings.Contains(string(got.Data), `"skipped":["PC2"]`) {
		t.Fatalf("bulk: %s", got.Data)
	}
}

// The owners and admins of an organization define its fields (#983): the
// Acme admin, a technician, creates, changes, orders and deletes Acme's.
// Everything else stays closed to them: Globex's fields, also as a plain
// member there, and the server's.
func TestOrganizationAdminsDefineTheirOwnFields(t *testing.T) {
	w := newWorld(t, nil)
	admin, operator := w.As("super_admin"), w.As("operator")
	if _, err := w.DB.Exec(context.Background(), `INSERT INTO org_users (id, org_id, username, password_hash, role, server_user_id) VALUES ('u3', 'globex', 'e2e_operator', 'x', 'user', 5)`); err != nil {
		t.Fatal(err)
	}
	server := createField(t, admin, `{"key":"customer","label":"Customer","type":"text"}`)
	globex := createField(t, admin, `{"key":"desk","label":"Desk","type":"text","org_id":"globex"}`)

	for _, role := range []string{"admin", "owner"} {
		if _, err := w.DB.Exec(context.Background(), `UPDATE org_users SET role = ? WHERE id = 'u1'`, role); err != nil {
			t.Fatal(err)
		}
		room := createField(t, operator, `{"key":"room","label":"Room","type":"text","org_id":"acme"}`)
		floor := createField(t, operator, `{"key":"floor","label":"Floor","type":"text","org_id":"acme"}`)
		mustDo(t, operator, 200, "PATCH", "/api/device-fields/"+itoa(room.ID), `{"label":"Office"}`)
		list := mustDo(t, operator, 200, "PUT", "/api/device-fields/order", `{"org_id":"acme","ids":[`+itoa(floor.ID)+`,`+itoa(room.ID)+`]}`)
		if ks := strings.Join(keys(t, list.Data), ","); ks != "customer,floor,room,desk" {
			t.Fatalf("%s: order %s", role, ks)
		}
		if !strings.Contains(string(list.Data), `"can_manage_server":false`) || !strings.Contains(string(list.Data), `"managed_orgs":["acme"]`) {
			t.Fatalf("%s: %s", role, list.Data)
		}
		for _, f := range []fieldOut{room, floor} {
			mustDo(t, operator, 200, "DELETE", "/api/device-fields/"+itoa(f.ID), "")
		}
	}

	for _, c := range [][3]string{
		{"POST", "/api/device-fields", `{"key":"x","label":"X","type":"text"}`},
		{"POST", "/api/device-fields", `{"key":"x","label":"X","type":"text","org_id":"globex"}`},
		{"PATCH", "/api/device-fields/" + itoa(server.ID), `{"label":"X"}`},
		{"PATCH", "/api/device-fields/" + itoa(globex.ID), `{"label":"X"}`},
		{"PUT", "/api/device-fields/order", `{"ids":[` + itoa(server.ID) + `]}`},
		{"PUT", "/api/device-fields/order", `{"org_id":"globex","ids":[` + itoa(globex.ID) + `]}`},
		{"DELETE", "/api/device-fields/" + itoa(server.ID) + "?confirm=true", ""},
		{"DELETE", "/api/device-fields/" + itoa(globex.ID) + "?confirm=true", ""},
		{"GET", "/api/device-fields/tag-conversion", ""},
		{"POST", "/api/device-fields/tag-conversion", `{"fields":[{"name":"room"}]}`},
	} {
		if got := operator.Do(c[0], c[1], c[2]); got.Status != 403 || read(t, got).Code != "device_field_forbidden" || strings.Contains(got.Body, "this device") {
			t.Errorf("Acme's owner %s %s %s: %d %s", c[0], c[1], c[2], got.Status, got.Body)
		}
	}
}

// An organization's admin without "See restricted device fields" sees a
// restricted field's definition, never its values: they can't open the
// field to read them, nor try types and lists, whose refusal counts the
// values that don't fit. An account that sees the values can.
func TestOrganizationAdminsKeepRestrictedFieldsClosed(t *testing.T) {
	w := newWorld(t, nil)
	price := createField(t, w.As("super_admin"), `{"key":"price","label":"Price","type":"number","org_id":"acme","restricted":true}`)
	operator := w.As("operator")
	path := "/api/device-fields/" + itoa(price.ID)
	mustDo(t, w.As("super_admin"), 200, "PUT", "/api/devices/PC1/fields", `{"values":{"price":120}}`)
	tier := createField(t, w.As("super_admin"), `{"key":"tier","label":"Tier","type":"choice","org_id":"acme","restricted":true,"choices":[{"label":"Gold"},{"label":"Silver"}]}`)
	mustDo(t, w.As("super_admin"), 200, "PUT", "/api/devices/PC1/fields", `{"values":{"tier":"Gold"}}`)
	list := "/api/device-fields/" + itoa(tier.ID)
	for _, c := range [][2]string{
		{path, `{"restricted":false}`},
		{path, `{"type":"choice","choices":[{"label":"120"}]}`},
		{path, `{"type":"date"}`},
		{path, `{"type":"text"}`},
		{list, `{"choices":[{"id":1,"label":"Gold"}]}`},
		{list, `{"choices":[{"id":2,"label":"Silver"}]}`},
		{list, `{"choices":[{"id":1,"label":"Gold"},{"id":2,"label":"Silver"},{"label":"Bronze"}]}`},
		{list, `{"multiple":true}`},
	} {
		got := operator.Do("PATCH", c[0], c[1])
		if a := read(t, got); got.Status != 403 || a.Code != "device_field_restricted_change" || a.Count != 0 {
			t.Errorf("%s: %d %s, want 403 without a count", c[1], got.Status, got.Body)
		}
	}
	// What the form sends along unchanged is no change
	mustDo(t, operator, 200, "PATCH", path, `{"label":"Contract price","type":"number","restricted":true}`)
	mustDo(t, operator, 200, "PATCH", list, `{"label":"Level","type":"choice","multiple":false,"choices":[{"id":1,"label":"Gold"},{"id":2,"label":"Silver"}]}`)
	if got := w.As("super_admin").Do("PATCH", list, `{"choices":[{"id":2,"label":"Silver"}]}`); got.Status != 409 || read(t, got).Count != 1 {
		t.Errorf("an account that sees the values: %d %s, want 409 with the count", got.Status, got.Body)
	}
}

// A type change that doesn't fit the stored values is refused with their
// count and changes nothing; deleting a field with values needs a
// confirmation and says how many devices have one.
func TestTypeChangeAndDelete(t *testing.T) {
	w := newWorld(t, nil)
	admin := w.As("super_admin")
	asset := createField(t, admin, `{"key":"asset","label":"Asset number","type":"text"}`)
	mustDo(t, admin, 200, "POST", "/api/device-fields/bulk", `{"devices":["PC1","PC2"],"key":"asset","value":"AX-1"}`)
	// Without a value and without clear nothing says the values may go
	if got := mustDo(t, admin, 400, "POST", "/api/device-fields/bulk", `{"devices":["PC1","PC2"],"key":"asset"}`); got.Code != "device_field_bad_body" {
		t.Errorf("a bulk change without a value: %+v, want device_field_bad_body", got)
	}
	mustDo(t, admin, 200, "PUT", "/api/devices/PC3/fields", `{"values":{"asset":"42"}}`)

	path := "/api/device-fields/" + itoa(asset.ID)
	got := admin.Do("PATCH", path, `{"type":"number"}`)
	if a := read(t, got); got.Status != 409 || a.Code != "device_field_type_misfit" || a.Count != 2 {
		t.Fatalf("type change: %d %s", got.Status, got.Body)
	}
	if v := mustDo(t, admin, 200, "GET", "/api/devices/PC1/fields", ""); !strings.Contains(string(v.Data), `"type":"text"`) || !strings.Contains(string(v.Data), `"value":"AX-1"`) {
		t.Fatalf("after the refused change: %s", v.Data)
	}

	got = admin.Do("DELETE", path, "")
	if a := read(t, got); got.Status != 409 || a.Code != "device_field_has_values" || a.Count != 3 {
		t.Fatalf("delete without confirm: %d %s", got.Status, got.Body)
	}
	mustDo(t, admin, 200, "DELETE", path+"?confirm=true", "")
	if got := admin.Do("GET", path, ""); got.Status != 404 {
		t.Fatalf("after delete: %d %s", got.Status, got.Body)
	}
	var n int
	if err := w.DB.QueryRow(context.Background(), `SELECT COUNT(*) FROM device_field_values`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d values left (%v)", n, err)
	}
	found := false
	for _, row := range w.AuditRows() {
		if strings.Contains(row, "device_field_deleted") && strings.Contains(row, "values of 3 device(s)") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no audit entry of the delete: %v", w.AuditRows())
	}
}

// Values are checked against the type, a required field can't be
// cleared, and every change is in the audit log with old and new value.
func TestSetValues(t *testing.T) {
	w := newWorld(t, nil)
	admin := w.As("global_admin")
	createField(t, admin, `{"key":"until","label":"Warranty until","type":"date","required":true}`)
	createField(t, admin, `{"key":"tier","label":"Tier","type":"choice","multiple":true,"choices":[{"label":"Gold"},{"label":"Silver"}]}`)
	if got := admin.Do("PUT", "/api/devices/PC2/fields", `{"values":{"until":"soon"}}`); got.Status != 400 || read(t, got).Code != "device_field_value_misfit" {
		t.Fatalf("a date that isn't one: %d %s", got.Status, got.Body)
	}
	mustDo(t, admin, 200, "PUT", "/api/devices/PC2/fields", `{"values":{"until":"2027-03-31","tier":["gold","Silver"]}}`)
	if got := admin.Do("PUT", "/api/devices/PC2/fields", `{"values":{"until":null}}`); got.Status != 400 || read(t, got).Code != "device_field_required" {
		t.Fatalf("clearing a required field: %d %s", got.Status, got.Body)
	}
	v := mustDo(t, admin, 200, "PUT", "/api/devices/PC2/fields", `{"values":{"until":"2027-04-30","tier":"Gold"}}`)
	if !strings.Contains(string(v.Data), `"value":["Gold"]`) {
		t.Fatalf("after the change: %s", v.Data)
	}
	want := `Device field \"until\" of device PC2: \"2027-03-31\" to \"2027-04-30\"`
	found := false
	for _, row := range w.AuditRows() {
		if strings.Contains(row, want) || strings.Contains(row, strings.ReplaceAll(want, `\"`, `"`)) {
			found = true
		}
	}
	if !found {
		t.Fatalf("audit log lacks %s: %v", want, w.AuditRows())
	}
	if got := admin.Do("PUT", "/api/devices/NOPE/fields", `{"values":{}}`); got.Status != 404 && got.Status != 403 {
		t.Fatalf("unknown device: %d %s", got.Status, got.Body)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// Acme and Globex may each have a field with one key. Setting it by key,
// on one device or in bulk, sets the field of each device's own
// organization.
func TestSetAKeyOfTwoOrganizations(t *testing.T) {
	w := newWorld(t, nil)
	admin := w.As("super_admin")
	createField(t, admin, `{"key":"site","label":"Acme site","type":"text","org_id":"acme"}`)
	createField(t, admin, `{"key":"site","label":"Globex site","type":"text","org_id":"globex"}`)
	mustDo(t, admin, 200, "PUT", "/api/devices/PC3/fields", `{"values":{"site":"Paris"}}`)
	got := mustDo(t, admin, 200, "POST", "/api/device-fields/bulk", `{"devices":["PC1","PC2","PC3"],"key":"site","value":"Berlin"}`)
	var d struct {
		Changed int      `json:"changed"`
		Skipped []string `json:"skipped"`
	}
	if err := json.Unmarshal(got.Data, &d); err != nil || d.Changed != 2 || len(d.Skipped) != 1 || d.Skipped[0] != "PC2" {
		t.Fatalf("bulk: %s", got.Data)
	}
	for _, id := range []string{"PC1", "PC3"} {
		values := mustDo(t, admin, 200, "GET", "/api/devices/"+id+"/fields", "")
		if !strings.Contains(string(values.Data), `"value":"Berlin"`) {
			t.Errorf("%s: %s", id, values.Data)
		}
	}
}

// An account outside the admin roles with server.config and
// device.fields_edit defines the server's fields and an organization's,
// as Settings › Device fields shows it the tab (round 2, finding 2).
func TestServerConfigDefinesFields(t *testing.T) {
	w := newWorld(t, routetest.Overrides{"viewer": {"server.config": true, "device.fields_edit": true}})
	setup(t, w)
	viewer := w.As("viewer")
	createField(t, viewer, `{"key":"room","label":"Room","type":"text"}`)
	createField(t, viewer, `{"key":"acme_floor","label":"Floor","type":"text","org_id":"acme"}`)
	if got := mustDo(t, viewer, 200, "GET", "/api/device-fields", ""); !strings.Contains(string(got.Data), `"can_manage_server":true`) {
		t.Fatalf("server.config with device.fields_edit: %s", got.Data)
	}
	// server.config alone defines nothing
	w = newWorld(t, routetest.Overrides{"viewer": {"server.config": true}})
	setup(t, w)
	if got := w.As("viewer").Do("POST", "/api/device-fields", `{"key":"room","label":"Room","type":"text"}`); got.Status != 403 {
		t.Fatalf("server.config without device.fields_edit: %d %s", got.Status, got.Body)
	}
}
