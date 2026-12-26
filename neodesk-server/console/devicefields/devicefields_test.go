package devicefields_test

import (
	"context"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func ptr[T any](v T) *T { return &v }

// each runs fn on SQLite and PostgreSQL, on a database the server set up
// first, so org_devices and org_users exist.
func each(t *testing.T, fn func(t *testing.T, s *devicefields.Service, db *store.DB)) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		fn(t, devicefields.New(db), db)
	})
}

func create(t *testing.T, s *devicefields.Service, in devicefields.Input) *devicefields.Field {
	t.Helper()
	f, err := s.Create(context.Background(), in)
	if err != nil {
		t.Fatalf("create %v: %v", *in.Key, err)
	}
	return f
}

func set(t *testing.T, s *devicefields.Service, f *devicefields.Field, device string, v any) {
	t.Helper()
	p, err := f.Parse(v)
	if err != nil {
		t.Fatalf("parse %v for %s: %v", v, f.Key, err)
	}
	if _, err := s.Write(context.Background(), []devicefields.Set{{Field: f, DeviceID: device, Value: p}}, 1); err != nil {
		t.Fatal(err)
	}
}

func match(t *testing.T, s *devicefields.Service, v *devicefields.Viewer, devices []string, conds ...string) []string {
	t.Helper()
	cs, err := devicefields.ParseConditions(conds)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Match(context.Background(), v, cs, devices)
	if err != nil {
		t.Fatalf("match %v: %v", conds, err)
	}
	sort.Strings(got)
	return got
}

// Numbers and dates compare as numbers and dates in the database, not as
// text: 9 < 10 and 2026-12-01 < 2027-01-01.
func TestFiltersCompareNumbersAndDates(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, _ *store.DB) {
		seats := create(t, s, devicefields.Input{Key: ptr("seats"), Label: ptr("Seats"), Type: ptr("number")})
		until := create(t, s, devicefields.Input{Key: ptr("until"), Label: ptr("Warranty until"), Type: ptr("date")})
		set(t, s, seats, "A", 9)
		set(t, s, seats, "B", "10")
		set(t, s, seats, "C", 100)
		set(t, s, seats, "D", -2.5)
		set(t, s, until, "A", "2026-12-01")
		set(t, s, until, "B", "2027-01-01")
		set(t, s, until, "C", "2026-02-15")
		all := []string{"A", "B", "C", "D", "E"}
		v := devicefields.System

		if got := match(t, s, v, all, "seats:min:10"); !reflect.DeepEqual(got, []string{"B", "C"}) {
			t.Errorf("seats >= 10: %v", got)
		}
		if got := match(t, s, v, all, "seats:max:9"); !reflect.DeepEqual(got, []string{"A", "D"}) {
			t.Errorf("seats <= 9: %v", got)
		}
		if got := match(t, s, v, all, "seats:eq:10.0"); !reflect.DeepEqual(got, []string{"B"}) {
			t.Errorf("seats = 10: %v", got)
		}
		if got := match(t, s, v, all, "until:max:2026-12-31"); !reflect.DeepEqual(got, []string{"A", "C"}) {
			t.Errorf("until <= 2026-12-31: %v", got)
		}
		if got := match(t, s, v, all, "until:min:2026-12-01", "until:max:2027-01-01"); !reflect.DeepEqual(got, []string{"A", "B"}) {
			t.Errorf("until in December to New Year: %v", got)
		}
		if got := match(t, s, v, all, "until:empty"); !reflect.DeepEqual(got, []string{"D", "E"}) {
			t.Errorf("until empty: %v", got)
		}
		if got := match(t, s, v, all, "seats:notempty"); !reflect.DeepEqual(got, []string{"A", "B", "C", "D"}) {
			t.Errorf("seats not empty: %v", got)
		}
		if _, err := s.Match(context.Background(), v, []devicefields.Condition{{Key: "seats", Op: "contains", Value: "1"}}, all); devicefields.IsRefusal(err) == nil {
			t.Errorf("contains on a number: %v", err)
		}
	})
}

// Text filters ignore letter case, choice filters find a value among
// several, and a device without a value is judged by the default.
func TestFiltersOnTextChoicesAndDefaults(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, _ *store.DB) {
		customer := create(t, s, devicefields.Input{Key: ptr("customer"), Label: ptr("Customer"), Type: ptr("text"), Default: "Internal", HasDefault: true})
		roles := create(t, s, devicefields.Input{Key: ptr("roles"), Label: ptr("Roles"), Type: ptr("choice"), Multiple: ptr(true),
			Choices: &[]devicefields.ChoiceInput{{Label: "Server"}, {Label: "Kiosk"}, {Label: "Laptop"}}})
		set(t, s, customer, "A", "Ärzte Müller")
		set(t, s, customer, "B", "Acme")
		set(t, s, roles, "A", []any{"server", "Kiosk"})
		set(t, s, roles, "B", "Laptop")
		all := []string{"A", "B", "C"}
		v := devicefields.System
		if got := match(t, s, v, all, "customer:contains:ÄRZTE"); !reflect.DeepEqual(got, []string{"A"}) {
			t.Errorf("contains in any case: %v", got)
		}
		if got := match(t, s, v, all, "customer:eq:internal"); !reflect.DeepEqual(got, []string{"C"}) {
			t.Errorf("the default: %v", got)
		}
		if got := match(t, s, v, all, "customer:empty"); len(got) != 0 {
			t.Errorf("empty with a default: %v", got)
		}
		if got := match(t, s, v, all, "roles:eq:kiosk"); !reflect.DeepEqual(got, []string{"A"}) {
			t.Errorf("a choice among several: %v", got)
		}
		if got := match(t, s, v, all, "roles:eq:Laptop"); !reflect.DeepEqual(got, []string{"B"}) {
			t.Errorf("roles = Laptop: %v", got)
		}
	})
}

// A type change that doesn't fit every stored value is refused with the
// count of misfits and changes nothing; one that fits converts them.
func TestTypeChangeMustFit(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, db *store.DB) {
		ctx := context.Background()
		asset := create(t, s, devicefields.Input{Key: ptr("asset"), Label: ptr("Asset number"), Type: ptr("text")})
		set(t, s, asset, "A", "1042")
		set(t, s, asset, "B", "AX-7")
		set(t, s, asset, "C", "AX-8")
		_, err := s.Update(ctx, asset.ID, devicefields.Input{Type: ptr("number")})
		r := devicefields.IsRefusal(err)
		if r == nil || r.Code != "type_misfit" || r.Count != 2 || r.Status != 409 {
			t.Fatalf("change to number: %#v (%v)", r, err)
		}
		after, err := s.Field(ctx, asset.ID)
		if err != nil || after.Type != "text" {
			t.Fatalf("the field changed: %+v %v", after, err)
		}
		values, _, err := s.Values(ctx, devicefields.System, []string{"A", "B", "C"})
		if err != nil || values["B"]["asset"] != "AX-7" || values["A"]["asset"] != "1042" {
			t.Fatalf("values changed: %v %v", values, err)
		}

		set(t, s, asset, "B", "7")
		set(t, s, asset, "C", "")
		change, err := s.Update(ctx, asset.ID, devicefields.Input{Type: ptr("number")})
		if err != nil || change.Converted != 2 || change.After.Type != "number" {
			t.Fatalf("change to number that fits: %+v %v", change, err)
		}
		var num float64
		if err := db.QueryRow(ctx, `SELECT value_num FROM device_field_values WHERE field_id = ? AND device_id = 'A'`, asset.ID).Scan(&num); err != nil || num != 1042 {
			t.Fatalf("value_num after the change: %v %v", num, err)
		}
	})
}

// A choice list keeps its ids: a renamed value is renamed on every
// device; removing a value in use, or one value instead of several where
// devices have more, is refused.
func TestChoiceRenameAndRemoval(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, _ *store.DB) {
		ctx := context.Background()
		tier := create(t, s, devicefields.Input{Key: ptr("tier"), Label: ptr("Tier"), Type: ptr("choice"), Multiple: ptr(true),
			Choices: &[]devicefields.ChoiceInput{{Label: "Gold"}, {Label: "Silver"}, {Label: "Bronze"}}})
		set(t, s, tier, "A", "Gold;Silver")
		set(t, s, tier, "B", "Silver")
		gold, silver, bronze := tier.Choices[0], tier.Choices[1], tier.Choices[2]
		renamed := []devicefields.ChoiceInput{{ID: gold.ID, Label: "Platinum"}, {ID: silver.ID, Label: "Silver"}, {ID: bronze.ID, Label: "Bronze"}}
		if _, err := s.Update(ctx, tier.ID, devicefields.Input{Choices: &renamed}); err != nil {
			t.Fatal(err)
		}
		values, _, _ := s.Values(ctx, devicefields.System, []string{"A", "B"})
		if !reflect.DeepEqual(values["A"]["tier"], []string{"Platinum", "Silver"}) {
			t.Fatalf("after the rename: %v", values["A"])
		}
		_, err := s.Update(ctx, tier.ID, devicefields.Input{Choices: &[]devicefields.ChoiceInput{{ID: gold.ID, Label: "Platinum"}, {ID: bronze.ID, Label: "Bronze"}}})
		if r := devicefields.IsRefusal(err); r == nil || r.Code != "type_misfit" || r.Count != 2 {
			t.Fatalf("removing Silver: %v", err)
		}
		_, err = s.Update(ctx, tier.ID, devicefields.Input{Multiple: ptr(false)})
		if r := devicefields.IsRefusal(err); r == nil || r.Count != 1 {
			t.Fatalf("one value only: %v", err)
		}
		if _, err := s.Update(ctx, tier.ID, devicefields.Input{Choices: &[]devicefields.ChoiceInput{{ID: gold.ID, Label: "Platinum"}, {ID: silver.ID, Label: "Silver"}}}); err != nil {
			t.Fatalf("removing Bronze, which no device has: %v", err)
		}
	})
}

// A restricted field and a field of another organization are invisible:
// not in Values, and a filter by them is refused the same way as a filter
// by a key that doesn't exist.
func TestVisibility(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, db *store.DB) {
		ctx := context.Background()
		for _, q := range []string{
			`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`,
			`INSERT INTO org_devices (org_id, device_id) VALUES ('acme', 'A'), ('globex', 'G')`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		price := create(t, s, devicefields.Input{Key: ptr("price"), Label: ptr("Contract price"), Type: ptr("number"), Restricted: ptr(true)})
		site := create(t, s, devicefields.Input{OrgID: ptr("acme"), Key: ptr("site"), Label: ptr("Acme site"), Type: ptr("text")})
		set(t, s, price, "A", 120)
		set(t, s, price, "G", 80)
		set(t, s, site, "A", "Berlin")

		acmeMember := &devicefields.Viewer{UserID: 5, Orgs: map[string]bool{"acme": true}}
		globexMember := &devicefields.Viewer{UserID: 6, Orgs: map[string]bool{"globex": true}}
		devices := []string{"A", "G"}

		values, fields, err := s.Values(ctx, globexMember, devices)
		if err != nil {
			t.Fatal(err)
		}
		if len(fields) != 0 || len(values) != 0 {
			t.Fatalf("a Globex member reads %v %v", values, fields)
		}
		values, _, _ = s.Values(ctx, acmeMember, devices)
		if !reflect.DeepEqual(values, map[string]map[string]any{"A": {"site": "Berlin"}}) {
			t.Fatalf("an Acme member reads %v", values)
		}
		// A field of Acme is not on Globex's device, even for the system
		values, _, _ = s.Values(ctx, devicefields.System, devices)
		if _, has := values["G"]["site"]; has || values["G"]["price"] != 80.0 {
			t.Fatalf("the system reads %v", values)
		}

		for _, cond := range []string{"price:min:100", "site:eq:Berlin", "nosuchfield:eq:1"} {
			cs, _ := devicefields.ParseConditions([]string{cond})
			got, err := s.Match(ctx, globexMember, cs, devices)
			r := devicefields.IsRefusal(err)
			if r == nil || r.Code != "unknown_field" || got != nil {
				t.Errorf("%s as a Globex member: %v %v", cond, got, err)
			}
			if !strings.Contains(r.English, "No device field has the key") {
				t.Errorf("%s: %q", cond, r.English)
			}
		}
		if got := match(t, s, &devicefields.Viewer{Restricted: true, AllOrgs: true}, devices, "price:min:100"); !reflect.DeepEqual(got, []string{"A"}) {
			t.Errorf("price >= 100: %v", got)
		}
		// An organization's field matches nothing outside it, not even empty
		if got := match(t, s, acmeMember, devices, "site:empty"); len(got) != 0 {
			t.Errorf("site empty: %v", got)
		}
	})
}

// Two organizations may each have a field with one key. A filter by the
// key looks at the field of each device's own organization, for a viewer
// that sees both.
func TestFilterByAKeyOfTwoOrganizations(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, db *store.DB) {
		ctx := context.Background()
		for _, q := range []string{
			`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`,
			`INSERT INTO org_devices (org_id, device_id) VALUES ('acme', 'A'), ('globex', 'G'), ('globex', 'H')`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		acme := create(t, s, devicefields.Input{OrgID: ptr("acme"), Key: ptr("site"), Label: ptr("Acme site"), Type: ptr("text")})
		globex := create(t, s, devicefields.Input{OrgID: ptr("globex"), Key: ptr("site"), Label: ptr("Globex site"), Type: ptr("text")})
		set(t, s, acme, "A", "Berlin")
		set(t, s, globex, "G", "Berlin")
		set(t, s, globex, "H", "Paris")
		devices := []string{"A", "G", "H"}
		both := &devicefields.Viewer{AllOrgs: true}
		if got := match(t, s, both, devices, "site:eq:Berlin"); !reflect.DeepEqual(got, []string{"A", "G"}) {
			t.Errorf("site Berlin: %v", got)
		}
		if got := match(t, s, both, devices, "site:notempty"); !reflect.DeepEqual(got, devices) {
			t.Errorf("site not empty: %v", got)
		}
		// a member of Globex sees Globex's field alone
		if got := match(t, s, &devicefields.Viewer{Orgs: map[string]bool{"globex": true}}, devices, "site:eq:Berlin"); !reflect.DeepEqual(got, []string{"G"}) {
			t.Errorf("site Berlin for Globex: %v", got)
		}
	})
}

// Keys are unique within a scope and across the server and an
// organization; the limits hold.
func TestDefinitionRules(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, _ *store.DB) {
		ctx := context.Background()
		create(t, s, devicefields.Input{Key: ptr("customer"), Label: ptr("Customer"), Type: ptr("text")})
		for _, tc := range []struct {
			in   devicefields.Input
			code string
		}{
			{devicefields.Input{Key: ptr("customer"), Label: ptr("Again"), Type: ptr("text")}, "key_taken"},
			{devicefields.Input{OrgID: ptr("acme"), Key: ptr("customer"), Label: ptr("Again"), Type: ptr("text")}, "key_taken"},
			{devicefields.Input{Key: ptr("Customer2"), Label: ptr("X"), Type: ptr("text")}, "bad_key"},
			{devicefields.Input{Key: ptr("x"), Label: ptr(""), Type: ptr("text")}, "label_required"},
			{devicefields.Input{Key: ptr("x"), Label: ptr("X"), Type: ptr("colour")}, "bad_type"},
			{devicefields.Input{Key: ptr("x"), Label: ptr("X"), Type: ptr("choice")}, "choices_required"},
			{devicefields.Input{Key: ptr("x"), Label: ptr("X"), Type: ptr("number"), Default: "many", HasDefault: true}, "bad_default"},
		} {
			_, err := s.Create(ctx, tc.in)
			if r := devicefields.IsRefusal(err); r == nil || r.Code != tc.code {
				t.Errorf("%s: %v", tc.code, err)
			} else if tc.code == "key_taken" && r.Key != "customer" {
				// the message names the key: "Another field already has the key {key}."
				t.Errorf("key_taken names the key %q, want customer", r.Key)
			}
		}
		for i := 1; i < devicefields.MaxFields; i++ {
			create(t, s, devicefields.Input{Key: ptr("f" + string(rune('a'+i/26)) + string(rune('a'+i%26))), Label: ptr("F"), Type: ptr("text")})
		}
		_, err := s.Create(ctx, devicefields.Input{Key: ptr("onemore"), Label: ptr("F"), Type: ptr("text")})
		if r := devicefields.IsRefusal(err); r == nil || r.Code != "too_many_fields" {
			t.Errorf("field %d: %v", devicefields.MaxFields+1, err)
		}
		// An organization has its own fifty
		create(t, s, devicefields.Input{OrgID: ptr("acme"), Key: ptr("onemore"), Label: ptr("F"), Type: ptr("text")})
	})
}

// Values are checked against their type.
func TestParse(t *testing.T) {
	cases := []struct {
		typ    string
		in     any
		stored string
		ok     bool
	}{
		{"number", "9", "9", true},
		{"number", 1.50, "1.5", true},
		{"number", "nine", "", false},
		{"date", "2026-12-31", "2026-12-31", true},
		{"date", "31.12.2026", "", false},
		{"yesno", "yes", "true", true},
		{"yesno", false, "false", true},
		{"yesno", "maybe", "", false},
		{"link", "https://example.com/x", "https://example.com/x", true},
		{"link", "javascript:alert(1)", "", false},
		{"text", "  two\nlines ", "two lines", true},
		{"text", strings.Repeat("x", devicefields.MaxText+1), "", false},
		{"longtext", "a\r\nb", "a\nb", true},
		{"longtext", strings.Repeat("x", devicefields.MaxValue+1), "", false},
	}
	for _, tc := range cases {
		f := &devicefields.Field{Key: "k", Label: "K", Type: tc.typ}
		p, err := f.Parse(tc.in)
		if (err == nil) != tc.ok || (tc.ok && p.Stored != tc.stored) {
			t.Errorf("%s %v: %+v %v", tc.typ, tc.in, p, err)
		}
	}
}

// Whose organizations an account sees is read by the account. A row that
// only has its name counts on a database whose org_users doesn't link the
// accounts, not when the read by the account failed.
func TestMembershipsGoByTheAccount(t *testing.T) {
	each(t, func(t *testing.T, _ *devicefields.Service, db *store.DB) {
		ctx := context.Background()
		exec := func(q string) {
			t.Helper()
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		exec(`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme')`)
		exec(`ALTER TABLE org_users RENAME TO org_users_away`)
		row := `CREATE VIEW org_users AS SELECT id AS org_id, CAST('olga' AS TEXT) AS username, CAST('owner' AS TEXT) AS role`
		exec(row + `, ` + db.Pick(`json('{' || id)`, `1 / (length(id) - length(id))`) + ` AS server_user_id FROM organizations`)
		if orgs, managed := devicefields.Memberships(ctx, db, 5, "olga"); len(orgs) != 0 || len(managed) != 0 {
			t.Errorf("after a failed read: %v, %v", orgs, managed)
		}
		exec(`DROP VIEW org_users`)
		exec(row + ` FROM organizations`)
		if orgs, managed := devicefields.Memberships(ctx, db, 5, "olga"); !orgs["acme"] || !managed["acme"] {
			t.Errorf("without the column: %v, %v", orgs, managed)
		}
	})
}
