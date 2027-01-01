package settings

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// Settings, Joining, "Server key": whether devices need the server's key
// (the Key of their network settings) to connect, as on a RustDesk
// server. The server decides it at its first start: on for a new
// install, off for an install that already had devices, which then
// shows how many devices connected without the key and a button that
// turns the check on.

// getServerKeyCheck answers GET /api/settings/server-key-check.
func (g *general) getServerKeyCheck(w http.ResponseWriter, r *http.Request) {
	check, err := g.d.GoAPI.GetServerKeyCheck(r.Context())
	if err != nil {
		g.serverError(w, r, "Get server key check error", err)
		return
	}
	kit.OK(w, r, check)
}

// setServerKeyCheck answers PUT /api/settings/server-key-check with
// {enforced}.
func (g *general) setServerKeyCheck(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	if kit.RefuseNothingToSave(w, r, body, "enforced") {
		return
	}
	enforced, ok := jsreq.Prop(body, "enforced").(bool)
	if !ok {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.enforced_must_true_false", nil))
		return
	}
	check, err := g.d.GoAPI.SetServerKeyCheck(r.Context(), enforced)
	if err != nil {
		g.serverError(w, r, "Set server key check error", err)
		return
	}
	details := "Server key check turned off: devices without the server's key can connect"
	if enforced {
		details = "Server key check turned on: devices need the server's key to connect"
	}
	if err := g.d.LogAction(r, "server_key_check_changed", details); err != nil {
		g.serverError(w, r, "Set server key check error", err)
		return
	}
	kit.OK(w, r, check)
}
