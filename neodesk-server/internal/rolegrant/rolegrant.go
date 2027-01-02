// Package rolegrant gives a built-in role permissions it lacks by default
// for the length of one test: for tests whose account only stands for some
// account with a permission (a scoped account that reads IoT devices, a
// member who reads its organization), where the harness has no role
// overrides of its own. The role's defaults themselves are tested where
// they are set (auth/permissions.go).
package rolegrant

import (
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
)

// Grant gives the role the permissions until the test ends. Tests that call
// it must not run in parallel with others of their package.
func Grant(t testing.TB, role string, permissions ...string) {
	t.Helper()
	defaults := auth.DefaultRolePermissions[role]
	saved := make(map[string]bool, len(defaults))
	granted := make(map[string]bool, len(defaults)+len(permissions))
	for p, on := range defaults {
		saved[p], granted[p] = on, on
	}
	for _, p := range permissions {
		if !auth.ValidPermission(p) {
			t.Fatalf("rolegrant: %s is no permission", p)
		}
		granted[p] = true
	}
	auth.DefaultRolePermissions[role] = granted
	t.Cleanup(func() { auth.DefaultRolePermissions[role] = saved })
}
