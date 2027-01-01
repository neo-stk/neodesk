package auth

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
)

// Custom roles are roles an administrator makes on the Permissions page,
// next to the built-in ones. Each has a stable name, CustomRolePrefix and
// a word made from its first label, that role maps, API keys and the
// users table store; the label is what the console shows and can change.
// A custom role has no built-in permissions: every permission it has is a
// granted row in role_permissions. It is no server-level role, gives no
// role and is on the level of Viewer (CustomRoleLevel).
//
// The roles live in the database (table custom_roles). Every process keeps
// a copy in memory that db.SyncCustomRoles reloads, so the role checks of
// this package never wait for the database.

// CustomRolePrefix starts the name of every custom role, so a custom role
// never takes the name of a built-in role, also not of one added later.
const CustomRolePrefix = "custom_"

// MaxCustomRoles is how many custom roles a server keeps at most.
const MaxCustomRoles = 50

// MaxCustomRoleLabel and MaxCustomRoleDescription are the longest label and
// description of a custom role, in characters.
const (
	MaxCustomRoleLabel       = 60
	MaxCustomRoleDescription = 300
)

// CustomRoleLevel is the level of every custom role (RoleLevel): that of
// Viewer and Guest link issuer. In a group to role map a custom role wins
// over Viewer only when its line comes first, and loses to Remote
// operator and the admin roles.
const CustomRoleLevel = 1

// CustomRole is one custom role as the role checks know it.
type CustomRole struct {
	Name        string
	Label       string
	Description string
}

var customRoleName = regexp.MustCompile(`^custom_[a-z0-9_]{1,40}$`)

// CustomRoleName reports whether name has the form of a custom role's
// name: CustomRolePrefix and up to 40 lower case letters, digits and
// underscores. It does not say whether the role exists.
func CustomRoleName(name string) bool { return customRoleName.MatchString(name) }

var customRoles atomic.Pointer[map[string]CustomRole]

// SetCustomRoles replaces the custom roles this process knows. Entries
// whose name has not the form of a custom role are left out.
func SetCustomRoles(list []CustomRole) {
	m := make(map[string]CustomRole, len(list))
	for _, r := range list {
		if CustomRoleName(r.Name) {
			m[r.Name] = r
		}
	}
	customRoles.Store(&m)
}

// IsCustomRole reports whether role is a custom role this process knows.
func IsCustomRole(role string) bool {
	if !strings.HasPrefix(role, CustomRolePrefix) {
		return false
	}
	_, ok := LookupCustomRole(role)
	return ok
}

// LookupCustomRole returns the custom role of that name.
func LookupCustomRole(role string) (CustomRole, bool) {
	m := customRoles.Load()
	if m == nil {
		return CustomRole{}, false
	}
	r, ok := (*m)[role]
	return r, ok
}

// CustomRoles returns the custom roles this process knows, by label.
func CustomRoles() []CustomRole {
	m := customRoles.Load()
	if m == nil {
		return nil
	}
	out := make([]CustomRole, 0, len(*m))
	for _, r := range *m {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b CustomRole) int { return CompareCustomRoles(a.Label, a.Name, b.Label, b.Name) })
	return out
}

// CompareCustomRoles is the order of two custom roles: by label without
// case, then by name.
func CompareCustomRoles(labelA, nameA, labelB, nameB string) int {
	return cmp.Or(strings.Compare(strings.ToLower(labelA), strings.ToLower(labelB)), strings.Compare(nameA, nameB))
}

// BuiltInRoles are the roles accounts and API keys can be given that the
// server brings, in the order the permissions page lists them.
var BuiltInRoles = []string{
	RoleSuperAdmin, RoleAdmin, RoleServerAdmin, RoleGlobalAdmin,
	RoleOperator, RoleViewer, RoleGuestIssuer, RolePro,
}

// AssignableRoles are the built-in roles followed by the custom roles, by
// label: every role an account or an API key can be given.
func AssignableRoles() []string {
	out := append([]string(nil), BuiltInRoles...)
	for _, r := range CustomRoles() {
		out = append(out, r.Name)
	}
	return out
}

// IsBuiltInRole reports whether role is one of BuiltInRoles.
func IsBuiltInRole(role string) bool {
	return slices.Contains(BuiltInRoles, role)
}
