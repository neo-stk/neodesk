// Package placement says where an account may put new computers: into which
// folders and which organizations. Invites, enrollment tokens and the
// Companion installer ask it.
package placement

import (
	"context"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
)

// Folder reads whether the folder is there and whether it is open to the
// account for putting devices into it (access.GroupRightsForUser).
func Folder(ctx context.Context, d *kit.Deps, user *session.User, folderID int64) (exists, open bool, err error) {
	folder, err := d.DeviceGroups.FolderByID(ctx, jsbind.Number(float64(folderID)))
	if err != nil || folder == nil {
		return false, false, err
	}
	group, err := d.Access.DeviceGroupByGUID(ctx, access.FolderGroupGUID(folderID))
	var rights access.GroupRights
	if err == nil {
		rights, err = d.Access.GroupRightsForUser(ctx, devicegroups.ScopeUser(user), group)
	}
	if err != nil {
		return true, false, err
	}
	return true, rights.Change, nil
}

// Everywhere reports whether every folder and organization is open to the
// account: it is a super admin or a global admin.
func Everywhere(user *session.User) bool {
	return user != nil && (auth.IsSuperAdminRole(user.Role) || user.Role == auth.RoleGlobalAdmin)
}

// Organization reports whether the account may reach the organization: one
// it is a member of, or any (Everywhere).
func Organization(ctx context.Context, d *kit.Deps, user *session.User, orgID string) bool {
	if Everywhere(user) {
		return true
	}
	if user == nil || d == nil || d.Store == nil {
		return false
	}
	orgs, _ := devicefields.Memberships(ctx, d.Store, user.ID, user.Username)
	return orgs[orgID]
}
