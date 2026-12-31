package devices

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/stepup"
)

// Device passwords set from the console: the permanent password of a
// device, typed or generated, which the server hands the device as a
// sealed hash and uses to connect without showing it.
//
//	GET    /api/devices/{id}/password          state, who set it and when, what the
//	                                           device's client can do, the policy;
//	                                           never the password (any of the three
//	                                           permissions)
//	PUT    /api/devices/{id}/password          {password} or {generate: true} (Set)
//	DELETE /api/devices/{id}/password          remove; ?forget=1 forgets the copy (Set)
//	POST   /api/devices/{id}/password/reveal   {password?, code?}: the password,
//	                                           readable, after the account proved
//	                                           itself again (console/stepup); a person,
//	                                           never an API token (Show)
//	POST   /api/device-passwords/bulk          {target_type, target_id, mode, password?}:
//	                                           every device of a group, folder or
//	                                           organization (Set)
//	GET    /api/device-password-policies       all, or ?target_type=&target_id= (Set)
//	PUT    /api/device-password-policies       {target_type, target_id, generate,
//	                                           rotate_days, rotate_after_session} (Set)
//
// The API server keeps the passwords sealed and decides the scope; this
// layer checks the permissions, refuses API tokens for Show, writes an
// audit entry for every change, every Show and every refused write, and
// writes the Show's entry before it answers. Nothing here logs a value.

const (
	passwordSet  = auth.PermDevicePasswordSet
	passwordUse  = auth.PermDevicePasswordUse
	passwordView = auth.PermDevicePasswordView
)

// showDevicePasswords switches Show device passwords on. With it off the
// reveal route answers 403 for everybody and the console hides the button.
const showDevicePasswords = true

// passwordShownFor is how long the console shows a revealed password
// before it hides it again, in seconds.
const passwordShownFor = 30

// devicePasswordPath reports whether the request is a write or a reveal
// of a device password: its handler checks the device scope itself, so a
// refusal of a device outside the scope reaches the audit log too.
func devicePasswordPath(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return false
	}
	path := strings.TrimSuffix(kit.RoutePath(r), "/")
	return strings.HasPrefix(path, "/api/devices/") && (strings.HasSuffix(path, "/password") || strings.HasSuffix(path, "/password/reveal"))
}

// passwordRefused writes the audit entry of a refused write or reveal.
func (h *handlers) passwordRefused(r *http.Request, what, target, reason string) {
	via := ""
	if admintoken.FromRequest(r) != nil {
		via = " (API token)"
	}
	h.audit(r, "device_password_refused", fmt.Sprintf("Device password %s on %s refused%s: %s", what, target, via, reason))
}

// passwordGuard checks the permissions and the device scope; it answers
// and audits the refusal and reports whether to go on.
func (h *handlers) passwordGuard(w http.ResponseWriter, r *http.Request, what string, perms ...string) bool {
	id := r.PathValue("id")
	for _, p := range perms {
		if !kit.HasPermission(r, p) {
			h.passwordRefused(r, what, id, "no permission "+p)
			fail(w, r, http.StatusForbidden, "errors.forbidden")
			return false
		}
	}
	device := h.backend.GetDeviceByID(r.Context(), id, false)
	if device == nil {
		fail(w, r, http.StatusNotFound, "devices.not_found")
		return false
	}
	ok, err := h.groups.UserCanAccessDevice(r.Context(), kit.User(r), device)
	if err != nil {
		h.serverError(w, r, "Device password scope error:", err)
		return false
	}
	if !ok {
		h.passwordRefused(r, what, id, "device outside the account's scope")
		fail(w, r, http.StatusForbidden, "errors.forbidden")
		return false
	}
	return true
}

func (h *handlers) devicePasswordAPI(r *http.Request) string {
	return "/peers/" + url.PathEscape(r.PathValue("id")) + "/device-password"
}

// devicePasswordStatus answers GET /api/devices/{id}/password, with what
// the account may do with it.
func (h *handlers) devicePasswordStatus(w http.ResponseWriter, r *http.Request) {
	if !kit.HasPermission(r, passwordSet) && !kit.HasPermission(r, passwordUse) && !kit.HasPermission(r, passwordView) {
		fail(w, r, http.StatusForbidden, "errors.forbidden")
		return
	}
	if _, ok := h.foundOr(w, r, h.failWith(w, r, "Device password error:", "Failed to read the device password")); !ok {
		return
	}
	a, err := h.askAsAccount(r, http.MethodGet, h.devicePasswordAPI(r), nil)
	if err != nil {
		h.serverError(w, r, "Device password error:", err)
		return
	}
	if a.status == http.StatusOK {
		var st map[string]any
		if err := json.Unmarshal(a.body, &st); err == nil && st != nil {
			person := admintoken.FromRequest(r) == nil
			st["may_set"] = kit.HasPermission(r, passwordSet)
			st["may_use"] = kit.HasPermission(r, passwordUse) && kit.HasPermission(r, auth.PermDeviceConnect)
			st["may_show"] = showDevicePasswords && person && kit.HasPermission(r, passwordView)
			if person {
				if acct, err := h.d.Authn.UserByUsername(r.Context(), kit.User(r).Username); err == nil && acct != nil {
					if needs, err := stepup.NeedsOf(r.Context(), h.d.Authn, acct); err == nil {
						st["show_needs"] = needs
					}
				}
			}
			answer(w, r, http.StatusOK, st)
			return
		}
	}
	passOn(w, r, a)
}

// devicePasswordSet answers PUT /api/devices/{id}/password.
func (h *handlers) devicePasswordSet(w http.ResponseWriter, r *http.Request) {
	if !h.passwordGuard(w, r, "set", passwordSet) {
		return
	}
	var body struct {
		Password string `json:"password"`
		Generate bool   `json:"generate"`
	}
	if err := kit.Bind(r, &body); err != nil {
		answer(w, r, http.StatusBadRequest, failure{Error: "invalid_json"})
		return
	}
	a, err := h.askAsAccount(r, http.MethodPut, h.devicePasswordAPI(r), body)
	body.Password = ""
	if err != nil {
		h.serverError(w, r, "Device password error:", err)
		return
	}
	id := r.PathValue("id")
	switch {
	case a.status != http.StatusOK:
		h.passwordRefused(r, "set", id, a.code())
	case body.Generate:
		h.audit(kit.ForDevice(r, id), "device_password_generated", "Device password generated for "+id)
	default:
		h.audit(kit.ForDevice(r, id), "device_password_set", "Device password set for "+id)
	}
	passOn(w, r, a)
}

// devicePasswordRemove answers DELETE /api/devices/{id}/password.
func (h *handlers) devicePasswordRemove(w http.ResponseWriter, r *http.Request) {
	if !h.passwordGuard(w, r, "remove", passwordSet) {
		return
	}
	path := h.devicePasswordAPI(r)
	// The command line sends forget=true, the console's own page forget=1
	forget, _ := strconv.ParseBool(r.URL.Query().Get("forget"))
	if forget {
		path += "?forget=1"
	}
	a, err := h.askAsAccount(r, http.MethodDelete, path, nil)
	if err != nil {
		h.serverError(w, r, "Device password error:", err)
		return
	}
	id := r.PathValue("id")
	if a.status == http.StatusOK {
		what := "removed; the device is asked to remove it"
		var st struct {
			Op string `json:"op"`
		}
		if json.Unmarshal(a.body, &st) == nil && st.Op == "" {
			what = "forgotten by the server; the device keeps it"
		}
		h.audit(kit.ForDevice(r, id), "device_password_removed", "Device password of "+id+" "+what)
	} else {
		h.passwordRefused(r, "remove", id, a.code())
	}
	passOn(w, r, a)
}

// revealAnswer is the answer of a reveal.
type revealAnswer struct {
	Success  bool       `json:"success"`
	Password string     `json:"password"`
	State    string     `json:"state"`
	SetAt    httpx.Time `json:"set_at"`
	// HideAfter is how long the console shows it, in seconds
	HideAfter int `json:"hide_after"`
}

// devicePasswordReveal answers POST /api/devices/{id}/password/reveal:
// the password, readable, for a person who just proved again to be
// themselves. The audit entry is written before the answer, and no answer
// goes out when it can't be written.
func (h *handlers) devicePasswordReveal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !showDevicePasswords {
		h.passwordRefused(r, "show", id, "showing device passwords is turned off")
		fail(w, r, http.StatusForbidden, "errors.forbidden")
		return
	}
	if admintoken.FromRequest(r) != nil {
		h.passwordRefused(r, "show", id, "showing needs a person in the console")
		answer(w, r, http.StatusForbidden, failure{Error: "token_not_allowed"})
		return
	}
	if !h.passwordGuard(w, r, "show", passwordView) {
		return
	}
	acct, err := h.d.Authn.UserByUsername(r.Context(), kit.User(r).Username)
	if err != nil || acct == nil {
		h.serverError(w, r, "Device password error:", fmt.Errorf("account of the session: %v", err))
		return
	}
	needs, err := stepup.NeedsOf(r.Context(), h.d.Authn, acct)
	if err != nil {
		h.serverError(w, r, "Device password error:", err)
		return
	}
	if !needs.Code {
		// A fresh second factor is what makes Show safe; without one there
		// is nothing fresh to ask for
		h.passwordRefused(r, "show", id, "the account has no two-factor sign-in")
		answer(w, r, http.StatusForbidden, failure{Error: "second_factor_required"})
		return
	}
	var body struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := kit.Bind(r, &body); err != nil {
		answer(w, r, http.StatusBadRequest, failure{Error: "invalid_json"})
		return
	}
	res, err := stepup.Check(r.Context(), h.d.Authn, acct, kit.ClientIP(r), body.Password, strings.TrimSpace(body.Code))
	body.Password = ""
	if err != nil {
		h.serverError(w, r, "Device password error:", err)
		return
	}
	if !res.OK {
		h.passwordRefused(r, "show", id, res.Reason)
		if res.Reason == stepup.TooManyCodes {
			stepup.Refuse(w, r, h.d.Authn, acct, res)
			return
		}
		if res.Reason == stepup.Locked {
			w.Header().Set("Retry-After", strconv.FormatInt(res.RetryAfter, 10))
			answer(w, r, http.StatusTooManyRequests, failure{Error: res.Reason})
			return
		}
		answer(w, r, http.StatusBadRequest, failure{Error: res.Reason})
		return
	}
	a, err := h.askAsAccount(r, http.MethodPost, h.devicePasswordAPI(r)+"/reveal", nil)
	if err != nil {
		h.serverError(w, r, "Device password error:", err)
		return
	}
	if a.status != http.StatusOK {
		h.passwordRefused(r, "show", id, a.code())
		passOn(w, r, a)
		return
	}
	var out revealAnswer
	if err := json.Unmarshal(a.body, &out); err != nil {
		answer(w, r, http.StatusBadGateway, failure{Error: "bad_answer"})
		return
	}
	if err := h.d.LogAction(kit.ForDevice(r, id), "device_password_shown", "Device password of "+id+" shown to "+kit.User(r).Username); err != nil {
		h.serverError(w, r, "Device password error:", err)
		return
	}
	out.Success, out.HideAfter = true, passwordShownFor
	w.Header().Set("Cache-Control", "no-store")
	answer(w, r, http.StatusOK, out)
}

// devicePasswordBulk answers POST /api/device-passwords/bulk.
func (h *handlers) devicePasswordBulk(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TargetType string `json:"target_type"`
		TargetID   string `json:"target_id"`
		Mode       string `json:"mode"`
		Password   string `json:"password"`
	}
	if err := kit.Bind(r, &body); err != nil {
		answer(w, r, http.StatusBadRequest, failure{Error: "invalid_json"})
		return
	}
	target := body.TargetType + " " + body.TargetID
	if !kit.HasPermission(r, passwordSet) {
		h.passwordRefused(r, "bulk set", target, "no permission "+passwordSet)
		fail(w, r, http.StatusForbidden, "errors.forbidden")
		return
	}
	a, err := h.askAsAccount(r, http.MethodPost, "/device-passwords/bulk", body)
	body.Password = ""
	if err != nil {
		h.serverError(w, r, "Device password error:", err)
		return
	}
	if a.status == http.StatusOK {
		var st struct {
			Set     int `json:"set"`
			Outside int `json:"outside_scope"`
			Stock   int `json:"stock"`
		}
		_ = json.Unmarshal(a.body, &st)
		how := "its own generated password for each device"
		if body.Mode == "same" {
			how = "the same password for all devices"
		}
		h.audit(r, "device_password_bulk", fmt.Sprintf("Device passwords set for %s: %s; %d set, %d outside the scope, %d stock clients left out", target, how, st.Set, st.Outside, st.Stock))
	} else {
		h.passwordRefused(r, "bulk set", target, a.code())
	}
	passOn(w, r, a)
}

// devicePasswordPolicies answers GET /api/device-password-policies.
func (h *handlers) devicePasswordPolicies(w http.ResponseWriter, r *http.Request) {
	path := "/device-password-policies"
	if q := r.URL.Query(); q.Get("target_type") != "" || q.Get("target_id") != "" {
		path += "?target_type=" + url.QueryEscape(q.Get("target_type")) + "&target_id=" + url.QueryEscape(q.Get("target_id"))
	}
	a, err := h.askAsAccount(r, http.MethodGet, path, nil)
	if err != nil {
		h.serverError(w, r, "Device password policy error:", err)
		return
	}
	passOn(w, r, a)
}

// devicePasswordPolicySet answers PUT /api/device-password-policies.
func (h *handlers) devicePasswordPolicySet(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TargetType         string `json:"target_type"`
		TargetID           string `json:"target_id"`
		Generate           bool   `json:"generate"`
		RotateDays         int    `json:"rotate_days"`
		RotateAfterSession bool   `json:"rotate_after_session"`
	}
	if err := kit.Bind(r, &body); err != nil {
		answer(w, r, http.StatusBadRequest, failure{Error: "invalid_json"})
		return
	}
	a, err := h.askAsAccount(r, http.MethodPut, "/device-password-policies", body)
	if err != nil {
		h.serverError(w, r, "Device password policy error:", err)
		return
	}
	target := body.TargetType + " " + body.TargetID
	if a.status == http.StatusOK {
		h.audit(r, "device_password_policy_changed", fmt.Sprintf("Device password policy of %s: generate %v, change every %d days, change after a session %v",
			target, body.Generate, body.RotateDays, body.RotateAfterSession))
	} else {
		h.passwordRefused(r, "policy", target, a.code())
	}
	passOn(w, r, a)
}
