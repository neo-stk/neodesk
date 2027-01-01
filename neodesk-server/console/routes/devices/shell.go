package devices

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// The shell of a device without a desktop (A283).
//
//	GET /api/devices/{id}/shell        {headless, shell_user, source, reported_user,
//	                                   console_user, root_allowed, may_shell}: who the
//	                                   shell runs as and where that comes from (View devices)
//	PUT /api/devices/{id}/shell-user   {shell_user}: the account the shell runs as, ""
//	                                   for the one the device was joined with (Edit devices
//	                                   and Open a shell on devices), audited
//
// may_shell tells the console whether to offer Terminal: Open a shell on
// devices and the terminal client feature, as the browser bridge asks for
// them. Terminal on NeoDesk agents is for another program. The API server
// keeps the account and refuses root for a device that wasn't joined to
// take it.

// shellStatus answers GET /api/devices/{id}/shell.
func (h *handlers) shellStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.foundOr(w, r, h.failWith(w, r, "Shell error:", "Failed to read the shell")); !ok {
		return
	}
	a, err := h.askAsAccount(r, http.MethodGet, "/peers/"+url.PathEscape(r.PathValue("id"))+"/shell", nil)
	if err != nil {
		kit.ServerError(w, r, h.log, "Shell error:", err)
		return
	}
	if a.status == http.StatusOK {
		var st map[string]any
		if err := json.Unmarshal(a.body, &st); err == nil && st != nil {
			st["may_shell"] = h.allowed(r, agentTool{auth.PermDeviceShell, terminalTool.feature})
			answer(w, r, http.StatusOK, st)
			return
		}
	}
	passOn(w, r, a)
}

// setShellUser answers PUT /api/devices/{id}/shell-user.
func (h *handlers) setShellUser(w http.ResponseWriter, r *http.Request) {
	if !kit.HasPermission(r, auth.PermDeviceShell) {
		kit.FailKey(w, r, http.StatusForbidden, "errors.forbidden")
		return
	}
	if _, ok := h.foundOr(w, r, h.failWith(w, r, "Shell error:", "Failed to change the shell user")); !ok {
		return
	}
	var body struct {
		ShellUser *string `json:"shell_user"`
	}
	if err := kit.Bind(r, &body); err != nil || body.ShellUser == nil {
		answer(w, r, http.StatusBadRequest, failure{Error: "invalid_user"})
		return
	}
	user := strings.TrimSpace(*body.ShellUser)
	id := r.PathValue("id")
	a, err := h.askAsAccount(r, http.MethodPut, "/peers/"+url.PathEscape(id)+"/shell", map[string]string{"shell_user": user})
	if err != nil {
		kit.ServerError(w, r, h.log, "Shell error:", err)
		return
	}
	if a.status == http.StatusOK {
		details := "Shell user of device " + auditlog.Value(id) + " reset"
		if user != "" {
			details = "Shell user of device " + auditlog.Value(id) + " changed; run_as=" + auditlog.Value(user)
		}
		h.audit(kit.ForDevice(r, id), "shell_user_changed", details)
	}
	passOn(w, r, a)
}
