package permissions

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Custom roles: roles a super admin makes next to the built-in ones
// (auth.CustomRole). The routes make, change and delete them; the role
// list (GET /api/panel/roles) lists them after the built-in roles. A
// custom role's permissions are changed here or with the override routes,
// which for a custom role write through the same path: the accounts with
// the role are signed out, as when an account gets another role.

// The codes of refusals the permissions page tells apart.
const (
	codeRoleInUse      = "role_in_use"
	codeRoleLimit      = "role_limit"
	codeRoleTaken      = "role_label_taken"
	codeRoleBuiltIn    = "role_built_in"
	codePermissionHeld = "permission_not_held"
)

// builtInLabels are the names of the built-in roles and their English
// labels. A custom role can't be called like one of them.
var builtInLabels = map[string]bool{
	"super admin": true, "administrator": true, "server admin": true, "global admin": true,
	"remote operator": true, "viewer": true, "guest link issuer": true,
	"pro license (client api only)": true, "pro license": true,
}

func init() {
	for _, r := range auth.BuiltInRoles {
		builtInLabels[r] = true
	}
}

// roleBody is the body of a create or a change. Fields left out keep what
// the role has; on a create the label is required.
type roleBody struct {
	Label       *string   `json:"label"`
	Description *string   `json:"description"`
	Permissions *[]string `json:"permissions"`
	CopyFrom    *string   `json:"copy_from"`
}

// customRole is a custom role as the routes answer it.
type customRole struct {
	Name        string   `json:"name"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
	Custom      bool     `json:"custom"`
}

func roleAnswer(r *db.CustomRole) customRole {
	perms := r.Permissions
	if perms == nil {
		perms = []string{}
	}
	return customRole{Name: r.Name, Label: r.Label, Description: r.Description, Permissions: perms, Custom: true}
}

// registerCustom adds the custom role routes. Only the super admin roles
// manage roles (DECISIONS: a role that could make roles could make one
// with every permission it holds and give it on, which the role rules of
// Global admin don't foresee).
func (h *handlers) registerCustom(d *kit.Deps, superAdminOnly kit.Middleware) {
	r := d.Router
	r.Post("/api/panel/roles", h.createRole, d.RequireAuth, superAdminOnly)
	r.Patch("/api/panel/roles/{role}", h.updateRole, d.RequireAuth, superAdminOnly)
	r.Delete("/api/panel/roles/{role}", h.deleteRole, d.RequireAuth, superAdminOnly)
	r.Get("/api/panel/roles/{role}/uses", h.roleUses, d.RequireAuth, superAdminOnly)
}

// checkLabel trims a label and checks it: 1 to 60 characters, no control
// characters, not a built-in role's name.
func checkLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		return "", errors.New("A role needs a name")
	}
	if utf8.RuneCountInString(label) > auth.MaxCustomRoleLabel {
		return "", fmt.Errorf("A role name can be at most %d characters long", auth.MaxCustomRoleLabel)
	}
	for _, c := range label {
		if unicode.IsControl(c) {
			return "", errors.New("A role name can't contain control characters")
		}
	}
	if builtInLabels[strings.ToLower(label)] {
		return "", errors.New("A built-in role has this name")
	}
	return label, nil
}

func checkDescription(text string) (string, error) {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > auth.MaxCustomRoleDescription {
		return "", fmt.Errorf("A role description can be at most %d characters long", auth.MaxCustomRoleDescription)
	}
	for _, c := range text {
		if unicode.IsControl(c) && c != '\n' {
			return "", errors.New("A role description can't contain control characters")
		}
	}
	return text, nil
}

// checkPermissions reads a permission list: every name known (an older
// name counts as the ones it stands for), each once, in the order of
// auth.AllPermissions. Permissions the code fixes for a custom role (it
// gives no role, so it creates and deletes no account) are left out: they
// would have no effect. A list the caller wrote is refused first when it
// names one (fixedNamed); a copied role's are left out.
func checkPermissions(role string, list []string) ([]string, error) {
	fixed := map[string]bool{}
	for _, f := range access.FixedPermissions(role) {
		fixed[f.Permission] = true
	}
	have := map[string]bool{}
	for _, p := range list {
		p = strings.TrimSpace(p)
		if _, legacy := auth.LegacyPermissions[p]; !legacy && !auth.ValidPermission(p) {
			return nil, errors.New("Unknown permission: " + p)
		}
		for _, now := range auth.ExpandLegacy(p) {
			have[now] = true
		}
	}
	out := []string{}
	for _, p := range auth.AllPermissions {
		if have[p] && !fixed[p] {
			out = append(out, p)
		}
	}
	return out, nil
}

// fixedNamed refuses a list that names a permission the code fixes for
// the role, as the batch route does: storing it would change nothing, and
// a 200 would tell the caller it did. Older names are not checked, since
// one stands for several permissions; checkPermissions leaves the fixed
// ones of them out.
func fixedNamed(role string, list []string) error {
	fixed := map[string]bool{}
	for _, f := range access.FixedPermissions(role) {
		fixed[f.Permission] = true
	}
	for _, p := range list {
		if p = strings.TrimSpace(p); fixed[p] {
			return errors.New(p + " is fixed for the role " + role + " and cannot be changed")
		}
	}
	return nil
}

// slug is the part of a new role's name made from its label: lower case
// letters and digits, other characters as one underscore, at most 30.
func slug(label string) string {
	var b strings.Builder
	under := false
	for _, c := range strings.ToLower(label) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteRune(c)
			under = false
		case b.Len() > 0 && !under:
			b.WriteByte('_')
			under = true
		}
		if b.Len() >= 30 {
			break
		}
	}
	out := strings.Trim(b.String(), "_")
	if len(out) > 30 {
		out = strings.Trim(out[:30], "_")
	}
	if out == "" {
		out = "role"
	}
	return out
}

// newName is a name no custom role has: custom_<slug>, else with _2, _3
// and so on.
func newName(label string, existing []*db.CustomRole) string {
	taken := map[string]bool{}
	for _, r := range existing {
		taken[r.Name] = true
	}
	base := auth.CustomRolePrefix + slug(label)
	name := base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s_%d", base, i)
	}
	return name
}

// findCustom returns the stored custom role of that name.
func findCustom(list []*db.CustomRole, name string) *db.CustomRole {
	for _, r := range list {
		if r.Name == name {
			return r
		}
	}
	return nil
}

// store answers 503 when the console runs without the server's database.
func (h *handlers) store(w http.ResponseWriter, r *http.Request) db.CustomRoleStore {
	if h.deps.CustomRoles == nil {
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "api_errors.custom_roles_not_available", nil))
	}
	return h.deps.CustomRoles
}

// mayHold refuses, with 403, permissions the caller does not hold: nobody
// makes, changes or gives a role with more than they have.
func (h *handlers) mayHold(w http.ResponseWriter, r *http.Request, permissions []string) bool {
	missing, err := h.access.MissingPermission(r.Context(), callerRole(r), permissions)
	if err != nil {
		kit.FailCode(w, r, http.StatusServiceUnavailable, access.MsgPermissionService, access.CodePermissionService)
		return false
	}
	if missing != "" {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.permission_not_held", kit.Vars("permissions", missing)), codePermissionHeld)
		return false
	}
	return true
}

func callerRole(r *http.Request) string {
	if u := kit.User(r); u != nil {
		return u.Role
	}
	return ""
}

func callerName(r *http.Request) string {
	if u := kit.User(r); u != nil {
		return u.Username
	}
	return ""
}

// readBody reads a role body; a body that is no such object is 400.
func readBody(w http.ResponseWriter, r *http.Request) (roleBody, bool) {
	var body roleBody
	if err := kit.Bind(r, &body); err != nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_request_body", nil))
		return body, false
	}
	return body, true
}

// reload hands the stored roles to the role checks of this process and
// drops the role's cached permissions. Other cluster nodes read them
// within db.CustomRoleSyncInterval, and their permission cache lasts a
// second.
func (h *handlers) reload(store db.CustomRoleStore, role string) {
	if err := db.LoadCustomRoles(store); err != nil {
		h.log.Warn("Reading the custom roles failed:", err)
	}
	h.access.InvalidateRole(role)
}

// createRole answers POST /api/panel/roles with {label, description,
// permissions} or {label, description, copy_from}: a new custom role with
// those permissions, or with the permissions copy_from has now.
func (h *handlers) createRole(w http.ResponseWriter, r *http.Request) {
	store := h.store(w, r)
	if store == nil {
		return
	}
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	if body.Label == nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.role_needs_name", nil))
		return
	}
	label, err := checkLabel(*body.Label)
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	description := ""
	if body.Description != nil {
		if description, err = checkDescription(*body.Description); err != nil {
			kit.Fail(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	if body.Permissions != nil && body.CopyFrom != nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.give_permissions_copy_from_not_both", nil))
		return
	}
	existing, err := store.ListCustomRoles()
	if err != nil {
		h.log.Warn("Reading the custom roles failed:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_read_roles", nil))
		return
	}
	if len(existing) >= auth.MaxCustomRoles {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.custom_role_limit", kit.Vars("count", auth.MaxCustomRoles)), codeRoleLimit)
		return
	}
	for _, other := range existing {
		if strings.EqualFold(other.Label, label) {
			kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.another_role_has_name", nil), codeRoleTaken)
			return
		}
	}
	name := newName(label, existing)
	var wanted []string
	switch {
	case body.CopyFrom != nil:
		from, err := access.SafeAPIID(*body.CopyFrom, "role")
		if err != nil || !auth.ValidRole(from) {
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_role_copy", nil))
			return
		}
		for _, p := range auth.AllPermissions {
			held, err := h.access.RoleHasEffectivePermission(r.Context(), from, p)
			if err != nil {
				kit.FailCode(w, r, http.StatusServiceUnavailable, access.MsgPermissionService, access.CodePermissionService)
				return
			}
			if held {
				wanted = append(wanted, p)
			}
		}
	case body.Permissions != nil:
		wanted = *body.Permissions
		if err := fixedNamed(name, wanted); err != nil {
			kit.Fail(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	permissions, err := checkPermissions(name, wanted)
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if !h.mayHold(w, r, permissions) {
		return
	}
	role := &db.CustomRole{Name: name, Label: label, Description: description, Permissions: permissions, CreatedBy: callerName(r)}
	if err := store.CreateCustomRole(role); err != nil {
		if errors.Is(err, db.ErrCustomRoleExists) {
			kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.another_role_has_name", nil), codeRoleTaken)
			return
		}
		h.log.Warn("Creating a custom role failed:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_create_role", nil))
		return
	}
	h.reload(store, name)
	details := fmt.Sprintf("Role %s (%s) with %s", label, name, permissionWords(permissions))
	if body.CopyFrom != nil {
		details += ", copied from " + strings.TrimSpace(*body.CopyFrom)
	}
	if err := h.deps.LogAction(r, "role_created", details); err != nil {
		h.log.Warn("Audit entry of a new role failed:", err)
	}
	kit.OK(w, r, roleAnswer(role))
}

// permissionWords is "no permissions", or "3 permissions: a, b, c".
func permissionWords(list []string) string {
	if len(list) == 0 {
		return "no permissions"
	}
	return fmt.Sprintf("%d permissions: %s", len(list), strings.Join(list, ", "))
}

// customTarget reads the {role} of the path: a custom role that is
// stored. A built-in role answers 400, an unknown one 404.
func (h *handlers) customTarget(w http.ResponseWriter, r *http.Request, store db.CustomRoleStore) (*db.CustomRole, bool) {
	name, err := access.SafeAPIID(r.PathValue("role"), "role")
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, err.Error())
		return nil, false
	}
	if auth.IsBuiltInRole(name) {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.built_roles_cannot_renamed_deleted", nil), codeRoleBuiltIn)
		return nil, false
	}
	list, err := store.ListCustomRoles()
	if err != nil {
		h.log.Warn("Reading the custom roles failed:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_read_roles", nil))
		return nil, false
	}
	role := findCustom(list, name)
	if role == nil {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.role_not_found", nil))
		return nil, false
	}
	return role, true
}

// updateRole answers PATCH /api/panel/roles/{role} with {label,
// description, permissions}, each optional: permissions replace the
// role's. The name stays. When the permissions change, the accounts with
// the role are signed out.
func (h *handlers) updateRole(w http.ResponseWriter, r *http.Request) {
	store := h.store(w, r)
	if store == nil {
		return
	}
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	if body.CopyFrom != nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.copy_from_only_works_when_role", nil))
		return
	}
	role, ok := h.customTarget(w, r, store)
	if !ok {
		return
	}
	changed := *role
	var err error
	if body.Label != nil {
		if changed.Label, err = checkLabel(*body.Label); err != nil {
			kit.Fail(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	if body.Description != nil {
		if changed.Description, err = checkDescription(*body.Description); err != nil {
			kit.Fail(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	changed.Permissions = nil
	if body.Permissions != nil {
		if err = fixedNamed(role.Name, *body.Permissions); err != nil {
			kit.Fail(w, r, http.StatusBadRequest, err.Error())
			return
		}
		if changed.Permissions, err = checkPermissions(role.Name, *body.Permissions); err != nil {
			kit.Fail(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	h.saveRole(w, r, store, role, &changed)
}

// saveRole stores changed over role after the give rule: the caller holds
// every permission the role has and gets. It signs out the role's
// accounts when the permissions change, writes the audit entry and
// answers the role.
func (h *handlers) saveRole(w http.ResponseWriter, r *http.Request, store db.CustomRoleStore, role, changed *db.CustomRole) {
	if !h.mayHold(w, r, role.Permissions) {
		return
	}
	if changed.Permissions != nil && !h.mayHold(w, r, changed.Permissions) {
		return
	}
	changed.UpdatedBy = callerName(r)
	if err := store.UpdateCustomRole(changed); err != nil {
		switch {
		case errors.Is(err, db.ErrCustomRoleExists):
			kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.another_role_has_name", nil), codeRoleTaken)
		case errors.Is(err, db.ErrNoCustomRole):
			kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.role_not_found", nil))
		default:
			h.log.Warn("Changing a custom role failed:", err)
			kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_change_role", nil))
		}
		return
	}
	h.reload(store, role.Name)
	var parts []string
	if changed.Label != role.Label {
		parts = append(parts, fmt.Sprintf("renamed from %s to %s", role.Label, changed.Label))
	}
	if changed.Description != role.Description {
		parts = append(parts, "description changed")
	}
	granted, taken := diff(role.Permissions, changed.Permissions)
	if len(granted) > 0 {
		parts = append(parts, strings.Join(granted, ", ")+" granted")
	}
	if len(taken) > 0 {
		parts = append(parts, strings.Join(taken, ", ")+" taken away")
	}
	signedOut := 0
	if len(granted)+len(taken) > 0 {
		n, err := h.signOutRole(r.Context(), role.Name)
		if err != nil {
			h.log.Warn("Signing out the accounts of role", role.Name, "failed:", err)
		}
		signedOut = n
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d accounts signed out", n))
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "nothing changed")
	}
	if err := h.deps.LogAction(r, "role_changed", fmt.Sprintf("Role %s (%s): %s", changed.Label, role.Name, strings.Join(parts, "; "))); err != nil {
		h.log.Warn("Audit entry of a role change failed:", err)
	}
	if changed.Permissions == nil {
		changed.Permissions = role.Permissions
	}
	type answer struct {
		customRole
		SignedOut int `json:"signed_out"`
	}
	kit.OK(w, r, answer{customRole: roleAnswer(changed), SignedOut: signedOut})
}

// diff is what after grants and takes away from before; a nil after
// changes nothing.
func diff(before, after []string) (granted, taken []string) {
	if after == nil {
		return nil, nil
	}
	had := map[string]bool{}
	for _, p := range before {
		had[p] = true
	}
	has := map[string]bool{}
	for _, p := range after {
		has[p] = true
		if !had[p] {
			granted = append(granted, p)
		}
	}
	for _, p := range before {
		if !has[p] {
			taken = append(taken, p)
		}
	}
	return granted, taken
}

// signOutRole ends the console sessions of every account with the role
// and revokes their client sign-ins, as a new role for one account does.
func (h *handlers) signOutRole(ctx context.Context, role string) (int, error) {
	rows, err := h.deps.Store.Query(ctx, `SELECT id FROM users WHERE role = ?`, role)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var first error
	for _, id := range ids {
		if h.deps.Sessions != nil {
			if err := h.deps.Sessions.EndAccount(ctx, id, ""); err != nil && first == nil {
				first = err
			}
		}
		if h.deps.Authn != nil {
			if err := h.deps.Authn.RevokeClientTokens(ctx, id, "", ""); err != nil && first == nil {
				first = err
			}
		}
	}
	return len(ids), first
}

// usesAnswer is what still names a role, with the sign-in settings by the
// part of Settings they are in: "ldap", "oidc", "saml" (SAML, and SCIM,
// which makes accounts with SAML's default role) and "passkeys".
type usesAnswer struct {
	Accounts int      `json:"accounts"`
	APIKeys  int      `json:"api_keys"`
	Settings []string `json:"settings"`
	InUse    bool     `json:"in_use"`
}

func usesOf(u db.CustomRoleUses) usesAnswer {
	out := usesAnswer{Accounts: u.Accounts, APIKeys: u.APIKeys, Settings: []string{}, InUse: u.InUse()}
	seen := map[string]bool{}
	for _, key := range u.Settings {
		part := strings.SplitN(key, ".", 2)[0]
		if key == "passkey_required_roles" {
			part = "passkeys"
		}
		if !seen[part] {
			seen[part] = true
			out.Settings = append(out.Settings, part)
		}
	}
	return out
}

// usesWords is the refusal's text: "3 accounts, 1 API key, the LDAP
// settings".
func usesWords(u usesAnswer) string {
	var parts []string
	plural := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	if u.Accounts > 0 {
		parts = append(parts, plural(u.Accounts, "account", "accounts"))
	}
	if u.APIKeys > 0 {
		parts = append(parts, plural(u.APIKeys, "API key", "API keys"))
	}
	names := map[string]string{"ldap": "LDAP", "oidc": "single sign-on (OIDC)", "saml": "SAML and SCIM", "passkeys": "passkey sign-in"}
	for _, s := range u.Settings {
		parts = append(parts, "the "+names[s]+" settings")
	}
	return strings.Join(parts, ", ")
}

// roleUses answers GET /api/panel/roles/{role}/uses.
func (h *handlers) roleUses(w http.ResponseWriter, r *http.Request) {
	store := h.store(w, r)
	if store == nil {
		return
	}
	role, ok := h.customTarget(w, r, store)
	if !ok {
		return
	}
	u, err := store.CustomRoleUses(role.Name)
	if err != nil {
		h.log.Warn("Counting the uses of a role failed:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_read_where_role_used", nil))
		return
	}
	kit.OK(w, r, usesOf(u))
}

// deleteRole answers DELETE /api/panel/roles/{role}. A role that accounts,
// API keys or sign-in settings still name answers 409 with what uses it.
func (h *handlers) deleteRole(w http.ResponseWriter, r *http.Request) {
	store := h.store(w, r)
	if store == nil {
		return
	}
	role, ok := h.customTarget(w, r, store)
	if !ok {
		return
	}
	if !h.mayHold(w, r, role.Permissions) {
		return
	}
	u, err := store.CustomRoleUses(role.Name)
	if err != nil {
		h.log.Warn("Counting the uses of a role failed:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_read_where_role_used", nil))
		return
	}
	if uses := usesOf(u); uses.InUse {
		type refusal struct {
			Success bool       `json:"success"`
			Error   string     `json:"error"`
			Code    string     `json:"code"`
			Uses    usesAnswer `json:"uses"`
		}
		kit.JSON(w, r, http.StatusConflict, refusal{Error: "This role is still in use: " + usesWords(uses), Code: codeRoleInUse, Uses: uses})
		return
	}
	if err := store.DeleteCustomRole(role.Name); err != nil {
		if errors.Is(err, db.ErrNoCustomRole) {
			kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.role_not_found", nil))
			return
		}
		h.log.Warn("Deleting a custom role failed:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_delete_role", nil))
		return
	}
	h.reload(store, role.Name)
	if err := h.deps.LogAction(r, "role_deleted", fmt.Sprintf("Role %s (%s), which had %s", role.Label, role.Name, permissionWords(role.Permissions))); err != nil {
		h.log.Warn("Audit entry of a deleted role failed:", err)
	}
	kit.OK(w, r, nil)
}

// changeCustom applies override changes to a custom role: granted true
// gives the permission, false and null take it away, since a custom role
// has no built-in permissions to go back to. It answers as the override
// routes do and reports whether it answered (role is a custom role).
func (h *handlers) changeCustom(w http.ResponseWriter, r *http.Request, roleName string, changes []batchChange, batch bool) bool {
	if !auth.IsCustomRole(roleName) {
		return false
	}
	store := h.store(w, r)
	if store == nil {
		return true
	}
	list, err := store.ListCustomRoles()
	if err != nil {
		h.log.Warn("Reading the custom roles failed:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_read_role_permissions", nil))
		return true
	}
	role := findCustom(list, roleName)
	if role == nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "users.invalid_role", nil))
		return true
	}
	had := map[string]bool{}
	for _, p := range role.Permissions {
		had[p] = true
	}
	previous := make([]batchChange, len(changes))
	next := map[string]bool{}
	for p := range had {
		next[p] = true
	}
	for i, c := range changes {
		previous[i] = batchChange{permission: c.permission}
		if had[c.permission] {
			yes := true
			previous[i].granted = &yes
		}
		next[c.permission] = c.granted != nil && *c.granted
	}
	var wanted []string
	for p, on := range next {
		if on {
			wanted = append(wanted, p)
		}
	}
	changed := *role
	if changed.Permissions, err = checkPermissions(role.Name, wanted); err != nil {
		kit.Fail(w, r, http.StatusBadRequest, err.Error())
		return true
	}
	if !h.mayHold(w, r, role.Permissions) || !h.mayHold(w, r, changed.Permissions) {
		return true
	}
	changed.UpdatedBy = callerName(r)
	if err := store.UpdateCustomRole(&changed); err != nil {
		h.log.Warn("Changing a custom role failed:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_set_permission", nil))
		return true
	}
	h.reload(store, role.Name)
	granted, taken := diff(role.Permissions, changed.Permissions)
	parts := []string{}
	if len(granted) > 0 {
		parts = append(parts, strings.Join(granted, ", ")+" granted")
	}
	if len(taken) > 0 {
		parts = append(parts, strings.Join(taken, ", ")+" taken away")
	}
	if len(parts) > 0 {
		if n, err := h.signOutRole(r.Context(), role.Name); err != nil {
			h.log.Warn("Signing out the accounts of role", role.Name, "failed:", err)
		} else if n > 0 {
			parts = append(parts, fmt.Sprintf("%d accounts signed out", n))
		}
		if err := h.deps.LogAction(r, "role_changed", fmt.Sprintf("Role %s (%s): %s", role.Label, role.Name, strings.Join(parts, "; "))); err != nil {
			h.log.Warn("Audit entry of a role change failed:", err)
		}
	}
	if !batch {
		kit.JSON(w, r, http.StatusOK, goapi.NewObject("success", true, "data", goapi.NewObject("status", "ok")))
		return true
	}
	perms := make([]any, 0, len(changed.Permissions))
	for _, p := range changed.Permissions {
		perms = append(perms, p)
	}
	data := goapi.NewObject("previous", changeList(previous), "permissions", perms)
	kit.JSON(w, r, http.StatusOK, goapi.NewObject("success", true, "data", data))
	return true
}
