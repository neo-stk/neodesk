package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
)

// TestCDAPListsKeepToTheScope: the lists of the connected CDAP devices and
// of the firing alerts leave out the devices outside the caller's scope,
// count only the others, and are an error when the scope can't be read.
func TestCDAPListsKeepToTheScope(t *testing.T) {
	srv := scopedFixture(t)
	if err := srv.db.SetRolePermission(auth.RoleOperator, auth.PermCDAPView, true); err != nil {
		t.Fatal(err)
	}
	gw, device := connectCDAPDevice(t, srv.db)
	srv.SetCDAPGateway(gw)
	device.send("heartbeat", map[string]any{"widget_values": map[string]any{"b1": 9}})
	device.expect("ping")

	acl := srv.panelStore.(*mockPanelACLStore)
	key := map[string]string{"X-API-Key": testOperatorKey}
	for _, path := range []string{"/api/cdap/devices", "/api/cdap/alerts", "/api/cdap/alerts?device_id=" + device.id} {
		acl.members[1] = []string{"PEERAAA1"}
		if status, body := listenerCall(t, srv, http.MethodGet, path, "", key); status != http.StatusOK || !strings.Contains(body, device.id) || !strings.Contains(body, `"total":1`) {
			t.Errorf("%s in the scope: %d %s, want %s", path, status, body, device.id)
		}
		acl.members[1] = []string{"PEERAAA1", device.id}
		if status, body := listenerCall(t, srv, http.MethodGet, path, "", key); status != http.StatusOK || strings.Contains(body, device.id) || !strings.Contains(body, `"total":0`) {
			t.Errorf("%s outside the scope: %d %s, want nothing", path, status, body)
		}
		if status, body := asConsole(t, srv, http.MethodGet, path, ""); status != http.StatusOK || !strings.Contains(body, device.id) {
			t.Errorf("%s as the console: %d %s, want %s", path, status, body, device.id)
		}
		srv.SetPanelStore(unreadableACL{acl, "groups"})
		if status, body := listenerCall(t, srv, http.MethodGet, path, "", key); status != http.StatusInternalServerError {
			t.Errorf("%s without the scope: %d %s, want 500", path, status, body)
		}
		srv.SetPanelStore(acl)
	}
}
