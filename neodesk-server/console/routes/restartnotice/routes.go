// Package restartnotice is how a remote session asks to be told when the
// device it restarts is back online (package console/restartnotices).
//
//	POST /api/devices/{id}/restart-notice {mail}   the web console's viewer, with the session
//	POST /api/restart-notice {id, mail}            NeoDesk Desktop, with its account's token
//
// Both begin a watch on the device for the account and answer whether the
// mail that was asked for will come. The account needs Connect to devices
// and the device in its scope, as for the session it restarts the device
// from.
package restartnotice

import (
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/restartnotices"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
)

// permission is what both routes ask of the account.
const permission = "device.connect"

type handlers struct {
	d   *kit.Deps
	log *kit.Logger
}

// Register adds the viewer's route, and Desktop's on the console's port.
// It comes after the device group, whose scope check guards every address
// below /api/devices/{id}.
func Register(d *kit.Deps) {
	h := &handlers{d: d, log: d.Log.Child("RESTART-NOTICE")}
	d.Router.Post("/api/devices/{id}/restart-notice", h.fromViewer, d.RequireAuth, d.RequirePermission(permission))
	d.Early.Post(DesktopPath, h.fromDesktop)
}

// DesktopPath is the route NeoDesk Desktop calls.
const DesktopPath = "/api/restart-notice"

// ClientAPI adds Desktop's route to the client API port, in both modes:
// a Desktop signed in there holds a token of the server's API, which
// kit.Deps.ClientSession reads.
func ClientAPI(d *kit.Deps) {
	h := &handlers{d: d, log: d.Log.Child("RESTART-NOTICE")}
	d.Early.Post(DesktopPath, h.fromDesktop)
}

// viewerAnswer is the answer to the viewer. At is when the watch began,
// which the bell's entry repeats as restarted_at.
type viewerAnswer struct {
	Success bool `json:"success"`
	restartnotices.Answer
	At string `json:"at"`
}

// fromViewer answers POST /api/devices/{id}/restart-notice {mail}.
//
//	200 {"success":true,"mail":true,"at":"2026-12-03T21:04:05.123Z"}
//	200 {"success":true,"mail":false,"reason":"no_address","at":...}   or "mail_off"
//	404 {"success":false,"error":<devices.not_found>}
func (h *handlers) fromViewer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mail bool `json:"mail"`
	}
	if err := kit.Bind(r, &body); err != nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_request", nil))
		return
	}
	id := r.PathValue("id")
	if !watchable(id) || h.d.Backend.GetDeviceByID(r.Context(), id, false) == nil {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "devices.not_found", nil))
		return
	}
	answer, err := h.d.RestartNotices.Watch(r.Context(), restartnotices.Request{UserID: kit.UserID(r), DeviceID: id, Mail: body.Mail})
	if err != nil {
		kit.ServerError(w, r, h.log, "Restart notice error:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, viewerAnswer{Success: true, Answer: answer, At: httpx.ISOTime(answer.At)})
}

// watchable reports whether the id can be a device's: well formed, and
// not a remote target's (rt_...), which registers with no signal server.
func watchable(id string) bool {
	return authn.IsDeviceID(id) && !strings.HasPrefix(id, "rt_")
}

// account is who a Desktop's token belongs to: an access token of the
// console, else a session of the server's API (the client API port in
// proxy mode), whose account the console finds by its name. ok is false
// when the lookup failed.
func (h *handlers) account(r *http.Request) (user *session.User, ok bool) {
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	token = strings.TrimSpace(token)
	if !found || token == "" {
		return nil, true
	}
	own, err := h.d.Authn.ValidateAccessToken(r.Context(), token)
	if err != nil {
		h.log.Error("Access token lookup failed:", err)
		return nil, false
	}
	if own != nil {
		return &session.User{ID: own.ID.V, Username: own.Username, Role: own.Role.String}, true
	}
	if h.d.ClientSession == nil {
		return nil, true
	}
	name, _, live := h.d.ClientSession(token)
	if !live {
		return nil, true
	}
	a, err := h.d.Authn.UserByUsername(r.Context(), name)
	if err != nil {
		h.log.Error("Account lookup failed:", err)
		return nil, false
	}
	if a == nil || a.Disabled.True() {
		return nil, true
	}
	return &session.User{ID: a.ID.V, Username: a.Username, Role: a.Role.String}, true
}

// fromDesktop answers POST /api/restart-notice {id, mail}.
//
//	200 {"mail":true}
//	200 {"mail":false,"reason":"no_address"}   or "mail_off"
//	400 {"error":"invalid_json"}               or "invalid_id"
//	401 {"error":"Authorization required"}
//	403 {"error":"forbidden"}                  no Connect to devices, or not the account's device
//	404 {"error":"not_found"}
func (h *handlers) fromDesktop(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, message string) { kit.FailText(w, r, status, message) }
	user, ok := h.account(r)
	if !ok {
		fail(http.StatusInternalServerError, "Server error")
		return
	}
	if user == nil {
		fail(http.StatusUnauthorized, "Authorization required")
		return
	}
	var body struct {
		ID   string `json:"id"`
		Mail bool   `json:"mail"`
	}
	if err := kit.Bind(r, &body); err != nil {
		fail(http.StatusBadRequest, "invalid_json")
		return
	}
	id := strings.TrimSpace(body.ID)
	if !watchable(id) {
		fail(http.StatusBadRequest, "invalid_id")
		return
	}
	ctx := r.Context()
	allowed, err := h.d.Access.RoleHasEffectivePermission(ctx, user.Role, permission)
	if err != nil {
		h.log.Error("Permission lookup failed:", err)
		fail(http.StatusInternalServerError, "Server error")
		return
	}
	if !allowed {
		fail(http.StatusForbidden, "forbidden")
		return
	}
	device := h.d.Backend.GetDeviceByID(ctx, id, false)
	if device == nil {
		fail(http.StatusNotFound, "not_found")
		return
	}
	if allowed, err = h.d.DeviceGroups.UserCanAccessDevice(ctx, user, device); err != nil {
		h.log.Error("Device scope check failed:", err)
		fail(http.StatusInternalServerError, "Server error")
		return
	}
	if !allowed {
		fail(http.StatusForbidden, "forbidden")
		return
	}
	answer, err := h.d.RestartNotices.Watch(ctx, restartnotices.Request{UserID: user.ID, DeviceID: id, Mail: body.Mail})
	if err != nil {
		h.log.Error("Restart notice error:", err)
		fail(http.StatusInternalServerError, "Server error")
		return
	}
	kit.JSON(w, r, http.StatusOK, answer)
}
