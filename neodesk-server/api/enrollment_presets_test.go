package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/devicefields"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// A computer that joins with an enrollment token gets the token's device
// field presets: the fields of the server, and a field of the token's
// organization. A field of another organization stays away, and a value
// the device has already is kept.
func TestEnrollmentTokenPresetsDeviceFields(t *testing.T) {
	placementStores(t, config.EnrollmentModeManaged, func(t *testing.T, f *placementFixture) {
		ctx := context.Background()
		sdb := f.sdb
		if err := sdb.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		fields := devicefields.New(sdb)
		field := func(in string) *devicefields.Field {
			t.Helper()
			var input devicefields.Input
			if err := json.Unmarshal([]byte(in), &input); err != nil {
				t.Fatal(err)
			}
			created, err := fields.Create(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			return created
		}
		customer := field(`{"key":"customer","label":"Customer","type":"text"}`)
		tier := field(`{"key":"tier","label":"Tier","type":"choice","choices":[{"label":"Gold"},{"label":"Silver"}]}`)
		site := field(`{"key":"site","label":"Site","type":"text","org_id":"` + f.org + `"}`)
		if err := f.srv.db.CreateOrganization(&db.Organization{ID: "org-other", Name: "Other", Slug: "other", Settings: "{}"}); err != nil {
			t.Fatal(err)
		}
		other := field(`{"key":"other_room","label":"Room","type":"text","org_id":"org-other"}`)

		var applied []EnrollmentPresets
		f.srv.SetEnrollmentPresets(func(e EnrollmentPresets) {
			applied = append(applied, e)
			if _, err := fields.ApplyPresets(ctx, e.TokenID, e.DeviceID, e.OrgID); err != nil {
				t.Errorf("apply presets: %v", err)
			}
		})

		// A rollout token, so that two computers join with it
		tokenID, plain := f.rolloutToken(t, 5, f.lab, f.org)
		values := map[*devicefields.Field]devicefields.Parsed{}
		for fd, v := range map[*devicefields.Field]any{customer: "Acme", tier: "silver", site: "Berlin"} {
			p, err := fd.Parse(v)
			if err != nil {
				t.Fatal(err)
			}
			values[fd] = p
		}
		if _, err := fields.SetPresets(ctx, tokenID, f.org, values); err != nil {
			t.Fatal(err)
		}
		// A preset of another organization's field, as a token that moved
		// would have it: the join leaves it out
		if _, err := sdb.Exec(ctx, `INSERT INTO device_field_presets (token_id, field_id, value) VALUES (?, ?, 'Room 7')`, tokenID, other.ID); err != nil {
			t.Fatal(err)
		}
		// The second computer has a customer already
		if _, err := fields.Write(ctx, []devicefields.Set{{Field: customer, DeviceID: "PRESET002", Value: devicefields.Parsed{Stored: "Hand-set"}}}, 0); err != nil {
			t.Fatal(err)
		}

		for _, id := range []string{"PRESET001", "PRESET002"} {
			if code, resp := f.registerCode(t, id, plain); resp.Status != "approved" {
				t.Fatalf("register %s: %d %+v", id, code, resp)
			}
		}
		if len(applied) != 2 || applied[0].TokenID != tokenID || applied[0].OrgID != f.org || applied[0].DeviceID != "PRESET001" {
			t.Fatalf("the hook heard %+v", applied)
		}
		got, _, err := fields.Values(ctx, devicefields.System, []string{"PRESET001", "PRESET002"})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]map[string]any{
			"PRESET001": {"customer": "Acme", "tier": "Silver", "site": "Berlin"},
			"PRESET002": {"customer": "Hand-set", "tier": "Silver", "site": "Berlin"},
		}
		for id, w := range want {
			for k, v := range w {
				if got[id][k] != v {
					t.Errorf("%s %s = %v, want %v (all: %v)", id, k, got[id][k], v, got[id])
				}
			}
			if _, ok := got[id]["other_room"]; ok {
				t.Errorf("%s got another organization's preset: %v", id, got[id])
			}
		}

		// No hook, no presets, and the enrollment still works
		f.srv.SetEnrollmentPresets(nil)
		if resp := f.register(t, map[string]any{"device_id": "PRESET003", "token": f.token(t, 0, "")}); resp.Status != "approved" {
			t.Fatalf("register without the hook: %+v", resp)
		}
		status, _ := asConsole(t, f.srv, http.MethodGet, "/api/peers/PRESET003", "")
		if status != http.StatusOK {
			t.Fatalf("the device without presets: %d", status)
		}
	})
}
