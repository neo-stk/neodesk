package devicefields_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

func orgs(t *testing.T, db *store.DB) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`,
		`INSERT INTO org_devices (org_id, device_id) VALUES ('acme', 'A1'), ('acme', 'A2'), ('globex', 'G1'), ('globex', 'G2')`,
	} {
		if _, err := db.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
}

// Two organizations may each have a field with the same key: a filter by
// the key judges each device by its own organization's field.
func TestSharedKeyFiltersEachOrganization(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, db *store.DB) {
		orgs(t, db)
		acme := create(t, s, devicefields.Input{OrgID: new("acme"), Key: new("site"), Label: new("Acme site"), Type: new("text")})
		globex := create(t, s, devicefields.Input{OrgID: new("globex"), Key: new("site"), Label: new("Globex site"), Type: new("text")})
		set(t, s, acme, "A1", "Berlin")
		set(t, s, acme, "A2", "Paris")
		set(t, s, globex, "G1", "Berlin")
		all := []string{"A1", "A2", "G1", "G2"}
		if got := match(t, s, devicefields.System, all, "site:eq:berlin"); !reflect.DeepEqual(got, []string{"A1", "G1"}) {
			t.Errorf("site = Berlin as the system: %v", got)
		}
		if got := match(t, s, devicefields.System, all, "site:empty"); !reflect.DeepEqual(got, []string{"G2"}) {
			t.Errorf("site empty as the system: %v", got)
		}
		globexMember := &devicefields.Viewer{UserID: 6, Orgs: map[string]bool{"globex": true}}
		if got := match(t, s, globexMember, all, "site:eq:berlin"); !reflect.DeepEqual(got, []string{"G1"}) {
			t.Errorf("site = Berlin as a Globex member: %v", got)
		}
	})
}
