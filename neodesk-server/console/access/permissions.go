package access

import (
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
)

const rolePro = auth.RolePro

// PermissionSet is the effective permission set of a role.
type PermissionSet map[string]struct{}

// Has reports whether the set holds the permission.
func (s PermissionSet) Has(permission string) bool {
	_, ok := s[permission]
	return ok
}

// clone returns a copy the caller may change.
func (s PermissionSet) clone() PermissionSet {
	out := make(PermissionSet, len(s))
	for p := range s {
		out[p] = struct{}{}
	}
	return out
}

func newPermissionSet(permissions []string) PermissionSet {
	out := make(PermissionSet, len(permissions))
	for _, p := range permissions {
		out[p] = struct{}{}
	}
	return out
}

// IsSuperAdminRole reports whether the role passes every permission check:
// super_admin and the older admin.
func IsSuperAdminRole(role string) bool { return auth.IsSuperAdminRole(role) }

// UnlimitedFormerID reports whether the role may hand on, release or approve an
// ID another device had: an account that isn't limited to an organization or
// groups — a super admin or a global admin, as the API server's deviceInScope.
func UnlimitedFormerID(role string) bool {
	return auth.IsSuperAdminRole(role) || role == auth.RoleGlobalAdmin
}

// IsAdminRole reports whether the role is one of the four admin roles the
// older role checks let through: super_admin, admin, global_admin and
// server_admin.
func IsAdminRole(role string) bool { return auth.IsServerLevel(role) }

// ProRoleBlocksPermission reports whether the permission is one a pro
// account can never hold, whatever the role's overrides say: device and
// remote target permissions and the assignment of devices to organizations.
func ProRoleBlocksPermission(role, permission string) bool {
	return auth.IsProRole(role) && auth.ProRoleBlocksPermission(permission)
}

// RoleHasPermission reports whether a role has a permission by the built-in
// map alone, without overrides. Super admins have every permission, unknown
// roles none.
func RoleHasPermission(role, permission string) bool {
	return auth.RoleHasPermission(role, permission)
}

// Context is what a request's permission checks look at: who is signed in,
// the role's effective permissions, the account's panel access policy and
// the panel section the guard found for the path. Service.Load fills it once
// per request; Guard sets Section.
type Context struct {
	// UserID is the id of the signed-in account, 0 without a session.
	UserID int64
	// HasUser reports whether the session carries its user record.
	HasUser bool
	// Role is the role in the session, "" without one.
	Role string

	// Loaded is set once the role's permissions were looked up for this
	// request, successfully or not. Checks on a context that was never
	// loaded fall back to the built-in role map.
	Loaded bool
	// Permissions is the role's effective set, nil when it was not loaded
	// (super admins, no role, or a failed lookup).
	Permissions PermissionSet
	// PermissionErr is why the role's permissions could not be loaded.
	PermissionErr error

	// Policy is the account's effective panel access policy, nil when it
	// was not loaded.
	Policy *Policy
	// PolicyErr is why the policy could not be loaded.
	PolicyErr error

	// Section is the panel section of the request's path, "" when no guard
	// rule matches or nobody is signed in.
	Section string

	// Cap is the permission set of the API token that signed the request
	// in, nil for a browser session. A permission counts only when the
	// role holds it and the token was given it, and a panel section's
	// level is at most what the token's permissions reach there
	// (LegacySectionCeiling). See package admintoken.
	Cap PermissionSet
	// CapFull says the token is full: made with every permission its
	// account held then, it may do what the account may do now. Checks by
	// role pass a token only when it is full.
	CapFull bool
	// withheld are the permissions the token was given that its cap
	// leaves out because it is not full (DropFromCap): server.config.
	withheld PermissionSet
}

// Token reports whether an API token signed the request in.
func (c *Context) Token() bool { return c.Cap != nil }

// LimitToToken caps the context to an API token. full is the token's
// stored mark (admintoken.Token.Full): a full token's cap is every
// permission of known, so it may do what the account may do now, also
// with permissions the account gained after the token was made. Any
// other token's cap is its own permissions. When the role's permissions
// could not be loaded the token does not count as full. Call it after
// Load.
func (c *Context) LimitToToken(permissions []string, full bool, known []string) {
	if full {
		c.Cap = newPermissionSet(known)
	} else {
		c.Cap = newPermissionSet(permissions)
	}
	c.CapFull = full && !c.permissionLookupFailed()
}

// DropFromCap takes a permission the token was given out of its cap,
// because the token is not full. A refusal for it says so
// (MsgTokenNotFullFor).
func (c *Context) DropFromCap(permission string) {
	if c.Cap != nil && c.Cap.Has(permission) {
		delete(c.Cap, permission)
		if c.withheld == nil {
			c.withheld = PermissionSet{}
		}
		c.withheld[permission] = struct{}{}
	}
}

// Withheld reports whether the token was given the permission and lost it
// because it is not full.
func (c *Context) Withheld(permission string) bool {
	return c.withheld.Has(permission)
}

// TokenLacks reports whether the role holds the permission but the
// request's API token was not given it.
func (c *Context) TokenLacks(permission string) bool {
	return c.Cap != nil && !c.Cap.Has(permission) && c.roleOrSuperHolds(permission)
}

func (c *Context) roleOrSuperHolds(permission string) bool {
	if ProRoleBlocksPermission(c.Role, permission) {
		return false
	}
	return IsSuperAdminRole(c.Role) || c.roleHolds(permission)
}

// permissionLookupFailed reports whether the role's permissions were looked
// up and the lookup failed.
func (c *Context) permissionLookupFailed() bool {
	return c.Loaded && c.PermissionErr != nil
}

// HasPermission reports whether the request's account has the permission.
// The role decides first, and the panel section can only take away:
//
//  1. A pro account never has a device permission.
//  2. Super admins have every permission.
//  3. The role must hold the permission: in its effective permissions when
//     they were loaded, never when loading them failed, else in the
//     built-in role map.
//  4. On a path with a panel section, the section's own two permissions
//     also need the account's level there: the read permission needs
//     read, the write permission needs write. The read permission is
//     looked at first, so in a section whose two permissions are the
//     same the permission needs read; the guard asks write for writes.
func (c *Context) HasPermission(permission string) bool {
	if ProRoleBlocksPermission(c.Role, permission) {
		return false
	}
	if c.Cap != nil && !c.Cap.Has(permission) {
		return false
	}
	if IsSuperAdminRole(c.Role) {
		return true
	}
	if !c.roleHolds(permission) {
		return false
	}
	if level, ok := c.sectionLevel(); ok {
		if entry, known := CatalogEntry(c.Section); known {
			if entry.ReadPermission != "" && string(entry.ReadPermission) == permission {
				return rank(level) >= rank(LevelRead)
			}
			if entry.WritePermission != "" && string(entry.WritePermission) == permission {
				return rank(level) >= rank(LevelWrite)
			}
		}
	}
	return true
}

// roleHolds reports whether the account's role has the permission: by its
// effective permissions when they were loaded, not at all when loading
// them failed, else by the built-in role map.
func (c *Context) roleHolds(permission string) bool {
	if c.Permissions != nil {
		return c.Permissions.Has(permission)
	}
	if c.permissionLookupFailed() {
		return false
	}
	return RoleHasPermission(c.Role, permission)
}

// sectionLevel returns the account's level in the request's section, when
// the policy has that section.
func (c *Context) sectionLevel() (Level, bool) {
	if c.Policy == nil || c.Section == "" {
		return LevelNone, false
	}
	entry, ok := c.Policy.Sections.Get(c.Section)
	if !ok {
		return LevelNone, false
	}
	return NormalizeLevel(string(entry.Access)), true
}

// UIPermissions lists every permission the web app checks in the browser.
// The bootstrap sends the ones the account has; the server still checks
// each request on its own.
var UIPermissions = []string{
	"server.config", "server.keys", "server.attestation", "blocklist.edit",
	"device.edit", "device.view", "device.connect", "device.ban", "device.delete",
	"device.connection_mode", "device.change_id",
	"org.manage_devices", "org.manage_users", "org.create", "org.edit", "org.delete",
	"branding.edit", "enrollment.approve", "enrollment.manage",
	"billing.view", "billing.manage", "billing.reports", "billing.export",
	"audit.view", "user.view", "user.create", "user.edit", "user.delete", "metrics.view",
	"remote_target.view", "remote_target.edit", "remote_target.delete",
	"remote_target.connect", "remote_target.test",
	"guest.create", "chat.support", "chat.team", "chat.assign", "chat.canned_manage", "chat.teams_manage", "cdap.view", "cdap.command", "cdap.terminal", "cdap.files",
	"mesh.terminal", "mesh.power", "mesh.files",
}

// LaterUIPermissions are the permissions the web console decides by that
// came after the Node console, whose list UIPermissions keeps as it was.
// The bootstrap lists them after UIPermissions (GrantedConsolePermissions).
var LaterUIPermissions = []string{
	// Saved sign-in (L469): the device panel offers its sheet and the
	// viewer its Sign in button by them
	"device.signin_use", "device.signin_manage",
	// User management: sign-in security of other accounts, "Sign in as",
	// and exporting and erasing an account's personal data
	"user.security", "user.impersonate", "user.personal_data",
	// Recordings kept on the server: the Recordings page, its download
	// and delete buttons, and the rules
	"recording.view", "recording.download", "recording.delete", "recording.manage",
	// Device passwords set from the console: the device panel offers its
	// sheet and Show by them
	"device.password_set", "device.password_use", "device.password_view",
	// Legal holds on recordings: the hold and lift buttons of a recording
	"recording.hold",
	// Device fields: the Fields card's edit, bulk edit, and the restricted
	// fields
	"device.fields_edit", "device.fields_restricted",
	// The check of the audit log's hash chain on Forwarding
	"audit.verify",
	// The device panel's Security tab: the Wazuh agent of a device
	"device.security_view",
	// The device panel's response actions: end sessions, block, lock,
	// message; and isolate and release
	"device.respond", "device.isolate",
	// The Wazuh connections an account reaches, without server.config
	"wazuh.manage",
	// The NeoDesk agent's Files view in the device panel
	"agent.files",
	// The terminal and files of a server without a desktop, and its
	// sign-in account
	"device.shell",
}

// GrantedConsolePermissions returns GrantedUIPermissions and then the
// permissions of LaterUIPermissions the account has, in that order: the
// permissions of the console's bootstrap.
func (c *Context) GrantedConsolePermissions() []string {
	out := c.GrantedUIPermissions()
	for _, p := range LaterUIPermissions {
		if c.HasPermission(p) {
			out = append(out, p)
		}
	}
	return out
}

// GrantedUIPermissions returns the permissions of UIPermissions the account
// has, in that order.
func (c *Context) GrantedUIPermissions() []string {
	out := make([]string, 0, len(UIPermissions))
	for _, p := range UIPermissions {
		if c.HasPermission(p) {
			out = append(out, p)
		}
	}
	return out
}
