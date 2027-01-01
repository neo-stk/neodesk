// Package noderoles holds the default permissions the Node console's
// built-in roles had and the console's roles have no longer, for the tests
// that replay Node's recordings: they run with Node's role table, so that
// they keep testing what the routes do with a role's permissions, while
// the console's own defaults are tested where they are set
// (auth/permissions.go, console/access TestBuiltInRoleNav and the
// contract goldens).
package noderoles

import (
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
)

// Removed are, by role, the default permissions Node's role had and the
// console's has no longer.
var Removed = map[string][]string{
	// The technician gets the support pages only (console menus M8, M9):
	// no Users, Audit log, Security checks, App usage, Reports, Billing,
	// Inventory, Network monitoring, Fleet tasks, IoT devices or Flow
	// builder. billing.reports stays for the work report after a billed
	// session.
	auth.RoleOperator: {auth.PermUserView, auth.PermAuditView, auth.PermMetricsView, auth.PermCDAPView, auth.PermCDAPCommand, auth.PermOrgManageDevices, auth.PermBillingView},
	// IoT devices sit in Settings, which a viewer doesn't get (M9)
	auth.RoleViewer: {auth.PermCDAPView},
}

// IsRemoved reports whether the role lost the permission against Node's
// defaults.
func IsRemoved(role, permission string) bool {
	return slices.Contains(Removed[role], permission)
}

// Use puts Node's default permissions of the built-in roles back until the
// test ends. Tests that call it must not run in parallel with others of
// their package.
func Use(t testing.TB) {
	t.Helper()
	for role, removed := range Removed {
		defaults := auth.DefaultRolePermissions[role]
		saved := make(map[string]bool, len(defaults))
		node := make(map[string]bool, len(defaults)+len(removed))
		for p, on := range defaults {
			saved[p], node[p] = on, on
		}
		for _, p := range removed {
			if saved[p] {
				t.Fatalf("%s still has %s, which noderoles lists as removed", role, p)
			}
			node[p] = true
		}
		auth.DefaultRolePermissions[role] = node
		t.Cleanup(func() { auth.DefaultRolePermissions[role] = saved })
	}
}
