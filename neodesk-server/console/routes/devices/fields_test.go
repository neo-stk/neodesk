package devices_test

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// fieldWorld is a console whose API server has four computers and one
// RDP target: PC1 and PC4 in Acme, PC3 in Globex, PC2 in no organization.
// The operator (e2e_operator) is an admin of Acme, the viewer a member of
// Globex. Every device has the same last contact, so the default order is
// the API server's.
func fieldWorld(t *testing.T, roles routetest.Overrides) *routetest.World {
	t.Helper()
	api := routetest.NewAPI()
	peers := `{"id":"PC1","hostname":"pc-one"},{"id":"PC2","hostname":"pc-two"},{"id":"PC3","hostname":"pc-three"},{"id":"PC4","hostname":"pc-four"}`
	api.Fallback = func(c routetest.Call) routetest.Reply {
		switch {
		case c.Target == "/api/peers" || strings.HasPrefix(c.Target, "/api/peers?"):
			return routetest.Reply{Status: 200, Body: `{"peers":[` + peers + `]}`}
		case strings.HasPrefix(c.Target, "/api/remote-targets"):
			return routetest.Reply{Status: 200, Body: `{"targets":[{"id":"rt_1","name":"rdp-box","protocol":"rdp"}]}`}
		case strings.HasPrefix(c.Target, "/api/peers/"):
			id := strings.TrimPrefix(c.Target, "/api/peers/")
			return routetest.Reply{Status: 200, Body: `{"id":"` + id + `","hostname":"h"}`}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	w := routetest.New(t, routetest.Options{DB: db, API: api, Roles: roles, Config: nodeLanguages})
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`,
		`INSERT INTO org_devices (org_id, device_id) VALUES ('acme', 'PC1'), ('acme', 'PC4'), ('globex', 'PC3')`,
		`INSERT INTO org_users (id, org_id, username, password_hash, role, server_user_id) VALUES ('u1', 'acme', 'e2e_operator', 'x', 'admin', 5), ('u2', 'globex', 'e2e_viewer', 'x', 'user', 6)`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	admin := w.As("super_admin")
	for _, body := range []string{
		`{"key":"customer","label":"Customer","type":"text"}`,
		`{"key":"seats","label":"Seats","type":"number"}`,
		`{"key":"until","label":"Warranty until","type":"date"}`,
		`{"key":"managed","label":"Managed","type":"yesno"}`,
		`{"key":"tier","label":"Tier","type":"choice","choices":[{"label":"Gold"},{"label":"Silver"},{"label":"Bronze"}]}`,
		`{"key":"secret","label":"Contract code","type":"text","restricted":true}`,
		`{"key":"acme_site","label":"Acme site","type":"text","org_id":"acme"}`,
		`{"key":"region","label":"Region","type":"text","default":"Nordwest"}`,
	} {
		if got := admin.Do("POST", "/api/device-fields", body); got.Status != 201 {
			t.Fatalf("create %s: %d %s", body, got.Status, got.Body)
		}
	}
	for device, values := range map[string]string{
		"PC1": `{"customer":"Acme Berlin","seats":120,"until":"2027-01-01","managed":true,"tier":"Silver","secret":"zebra-77","acme_site":"Kreuzberg","region":"Ost"}`,
		"PC2": `{"customer":"Initech","seats":9,"until":"2026-12-01","managed":false,"tier":"Gold","secret":"apple-12"}`,
		"PC3": `{"customer":"Globex","seats":10,"until":"2026-09-30","tier":"Bronze"}`,
	} {
		if got := admin.Do("PUT", "/api/devices/"+device+"/fields", `{"values":`+values+`}`); got.Status != 200 {
			t.Fatalf("set %s: %d %s", device, got.Status, got.Body)
		}
	}
	return w
}

type listed struct {
	ID     string                     `json:"id"`
	Fields map[string]json.RawMessage `json:"fields"`
	Has    bool                       `json:"-"`
}

type listAnswer struct {
	Status int
	Body   string
	IDs    []string
	ByID   map[string]listed
	Code   string
}

// list asks for GET /api/devices with the query and reads the answer.
func list(t *testing.T, a *routetest.Agent, query string) listAnswer {
	t.Helper()
	got := a.Do("GET", "/api/devices?"+query, "")
	out := listAnswer{Status: got.Status, Body: got.Body, ByID: map[string]listed{}}
	var body struct {
		Code string `json:"code"`
		Data struct {
			Devices []json.RawMessage `json:"devices"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(got.Body), &body); err != nil {
		t.Fatalf("%s: %d %s", query, got.Status, got.Body)
	}
	out.Code = body.Code
	for _, raw := range body.Data.Devices {
		var d listed
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		var keys map[string]json.RawMessage
		_ = json.Unmarshal(raw, &keys)
		_, d.Has = keys["fields"]
		out.IDs = append(out.IDs, d.ID)
		out.ByID[d.ID] = d
	}
	return out
}

func mustList(t *testing.T, a *routetest.Agent, query string) listAnswer {
	t.Helper()
	got := list(t, a, query)
	if got.Status != 200 {
		t.Fatalf("GET /api/devices?%s: %d %s", query, got.Status, got.Body)
	}
	return got
}

func q(pairs ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		v.Add(pairs[i], pairs[i+1])
	}
	return v.Encode()
}

func wantIDs(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got == nil {
		got = []string{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}

// Each device carries the values of the fields the account sees, the
// default where it has no value; remote targets have none.
func TestListGivesFieldValues(t *testing.T) {
	w := fieldWorld(t, nil)
	got := mustList(t, w.As("super_admin"), "")
	pc1 := got.ByID["PC1"].Fields
	for key, want := range map[string]string{
		"customer": `"Acme Berlin"`, "seats": `120`, "until": `"2027-01-01"`, "managed": `true`,
		"tier": `"Silver"`, "secret": `"zebra-77"`, "acme_site": `"Kreuzberg"`, "region": `"Ost"`,
	} {
		if string(pc1[key]) != want {
			t.Errorf("PC1 %s = %s, want %s", key, pc1[key], want)
		}
	}
	if string(got.ByID["PC2"].Fields["region"]) != `"Nordwest"` {
		t.Errorf("PC2 has no default region: %v", got.ByID["PC2"].Fields)
	}
	// Acme's field: null on Acme's PC4 without a value, absent on PC2
	if v, ok := got.ByID["PC4"].Fields["acme_site"]; !ok || string(v) != "null" {
		t.Errorf("PC4 acme_site = %q (%v), want null", v, ok)
	}
	if _, ok := got.ByID["PC2"].Fields["acme_site"]; ok {
		t.Errorf("PC2 has Acme's field: %v", got.ByID["PC2"].Fields)
	}
	if rt := got.ByID["rt_1"]; len(rt.Fields) != 0 {
		t.Errorf("the remote target has values: %v", rt.Fields)
	}
}

// A server without fields answers as before: no "fields" on the devices.
func TestListWithoutFields(t *testing.T) {
	w := fieldWorld(t, nil)
	admin := w.As("super_admin")
	for _, id := range []string{"1", "2", "3", "4", "5", "6", "7", "8"} {
		if got := admin.Do("DELETE", "/api/device-fields/"+id+"?confirm=true", ""); got.Status != 200 {
			t.Fatalf("delete %s: %d %s", id, got.Status, got.Body)
		}
	}
	got := mustList(t, admin, "")
	for id, d := range got.ByID {
		if d.Has {
			t.Errorf("%s has fields: %s", id, got.Body)
		}
	}
}

// Filters compare numbers and dates as numbers and dates, text in any
// letter case, and combine; remote targets meet no condition.
func TestListFiltersByFields(t *testing.T) {
	w := fieldWorld(t, nil)
	admin := w.As("super_admin")
	for _, c := range []struct {
		filters []string
		want    []string
	}{
		{[]string{"seats:min:10"}, []string{"PC1", "PC3"}},
		{[]string{"seats:max:10"}, []string{"PC2", "PC3"}},
		{[]string{"until:min:2026-12-01", "until:max:2027-01-31"}, []string{"PC1", "PC2"}},
		{[]string{"customer:contains:ACME"}, []string{"PC1"}},
		{[]string{"customer:eq:globex"}, []string{"PC3"}},
		{[]string{"managed:eq:no"}, []string{"PC2"}},
		{[]string{"tier:eq:gold"}, []string{"PC2"}},
		{[]string{"managed:empty"}, []string{"PC3", "PC4"}},
		{[]string{"customer:notempty", "seats:min:10", "tier:eq:Bronze"}, []string{"PC3"}},
		{[]string{"region:eq:nordwest"}, []string{"PC2", "PC3", "PC4"}},
		{[]string{"acme_site:empty"}, []string{"PC4"}},
	} {
		pairs := []string{"sort_by", "id", "sort_order", "asc"}
		for _, f := range c.filters {
			pairs = append(pairs, "f", f)
		}
		wantIDs(t, strings.Join(c.filters, " "), mustList(t, admin, q(pairs...)).IDs, c.want...)
	}
	// Combined with the search and the status
	wantIDs(t, "search and filter", mustList(t, admin, q("search", "pc-t", "f", "seats:max:10", "sort_by", "id", "sort_order", "asc")).IDs, "PC2", "PC3")

	for _, f := range []string{"nosuch:eq:x", "seats:contains:1", "seats:min:many", "tier:eq:Platinum", "broken"} {
		got := list(t, admin, q("f", f))
		if got.Status != 400 || !strings.HasPrefix(got.Code, "device_field_") {
			t.Errorf("f=%s: %d %s", f, got.Status, got.Body)
		}
	}
}

// sort_by=field.<key> orders by the typed value, devices without one last
// in both directions.
func TestListSortsByField(t *testing.T) {
	w := fieldWorld(t, nil)
	admin := w.As("super_admin")
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"sort_by=field.seats&sort_order=asc", []string{"PC2", "PC3", "PC1", "PC4", "rt_1"}},
		{"sort_by=field.seats&sort_order=desc", []string{"PC1", "PC3", "PC2", "PC4", "rt_1"}},
		{"sort_by=field.until&sort_order=asc", []string{"PC3", "PC2", "PC1", "PC4", "rt_1"}},
		{"sort_by=field.customer&sort_order=asc", []string{"PC1", "PC3", "PC2", "PC4", "rt_1"}},
		// Choices in the order of the list: Gold, Silver, Bronze
		{"sort_by=field.tier&sort_order=asc", []string{"PC2", "PC1", "PC3", "PC4", "rt_1"}},
		{"sort_by=field.managed&sort_order=desc", []string{"PC1", "PC2", "PC3", "PC4", "rt_1"}},
	} {
		wantIDs(t, c.query, mustList(t, admin, c.query).IDs, c.want...)
	}
}

// The search finds text, long text and link values the account sees,
// and defaults.
func TestListSearchFindsFieldValues(t *testing.T) {
	w := fieldWorld(t, nil)
	admin := w.As("super_admin")
	wantIDs(t, "search initech", mustList(t, admin, "search=INITECH").IDs, "PC2")
	wantIDs(t, "search kreuz", mustList(t, admin, "search=kreuz").IDs, "PC1")
	wantIDs(t, "search default", mustList(t, admin, "search=nordwest&sort_by=id&sort_order=asc").IDs, "PC2", "PC3", "PC4")
	wantIDs(t, "search hostname still", mustList(t, admin, "search=pc-four").IDs, "PC4")
	// Numbers are not text
	wantIDs(t, "search number", mustList(t, admin, "search=120").IDs)
}

// An account without "See restricted device fields" never gets a
// restricted value: not in the list, not through the search, and a filter
// or a sort by the restricted field tells it nothing.
func TestListRestrictedFieldsNeverLeave(t *testing.T) {
	w := fieldWorld(t, nil)
	admin := w.As("super_admin")
	viewer := w.As("viewer") // no device.fields_restricted

	all := mustList(t, viewer, "")
	if strings.Contains(all.Body, "zebra") || strings.Contains(all.Body, "apple-12") || strings.Contains(all.Body, `"secret"`) {
		t.Fatalf("the list holds the restricted field: %s", all.Body)
	}
	if len(all.ByID["PC1"].Fields) == 0 {
		t.Fatalf("the viewer gets no values at all: %s", all.Body)
	}

	wantIDs(t, "admin searches the restricted value", mustList(t, admin, "search=zebra").IDs, "PC1")
	wantIDs(t, "viewer searches the restricted value", mustList(t, viewer, "search=zebra").IDs)

	for _, op := range []string{"eq:zebra-77", "contains:zeb", "empty", "notempty"} {
		restricted := list(t, viewer, q("f", "secret:"+op))
		unknown := list(t, viewer, q("f", "nosecret:"+op))
		if restricted.Status != 400 || restricted.Code != "device_field_unknown_field" {
			t.Errorf("viewer filters by secret:%s: %d %s", op, restricted.Status, restricted.Body)
		}
		if strings.ReplaceAll(restricted.Body, "nosecret", "secret") != strings.ReplaceAll(unknown.Body, "nosecret", "secret") {
			t.Errorf("secret:%s is refused unlike a key that doesn't exist:\n%s\n%s", op, restricted.Body, unknown.Body)
		}
	}
	wantIDs(t, "admin filters by secret", mustList(t, admin, q("f", "secret:notempty", "sort_by", "id", "sort_order", "asc")).IDs, "PC1", "PC2")

	// A sort by it is ignored like one by a key that doesn't exist
	adminOrder := mustList(t, admin, "sort_by=field.secret&sort_order=asc").IDs
	wantIDs(t, "admin sorts by secret", adminOrder, "PC2", "PC1", "PC3", "PC4", "rt_1")
	unknownOrder := mustList(t, viewer, "sort_by=field.nosuch&sort_order=asc").IDs
	wantIDs(t, "viewer sorts by secret", mustList(t, viewer, "sort_by=field.secret&sort_order=asc").IDs, unknownOrder...)
}

// An organization's field is invisible outside the organization: not in
// the list, refused in a filter, not found by the search.
func TestListOrganizationFields(t *testing.T) {
	w := fieldWorld(t, routetest.Overrides{"viewer": {"device.fields_restricted": true}})
	viewer := w.As("viewer") // Globex member
	operator := w.As("operator")
	if got := mustList(t, viewer, ""); strings.Contains(got.Body, "acme_site") || strings.Contains(got.Body, "Kreuzberg") {
		t.Fatalf("Globex member reads Acme's field: %s", got.Body)
	}
	if got := list(t, viewer, q("f", "acme_site:empty")); got.Status != 400 {
		t.Errorf("Globex member filters by Acme's field: %d %s", got.Status, got.Body)
	}
	wantIDs(t, "Globex member searches Acme's value", mustList(t, viewer, "search=kreuzberg").IDs)
	wantIDs(t, "Acme admin searches Acme's value", mustList(t, operator, "search=kreuzberg").IDs, "PC1")
	wantIDs(t, "Acme admin filters", mustList(t, operator, q("f", "acme_site:notempty")).IDs, "PC1")
}
