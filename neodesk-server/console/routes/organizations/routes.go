// Package organizations holds the organization routes under
// /api/panel/org: organizations, their users and members, invitations,
// devices, settings, the shared address book and the peer credential
// vault, all kept by the API server, and the device and user groups the
// console links to an organization; and the two routes under
// /api/invitations that redeem an invitation (invitations.go).
//
// Most routes pass the request on to the API server and answer with what
// it said. Reading needs user.view, which the roles of the pages that read
// organizations have (DECISIONS A39). An owner or admin of an organization
// who defines its device fields reads that organization's name without it
// (list.go), for the page they are on; the devices with a stored password
// need org.manage_devices, and writing the permission the route names.
package organizations

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

type handlers struct {
	api     *goapi.Client
	groups  *devicegroups.Service
	backend *goapi.Backend
	log     *kit.Logger
	d       *kit.Deps
	// store holds the memberships the list keeps to (list.go)
	store *store.DB
	// logAction writes the audit log (kit.Deps.LogAction); nil writes
	// nothing.
	logAction func(r *http.Request, action, details string) error
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	h := &handlers{api: d.GoAPI, groups: d.DeviceGroups, backend: d.Backend, log: d.Log, store: d.Store, d: d}
	if d.Audit != nil {
		h.logAction = d.LogAction
	}
	r := d.Router
	auth := d.RequireAuth
	can := d.RequirePermission
	// The routes of one organization reach only what the list shows (#529)
	member := kit.Middleware(h.memberOnly)

	// Organizations
	r.Get("/api/panel/org", h.list, auth, h.orReadsOwn(can("user.view")))
	r.Post("/api/panel/org", h.create, auth, can("org.create"))
	r.Get("/api/panel/org/{id}", h.show, auth, h.orReadsOwn(can("user.view")), member)
	r.Put("/api/panel/org/{id}", h.update, auth, can("org.edit"), member)
	r.Delete("/api/panel/org/{id}", h.remove, auth, can("org.delete"), member)

	// Users of an organization
	r.Get("/api/panel/org/{id}/users", h.pass("GET", orgPath("/users"), false), auth, can("user.view"), can("org.manage_users"), member)
	r.Post("/api/panel/org/{id}/users", h.createAccount, auth, can("org.manage_users"), member)
	r.Put("/api/panel/org/{id}/users/{uid}", h.changeAccount, auth, can("org.manage_users"), member)
	r.Delete("/api/panel/org/{id}/users/{uid}", h.deleteAccount, auth, can("org.manage_users"), member)

	// Console accounts as members
	r.Get("/api/panel/org/{id}/available-users", h.pass("GET", orgPath("/available-users"), false), auth, can("org.manage_users"), member)
	r.Post("/api/panel/org/{id}/members", h.addMember, auth, can("org.manage_users"), member)
	r.Put("/api/panel/org/{id}/members/{userId}/role", h.setMemberRole, auth, can("org.manage_users"), member)
	r.Delete("/api/panel/org/{id}/members/{userId}", h.removeMember, auth, can("org.manage_users"), member)

	// Invitations, and the two routes of the page that redeems one
	// (invitations.go), which need no session
	r.Post("/api/panel/org/{id}/invite", h.invite, auth, can("org.manage_users"), member)
	r.Get("/api/panel/org/{id}/invitations", h.pass("GET", orgPath("/invitations"), false), auth, can("org.manage_users"), member)
	r.Delete("/api/panel/org/{id}/invitations/{invId}", h.revokeInvitation, auth, can("org.manage_users"), member)
	r.Post("/api/invitations/lookup", h.lookupInvitation, invitationLimit(d)...)
	r.Post("/api/invitations/redeem", h.redeemInvitation, invitationLimit(d)...)

	// Devices
	r.Post("/api/panel/org/{id}/devices", h.assignDevice, auth, can("org.manage_devices"), member)
	r.Get("/api/panel/org/{id}/devices", h.listDevices, auth, can("user.view"), member)
	r.Delete("/api/panel/org/{id}/devices/{did}", h.unassignDevice, auth, can("org.manage_devices"), member)

	// Settings
	r.Get("/api/panel/org/{id}/settings", h.pass("GET", orgPath("/settings"), false), auth, can("user.view"), member)
	r.Put("/api/panel/org/{id}/settings", h.saveSetting, auth, can("org.edit"), member)

	// The shared address book
	r.Get("/api/panel/org/{id}/address-book", h.pass("GET", orgPath("/address-book"), false), auth, can("user.view"), member)
	r.Put("/api/panel/org/{id}/address-book", h.saveAddressBook, auth, can("org.edit"), member)

	// The peer credential vault
	r.Get("/api/panel/org/{id}/peer-credentials", h.listCredentials, auth, can("org.manage_devices"), member)
	r.Put("/api/panel/org/{id}/peer-credentials/{peerId}", h.setCredential, auth, can("org.edit"), member)
	r.Delete("/api/panel/org/{id}/peer-credentials/{peerId}", h.setCredential, auth, can("org.edit"), member)

	r.Get("/api/panel/org/{id}/device-groups", h.deviceGroups, auth, can("user.view"), member)
}

// invitationLimit is the limit of the invitation page's routes; none for a
// Deps without limiters.
func invitationLimit(d *kit.Deps) []kit.Middleware {
	if d.Limits == nil || d.Limits.Invitation == nil {
		return nil
	}
	return []kit.Middleware{d.Limits.Invitation.Middleware}
}

// unreachable is the answer's error when the API server gave no body.
const unreachable = "Go server unreachable"

// path builds the API path of a call from the request; an error whose
// text starts with "Invalid " is answered with 400.
type path func(r *http.Request) (string, error)

func fixed(p string) path {
	return func(*http.Request) (string, error) { return p, nil }
}

// orgPath is /org/<id><suffix>, the id checked by goapipath.SafeSegment.
func orgPath(suffix string) path {
	return func(r *http.Request) (string, error) {
		id, err := goapipath.SafeSegment(r.PathValue("id"), "orgId")
		if err != nil {
			return "", err
		}
		return "/org/" + id + suffix, nil
	}
}

// orgItemPath is /org/<id><infix><item>, both checked; the item's
// parameter is named label in the refusal.
func orgItemPath(infix, param, label string) path {
	return func(r *http.Request) (string, error) {
		org, err := orgPath("")(r)
		if err != nil {
			return "", err
		}
		item, err := goapipath.SafeSegment(r.PathValue(param), label)
		if err != nil {
			return "", err
		}
		return org + infix + item, nil
	}
}

// credentialPath is /org/<id>/peer-credentials/<peerId>, both ids checked.
var credentialPath = orgItemPath("/peer-credentials/", "peerId", "peerId")

// pass is a route that calls the API server at the path and answers with
// its status and body; withBody sends req.body along.
func (h *handlers) pass(method string, build path, withBody bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		target, err := build(r)
		if err != nil {
			invalid(w, r, err)
			return
		}
		h.proxy(w, r, method, target, withBody)
	}
}

// invalid answers 400 {"error": the refusal}.
func invalid(w http.ResponseWriter, r *http.Request, err error) {
	goapipath.WriteJSON(w, r, http.StatusBadRequest, goapipath.ErrorBody{Error: err.Error()})
}

// proxy calls the API server. Its answer goes out with its status and
// body; a call that failed answers the API server's status (500 without
// an answer) and body, or {"error":"Go server unreachable"} without one.
// A path the API client refuses is such a failure.
func (h *handlers) proxy(w http.ResponseWriter, r *http.Request, method, target string, withBody bool) {
	h.write(w, r, method, target, withBody)
}

// write is proxy for a change: it reports the API server's answer and
// whether the API server took the change (an answer with a 2xx status),
// so that the route can write its audit entry.
func (h *handlers) write(w http.ResponseWriter, r *http.Request, method, target string, withBody bool) (any, bool) {
	if withBody {
		return h.send(w, r, method, target, goapipath.RequestBody(r))
	}
	return h.send(w, r, method, target, nil)
}

// send is write with the body given; nil sends none.
func (h *handlers) send(w http.ResponseWriter, r *http.Request, method, target string, body any) (any, bool) {
	var opts []goapi.CallOption
	if body != nil {
		// The members the routes and their audit entries read
		opts = append(opts, goapipath.Body(goapipath.ExactNames(body, "device_id", "user_id", "username", "display_name", "email", "password", "key", "role")))
	}
	resp, err := h.api.Request(r.Context(), method, target, opts...)
	if err != nil {
		status, data := goapipath.FailureOf(err, unreachable)
		goapipath.WriteJSON(w, r, status, data)
		return nil, false
	}
	data := resp.Data()
	goapipath.WriteJSON(w, r, resp.Status, data)
	return data, resp.Status >= 200 && resp.Status < 300
}
