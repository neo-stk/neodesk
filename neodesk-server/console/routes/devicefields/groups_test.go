package devicefields_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
)

type groupOut struct {
	GUID         string   `json:"guid"`
	Name         string   `json:"name"`
	SourceType   string   `json:"source_type"`
	TagFilter    string   `json:"tag_filter"`
	FieldFilter  []string `json:"field_filter"`
	Hidden       int      `json:"field_filter_hidden_count"`
	FilterLocked bool     `json:"filter_locked"`
	MemberCount  int      `json:"member_count"`
}

func saveGroup(t *testing.T, a *routetest.Agent, status int, body string) groupOut {
	t.Helper()
	got := mustDo(t, a, status, "POST", "/api/device-groups", body)
	var g groupOut
	_ = json.Unmarshal(got.Data, &g)
	return g
}

func groupNamed(t *testing.T, a *routetest.Agent, name string) (groupOut, string) {
	t.Helper()
	got := a.Do("GET", "/api/device-groups", "")
	if got.Status != 200 {
		t.Fatalf("list groups: %d %s", got.Status, got.Body)
	}
	var d struct {
		Groups []groupOut `json:"groups"`
	}
	_ = json.Unmarshal(read(t, got).Data, &d)
	for _, g := range d.Groups {
		if g.Name == name {
			return g, got.Body
		}
	}
	t.Fatalf("no group %q in %s", name, got.Body)
	return groupOut{}, ""
}

// A field group takes in the devices whose values meet its filter, judged
// with every field, whoever looks. Only an account that sees every field
// of the filter sets it; the others see the group without the conditions
// they can't see and may rename it, but not change its filter or kind.
func TestFieldGroupsKeepRestrictedFieldsHidden(t *testing.T) {
	w := newWorld(t, nil)
	setup(t, w)
	admin := w.As("super_admin")
	operator := w.As("operator") // no device.fields_restricted

	// The operator can't name the restricted field, and can't tell it from
	// one that doesn't exist
	restricted := operator.Do("POST", "/api/device-groups", `{"name":"Big","source_type":"field","field_filter":["price:min:100"]}`)
	unknown := operator.Do("POST", "/api/device-groups", `{"name":"Big","source_type":"field","field_filter":["nosuch:min:100"]}`)
	if restricted.Status != 400 || read(t, restricted).Code != "device_field_unknown_field" {
		t.Fatalf("operator makes a group by the restricted field: %d %s", restricted.Status, restricted.Body)
	}
	if strings.ReplaceAll(restricted.Body, "price", "nosuch") != unknown.Body {
		t.Fatalf("the refusals differ:\n%s\n%s", restricted.Body, unknown.Body)
	}
	if got := operator.Do("POST", "/api/device-groups", `{"name":"Empty","source_type":"field","field_filter":[]}`); got.Status != 400 || read(t, got).Code != "device_field_group_filter_required" {
		t.Fatalf("a field group without conditions: %d %s", got.Status, got.Body)
	}

	saved := saveGroup(t, admin, 200, `{"name":"Big contracts","source_type":"field","field_filter":[{"key":"customer","op":"notempty"},"price:min:100"]}`)
	if saved.SourceType != "field" || !reflect.DeepEqual(saved.FieldFilter, []string{"customer:notempty", "price:min:100"}) || saved.FilterLocked {
		t.Fatalf("saved %+v", saved)
	}
	g, _ := groupNamed(t, admin, "Big contracts")
	if g.MemberCount != 1 || g.Hidden != 0 || g.TagFilter != "customer:notempty\nprice:min:100" {
		t.Fatalf("the admin lists %+v", g)
	}

	// The operator sees the group and its member count, not the condition
	g, body := groupNamed(t, operator, "Big contracts")
	if g.MemberCount != 1 || g.Hidden != 1 || !g.FilterLocked || !reflect.DeepEqual(g.FieldFilter, []string{"customer:notempty"}) || g.TagFilter != "customer:notempty" {
		t.Fatalf("the operator lists %+v", g)
	}
	if strings.Contains(body, "price") || strings.Contains(body, "min:100") {
		t.Fatalf("the operator's list holds the restricted condition: %s", body)
	}
	members := mustDo(t, operator, 200, "GET", "/api/devices/PC1/groups", "")
	if !strings.Contains(string(members.Data), `"name":"Big contracts"`) || strings.Contains(string(members.Data), "price") {
		t.Fatalf("PC1's groups for the operator: %s", members.Data)
	}

	// The device list carries the field group on PC1, without its filter
	var list struct {
		Devices []struct {
			ID     string `json:"id"`
			Groups []struct {
				GUID       string `json:"guid"`
				SourceType string `json:"source_type"`
			} `json:"groups"`
		} `json:"devices"`
	}
	devices := operator.Do("GET", "/api/devices", "")
	_ = json.Unmarshal(read(t, devices).Data, &list)
	inGroup := map[string]bool{}
	for _, d := range list.Devices {
		for _, m := range d.Groups {
			if m.GUID == g.GUID && m.SourceType == "field" {
				inGroup[d.ID] = true
			}
		}
	}
	if !inGroup["PC1"] || len(inGroup) != 1 || strings.Contains(devices.Body, "price") {
		t.Fatalf("the device list's field group members: %v in %s", inGroup, devices.Body)
	}

	// Renaming with the filter as shown keeps the stored one
	renamed := saveGroup(t, operator, 200, `{"guid":"`+g.GUID+`","name":"Large contracts","source_type":"field","field_filter":["customer:notempty"]}`)
	if strings.Contains(renamed.TagFilter, "price") || renamed.Hidden != 1 {
		t.Fatalf("the rename answers %+v", renamed)
	}
	if g, _ := groupNamed(t, admin, "Large contracts"); g.TagFilter != "customer:notempty\nprice:min:100" || g.MemberCount != 1 {
		t.Fatalf("after the rename the admin lists %+v", g)
	}
	// Any other filter, or another kind, is refused
	for _, body := range []string{
		`{"guid":"` + g.GUID + `","name":"Large contracts","source_type":"field","field_filter":["customer:eq:Acme"]}`,
		`{"guid":"` + g.GUID + `","name":"Large contracts","source_type":"manual"}`,
		`{"guid":"` + g.GUID + `","name":"Large contracts","source_type":"tag","tag_filter":"x"}`,
	} {
		if got := operator.Do("POST", "/api/device-groups", body); got.Status != 403 || read(t, got).Code != "device_field_group_filter_locked" {
			t.Fatalf("%s: %d %s", body, got.Status, got.Body)
		}
	}
	if g, _ := groupNamed(t, admin, "Large contracts"); g.SourceType != "field" || g.TagFilter != "customer:notempty\nprice:min:100" {
		t.Fatalf("a refused change changed the group: %+v", g)
	}
}

// An organization's field selects only for members of the organization
// and the server-level roles, and only on its devices.
func TestFieldGroupsByOrganizationField(t *testing.T) {
	w := newWorld(t, routetest.Overrides{"viewer": {"device.edit": true}})
	setup(t, w)
	operator := w.As("operator") // admin of Acme
	viewer := w.As("viewer")     // member of Globex

	if got := viewer.Do("POST", "/api/device-groups", `{"name":"Berlin","source_type":"field","field_filter":["acme_site:eq:Berlin"]}`); got.Status != 400 || read(t, got).Code != "device_field_unknown_field" {
		t.Fatalf("a Globex member makes a group by Acme's field: %d %s", got.Status, got.Body)
	}
	saveGroup(t, operator, 200, `{"name":"Berlin","source_type":"field","field_filter":["acme_site:eq:Berlin"]}`)
	g, body := groupNamed(t, viewer, "Berlin")
	if g.Hidden != 1 || len(g.FieldFilter) != 0 || strings.Contains(body, "acme_site") || strings.Contains(body, "Berlin\\n") {
		t.Fatalf("the Globex member lists %+v: %s", g, body)
	}
	if g, _ := groupNamed(t, operator, "Berlin"); g.MemberCount != 1 || g.Hidden != 0 {
		t.Fatalf("the Acme admin lists %+v", g)
	}
}

// A field group with an access list closes the devices its filter takes
// in to everyone else, as a manual or tag group does.
func TestFieldGroupAccessListScopesDevices(t *testing.T) {
	w := newWorld(t, nil)
	setup(t, w)
	admin := w.As("super_admin")
	viewer := w.As("viewer")
	before := viewer.Do("GET", "/api/devices", "")
	if before.Status != 200 || !strings.Contains(before.Body, `"PC1"`) {
		t.Fatalf("before the group the viewer lists %d %s", before.Status, before.Body)
	}
	saveGroup(t, admin, 200, `{"name":"Acme only","source_type":"field","field_filter":["customer:eq:Acme"],"allowed_users":["e2e_operator"]}`)
	after := viewer.Do("GET", "/api/devices", "")
	if after.Status != 200 || strings.Contains(after.Body, `"PC1"`) || !strings.Contains(after.Body, `"PC3"`) {
		t.Fatalf("after the group the viewer lists %d %s", after.Status, after.Body)
	}
}

// A device stays in a field group closed to the account: values that take it
// out are refused on every way to set them, others are stored.
func TestValuesKeepClosedFieldGroups(t *testing.T) {
	w := newWorld(t, routetest.Overrides{"operator": {"device.fields_edit": true, "device.edit": true}})
	setup(t, w)
	admin, operator := w.As("super_admin"), w.As("operator")
	createField(t, admin, `{"key":"level","label":"Level","type":"number","default":5}`)
	for _, q := range []string{
		`INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-boss', 'Boss', '', '', 'field', 'customer:eq:acme')`,
		`INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-level', 'Level', '', '', 'field', 'level:min:5')`,
		`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 6 FROM device_groups WHERE guid IN ('g-boss', 'g-level')`,
		`INSERT INTO user_peer_grants (user_id, peer_id) VALUES (5, 'PC1'), (5, 'PC2')`,
	} {
		if _, err := w.DB.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, c := range []struct {
		who                *routetest.Agent
		method, path, body string
		status             int
	}{
		{operator, "PUT", "/api/devices/PC1/fields", `{"values":{"customer":"Other"}}`, 403},
		{operator, "PUT", "/api/devices/PC1/fields", `{"values":{"customer":null}}`, 403},
		{operator, "PUT", "/api/devices/PC1/fields", `{"values":{"level":4}}`, 403},
		{operator, "POST", "/api/device-fields/bulk", `{"devices":["PC2","PC1"],"key":"customer","value":"Other"}`, 403},
		{operator, "POST", "/api/device-fields/import", "id,customer\nPC2,Other\nPC1,Other\n", 403},
		{operator, "PUT", "/api/devices/PC1/fields", `{"values":{"customer":"ACME","level":6,"acme_site":"Bonn"}}`, 200},
		{operator, "PUT", "/api/devices/PC1/fields", `{"values":{"level":null}}`, 200},
		{operator, "POST", "/api/device-fields/bulk", `{"devices":["PC2"],"key":"customer","value":"Other"}`, 200},
		{admin, "PUT", "/api/devices/PC1/fields", `{"values":{"customer":"Other"}}`, 200},
	} {
		header := []string{}
		if strings.HasSuffix(c.path, "/import") {
			header = []string{"Content-Type", "text/csv"}
		}
		if got := c.who.Do(c.method, c.path, c.body, header...); got.Status != c.status {
			t.Errorf("%s %s: %d %s, want %d", c.path, c.body, got.Status, got.Body, c.status)
		}
	}
}
