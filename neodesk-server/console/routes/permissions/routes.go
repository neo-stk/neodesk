// Package permissions answers the permissions page: the roles with their
// built-in permissions, a role's permissions in effect, and the stored
// overrides, which only super admins may change. The data is the API
// server's; the answers are those of its client (console/goapi), {success,
// data} or {success, error}. A call the API server refused is answered
// with its status and its reason, one that got no answer with 502.
package permissions

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

type handlers struct {
	api    *goapi.Client
	access *access.Service
	deps   *kit.Deps
	log    *kit.Logger
}

// Register adds the group's routes. Changing an override takes the super
// admin role, not server.config: with that permission alone a server admin
// could grant its own role anything.
func Register(d *kit.Deps) {
	h := &handlers{api: d.GoAPI, access: d.Access, deps: d, log: d.Log}
	r := d.Router
	superAdminOnly := d.RequireRole("super_admin")
	r.Get("/api/panel/roles", h.roles, d.RequireAuth, d.RequirePermission("user.view"))
	r.Get("/api/panel/roles/{role}/permissions", h.rolePermissions, d.RequireAuth, d.RequirePermission("user.view"))
	r.Get("/api/panel/role-permissions", h.overrides, d.RequireAuth, d.RequirePermission("server.config"))
	r.Post("/api/panel/role-permissions", h.setOverride, d.RequireAuth, superAdminOnly)
	r.Post("/api/panel/role-permissions/batch", h.batch, d.RequireAuth, superAdminOnly)
	r.Delete("/api/panel/role-permissions/{role}/{permission}", h.deleteOverride, d.RequireAuth, superAdminOnly)
	h.registerCustom(d, superAdminOnly)
}

// failed is the answer to a call that did not work. The error is what the
// client reported; the key is left out when it reported none.
type failed struct {
	Success bool `json:"success"`
	Error   any  `json:"error,omitempty"`
}

// errorOf is result.error for the answer: nil when the result has no such
// key, so that the key is left out, as an undefined value is.
func errorOf(result *goapi.Object) any {
	if !result.Has("error") {
		return nil
	}
	if e := result.Get("error"); e != nil {
		return e
	}
	return jsonNull{}
}

// jsonNull is an error the result holds as null: it is sent as null.
type jsonNull struct{}

func (jsonNull) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// answerRead sends the result of a read: as it is when it worked, with
// the API server's status and reason when it refused, and with status 500
// and the error when the API server named one in a good answer.
func answerRead(w http.ResponseWriter, r *http.Request, result *goapi.Object) {
	if status, reason, refused := jsreq.Refusal(result); refused {
		kit.JSON(w, r, status, failed{Error: reason})
		return
	}
	if !result.Bool("success") {
		kit.JSON(w, r, http.StatusInternalServerError, failed{Error: errorOf(result)})
		return
	}
	kit.JSON(w, r, http.StatusOK, result)
}

// roles answers GET /api/panel/roles: the API server's list with, on
// each role, "fixed": the permissions the code decides for the role, each
// with the rule's name (access.FixedPermissions). A tick on one of them
// has no effect.
func (h *handlers) roles(w http.ResponseWriter, r *http.Request) {
	result := h.api.ListRoles(r.Context())
	if roles, isList := goapi.Dig(result, "data", "roles").([]any); isList {
		for _, entry := range roles {
			role, isObject := entry.(*goapi.Object)
			if !isObject {
				continue
			}
			fixed := goapi.NewObject()
			if name, isText := role.Get("name").(string); isText {
				for _, f := range access.FixedPermissions(name) {
					fixed.Set(f.Permission, f.Reason)
				}
			}
			role.Set("fixed", fixed)
		}
	}
	if data, isObject := result.Get("data").(*goapi.Object); isObject && result.Bool("success") {
		data.Set("requires", requiresObject())
	}
	answerRead(w, r, result)
}

// requiresObject is access.PermissionNeeds as the role list sends it:
// {permission: [{permission, reason}]}, in the order of the permission
// list.
func requiresObject() *goapi.Object {
	needs := access.PermissionNeeds()
	out := goapi.NewObject()
	for _, p := range auth.AllPermissions {
		list := needs[p]
		if len(list) == 0 {
			continue
		}
		entries := make([]any, 0, len(list))
		for _, n := range list {
			entries = append(entries, goapi.NewObject("permission", n.Permission, "reason", n.Reason))
		}
		out.Set(p, entries)
	}
	return out
}

// rolePermissions answers GET /api/panel/roles/{role}/permissions: the
// built-in permissions of the role with its overrides applied.
func (h *handlers) rolePermissions(w http.ResponseWriter, r *http.Request) {
	role, err := access.SafeAPIID(r.PathValue("role"), "role")
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	answerRead(w, r, h.api.GetRolePermissions(r.Context(), role))
}

// overrides answers GET /api/panel/role-permissions, for one role with
// ?role=.
func (h *handlers) overrides(w http.ResponseWriter, r *http.Request) {
	role := jsreq.StringOr(jsreq.Query(r, "role"), "")
	answerRead(w, r, h.api.ListRolePermissionOverrides(r.Context(), role))
}

// setOverride answers POST /api/panel/role-permissions with the body
// {role, permission, granted}: it grants a permission to a role or takes
// it away, and drops the role's permissions the console has in memory.
func (h *handlers) setOverride(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	role, permission := jsreq.Prop(body, "role"), jsreq.Prop(body, "permission")
	granted, isBool := jsreq.Prop(body, "granted").(bool)
	if !goapi.Truthy(role) || !goapi.Truthy(permission) || !isBool {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.missing_required_fields_role_permission_granted", nil))
		return
	}
	h.change(w, r, jsreq.String(role), jsreq.String(permission), "Failed to set permission", &granted,
		func(safeRole, safePermission string) *goapi.Object {
			return h.api.SetRolePermission(r.Context(), safeRole, safePermission, granted)
		})
}

// deleteOverride answers DELETE /api/panel/role-permissions/{role}/{permission}:
// the built-in permissions decide again.
func (h *handlers) deleteOverride(w http.ResponseWriter, r *http.Request) {
	h.change(w, r, r.PathValue("role"), r.PathValue("permission"), "Failed to delete override", nil,
		func(safeRole, safePermission string) *goapi.Object {
			return h.api.DeleteRolePermission(r.Context(), safeRole, safePermission)
		})
}

// change checks the two names, makes the call, writes the audit entry
// and answers. A name that is no plain word and a permission the code
// fixes for the role answer 400, a call the API
// server refused its status and reason, and an error the API server named
// in a good answer 400; fallback stands in for a reason that is empty. A
// custom role is
// changed through changeCustom instead, with granted the change (nil
// for a delete).
func (h *handlers) change(w http.ResponseWriter, r *http.Request, role, permission, fallback string, granted *bool, call func(safeRole, safePermission string) *goapi.Object) {
	safeRole, err := access.SafeAPIID(role, "role")
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	safePermission, err := access.SafeAPIID(permission, "permission")
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	// Putting back the default is what the code does already
	if granted != nil {
		if err := fixedNamed(safeRole, []string{safePermission}); err != nil {
			kit.Fail(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	if auth.IsCustomRole(safeRole) {
		if !auth.ValidPermission(safePermission) {
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_permission", nil))
			return
		}
		h.changeCustom(w, r, safeRole, []batchChange{{permission: safePermission, granted: granted}}, false)
		return
	}
	result := call(safeRole, safePermission)
	if status, reason, refused := jsreq.Refusal(result); refused {
		if !goapi.Truthy(reason) {
			reason = fallback
		}
		kit.JSON(w, r, status, failed{Error: reason})
		return
	}
	if !result.Bool("success") {
		reason := result.Get("error")
		if !goapi.Truthy(reason) {
			reason = fallback
		}
		kit.JSON(w, r, http.StatusBadRequest, failed{Error: reason})
		return
	}
	h.access.InvalidateRole(safeRole)
	if err := h.deps.LogAction(r, "role_permissions_changed", "Role "+safeRole+": "+describe([]batchChange{{permission: safePermission, granted: granted}})); err != nil {
		h.log.Warn("Audit entry of a permission change failed:", err)
	}
	kit.JSON(w, r, http.StatusOK, result)
}
