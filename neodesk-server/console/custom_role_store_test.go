package console

import (
	"errors"
	"reflect"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// TestCustomRoleStore runs the custom role table on SQLite and
// PostgreSQL: a role keeps its permissions, a second role can't take a
// label in another case, a change replaces the permissions, the uses are
// counted, and a delete takes the permissions along.
func TestCustomRoleStore(t *testing.T) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		gdb := storetest.GoServer(t, sdb)
		role := &db.CustomRole{Name: "custom_desk", Label: "Desk", Description: "First line",
			Permissions: []string{auth.PermAuditView, auth.PermDeviceView, "no.such"}, CreatedBy: "alice"}
		if err := gdb.CreateCustomRole(role); err != nil {
			t.Fatal(err)
		}
		if err := gdb.CreateCustomRole(&db.CustomRole{Name: "custom_desk_2", Label: "DESK"}); !errors.Is(err, db.ErrCustomRoleExists) {
			t.Errorf("a second role called DESK: %v", err)
		}
		list, err := gdb.ListCustomRoles()
		if err != nil || len(list) != 1 {
			t.Fatalf("list: %v %v", list, err)
		}
		if got := list[0].Permissions; !reflect.DeepEqual(got, []string{auth.PermDeviceView, auth.PermAuditView}) {
			t.Errorf("permissions %v", got)
		}
		if list[0].Label != "Desk" || list[0].Description != "First line" || list[0].CreatedBy != "alice" || list[0].CreatedAt.IsZero() {
			t.Errorf("stored %+v", list[0])
		}

		if err := gdb.UpdateCustomRole(&db.CustomRole{Name: "custom_desk", Label: "Front desk", Permissions: []string{auth.PermUserView}}); err != nil {
			t.Fatal(err)
		}
		if err := gdb.UpdateCustomRole(&db.CustomRole{Name: "custom_gone", Label: "x"}); !errors.Is(err, db.ErrNoCustomRole) {
			t.Errorf("change of a role that is not there: %v", err)
		}
		list, _ = gdb.ListCustomRoles()
		if list[0].Label != "Front desk" || !reflect.DeepEqual(list[0].Permissions, []string{auth.PermUserView}) {
			t.Errorf("after the change %+v", list[0])
		}

		if err := gdb.CreateUser(&db.User{Username: "dora", PasswordHash: "x", Role: "custom_desk", AuthProvider: "local"}); err != nil {
			t.Fatal(err)
		}
		if err := gdb.SetConfig("oidc.default_role", "custom_desk"); err != nil {
			t.Fatal(err)
		}
		if err := gdb.SetConfig("passkey_required_roles", `["operator","custom_desk"]`); err != nil {
			t.Fatal(err)
		}
		uses, err := gdb.CustomRoleUses("custom_desk")
		want := db.CustomRoleUses{Accounts: 1, Settings: []string{"oidc.default_role", "passkey_required_roles"}}
		if err != nil || !reflect.DeepEqual(uses, want) {
			t.Errorf("uses %+v %v, want %+v", uses, err, want)
		}

		if err := gdb.DeleteCustomRole("custom_desk"); err != nil {
			t.Fatal(err)
		}
		if left, _ := gdb.ListRolePermissions("custom_desk"); len(left) != 0 {
			t.Errorf("permissions left after the delete: %v", left)
		}
		if err := gdb.DeleteCustomRole("custom_desk"); !errors.Is(err, db.ErrNoCustomRole) {
			t.Errorf("second delete: %v", err)
		}
	})
}
