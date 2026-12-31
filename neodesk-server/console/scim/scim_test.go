package scim

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.NewReplacer("USER_ID", "42", "GROUP_ID", "7").Replace(string(b)))
}

func object(t *testing.T, name string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(fixture(t, name), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func patch(t *testing.T, name string) *Patch {
	t.Helper()
	p, err := ParsePatch(fixture(t, name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return p
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// The users Entra ID and Okta send: the name, the primary address, the
// external id and active; the enterprise extension, roles, locale and
// Okta's password are taken and ignored.
func TestUserFromProviders(t *testing.T) {
	for _, c := range []struct {
		file, user, email, name, ext string
	}{
		{"entra/create-user.json", "Test_User_ab6490ee-1e48-479e-a20b-2d77186b5dd1@contoso.com", "Test_User_fd0ea19b-0eaf-4b21-a1f6-8a85d7a4b2e3@contoso.com", "givenName familyName", "0a21f0f2-8d2a-4f8e-bf98-7363c4aed4ef"},
		{"okta/create-user.json", "test.user@okta.local", "test.user@okta.local", "Test User", "00ujl29u0le5T6Aj10h7"},
		{"okta/put-user.json", "test.user@okta.local", "test.user@okta.local", "Another User", "00ujl29u0le5T6Aj10h7"},
	} {
		got, err := UserFromJSON(object(t, c.file))
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		if str(got.UserName) != c.user || str(got.Email) != c.email || str(got.DisplayName) != c.name || str(got.ExternalID) != c.ext || got.Active == nil || !*got.Active {
			t.Errorf("%s: %s %s %s %s %v", c.file, str(got.UserName), str(got.Email), str(got.DisplayName), str(got.ExternalID), got.Active)
		}
	}
	if _, err := UserFromJSON(map[string]any{"emails": []any{}}); err == nil {
		t.Error("a user without userName was taken")
	}
	if _, err := UserFromJSON(map[string]any{"userName": "a", "active": "maybe"}); err == nil {
		t.Error("active that is no boolean was taken")
	}
}

// Entra ID's PATCH: capitalised ops, the address by a filter path, the
// name by a sub-attribute, and active as the text "False"; Okta's without
// a path.
func TestUserPatches(t *testing.T) {
	c, err := UserPatch(patch(t, "entra/patch-replace.json"))
	if err != nil || str(c.Email) != "updatedEmail@microsoft.com" || str(c.DisplayName) != "Updated Name" || str(c.ExternalID) != "ext-2" || c.Active != nil {
		t.Errorf("entra replace: %v %s %s %s", err, str(c.Email), str(c.DisplayName), str(c.ExternalID))
	}
	for file, want := range map[string]bool{"entra/patch-deactivate.json": false, "entra/patch-reactivate.json": true, "okta/patch-deactivate.json": false} {
		c, err := UserPatch(patch(t, file))
		if err != nil || c.Active == nil || *c.Active != want {
			t.Errorf("%s: %v %v", file, err, c.Active)
		}
	}
	for _, bad := range []string{
		`{"Operations":[]}`,
		`{"Operations":[{"op":"move","path":"active","value":true}]}`,
		`not json`,
	} {
		if _, err := ParsePatch([]byte(bad)); err == nil {
			t.Errorf("patch %s was taken", bad)
		}
	}
	if _, err := UserPatch(&Patch{Operations: []Op{{Op: "replace", Path: "active", Value: "perhaps"}}}); err == nil {
		t.Error("active perhaps was taken")
	}
}

// userPatch is the change a PATCH with these operations makes.
func userPatch(t *testing.T, operations string) UserChange {
	t.Helper()
	p, err := ParsePatch([]byte(`{"Operations":[` + operations + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	c, err := UserPatch(p)
	if err != nil {
		t.Fatalf("%s: %v", operations, err)
	}
	return c
}

// Without a primary address the work one counts, wherever it stands.
func TestWorkAddressFirst(t *testing.T) {
	home := map[string]any{"type": "home", "value": "h@example.test"}
	work := map[string]any{"type": "work", "value": "w@example.test"}
	primary := map[string]any{"type": "other", "value": "p@example.test", "primary": true}
	for want, list := range map[string][]any{
		"w@example.test": {home, work},
		"h@example.test": {home},
		"p@example.test": {home, work, primary},
	} {
		if got, ok := emailOf(list); !ok || got != want {
			t.Errorf("%v: %q, want %q", list, got, want)
		}
	}
}

// An empty display name leaves the name to the name object, in whatever
// order the attributes are read.
func TestEmptyDisplayName(t *testing.T) {
	var c UserChange
	for _, attr := range []struct {
		key string
		v   any
	}{{"displayName", ""}, {"name", map[string]any{"formatted": "Ada"}}, {"displayName", ""}} {
		if err := setUserAttr(&c, attr.key, "", attr.v); err != nil {
			t.Fatal(err)
		}
	}
	if str(c.DisplayName) != "Ada" {
		t.Errorf("name: %q", str(c.DisplayName))
	}
}

// A first and a last name given one by one make the name, unless a
// display name comes with them; one part alone never replaces the whole.
func TestPatchedNameParts(t *testing.T) {
	const both = `{"op":"replace","path":"name.givenName","value":"Ada"},{"op":"replace","path":"name.familyName","value":"Lovelace"}`
	for ops, want := range map[string]string{
		both: "Ada Lovelace",
		`{"op":"replace","value":{"name.familyName":"Lovelace","name.givenName":"Ada"}}`:              "Ada Lovelace",
		both + `,{"op":"replace","path":"displayName","value":"Countess"}`:                            "Countess",
		`{"op":"replace","value":{"name.formatted":"Ada L.","displayName":"Countess"}}`:               "Countess",
		`{"op":"remove","path":"name.familyName"}`:                                                    "<nil>",
		`{"op":"remove","path":"name.familyName"},{"op":"add","path":"name.givenName","value":"Ada"}`: "Ada",
	} {
		if c := userPatch(t, ops); str(c.DisplayName) != want {
			t.Errorf("%s: %s, want %s", ops, str(c.DisplayName), want)
		}
	}
}

// A change of another address than the work or primary one leaves the
// account's address alone.
func TestPatchedOtherAddress(t *testing.T) {
	for ops, want := range map[string]string{
		`{"op":"replace","path":"emails[type eq \"home\"].value","value":"h@example.test"}`:   "<nil>",
		`{"op":"remove","path":"emails[type eq \"home\"]"}`:                                   "<nil>",
		`{"op":"replace","path":"emails[type eq \"work\"].primary","value":true}`:             "<nil>",
		`{"op":"replace","value":{"emails[type eq \"home\"].value":"h@example.test"}}`:        "<nil>",
		`{"op":"replace","path":"emails[type eq \"work\"].value","value":"w@example.test"}`:   "w@example.test",
		`{"op":"replace","path":"emails[primary eq true].value","value":"p@example.test"}`:    "p@example.test",
		`{"op":"remove","path":"emails[type eq \"work\"]"}`:                                   "",
		`{"op":"remove","path":"emails","value":[{"type":"home","value":"h@example.test"}]}`:  "<nil>",
		`{"op":"remove","path":"emails","value":[{"type":"work","value":"w@example.test"}]}`:  "",
		`{"op":"replace","path":"emails","value":[{"type":"work","value":"w@example.test"}]}`: "w@example.test",
		`{"op":"add","path":"emails","value":[{"type":"home","value":"h@example.test"}]}`:     "<nil>",
		`{"op":"add","value":{"emails":[{"type":"home","value":"h@example.test"}]}}`:          "<nil>",
		`{"op":"add","path":"emails","value":[{"type":"work","value":"w@example.test"}]}`:     "w@example.test",
		`{"op":"add","value":{"emails":[{"value":"w@example.test"}]}}`:                        "w@example.test",
		`{"op":"add","path":"emails","value":[{"type":"home","value":"h@example.test"},` +
			`{"type":"home","primary":true,"value":"p@example.test"}]}`: "p@example.test",
		`{"op":"replace","path":"emails","value":[{"type":"home","value":"h@example.test"}]}`: "h@example.test",
	} {
		if c := userPatch(t, ops); str(c.Email) != want {
			t.Errorf("%s: %q, want %q", ops, str(c.Email), want)
		}
	}
}

// Group changes: Entra ID adds and removes members with a value list,
// Okta removes by a member filter and renames without a path.
func TestGroupChanges(t *testing.T) {
	g, err := GroupFromJSON(object(t, "entra/create-group.json"))
	if err != nil || str(g.DisplayName) != "displayName" || str(g.ExternalID) != "8aa1a0c0-c4c3-4bc0-b4a5-2ef676900159" || g.SetMembers {
		t.Errorf("entra group: %v %+v", err, g)
	}
	g, err = GroupFromJSON(object(t, "okta/create-group.json"))
	if err != nil || str(g.DisplayName) != "Test SCIMv2" || !g.SetMembers || len(g.Members) != 0 {
		t.Errorf("okta group: %v %+v", err, g)
	}
	for file, want := range map[string]GroupChange{
		"entra/patch-group-add.json":    {Add: []int64{42}},
		"entra/patch-group-remove.json": {Remove: []int64{42}},
		"okta/patch-group-add.json":     {Add: []int64{42}},
		"okta/patch-group-remove.json":  {Remove: []int64{42}},
	} {
		got, err := GroupPatch(patch(t, file))
		if err != nil || !reflect.DeepEqual(got.Add, want.Add) || !reflect.DeepEqual(got.Remove, want.Remove) || got.SetMembers {
			t.Errorf("%s: %v %+v", file, err, got)
		}
	}
	for file, name := range map[string]string{"entra/patch-group-rename.json": "1879db59-3bdf-4490-ad68-ab880a269474updatedDisplayName", "okta/patch-group-rename.json": "Test SCIMv2 renamed"} {
		got, err := GroupPatch(patch(t, file))
		if err != nil || str(got.DisplayName) != name {
			t.Errorf("%s: %v %s", file, err, str(got.DisplayName))
		}
	}
	if _, err := GroupPatch(&Patch{Operations: []Op{{Op: "add", Path: "members", Value: []any{map[string]any{"value": "abc"}}}}}); err == nil {
		t.Error("a member that is no id was taken")
	}
}

func TestFilters(t *testing.T) {
	for raw, want := range map[string]Filter{
		`userName eq "Ada@Example.com"`:           {"username", "Ada@Example.com"},
		`externalId eq "0a21"`:                    {"externalid", "0a21"},
		`displayName eq "Sales \"EU\""`:           {"displayname", `Sales "EU"`},
		`emails[type eq "work"].value eq "a@b.c"`: {"emails.value", "a@b.c"},
		`USERNAME EQ "x"`:                         {"username", "x"},
	} {
		f, err := ParseFilter(raw)
		if err != nil || f == nil || *f != want {
			t.Errorf("%s: %v %+v", raw, err, f)
		}
	}
	for _, raw := range []string{`userName co "a"`, `userName eq "a" or userName eq "b"`, `title eq "x"`, `userName eq a`} {
		if _, err := ParseFilter(raw); err == nil {
			t.Errorf("%s was taken", raw)
		}
	}
	if f, err := ParseFilter(" "); f != nil || err != nil {
		t.Errorf("empty filter: %+v %v", f, err)
	}
}
