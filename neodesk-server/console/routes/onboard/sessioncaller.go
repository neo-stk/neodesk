package onboard

import (
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// sessionCallerAnswer is POST /api/nd/session/caller when the server
// names the caller.
type sessionCallerAnswer struct {
	Success        bool   `json:"success"`
	Confirmed      bool   `json:"confirmed"`
	DeviceID       string `json:"device_id"`
	Session        string `json:"session"`
	Helper         string `json:"helper"`
	HelperUsername string `json:"helper_username"`
	HelperAvatar   string `json:"helper_avatar,omitempty"`
	Via            string `json:"via"`
}

// sessionCaller answers POST /api/nd/session/caller with the body
// {session, secret, prompt}: a NeoDesk app let a relayed caller in with
// the device's password (the one the console stored, or one typed) and
// asks who it is, to name the person in its connection bar instead of
// "Someone unknown" (#673). With prompt the caller isn't in yet: the app
// is about to ask the person at the computer for Allow and names who
// asks (#1184), so the account also needs Connect to devices and has to
// see the device (no_permission). Unlike /api/nd/unattended/caller it
// lets nobody in and checks no rule. The server
// names the account that opened the live relay session to the token's
// device from the browser viewer of a console session or NeoDesk Desktop
// signed in to NeoDesk, over HTTPS, in the session's first minute, once
// per relay session (the claim the unattended and quick support routes
// share), when the caller secret matches and the account is enabled.
// Anything else is 409 not_confirmed with the reason, and the app keeps
// calling the caller unknown. No audit entry: the use of the stored
// password is in the log already.
func (h *handlers) sessionCaller(w http.ResponseWriter, r *http.Request) {
	device := kit.Device(r).DeviceID
	var body struct {
		Session string `json:"session"`
		Secret  string `json:"secret"`
		Prompt  bool   `json:"prompt"`
	}
	if err := kit.Bind(r, &body); err != nil {
		appFail(w, r, http.StatusBadRequest, "invalid_body", "")
		return
	}
	relaySession := strings.TrimSpace(body.Session)
	if relaySession == "" || len(relaySession) > 128 || device == "" {
		appFail(w, r, http.StatusBadRequest, "invalid_body", "")
		return
	}
	notConfirmed := func(reason string) {
		kit.JSON(w, r, http.StatusConflict, refusal{Error: "not_confirmed", Reason: reason})
	}
	// On plain HTTP someone on the way could fake this answer (A273)
	if !kit.Secure(r) {
		notConfirmed("not_https")
		return
	}
	ctx := r.Context()
	pair, refused, account, err := h.sessions.UnattendedCaller(ctx, device, relaySession, strings.TrimSpace(body.Secret))
	if err != nil {
		h.log.Error("Session caller:", err)
		appFail(w, r, http.StatusInternalServerError, "server_error", "")
		return
	}
	if refused != "" {
		notConfirmed(refused)
		return
	}
	if h.d.Authn == nil || account <= 0 {
		notConfirmed("no_account")
		return
	}
	acct, err := h.d.Authn.UserByID(ctx, account)
	if err != nil {
		h.log.Error("Session caller account:", err)
		appFail(w, r, http.StatusInternalServerError, "server_error", "")
		return
	}
	if acct == nil || acct.Disabled.True() {
		notConfirmed("no_account")
		return
	}
	if body.Prompt {
		may, err := h.mayConnect(ctx, account, acct.Username, acct.Role.String, device)
		if err != nil {
			h.log.Error("Session caller permission:", err)
			appFail(w, r, http.StatusInternalServerError, "server_error", "")
			return
		}
		if !may {
			notConfirmed("no_permission")
			return
		}
	}
	kit.JSON(w, r, http.StatusOK, sessionCallerAnswer{
		Success: true, Confirmed: true, DeviceID: device, Session: relaySession,
		Helper: h.personName(ctx, account, acct.Username), HelperUsername: acct.Username,
		HelperAvatar: h.helperAvatar(ctx, account), Via: pair.Via,
	})
}
