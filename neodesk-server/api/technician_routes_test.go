package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The older API's organization reads ask what the console's routes for
// the same data ask, not only membership, and its CDAP video and audio
// streams ask cdap.command as the console's proxy does: a technician who
// is a member of an organization reads none of them, a global admin reads
// them all (round 2, finding 3).
func TestOldAPIOrganizationReadsAskTheConsolesChecks(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	const globalKey = "global-admin-api-key-12345"
	addTestAPIKey(t, database, globalKey, "global-key", auth.RoleGlobalAdmin)
	if err := database.CreateOrganization(&db.Organization{ID: "org-a", Name: "Acme", Slug: "acme", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	technician := orgCaller(t, srv, database, "org-a", db.OrgRoleAdmin)
	reads := []string{
		"/api/org", "/api/org/org-a", "/api/org/org-a/users", "/api/org/org-a/devices", "/api/org/org-a/settings",
		"/api/org/org-a/address-book", "/api/org/org-a/peer-credentials", "/api/org/org-a/policy",
		"/api/org/org-a/policy/effective/PEERAAA1", "/api/org/org-a/policy/audit", "/api/org/org-a/policy/lockout",
	}
	for _, path := range reads {
		if status, body := listenerCall(t, srv, http.MethodGet, path, "", technician); status != http.StatusForbidden {
			t.Errorf("GET %s as a technician who administers the organization: %d %s, want 403", path, status, body)
		}
		if status, body := listenerCall(t, srv, http.MethodGet, path, "", map[string]string{"X-API-Key": globalKey}); status == http.StatusForbidden || status == http.StatusUnauthorized {
			t.Errorf("GET %s as a global admin: %d %s", path, status, body)
		}
	}
	// The peer credentials are flags (org, device, whether a password is
	// set, when and by whom), read with org.manage_devices
	if err := database.SetRolePermission(auth.RoleOperator, auth.PermOrgManageDevices, true); err != nil {
		t.Fatal(err)
	}
	if status, body := listenerCall(t, srv, http.MethodGet, "/api/org/org-a/peer-credentials", "", technician); status != http.StatusOK {
		t.Errorf("peer credentials with org.manage_devices: %d %s, want 200", status, body)
	}
	for _, path := range []string{"/api/cdap/devices/PEERAAA1/video", "/api/cdap/devices/PEERAAA1/audio"} {
		if status, body := listenerCall(t, srv, http.MethodGet, path, "", map[string]string{"X-API-Key": testOperatorKey}); status != http.StatusForbidden || body != `{"error":"Insufficient permissions"}` {
			t.Errorf("GET %s as a technician (device.connect, no cdap.command): %d %s, want 403", path, status, body)
		}
		if status, body := listenerCall(t, srv, http.MethodGet, path, "", map[string]string{"X-API-Key": globalKey}); body == `{"error":"Insufficient permissions"}` {
			t.Errorf("GET %s as a global admin: %d %s", path, status, body)
		}
	}
	// The streams are remote control as well: cdap.command alone is not
	// enough either
	if err := database.SetRolePermission(auth.RoleViewer, auth.PermCDAPCommand, true); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/cdap/devices/PEERAAA1/video", "/api/cdap/devices/PEERAAA1/audio"} {
		if status, body := listenerCall(t, srv, http.MethodGet, path, "", map[string]string{"X-API-Key": testViewerKey}); status != http.StatusForbidden || body != `{"error":"Insufficient permissions"}` {
			t.Errorf("GET %s with cdap.command and no device.connect: %d %s, want 403", path, status, body)
		}
	}
}
