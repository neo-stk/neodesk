package console_test

import (
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
)

// closedRoute is a read route that only a page technicians and viewers no
// longer open calls.
type closedRoute struct{ method, path, body string }

var (
	// Settings › General and the server's API key: server.config or an
	// admin role
	generalRoutes = []closedRoute{
		{"GET", "/api/keys/api", ""},
		{"GET", "/api/keys/server-info", ""},
		{"GET", "/api/settings/server-info", ""},
		{"GET", "/api/settings/info", ""},
	}
	// Settings › Appearance and Branding: server.config or branding.edit
	lookRoutes = []closedRoute{
		{"GET", "/api/settings/branding", ""},
		{"GET", "/api/settings/appearance", ""},
		{"GET", "/api/settings/branding/backgrounds", ""},
		{"GET", "/api/settings/branding/profiles", ""},
		{"GET", "/api/settings/themes", ""},
		{"GET", "/api/settings/fonts?q=inter", ""},
		{"GET", "/api/settings/fonts/local", ""},
	}
	// Devices › Add computers › Manual setup: enrollment.approve or
	// enrollment.manage
	joinRoutes = []closedRoute{
		{"GET", "/api/keys/public", ""},
		{"GET", "/api/keys/public/qr", ""},
		{"GET", "/api/keys/public/download", ""},
		{"GET", "/api/keys/qr", ""},
		{"GET", "/api/generator/config", ""},
		{"POST", "/api/generator/generate-config", "{}"},
	}
)

func closedWorld(t *testing.T, roles routetest.Overrides) *routetest.World {
	t.Helper()
	api := routetest.NewAPI()
	api.Fallback = func(routetest.Call) routetest.Reply { return routetest.Reply{Status: 200, Body: `{}`} }
	return routetest.New(t, routetest.Options{API: api, Roles: roles})
}

func refused(status int) bool { return status == 401 || status == 403 }

// The routes behind Settings › General, Appearance and Branding and Add
// computers › Manual setup ask the page's check: technicians, viewers and
// guest issuers get 403 from every one, the roles the page is for get
// through. No account reads the server's API key, also shortened, without
// server.config or an admin role (console menus M8, M9, round 2).
func TestClosedPagesCloseTheirRoutes(t *testing.T) {
	w := closedWorld(t, nil)
	all := append(append(append([]closedRoute{}, generalRoutes...), lookRoutes...), joinRoutes...)
	for _, role := range []string{"operator", "viewer", "guest_issuer"} {
		a := w.As(role)
		for _, r := range all {
			if got := a.Do(r.method, r.path, r.body); got.Status != 403 {
				t.Errorf("%s %s as %s: %d %s, want 403", r.method, r.path, role, got.Status, got.Body)
			}
		}
	}
	// global_admin: an admin role with branding.edit and enrollment, no
	// server.config; server_admin: server.config and enrollment.manage
	for _, role := range []string{"global_admin", "server_admin"} {
		a := w.As(role)
		for _, r := range all {
			if got := a.Do(r.method, r.path, r.body); refused(got.Status) {
				t.Errorf("%s %s as %s: %d %s, want it let through", r.method, r.path, role, got.Status, got.Body)
			}
		}
	}
}

// The checks are permissions: a viewer given branding.edit reads what
// Appearance and Branding read, one given enrollment.approve what Manual
// setup reads, and neither reads the API key or the server information.
func TestClosedRoutesFollowThePermission(t *testing.T) {
	w := closedWorld(t, routetest.Overrides{"viewer": {"branding.edit": true, "enrollment.approve": true}})
	a := w.As("viewer")
	for _, r := range append(append([]closedRoute{}, lookRoutes...), joinRoutes...) {
		if got := a.Do(r.method, r.path, r.body); refused(got.Status) {
			t.Errorf("%s %s as a viewer with branding.edit and enrollment.approve: %d %s", r.method, r.path, got.Status, got.Body)
		}
	}
	for _, r := range generalRoutes {
		if got := a.Do(r.method, r.path, r.body); got.Status != 403 {
			t.Errorf("%s %s as a viewer without server.config: %d %s, want 403", r.method, r.path, got.Status, got.Body)
		}
	}
}

// Inventory is a page of the devices section that asks metrics.view, and
// Network monitoring reads with metrics.view in its section: an account
// with metrics.view and without device.view gets neither the inventory list
// nor, without metrics.view, the network targets.
func TestInventoryAndNetworkAskBothChecks(t *testing.T) {
	w := closedWorld(t, routetest.Overrides{"viewer": {"device.view": false}, "global_admin": {"metrics.view": false}})
	if got := w.As("viewer").Do("GET", "/api/inventory", ""); got.Status != 403 || !strings.Contains(got.Body, "Panel access denied: devices") {
		t.Errorf("inventory as a viewer without device.view: %d %s, want the devices section's 403", got.Status, got.Body)
	}
	if got := w.As("global_admin").Do("GET", "/api/network/targets", ""); got.Status != 403 || !strings.Contains(got.Body, "Panel access denied: network") {
		t.Errorf("network targets without metrics.view: %d %s, want the network section's 403", got.Status, got.Body)
	}
	if got := w.As("operator").Do("GET", "/api/network/targets", ""); got.Status != 403 || !strings.Contains(got.Body, "Panel access denied: network") {
		t.Errorf("network targets as a technician: %d %s, want the network section's 403", got.Status, got.Body)
	}
	if got := w.As("server_admin").Do("GET", "/api/inventory", ""); refused(got.Status) {
		t.Errorf("inventory as a server admin: %d %s", got.Status, got.Body)
	}
}
