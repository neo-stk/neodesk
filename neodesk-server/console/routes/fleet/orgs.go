package fleet

import (
	"context"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/placement"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
)

// The API server holds the resource routes to the caller's organizations
// (requireOrgMembership), but the console calls it as itself, which
// passes for every organization. So the console holds the signed-in
// account to its organizations here, as the API server would: an admin
// or global admin reaches every organization, any other account the
// ones it is a member of (org_users).

const notMember = "Not a member of this organization"

// mayReach is the check of memberOf: whether the account may reach the
// organization's resources.
func (h *handlers) mayReach(ctx context.Context, user *session.User, orgID string) bool {
	return placement.Organization(ctx, h.d, user, orgID)
}

// organizations answers GET /api/panel/fleet/organizations: the API
// server's organizations whose resources the account may reach, under
// "organizations" as GET /api/panel/org answers them, and limited true
// when the list holds only the account's own. The fleet page offers
// these, so it never asks for an organization's resources the account
// would be refused.
func (h *handlers) organizations(w http.ResponseWriter, r *http.Request) {
	resp, err := h.api.Get(r.Context(), "/org")
	if err != nil {
		status, data := goapipath.FailureOf(err, "Go server unreachable")
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	obj, _ := resp.Data().(*goapi.Object)
	var list []any
	if obj != nil {
		list, _ = obj.Get("organizations").([]any)
	}
	user := kit.User(r)
	kept := make([]any, 0, len(list))
	for _, entry := range list {
		org, _ := entry.(*goapi.Object)
		if org == nil {
			continue
		}
		id := org.Str("id")
		if id != "" && h.mayReach(r.Context(), user, id) {
			kept = append(kept, org)
		}
	}
	limited := user == nil || !(auth.IsSuperAdminRole(user.Role) || user.Role == auth.RoleGlobalAdmin)
	goapipath.WriteJSON(w, r, http.StatusOK, goapi.NewObject("success", true, "organizations", kept, "limited", limited))
}

// memberOf lets a route of one organization's resources on for an
// account that may reach the organization, and answers 403 otherwise. A
// path the API server would not be called with (pattern's parameters are
// checked first) goes on, so the route answers its 400 as before.
func (h *handlers) memberOf(pattern string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := kit.User(r)
		if user == nil {
			kit.FailText(w, r, http.StatusForbidden, notMember)
			return
		}
		if auth.IsSuperAdminRole(user.Role) || user.Role == auth.RoleGlobalAdmin {
			next(w, r)
			return
		}
		if _, err := goapipath.PathOf(r, pattern)(); err != nil {
			next(w, r)
			return
		}
		if !h.mayReach(r.Context(), user, r.PathValue("orgId")) {
			kit.FailText(w, r, http.StatusForbidden, notMember)
			return
		}
		next(w, r)
	}
}
