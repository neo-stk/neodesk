package securitymail

import (
	"context"
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The mail about password sign-in goes to the super admins with an address
// who can sign in.
func TestSuperAdminsWhoCanSignIn(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		off, on := db.Pick("0", "FALSE"), db.Pick("1", "TRUE")
		for _, u := range []struct{ id, name, role, email, disabled string }{
			{"101", "ada", "super_admin", "ada@example.test", off},
			{"102", "bea", "admin", "bea@example.test", off},
			{"103", "cid", "super_admin", "cid@example.test", on},
			{"104", "dot", "super_admin", "", off},
			{"105", "eve", "operator", "eve@example.test", off},
		} {
			if _, err := db.Exec(ctx, `INSERT INTO users (id, username, password_hash, role, email, disabled)
				VALUES (`+u.id+`, ?, 'x', ?, ?, `+u.disabled+`)`, u.name, u.role, u.email); err != nil {
				t.Fatal(err)
			}
		}
		if ids, err := superAdmins(ctx, db); err != nil || !slices.Equal(ids, []int64{101, 102}) {
			t.Errorf("super admins %v, %v; want 101 and 102", ids, err)
		}
	})
}
