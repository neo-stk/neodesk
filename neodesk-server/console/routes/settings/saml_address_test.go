package settings_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// SAML is turned on once the console's address is set. A server that has
// it on without one keeps it and saves its other settings.
func TestSAMLIsTurnedOnWithASetAddress(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		storetest.GoServerMigrate(t, db)
		admin := newSite(t, db, nil, nil).As("admin")
		exec(t, db, `INSERT INTO server_config (key, value) VALUES ('saml.metadata_xml', '<EntityDescriptor/>')`)
		const path = "/api/settings/saml"
		if res := admin.Do("PUT", path, `{"enabled":true}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"code":"address_required"`) {
			t.Errorf("turned on without an address: %d %s, want 400", res.Status, res.Body)
		}
		if res := admin.Do("GET", path, ""); !strings.Contains(res.Body, `"enabled":false`) {
			t.Errorf("after the refusal: %s, want SAML off", res.Body)
		}
		exec(t, db, `INSERT INTO server_config (key, value) VALUES ('oidc.panel_url', 'https://console.example.org')`)
		if res := admin.Do("PUT", path, `{"enabled":true}`); res.Status != http.StatusOK {
			t.Errorf("turned on with an address: %d %s, want 200", res.Status, res.Body)
		}
		exec(t, db, `DELETE FROM server_config WHERE key = 'oidc.panel_url'`)
		if res := admin.Do("PUT", path, `{"display_name":"Example"}`); res.Status != http.StatusOK {
			t.Errorf("another setting while it is on without an address: %d %s, want 200", res.Status, res.Body)
		}
	})
}
