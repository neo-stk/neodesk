package organizations

import (
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	devicefieldroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/devicefields"
)

// list answers GET /api/panel/org: the API server's organizations, which
// the console sees all of, held to the ones the signed-in account may
// reach: a server-level role (admin, super admin, server admin, global
// admin) every one, any other account those it is a member of
// (org_users). The rest of the answer goes out as the API
// server gave it.
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	resp, err := h.api.Get(r.Context(), "/org")
	if err != nil {
		status, data := goapipath.FailureOf(err, unreachable)
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	data := resp.Data()
	own := !kit.HasPermission(r, "user.view")
	member, all := h.reach(r)
	if own {
		member, all = h.managed(r), false
	}
	if all {
		goapipath.WriteJSON(w, r, resp.Status, data)
		return
	}
	if obj, ok := data.(*goapi.Object); ok {
		if list, ok := obj.Get("organizations").([]any); ok {
			kept := make([]any, 0, len(list))
			for _, entry := range list {
				if org, ok := entry.(*goapi.Object); ok && member[org.Str("id")] {
					if own {
						org = nameOnly(org)
					}
					kept = append(kept, org)
				}
			}
			obj = obj.Clone()
			obj.Set("organizations", kept)
			data = obj
		}
	}
	goapipath.WriteJSON(w, r, resp.Status, data)
}

// show answers GET /api/panel/org/{id}: the organization as the API server
// gave it, or its name alone for an account that reads it only as its
// owner or admin.
func (h *handlers) show(w http.ResponseWriter, r *http.Request) {
	if kit.HasPermission(r, "user.view") {
		h.pass("GET", orgPath(""), false)(w, r)
		return
	}
	target, err := orgPath("")(r)
	if err != nil {
		h.pass("GET", orgPath(""), false)(w, r)
		return
	}
	if !h.managed(r)[strings.TrimPrefix(target, "/org/")] {
		goapipath.WriteJSON(w, r, http.StatusNotFound, goapipath.ErrorBody{Error: "not found"})
		return
	}
	resp, err := h.api.Get(r.Context(), target)
	if err != nil {
		status, data := goapipath.FailureOf(err, unreachable)
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	data := resp.Data()
	if org, ok := data.(*goapi.Object); ok {
		data = nameOnly(org)
	}
	goapipath.WriteJSON(w, r, resp.Status, data)
}

// nameOnly is an organization without its stored settings.
func nameOnly(org *goapi.Object) *goapi.Object {
	out := org.Clone()
	out.Delete("settings")
	return out
}

// managed are the organizations whose device fields the account defines as
// their owner or admin.
func (h *handlers) managed(r *http.Request) map[string]bool {
	out := map[string]bool{}
	if h.store == nil || kit.User(r) == nil {
		return out
	}
	v := devicefieldroutes.ViewerOf(h.d, r)
	for org := range v.ManagedOrgs {
		if v.Manages(org) {
			out[org] = true
		}
	}
	return out
}

// orReadsOwn lets a request pass that the permission check would refuse
// when the account defines the device fields of an organization as its
// owner or admin: list and show give it these organizations and no others.
func (h *handlers) orReadsOwn(permission kit.Middleware) kit.Middleware {
	return func(next http.Handler) http.Handler {
		checked := permission(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !kit.HasPermission(r, "user.view") && len(h.managed(r)) > 0 {
				next.ServeHTTP(w, r)
				return
			}
			checked.ServeHTTP(w, r)
		})
	}
}

// reach is which organizations the signed-in account may reach: all for a
// server-level role (admin, super admin, server admin, global admin),
// else those it is a member of.
func (h *handlers) reach(r *http.Request) (member map[string]bool, all bool) {
	user := kit.User(r)
	if user != nil && auth.IsServerLevel(user.Role) {
		return nil, true
	}
	if user != nil && h.store != nil {
		member, _ = devicefields.Memberships(r.Context(), h.store, user.ID, user.Username)
	}
	return member, false
}

// memberOnly holds the routes of one organization to the list's rule: an
// organization the account may not reach answers 404, as one that is not
// there (#529). An id the API server would not be called with goes on,
// so the route answers its 400 as before.
func (h *handlers) memberOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if target, err := orgPath("")(r); err == nil {
			if member, all := h.reach(r); !all && !member[strings.TrimPrefix(target, "/org/")] {
				goapipath.WriteJSON(w, r, http.StatusNotFound, goapipath.ErrorBody{Error: "not found"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
