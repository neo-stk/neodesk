// Package impersonate holds the routes of "Sign in as": an admin with
// user.impersonate views the console as an account with fewer rights, to
// reproduce a problem or check what a role can do. It is read-only; the
// rules are package impersonation's, the session package session's.
//
//	GET  /api/users/{id}/impersonation  whether the caller may, and what the start asks for
//	POST /api/users/{id}/impersonate    start: the caller's password (and code), a reason
//	GET  /api/impersonation             the impersonation of this browser, if any
//	POST /api/impersonation/extend      15 minutes more, once
//	POST /api/impersonation/stop        back to the admin's own session
//	GET  /api/settings/impersonation    the notice mail switch
//	PUT  /api/settings/impersonation
//
// An API token can't start one, and the command line has no command for
// these routes but the settings.
package impersonate

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/impersonation"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

type handlers struct {
	d   *kit.Deps
	svc *impersonation.Service
	log *kit.Logger
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	h := &handlers{d: d, svc: impersonation.New(d), log: d.Log.Child("IMPERSONATION")}
	r := d.Router
	may := d.RequirePermission(auth.PermUserImpersonate)
	r.Get("/api/users/{id}/impersonation", h.check, d.RequireAuth, may)
	// Starting asks the users section at write (A274): a panel access row
	// that leaves an admin's Users at read takes Sign in as away. Extend
	// and stop belong to no section, so whoever is viewing can get back.
	r.SectionLevel("users", access.LevelWrite).Post("/api/users/{id}/impersonate", h.start, d.RequireAuth, may)
	r.Get("/api/impersonation", h.answerStatus, d.RequireAuth)
	r.Post("/api/impersonation/extend", h.extend, d.RequireAuth)
	r.Post("/api/impersonation/stop", h.stop, d.RequireAuth)
	server := d.RequirePermission(auth.PermServerConfig)
	r.Get("/api/settings/impersonation", h.settings, d.RequireAuth, server)
	r.Put("/api/settings/impersonation", h.saveSettings, d.RequireAuth, server)
}

// fail is kit.FailCode, the code in front of the text.
func fail(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	kit.FailCode(w, r, status, message, code)
}

// failKey answers with the text of a language key, english when the
// language files have none.
func (h *handlers) failKey(w http.ResponseWriter, r *http.Request, status int, code, key, english string, vars ...any) {
	fail(w, r, status, code, h.text(r, key, english, vars...))
}

// text is the request language's text for key, english (with the vars
// filled in) when the files have none.
func (h *handlers) text(r *http.Request, key, english string, vars ...any) string {
	refusal := &impersonation.Refusal{Key: key, English: english, Vars: kit.Vars(vars...)}
	return refusal.Text(kit.Lang(r), h.d.I18n.Bundle)
}

func (h *handlers) refuse(w http.ResponseWriter, r *http.Request, status int, why *impersonation.Refusal) {
	fail(w, r, status, why.Code, why.Text(kit.Lang(r), h.d.I18n.Bundle))
}
