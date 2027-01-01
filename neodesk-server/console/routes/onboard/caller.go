package onboard

import (
	"context"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/avatars"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/onboard"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
)

// callerAnswer is POST /api/support/session/caller when the server
// vouches for the caller.
type callerAnswer struct {
	Success  bool   `json:"success"`
	Vouched  bool   `json:"vouched"`
	DeviceID string `json:"device_id"`
	Session  string `json:"session"`
	Helper   string `json:"helper"`
	// HelperAvatar is the helper's console picture as a data URL, left
	// out when the account has none or it does not fit
	HelperAvatar string `json:"helper_avatar,omitempty"`
}

// The size of the helper's picture in the vouch answer. The apps take a
// data URL of at most helperAvatarMaxLen bytes, the same figure
// (AVATAR_MAX_BYTES in src/onboard/caller.rs of neodesk-client): 48 kB,
// 48,000 bytes with the data: prefix.
const (
	helperAvatarSide   = 96
	helperAvatarMaxLen = 48_000
)

// helperAvatar is the account's picture as a data URL of at most 96 by 96
// pixels and 48 kB, "" when it has none or it can't be made that small.
// The scaled picture is kept by the picture's version.
func (h *handlers) helperAvatar(ctx context.Context, account int64) string {
	if h.d.Avatars == nil {
		return ""
	}
	pic, err := h.d.Avatars.GetAvatar(ctx, account)
	if err != nil {
		h.log.Warn("Quick support caller picture:", err)
		return ""
	}
	if pic == nil {
		return ""
	}
	h.thumbMu.Lock()
	kept, ok := h.thumbs[account]
	h.thumbMu.Unlock()
	if ok && kept.version == pic.Version {
		return kept.url
	}
	url, _ := avatars.Thumbnail(avatars.Image{MimeType: pic.MimeType, Data: pic.Data}, helperAvatarSide, helperAvatarMaxLen)
	h.thumbMu.Lock()
	h.thumbs[account] = thumb{version: pic.Version, url: url}
	h.thumbMu.Unlock()
	return url
}

// sessionLabel is the start of a relay session's id, for the audit log.
func sessionLabel(session string) string {
	return httpx.CutBytes(session, 8)
}

// appCaller answers POST /api/support/session/caller with the body
// {session}: the Companion got a connection without the session
// password through the relay session it names, and asks whether a
// signed-in helper of the console opened it (A271). The server vouches
// only when the person allowed quick support, the relay session runs to
// the session's device from the browser viewer of a signed-in console
// session and met on the relay less than a minute ago, and the account
// may connect to the device. It vouches once per relay session, names the
// helper as the console knows them and writes the audit entry before it
// answers. Anything else is 409 not_vouched with the reason, and the app
// asks for the password as before. Wire format: PROTOCOL.md.
func (h *handlers) appCaller(w http.ResponseWriter, r *http.Request) {
	sess := appSessionOf(r)
	var body struct {
		Session string `json:"session"`
		// Secret is the caller secret the controller got from signal and
		// put into its login (UNATTENDED-CONTRACT.md)
		Secret string `json:"secret"`
	}
	if err := kit.Bind(r, &body); err != nil {
		appFail(w, r, http.StatusBadRequest, "invalid_body", "")
		return
	}
	relaySession := strings.TrimSpace(body.Session)
	if relaySession == "" || len(relaySession) > 128 {
		appFail(w, r, http.StatusBadRequest, "invalid_body", "")
		return
	}
	// The helper's viewer reads what the app was told (deviceCaller)
	notVouched := func(reason string) {
		state := onboard.CallerRefused
		switch reason {
		case "not_https":
			state = onboard.CallerNotHTTPS
		case "session_state":
			state = onboard.CallerNotAllowedYet
		}
		h.callers.Note(relaySession, sess.DeviceID, state)
		kit.JSON(w, r, http.StatusConflict, refusal{Error: "not_vouched", Reason: reason})
	}
	// Accepting by click needs HTTPS (A273): on plain HTTP someone on the
	// way could fake this answer
	if !kit.Secure(r) {
		notVouched("not_https")
		return
	}
	if sess.Status != onboard.StatusAllowed || sess.DeviceID == "" {
		notVouched("session_state")
		return
	}
	ctx := r.Context()
	account, refused, err := h.sessions.CallerAccount(ctx, sess.DeviceID, relaySession, strings.TrimSpace(body.Secret))
	if err != nil {
		h.log.Error("Quick support caller:", err)
		appFail(w, r, http.StatusInternalServerError, "server_error", "")
		return
	}
	if refused != "" {
		notVouched(refused)
		return
	}
	// The entries are about the helper; the Companion asked, no
	// account did it (L341)
	refuseAccount := func(why string) {
		if h.d.Audit != nil {
			details := "Quick support session " + sess.ID + " of " + auditlog.Value(sess.CreatedBy) + ": the server did not vouch for the caller of relay session " +
				auditlog.Value(sessionLabel(relaySession)) + " to device " + sess.DeviceID + ": " + auditlog.Value(why)
			if err := h.d.Audit.WriteAbout(ctx, 0, account, "quick_support_caller_refused", details, kit.ClientIP(r)); err != nil {
				h.log.Warn("Audit entry quick_support_caller_refused failed:", err)
			}
		}
		notVouched("no_permission")
	}
	if h.d.Authn == nil || h.d.Access == nil {
		notVouched("no_permission")
		return
	}
	acct, err := h.d.Authn.UserByID(ctx, account)
	if err != nil {
		h.log.Error("Quick support caller account:", err)
		appFail(w, r, http.StatusInternalServerError, "server_error", "")
		return
	}
	if acct == nil || acct.Disabled.True() {
		refuseAccount("the account is gone or disabled")
		return
	}
	role := acct.Role.String
	may, err := h.d.Access.RoleHasEffectivePermission(ctx, role, auth.PermDeviceConnect)
	if err != nil {
		h.log.Error("Quick support caller permission:", err)
		appFail(w, r, http.StatusInternalServerError, "server_error", "")
		return
	}
	if !may {
		refuseAccount(acct.Username + " may not connect to devices")
		return
	}
	if h.d.DeviceGroups != nil && h.d.Backend != nil {
		device := h.d.Backend.GetDeviceByID(ctx, sess.DeviceID, false)
		inScope, err := h.d.DeviceGroups.UserCanAccessDevice(ctx, &session.User{ID: account, Username: acct.Username, Role: role}, device)
		if err != nil {
			h.log.Error("Quick support caller scope:", err)
			appFail(w, r, http.StatusInternalServerError, "server_error", "")
			return
		}
		if !inScope {
			refuseAccount("device " + sess.DeviceID + " is outside the scope of " + acct.Username)
			return
		}
	}
	name := h.personName(ctx, account, acct.Username)
	if h.d.Audit != nil {
		details := "Quick support session " + sess.ID + " of " + auditlog.Value(sess.CreatedBy) + ": the server vouched to device " + sess.DeviceID +
			" that " + auditlog.Value(name) + " (" + auditlog.Value(acct.Username) + ") is the caller of relay session " + auditlog.Value(sessionLabel(relaySession)) +
			", so the person may accept by click"
		if err := h.d.Audit.WriteAbout(ctx, 0, account, "quick_support_caller", details, kit.ClientIP(r)); err != nil {
			// No proof goes out that the log does not hold
			h.log.Error("Quick support caller audit:", err)
			appFail(w, r, http.StatusInternalServerError, "audit_failed", "")
			return
		}
	}
	h.callers.Note(relaySession, sess.DeviceID, onboard.CallerVouched)
	kit.JSON(w, r, http.StatusOK, callerAnswer{
		Success: true, Vouched: true, DeviceID: sess.DeviceID, Session: relaySession, Helper: name,
		HelperAvatar: h.helperAvatar(ctx, account),
	})
}

// deviceCallerAnswer is POST /api/support/devices/{id}/caller.
type deviceCallerAnswer struct {
	Success bool   `json:"success"`
	State   string `json:"state"`
	// AppHTTPS is whether the Companion's last request came over
	// HTTPS; left out when the console has not heard from it since it
	// started
	AppHTTPS *bool `json:"app_https,omitempty"`
}

// deviceCaller answers POST /api/support/devices/{id}/caller with the body
// {session}: the viewer of a helper whose quick support session runs on
// the device asks what the device's app was told about the caller of its
// relay session (A273), so it can say at once why the person sees no
// Allow: vouched, not_allowed_yet, not_https, refused, or not_asked when
// the app did not ask (an app too old to accept by click never asks, and
// a new one does not ask on plain HTTP). 404 when the account has no
// quick support session on the device.
func (h *handlers) deviceCaller(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		Session string `json:"session"`
	}
	if err := kit.Bind(r, &body); err != nil || strings.TrimSpace(body.Session) == "" || len(body.Session) > 128 {
		fail(w, r, http.StatusBadRequest, "invalid_body")
		return
	}
	sess, ok := h.sessions.OpenOnDevice(r.Context(), deviceID, kit.UserID(r))
	if !ok {
		fail(w, r, http.StatusNotFound, "no_session")
		return
	}
	out := deviceCallerAnswer{Success: true, State: h.callers.State(strings.TrimSpace(body.Session), deviceID)}
	if https, known := h.callers.AppHTTPS(sess.ID); known {
		out.AppHTTPS = &https
	}
	kit.JSON(w, r, http.StatusOK, out)
}
