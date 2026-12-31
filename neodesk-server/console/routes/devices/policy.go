package devices

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// The unattended access policy of a device and whether its organization
// stored a connect password, both kept by the server.

// accessPolicy answers GET /api/devices/{id}/access-policy with what the
// server answered, always with 200.
func (h *handlers) accessPolicy(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.foundOr(w, r, h.failWith(w, r, "Get access policy error:", "Failed to get access policy")); !ok {
		return
	}
	answer(w, r, http.StatusOK, h.api.GetAccessPolicy(r.Context(), r.PathValue("id")))
}

// saveAccessPolicy answers PUT /api/devices/{id}/access-policy: the body
// goes to the server as it is, as the signed-in account (the server asks
// for an admin role again and records the account), and a save goes to
// the audit log.
func (h *handlers) saveAccessPolicy(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.foundOr(w, r, h.failWith(w, r, "Save access policy error:", "Failed to save access policy")); !ok {
		return
	}
	user := kit.User(r)
	if user == nil {
		answer(w, r, http.StatusForbidden, forbidden{Error: "forbidden"})
		return
	}
	id := r.PathValue("id")
	body := jsreq.Body(r)
	out := h.api.SaveAccessPolicy(r.Context(), id, body, goapi.As(api.Identity{Username: user.Username, Role: user.Role}))
	if out.Get("success") == true {
		if err := h.d.LogAction(kit.ForDevice(r, id), "access_policy_updated", "Access policy of device "+id+" saved"+accessPolicySummary(body)); err != nil {
			h.log.Warn("Audit entry access_policy_updated failed:", err)
		}
	}
	answer(w, r, http.StatusOK, out)
}

// deleteAccessPolicy answers DELETE /api/devices/{id}/access-policy, as
// saveAccessPolicy does.
func (h *handlers) deleteAccessPolicy(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.foundOr(w, r, h.failWith(w, r, "Delete access policy error:", "Failed to delete access policy")); !ok {
		return
	}
	user := kit.User(r)
	if user == nil {
		answer(w, r, http.StatusForbidden, forbidden{Error: "forbidden"})
		return
	}
	id := r.PathValue("id")
	out := h.api.DeleteAccessPolicy(r.Context(), id, goapi.As(api.Identity{Username: user.Username, Role: user.Role}))
	if out.Get("success") == true {
		if err := h.d.LogAction(kit.ForDevice(r, id), "access_policy_deleted", "Access policy of device "+id+" deleted"); err != nil {
			h.log.Warn("Audit entry access_policy_deleted failed:", err)
		}
	}
	answer(w, r, http.StatusOK, out)
}

// accessPolicySummary is what a save set, as key=value fields of an audit
// entry, each after "; ", without the members the body left out; values lose ";" and "=", so no value reads as another field.
func accessPolicySummary(body any) string {
	o, _ := body.(*goapi.Object)
	summary := ""
	for _, f := range [][2]string{
		{"unattended", "unattended_enabled"},
		{"schedule", "schedule_enabled"},
		{"days", "schedule_days"},
		{"start", "schedule_start_time"},
		{"end", "schedule_end_time"},
		{"timezone", "schedule_timezone"},
		{"operators", "allowed_operators"},
	} {
		if o != nil && o.Get(f[1]) != nil {
			summary += "; " + f[0] + "=" + auditValue(fmt.Sprint(o.Get(f[1])))
		}
	}
	return summary
}

// auditValue is a value for a key=value field of an audit entry: ";" and
// "=" become "," and ":", and line breaks spaces.
func auditValue(v string) string {
	return strings.NewReplacer(";", ",", "=", ":", "\r", " ", "\n", " ").Replace(v)
}

// connectPassword answers GET /api/devices/{id}/connect-password with the
// server's answer: whether the device's organization stored a connect
// password, never the password (the viewer signs in with the server's
// answer to the device's question, answer.go). The call goes to the server
// as the signed-in account, not as the console's API key, so the server
// tells it only to the organization's members and to the roles that see
// every organization. A device without a stored password is
// {"password_set":false} with 200, and the server's 403 is
// {"error":"forbidden"}.
func (h *handlers) connectPassword(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.foundOr(w, r, h.failWith(w, r, "Get connect password error:", "Failed to get connect password")); !ok {
		return
	}
	user := kit.User(r)
	if user == nil {
		answer(w, r, http.StatusForbidden, forbidden{Error: "forbidden"})
		return
	}
	account := api.Identity{Username: user.Username, Role: user.Role}
	data, err := h.api.GetPeerConnectPassword(r.Context(), r.PathValue("id"), goapi.As(account))
	if err == nil {
		answer(w, r, http.StatusOK, data)
		return
	}
	switch goapi.AsError(err).Status() {
	case http.StatusNotFound:
		answer(w, r, http.StatusOK, passwordUnset{})
	case http.StatusForbidden:
		answer(w, r, http.StatusForbidden, forbidden{Error: "forbidden"})
	default:
		h.log.Error("Get connect password error:", goapi.AsError(err).Message)
		answer(w, r, http.StatusInternalServerError, failure{Error: "Failed to get connect password"})
	}
}

type passwordUnset struct {
	PasswordSet bool `json:"password_set"`
}

type forbidden struct {
	Error string `json:"error"`
}

// failWith answers a failure with 500 and a fixed text, as the policy
// routes' catch did.
func (h *handlers) failWith(w http.ResponseWriter, r *http.Request, what, message string) func(err error) {
	return func(err error) {
		h.log.Error(what, err)
		answer(w, r, http.StatusInternalServerError, failure{Error: message})
	}
}
