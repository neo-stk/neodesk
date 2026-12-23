package db

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// TestSetOrgMemberRole: the organization role of a linked account changes
// in that organization only, and says whether it changed; an account that
// is no member and an organization's own accounts (no server user) stay as
// they are.
func TestSetOrgMemberRole(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		now := httpx.TimeOf(time.Now())
		user := &User{Username: "role-member", PasswordHash: "x", Role: "operator"}
		if err := database.CreateUser(user); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"role-a", "role-b"} {
			if err := database.CreateOrganization(&Organization{ID: id, Name: id, Slug: id, Settings: "{}", CreatedAt: now}); err != nil {
				t.Fatal(err)
			}
			if _, err := database.LinkUserToOrg(id, user.ID, OrgRoleUser); err != nil {
				t.Fatal(err)
			}
		}
		if err := database.CreateOrgUser(&OrgUser{ID: "role-own", OrgID: "role-a", Username: "own", PasswordHash: "x", Role: OrgRoleUser, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			user    int64
			role    string
			changed bool
		}{{user.ID, OrgRoleAdmin, true}, {user.ID, OrgRoleAdmin, false}, {user.ID, OrgRoleUser, true}, {user.ID, OrgRoleAdmin, true}, {user.ID + 1000, OrgRoleAdmin, false}, {0, OrgRoleAdmin, false}} {
			if changed, err := database.SetOrgMemberRole("role-a", c.user, c.role); err != nil || changed != c.changed {
				t.Errorf("user %d to %s: changed %v, %v, want %v", c.user, c.role, changed, err, c.changed)
			}
		}
		for org, want := range map[string]string{"role-a": OrgRoleAdmin, "role-b": OrgRoleUser} {
			if u, err := database.GetOrgUserByServerUserID(org, user.ID); err != nil || u == nil || u.Role != want {
				t.Errorf("the role in %s: %+v, %v, want %s", org, u, err, want)
			}
		}
		if u, err := database.GetOrgUser("role-own"); err != nil || u == nil || u.Role != OrgRoleUser {
			t.Errorf("the organization's own account: %+v, %v", u, err)
		}
	})
}
