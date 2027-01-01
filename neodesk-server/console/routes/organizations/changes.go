package organizations

import (
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// The writes below pass the request on to the API server like pass and,
// when the API server took it, write an audit entry that names the
// organization and what changed. A refused write writes none.

// update answers PUT /api/panel/org/{id}: the name, slug or other fields
// of an organization.
func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	target, err := orgPath("")(r)
	if err != nil {
		invalid(w, r, err)
		return
	}
	if answer, ok := h.write(w, r, http.MethodPut, target, true); ok {
		h.d.Note(r, h.log, "org_changed", "Organization "+orgLabel(answer, r.PathValue("id"))+" saved")
	}
}

// createAccount answers POST /api/panel/org/{id}/users: an account of the
// organization, for its clients to sign in with.
func (h *handlers) createAccount(w http.ResponseWriter, r *http.Request) {
	target, err := orgPath("/users")(r)
	if err != nil {
		invalid(w, r, err)
		return
	}
	if answer, ok := h.write(w, r, http.MethodPost, target, true); ok {
		h.d.Note(r, h.log, "org_account_created", "Organization "+h.named(r)+": account "+accountLabel(answer, jsreq.Prop(jsreq.Body(r), "username"))+" created")
	}
}

// changeAccount answers PUT /api/panel/org/{id}/users/{uid}. The entry
// names the fields the request changed, never their values.
func (h *handlers) changeAccount(w http.ResponseWriter, r *http.Request) {
	target, err := orgItemPath("/users/", "uid", "userId")(r)
	if err != nil {
		invalid(w, r, err)
		return
	}
	answer, ok := h.write(w, r, http.MethodPut, target, true)
	if !ok {
		return
	}
	body := jsreq.Body(r)
	var fields []string
	for _, f := range []struct{ key, word string }{{"display_name", "display name"}, {"email", "email"}, {"password", "password"}} {
		if jsreq.Prop(body, f.key) != nil {
			fields = append(fields, f.word)
		}
	}
	details := "Organization " + h.named(r) + ": account " + accountLabel(answer, r.PathValue("uid")) + " changed"
	if len(fields) > 0 {
		details += " (" + strings.Join(fields, ", ") + ")"
	}
	h.d.Note(r, h.log, "org_account_changed", details)
}

// deleteAccount answers DELETE /api/panel/org/{id}/users/{uid}.
func (h *handlers) deleteAccount(w http.ResponseWriter, r *http.Request) {
	target, err := orgItemPath("/users/", "uid", "userId")(r)
	if err != nil {
		invalid(w, r, err)
		return
	}
	if _, ok := h.write(w, r, http.MethodDelete, target, false); ok {
		h.d.Note(r, h.log, "org_account_deleted", "Organization "+h.named(r)+": account "+r.PathValue("uid")+" deleted")
	}
}

// addMember answers POST /api/panel/org/{id}/members with {user_id}: a
// console account joins the organization.
func (h *handlers) addMember(w http.ResponseWriter, r *http.Request) {
	target, err := orgPath("/members")(r)
	if err != nil {
		invalid(w, r, err)
		return
	}
	if answer, ok := h.write(w, r, http.MethodPost, target, true); ok {
		h.d.Note(r, h.log, "org_user_linked", "Organization "+h.named(r)+": account "+accountLabel(answer, jsreq.Prop(jsreq.Body(r), "user_id"))+" added")
	}
}

// setMemberRole answers PUT /api/panel/org/{id}/members/{userId}/role with
// {role: "admin" | "user"}: a member that is a console account becomes an
// admin of the organization, or a plain member again. A member that had the
// role already is not in the audit log.
func (h *handlers) setMemberRole(w http.ResponseWriter, r *http.Request) {
	target, err := orgItemPath("/members/", "userId", "userId")(r)
	if err != nil {
		invalid(w, r, err)
		return
	}
	answer, ok := h.write(w, r, http.MethodPut, target+"/role", true)
	if o, isObject := answer.(*goapi.Object); ok && isObject && o.Bool("changed") {
		what := " is no longer an organization admin"
		if o.Str("role") == "admin" {
			what = " made an organization admin"
		}
		h.d.Note(r, h.log, "org_member_role_changed", "Organization "+h.named(r)+": account "+accountLabel(answer, r.PathValue("userId"))+what)
	}
}

// saveSetting answers PUT /api/panel/org/{id}/settings with {key, value}.
// The entry names the setting, not its value.
func (h *handlers) saveSetting(w http.ResponseWriter, r *http.Request) {
	target, err := orgPath("/settings")(r)
	if err != nil {
		invalid(w, r, err)
		return
	}
	if _, ok := h.write(w, r, http.MethodPut, target, true); ok {
		h.d.Note(r, h.log, "org_settings_changed", "Organization "+h.named(r)+": setting "+jsreq.StringOr(jsreq.Prop(jsreq.Body(r), "key"), "?")+" saved")
	}
}

// saveAddressBook answers PUT /api/panel/org/{id}/address-book.
func (h *handlers) saveAddressBook(w http.ResponseWriter, r *http.Request) {
	target, err := orgPath("/address-book")(r)
	if err != nil {
		invalid(w, r, err)
		return
	}
	if _, ok := h.write(w, r, http.MethodPut, target, true); ok {
		h.d.Note(r, h.log, "org_address_book_changed", "Organization "+h.named(r)+": shared address book saved")
	}
}

// named is "Acme (o1)" for the organization of the path, as the API
// server names it, or the id alone when it cannot be read.
func (h *handlers) named(r *http.Request) string {
	id := r.PathValue("id")
	target, err := orgPath("")(r)
	if err != nil {
		return id
	}
	resp, err := h.api.Request(r.Context(), http.MethodGet, target)
	if err != nil {
		return id
	}
	return orgLabel(resp.Data(), id)
}

// orgLabel is "Acme (o1)" for an answer with the organization's name, the
// id alone otherwise.
func orgLabel(answer any, id string) string {
	if o, isObject := answer.(*goapi.Object); isObject && o != nil {
		if name := jsbind.Trim(jsreq.StringOr(o.Get("name"), "")); name != "" {
			return name + " (" + id + ")"
		}
	}
	return id
}

// accountLabel is the username in the API server's answer, or what the
// request named the account by.
func accountLabel(answer any, given any) string {
	if o, isObject := answer.(*goapi.Object); isObject && o != nil {
		if name := jsbind.Trim(jsreq.StringOr(o.Get("username"), "")); name != "" {
			return name
		}
	}
	if given == nil {
		return "?"
	}
	return jsreq.String(given)
}
