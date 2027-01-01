package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/passkeys"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securitymail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/stepup"
)

// Passkeys and security keys (console/passkeys). The browser runs each
// ceremony in two requests: the options (a challenge the session keeps,
// with what it is for), then the passkey's answer. A ceremony works once,
// for passkeys.CeremonyLifetime, and only for the purpose, account and
// address it was started for.
//
//   - Your account: list, add (with the password, or for an account
//     without one a sign-in of the last ten minutes), rename, remove (with
//     the password, or a passkey or the app's code: stepup.Reconfirm).
//   - Sign-in without a user name or password: a passkey whose
//     authenticator verified the person. An admin can turn it off.
//   - The second step after the password, next to the app's code.
//   - A role that must use a passkey adds one during the sign-in, after
//     the password (and the app's code when the account has one).
//   - Confirming a sensitive action: the answer is a proof that goes where
//     the app's code would go (authn.VerifyTOTPCode).

// The fields of a session.
const (
	// passkeyCeremony is the ceremony that waits for the passkey's answer.
	passkeyCeremony = "passkeyCeremony"
	// The account that adds the passkey its role requires before its
	// sign-in ends, its user JSON and since when.
	passkeySetupUserID = "pendingPasskeySetupUserId"
	passkeySetupUser   = "pendingPasskeySetupUser"
	passkeySetupSince  = "pendingPasskeySetupAt"
)

// freshSignIn is how recent the sign-in of an account without a password
// (single sign-on) must be for it to add a passkey.
const freshSignIn = 10 * time.Minute

// maxCredentialBytes is the largest answer of a passkey the console reads.
const maxCredentialBytes = 64 << 10

// passkeyRP is the relying party for the request's page: the console's
// address when an admin set one, else the page's own host.
func (h *handlers) passkeyRP(r *http.Request) (passkeys.RP, error) {
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	if i := strings.IndexByte(host, ','); i >= 0 {
		host = host[:i]
	}
	scheme := "http"
	if kit.Secure(r) {
		scheme = "https"
	}
	// Console address in Settings, Single sign-on; else PANEL_PUBLIC_URL,
	// PUBLIC_URL or PANEL_PUBLIC_HOST, as the console's mails use them
	configured, _ := h.authn.ServerConfig(r.Context(), "oidc.panel_url")
	configured = strings.TrimSpace(configured)
	if configured == "" && h.d.Mail != nil {
		configured = h.d.Mail.GetPanelBaseURL()
	}
	name := "NeoDesk"
	if h.d.Branding != nil {
		name = strings.TrimSpace(h.d.Branding.AppName(name))
	}
	return passkeys.RelyingParty(scheme+"://"+strings.TrimSpace(host), configured, name)
}

func (h *handlers) passkeyStore() *passkeys.Store { return passkeys.New(h.d.Store, h.now) }

// keepCeremony stores the ceremony in the session.
func keepCeremony(sess *session.Session, c passkeys.Ceremony) { sess.Set(passkeyCeremony, c) }

// takeCeremony returns the session's ceremony and removes it: an answer
// is checked once, whatever the outcome.
func takeCeremony(sess *session.Session) passkeys.Ceremony {
	var c passkeys.Ceremony
	sess.Get(passkeyCeremony, &c)
	sess.Delete(passkeyCeremony)
	return c
}

// credentialOf returns the passkey's answer of the body as JSON, nil when
// there is none or it is too large.
func credentialOf(r *http.Request) []byte {
	raw := kit.Body(r).Get("credential").Raw()
	if len(raw) > maxCredentialBytes || len(raw) < 2 || raw[0] != '{' {
		return nil
	}
	return []byte(raw)
}

type optionsAnswer struct {
	Success bool `json:"success"`
	Options any  `json:"options"`
}

// failPasskey answers with a code and the request language's text.
func failPasskey(w http.ResponseWriter, r *http.Request, status int, code, key string) {
	kit.FailCode(w, r, status, kit.T(r, key, nil), code)
}

// unavailable answers a page passkeys can't work at.
func unavailable(w http.ResponseWriter, r *http.Request) {
	failPasskey(w, r, http.StatusConflict, "passkey_unavailable", "auth.passkey_unavailable")
}

// ceremonyFailed answers a passkey answer that did not pass, and logs why.
func (h *handlers) ceremonyFailed(w http.ResponseWriter, r *http.Request, err error) {
	h.log.Warn("Passkey not accepted:", err.Error())
	failPasskey(w, r, http.StatusUnauthorized, "passkey_not_accepted", "auth.passkey_not_accepted")
}

// ---- Your account ----

type passkeyList struct {
	Success bool            `json:"success"`
	Data    passkeyListData `json:"data"`
}

type passkeyListData struct {
	// Available: this page can use passkeys (a host name and HTTPS).
	Available bool `json:"available"`
	// RPID is the domain passkeys are made for here.
	RPID     string             `json:"rp_id"`
	Passkeys []passkeys.Passkey `json:"passkeys"`
	// SignInAllowed: a passkey may sign in without a password here.
	SignInAllowed bool `json:"signin_allowed"`
	// Required: the account's role must sign in with a passkey.
	Required bool `json:"required"`
	// NeedsPassword: adding one asks for the account's password.
	NeedsPassword bool `json:"needs_password"`
	// RecoveryCodesLeft is the number of unused recovery codes.
	RecoveryCodesLeft int `json:"recovery_codes_left"`
}

// passkeyListRoute answers GET /api/auth/passkeys: the signed-in
// account's passkeys and what this page can do with them.
func (h *handlers) passkeyListRoute(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID := kit.UserID(r)
	user, err := h.authn.UserByID(ctx, userID)
	if err != nil || user == nil {
		kit.ServerError(w, r, h.log, "Passkey list error:", err)
		return
	}
	list, err := h.passkeyStore().List(ctx, userID)
	if err != nil {
		kit.ServerError(w, r, h.log, "Passkey list error:", err)
		return
	}
	data := passkeyListData{Passkeys: list, NeedsPassword: !authn.IsExternalAccount(user)}
	if rp, err := h.passkeyRP(r); err == nil {
		data.Available, data.RPID = true, rp.ID
	}
	if data.SignInAllowed, err = h.authn.PasskeySignInAllowed(ctx); err == nil {
		data.Required, err = h.authn.PasskeyRequiredFor(ctx, user.Role.String)
	}
	if err == nil {
		data.RecoveryCodesLeft, err = h.authn.RecoveryCodesLeft(ctx, userID)
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "Passkey list error:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, passkeyList{Success: true, Data: data})
}

// registrant is the account that adds a passkey: the signed-in one, or
// the one whose sign-in waits for the passkey its role requires.
func (h *handlers) registrant(r *http.Request) (who account, pending bool, ok bool) {
	if id := kit.UserID(r); id != 0 {
		u := kit.Session(r).User()
		if u == nil {
			return account{}, false, false
		}
		return account{id: id, username: u.Username}, false, true
	}
	who, ok = h.pendingPasskeySetup(kit.Session(r))
	return who, true, ok
}

// passkeyRegisterOptions answers POST /api/auth/passkeys/register/options
// with the body {password?}: the options for the browser to make a new
// passkey. A signed-in local or directory account gives its password, an
// account without one must have signed in in the last ten minutes. A
// sign-in that waits for the passkey its role requires needs neither: the
// password was just given.
func (h *handlers) passkeyRegisterOptions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	who, pending, ok := h.registrant(r)
	if !ok {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_session_expired", nil))
		return
	}
	user, err := h.authn.UserByID(ctx, who.id)
	if err != nil || user == nil {
		kit.ServerError(w, r, h.log, "Passkey registration error:", err)
		return
	}
	if !pending && !h.provenForPasskey(w, r, user) {
		return
	}
	rp, err := h.passkeyRP(r)
	if err != nil {
		unavailable(w, r)
		return
	}
	options, c, err := h.passkeyStore().BeginRegistration(ctx, rp, passkeys.Account{ID: who.id, Name: user.Username})
	switch {
	case errors.Is(err, passkeys.ErrTooMany):
		failPasskey(w, r, http.StatusConflict, "passkey_limit", "auth.passkey_limit")
		return
	case err != nil:
		kit.ServerError(w, r, h.log, "Passkey registration error:", err)
		return
	}
	keepCeremony(kit.Session(r), c)
	kit.JSON(w, r, http.StatusOK, optionsAnswer{Success: true, Options: options})
}

// provenForPasskey checks what a signed-in account gives before it adds a
// passkey, and answers when it does not fit.
func (h *handlers) provenForPasskey(w http.ResponseWriter, r *http.Request, user *authn.Account) bool {
	ctx := r.Context()
	if authn.IsExternalAccount(user) {
		var since int64
		if !kit.Session(r).Get("createdAt", &since) || h.now().UnixMilli()-since > freshSignIn.Milliseconds() {
			failPasskey(w, r, http.StatusForbidden, "passkey_sign_in_again", "auth.passkey_sign_in_again")
			return false
		}
		return true
	}
	password, isText := kit.Body(r).Get("password").Str()
	if !isText || password == "" {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "auth.password_required", nil), "password_required")
		return false
	}
	ip := kit.ClientIP(r)
	lockout, err := h.authn.CheckBruteForce(ctx, user.Username, ip)
	if err != nil {
		kit.ServerError(w, r, h.log, "Passkey registration error:", err)
		return false
	}
	if lockout.Blocked {
		h.refuseLockedOut(w, r, lockout, h.sessions.ClientMeta(r, ""))
		return false
	}
	valid, err := h.authn.VerifyPassword(ctx, password, user.PasswordHash.String)
	if err != nil {
		kit.ServerError(w, r, h.log, "Passkey registration error:", err)
		return false
	}
	if !valid {
		h.recordAttempt(r, user.Username, false)
		// 400, not 401: the person is still signed in
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "auth.current_password_wrong", nil), "wrong_password")
		return false
	}
	return true
}

type passkeyAdded struct {
	Success bool              `json:"success"`
	Data    *passkeys.Passkey `json:"data"`
	// RecoveryCodes are new codes when this passkey is the account's first
	// second factor, shown this once.
	RecoveryCodes []string `json:"recovery_codes,omitempty"`
}

type passkeySignedIn struct {
	signedIn
	RecoveryCodes []string `json:"recovery_codes,omitempty"`
}

// passkeyRegister answers POST /api/auth/passkeys/register with the body
// {name, credential, return?}: the browser's answer to the options. The
// passkey is stored under the name. When it is the account's first second
// factor, the answer holds new recovery codes. For a sign-in that waited
// for it, the sign-in ends and the answer is that of a finished sign-in.
func (h *handlers) passkeyRegister(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess := kit.Session(r)
	who, pending, ok := h.registrant(r)
	if !ok {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_session_expired", nil))
		return
	}
	c := takeCeremony(sess)
	name, _ := kit.Body(r).Get("name").Str()
	if _, err := passkeys.CleanName(name); err != nil {
		failPasskey(w, r, http.StatusBadRequest, "passkey_name", "auth.passkey_name_invalid")
		return
	}
	answer := credentialOf(r)
	if answer == nil {
		failPasskey(w, r, http.StatusBadRequest, "passkey_not_accepted", "auth.passkey_not_accepted")
		return
	}
	user, err := h.authn.UserByID(ctx, who.id)
	if err != nil || user == nil {
		kit.ServerError(w, r, h.log, "Passkey registration error:", err)
		return
	}
	if user.Disabled.True() {
		refuseDisabled(w, r)
		return
	}
	hadFactor, err := h.authn.HasTwoFactor(ctx, who.id)
	if err != nil {
		kit.ServerError(w, r, h.log, "Passkey registration error:", err)
		return
	}
	rp, err := h.passkeyRP(r)
	if err != nil {
		unavailable(w, r)
		return
	}
	p, err := h.passkeyStore().FinishRegistration(ctx, rp, c, passkeys.Account{ID: who.id, Name: user.Username}, name, answer)
	switch {
	case errors.Is(err, passkeys.ErrCeremony):
		h.ceremonyFailed(w, r, err)
		return
	case errors.Is(err, passkeys.ErrKnown):
		failPasskey(w, r, http.StatusConflict, "passkey_known", "auth.passkey_known")
		return
	case errors.Is(err, passkeys.ErrTooMany):
		failPasskey(w, r, http.StatusConflict, "passkey_limit", "auth.passkey_limit")
		return
	case err != nil:
		kit.ServerError(w, r, h.log, "Passkey registration error:", err)
		return
	}
	var codes []string
	if !hadFactor {
		if codes, err = h.authn.NewRecoveryCodes(ctx, who.id); err != nil {
			kit.ServerError(w, r, h.log, "Passkey registration error:", err)
			return
		}
	}
	how := ""
	if pending {
		how = " (required at sign-in)"
	}
	if err := h.audit(r, who.id, "passkey_added", "Passkey added: "+p.Name+how); err != nil {
		kit.ServerError(w, r, h.log, "Passkey registration error:", err)
		return
	}
	h.notices.TwoFactorChanged(ctx, who.id, securitymail.PasskeyAdded)
	if !pending {
		kit.JSON(w, r, http.StatusOK, passkeyAdded{Success: true, Data: p, RecoveryCodes: codes})
		return
	}
	var meta session.Meta
	var rawMeta json.RawMessage
	if sess.Get(pendingMeta, &rawMeta); !jsonTruthy(rawMeta) || json.Unmarshal(rawMeta, &meta) != nil {
		meta = h.clientMeta(r, kit.Body(r))
	}
	endPasskeySetup(sess)
	est, err := h.establish(r, who, meta)
	replaced := len(est.Ended)
	if err != nil {
		h.sessionFailure(w, r, "Session establish error:", err)
		return
	}
	h.recordAttempt(r, who.username, true)
	h.signedInNotes(w, r, who.id, meta)
	err = h.authn.TouchLastLogin(ctx, who.id)
	if err == nil {
		details := "User logged in (passkey added at sign-in); ip=" + meta.IP + "; ua=" + cutUTF16(meta.UserAgent, 160) + replacedNote(replaced)
		err = h.audit(r, who.id, "login", details)
	}
	if err == nil {
		err = h.auditEnded(r, who.id, est, meta, "Passkey login")
	}
	if err != nil {
		h.sessionFailure(w, r, "Passkey post-auth bookkeeping error:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, passkeySignedIn{signedIn: h.signedInAnswer(r, who, replaced, kit.Body(r)), RecoveryCodes: codes})
}

// passkeyID reads the {id} of the path; 0 for one that is no id.
func passkeyID(r *http.Request) int64 {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

type passkeyAnswer struct {
	Success bool              `json:"success"`
	Data    *passkeys.Passkey `json:"data"`
}

// passkeyRename answers PATCH /api/auth/passkeys/{id} with the body
// {name}: a new name for a passkey of the signed-in account.
func (h *handlers) passkeyRename(w http.ResponseWriter, r *http.Request) {
	userID := kit.UserID(r)
	name, _ := kit.Body(r).Get("name").Str()
	p, err := h.passkeyStore().Rename(r.Context(), userID, passkeyID(r), name)
	switch {
	case errors.Is(err, passkeys.ErrBadName):
		failPasskey(w, r, http.StatusBadRequest, "passkey_name", "auth.passkey_name_invalid")
		return
	case errors.Is(err, passkeys.ErrNotFound):
		failPasskey(w, r, http.StatusNotFound, "passkey_not_found", "auth.passkey_not_found")
		return
	case err != nil:
		kit.ServerError(w, r, h.log, "Passkey rename error:", err)
		return
	}
	if err := h.audit(r, userID, "passkey_renamed", "Passkey renamed: "+p.Name); err != nil {
		kit.ServerError(w, r, h.log, "Passkey rename error:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, passkeyAnswer{Success: true, Data: p})
}

// passkeyRemove answers DELETE /api/auth/passkeys/{id} with the body
// {password} or {code}: a passkey of the signed-in account goes once the
// person confirmed it is them (stepup.Reconfirm). The last passkey of an
// account whose role must use one stays (409): the account would have no
// way to sign in.
func (h *handlers) passkeyRemove(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID := kit.UserID(r)
	store := h.passkeyStore()
	if _, err := store.Get(ctx, userID, passkeyID(r)); errors.Is(err, passkeys.ErrNotFound) {
		failPasskey(w, r, http.StatusNotFound, "passkey_not_found", "auth.passkey_not_found")
		return
	} else if err != nil {
		kit.ServerError(w, r, h.log, "Passkey remove error:", err)
		return
	}
	user, err := h.authn.UserByID(ctx, userID)
	if err != nil || user == nil {
		kit.ServerError(w, r, h.log, "Passkey remove error:", err)
		return
	}
	required, err := h.authn.PasskeyRequiredFor(ctx, user.Role.String)
	if err != nil {
		kit.ServerError(w, r, h.log, "Passkey remove error:", err)
		return
	}
	if required {
		if n, err := store.Count(ctx, userID); err != nil {
			kit.ServerError(w, r, h.log, "Passkey remove error:", err)
			return
		} else if n <= 1 {
			failPasskey(w, r, http.StatusConflict, "passkey_last_required", "auth.passkey_last_required")
			return
		}
	}
	if ok, err := stepup.Reconfirmed(w, r, h.authn, user); err != nil {
		kit.ServerError(w, r, h.log, "Passkey remove error:", err)
		return
	} else if !ok {
		return
	}
	p, err := store.Remove(ctx, userID, passkeyID(r))
	if errors.Is(err, passkeys.ErrNotFound) {
		failPasskey(w, r, http.StatusNotFound, "passkey_not_found", "auth.passkey_not_found")
		return
	}
	if err == nil {
		err = h.audit(r, userID, "passkey_removed", "Passkey removed: "+p.Name)
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "Passkey remove error:", err)
		return
	}
	h.notices.TwoFactorChanged(ctx, userID, securitymail.PasskeyRemoved)
	kit.OK(w, r, nil)
}

// ---- Signing in ----

// passkeySignInOptions answers POST /api/auth/passkeys/signin/options
// with the body {step?}: step "second" is the second step of the password
// sign-in the session waits for, with the passkeys of that account; any
// other step is a sign-in without a user name, which the authenticator
// answers with the account's passkey.
func (h *handlers) passkeySignInOptions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess := kit.Session(r)
	rp, err := h.passkeyRP(r)
	if err != nil {
		unavailable(w, r)
		return
	}
	step, _ := kit.Body(r).Get("step").Str()
	purpose, userID := passkeys.PurposeSignIn, int64(0)
	if step == "second" {
		who, ok := h.pendingSecondFactor(sess)
		if !ok {
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_session_expired", nil))
			return
		}
		purpose, userID = passkeys.PurposeSecondFactor, who.id
	} else if allowed, err := h.authn.PasskeySignInAllowed(ctx); err != nil {
		kit.ServerError(w, r, h.log, "Passkey sign-in error:", err)
		return
	} else if !allowed {
		failPasskey(w, r, http.StatusForbidden, "passkey_signin_off", "auth.passkey_signin_off")
		return
	}
	options, c, err := h.passkeyStore().BeginSignIn(ctx, rp, purpose, userID)
	switch {
	case errors.Is(err, passkeys.ErrNotFound):
		failPasskey(w, r, http.StatusConflict, "passkey_none_here", "auth.passkey_none_here")
		return
	case err != nil:
		kit.ServerError(w, r, h.log, "Passkey sign-in error:", err)
		return
	}
	keepCeremony(sess, c)
	kit.JSON(w, r, http.StatusOK, optionsAnswer{Success: true, Options: options})
}

// pendingSecondFactor is the account a session waits for the second
// factor of, or false.
func (h *handlers) pendingSecondFactor(sess *session.Session) (account, bool) {
	var rawID, rawUser json.RawMessage
	sess.Get(pendingUserID, &rawID)
	sess.Get(pendingUser, &rawUser)
	if !jsonTruthy(rawID) || !jsonTruthy(rawUser) {
		return account{}, false
	}
	if !h.pendingInTime(sess) {
		endPending(sess)
		return account{}, false
	}
	who := pendingAccount(rawUser)
	who.id = jsonInt(rawID)
	return who, true
}

// passkeySignIn answers POST /api/auth/passkeys/signin with the body
// {credential, step?, return?, client_fingerprint?}: the passkey's answer
// to passkeySignInOptions. As the second step it finishes the password
// sign-in the session waits for. Otherwise the account the passkey
// belongs to signs in: refused when it is disabled, locked out, or a
// desktop-only account; an account that must choose a new password does
// that first.
func (h *handlers) passkeySignIn(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess := kit.Session(r)
	body := kit.Body(r)
	if refuseOldNames(w, r, body) {
		return
	}
	c := takeCeremony(sess)
	rp, err := h.passkeyRP(r)
	if err != nil {
		unavailable(w, r)
		return
	}
	answer := credentialOf(r)
	step, _ := body.Get("step").Str()
	if step == "second" {
		who, ok := h.pendingSecondFactor(sess)
		if !ok {
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_session_expired", nil))
			return
		}
		lockout, err := h.authn.CheckBruteForce(ctx, who.username, kit.ClientIP(r))
		if err != nil {
			kit.ServerError(w, r, h.log, "Passkey sign-in error:", err)
			return
		}
		if lockout.Blocked {
			endPending(sess)
			h.refuseLockedOut(w, r, lockout, h.sessions.ClientMeta(r, ""))
			return
		}
		if answer == nil {
			failPasskey(w, r, http.StatusBadRequest, "passkey_not_accepted", "auth.passkey_not_accepted")
			return
		}
		if _, err := h.passkeyStore().FinishSignIn(ctx, rp, c, passkeys.PurposeSecondFactor, who.id, answer); err != nil {
			if !errors.Is(err, passkeys.ErrCeremony) {
				kit.ServerError(w, r, h.log, "Passkey sign-in error:", err)
				return
			}
			h.authn.CountSecondFactor(false)
			h.wrongCode(r, sess, who)
			if err := h.audit(r, who.id, "totp_failed", "Method: passkey"); err != nil {
				h.log.Warn("Audit entry of a refused passkey failed:", err)
			}
			h.ceremonyFailed(w, r, err)
			return
		}
		h.authn.CountSecondFactor(true)
		h.finishSecondFactor(w, r, who, "passkey")
		return
	}

	if allowed, err := h.authn.PasskeySignInAllowed(ctx); err != nil {
		kit.ServerError(w, r, h.log, "Passkey sign-in error:", err)
		return
	} else if !allowed {
		failPasskey(w, r, http.StatusForbidden, "passkey_signin_off", "auth.passkey_signin_off")
		return
	}
	if answer == nil {
		failPasskey(w, r, http.StatusBadRequest, "passkey_not_accepted", "auth.passkey_not_accepted")
		return
	}
	meta := h.clientMeta(r, body)
	client := "; ip=" + meta.IP + "; ua=" + cutUTF16(meta.UserAgent, 160)
	res, err := h.passkeyStore().FinishSignIn(ctx, rp, c, passkeys.PurposeSignIn, 0, answer)
	if err != nil {
		if !errors.Is(err, passkeys.ErrCeremony) {
			kit.ServerError(w, r, h.log, "Passkey sign-in error:", err)
			return
		}
		if err := h.audit(r, 0, "login_failed", "Passkey not accepted"+client); err != nil {
			h.log.Warn("Audit entry of a refused passkey failed:", err)
		}
		h.ceremonyFailed(w, r, err)
		return
	}
	user, err := h.authn.UserByID(ctx, res.UserID)
	if err != nil {
		kit.ServerError(w, r, h.log, "Passkey sign-in error:", err)
		return
	}
	if user == nil {
		h.ceremonyFailed(w, r, errors.New("the passkey's account is gone"))
		return
	}
	lockout, err := h.authn.CheckBruteForce(ctx, user.Username, kit.ClientIP(r))
	if err != nil {
		kit.ServerError(w, r, h.log, "Passkey sign-in error:", err)
		return
	}
	if lockout.Blocked {
		h.refuseLockedOut(w, r, lockout, meta)
		return
	}
	if user.Disabled.True() || h.authn.AccountEnded(ctx, user) {
		if err := h.audit(r, 0, "login_failed", "Account disabled (passkey): "+auditlog.RedactUsername(user.Username)+client); err != nil {
			h.log.Warn("Audit entry of a refused passkey failed:", err)
		}
		refuseDisabled(w, r)
		return
	}
	if user.Role.String == "pro" {
		h.auditRefused(r, "Account for the desktop app only (passkey): "+auditlog.RedactUsername(user.Username)+client)
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "auth.pro_only_account", nil))
		return
	}
	who := newAccount(user.ID, user.Username, user.Role, user.PreferredLanguage)
	if due, err := h.passwordChangeDue(r, who.id); err != nil {
		kit.ServerError(w, r, h.log, "Passkey sign-in error:", err)
		return
	} else if due {
		h.recordAttempt(r, who.username, true)
		h.beginPasswordChange(w, r, who, meta)
		return
	}
	h.finishSignIn(w, r, who, meta, "passkey: "+res.Passkey.Name)
}

// ---- A passkey the role requires, added during the sign-in ----

type passkeySetupDue struct {
	Success              bool `json:"success"`
	PasskeySetupRequired bool `json:"passkey_setup_required"`
}

// holdForPasskeySetup puts the account into a new session that waits for
// the passkey its role requires, and answers with passkeySetupRequired.
func (h *handlers) holdForPasskeySetup(w http.ResponseWriter, r *http.Request, who account, meta session.Meta) {
	sess := kit.Session(r)
	if err := sess.Regenerate(); err != nil {
		h.sessionFailure(w, r, "Session regeneration error (passkey set-up):", err)
		return
	}
	sess.Set(passkeySetupUserID, who.ID)
	sess.Set(passkeySetupUser, sessionUser{ID: who.ID, Username: who.Username, Role: who.Role, PreferredLanguage: who.PreferredLanguage})
	sess.Set(pendingMeta, meta)
	sess.Set(passkeySetupSince, h.now().UnixMilli())
	kit.JSON(w, r, http.StatusOK, passkeySetupDue{Success: true, PasskeySetupRequired: true})
}

// pendingPasskeySetup is the account a session waits for the passkey of,
// or false when it waits for none or the wait is over (which ends it).
func (h *handlers) pendingPasskeySetup(sess *session.Session) (account, bool) {
	var rawID, rawUser json.RawMessage
	sess.Get(passkeySetupUserID, &rawID)
	sess.Get(passkeySetupUser, &rawUser)
	if !jsonTruthy(rawID) || !jsonTruthy(rawUser) {
		return account{}, false
	}
	var since int64
	if !sess.Get(passkeySetupSince, &since) || h.now().UnixMilli()-since > setupWindow.Milliseconds() {
		endPasskeySetup(sess)
		return account{}, false
	}
	who := pendingAccount(rawUser)
	who.id = jsonInt(rawID)
	return who, true
}

// endPasskeySetup drops the waiting set-up from the session.
func endPasskeySetup(sess *session.Session) {
	for _, key := range []string{passkeySetupUserID, passkeySetupUser, pendingMeta, passkeySetupSince, passkeyCeremony} {
		sess.Delete(key)
	}
}

// passkeySetupDueFor reports whether the account must add the passkey its
// role requires before its sign-in ends.
func (h *handlers) passkeySetupDueFor(r *http.Request, userID int64) (bool, error) {
	f, err := h.authn.SecondFactorsOf(r.Context(), userID)
	return f.PasskeyRequired && f.Passkeys == 0, err
}

// ---- Confirming a sensitive action ----

type proofAnswer struct {
	Success bool      `json:"success"`
	Data    proofData `json:"data"`
}

type proofData struct {
	// Proof goes where the code of the authenticator app would go.
	Proof     string `json:"proof"`
	ExpiresIn int    `json:"expires_in_seconds"`
}

// passkeyConfirmOptions answers POST /api/auth/passkeys/confirm/options:
// the options to confirm the signed-in person with one of the account's
// passkeys.
func (h *handlers) passkeyConfirmOptions(w http.ResponseWriter, r *http.Request) {
	rp, err := h.passkeyRP(r)
	if err != nil {
		unavailable(w, r)
		return
	}
	options, c, err := h.passkeyStore().BeginSignIn(r.Context(), rp, passkeys.PurposeConfirm, kit.UserID(r))
	switch {
	case errors.Is(err, passkeys.ErrNotFound):
		failPasskey(w, r, http.StatusConflict, "passkey_none_here", "auth.passkey_none_here")
		return
	case err != nil:
		kit.ServerError(w, r, h.log, "Passkey confirmation error:", err)
		return
	}
	keepCeremony(kit.Session(r), c)
	kit.JSON(w, r, http.StatusOK, optionsAnswer{Success: true, Options: options})
}

// passkeyConfirm answers POST /api/auth/passkeys/confirm with the body
// {credential}: the passkey's answer. The answer holds a proof that works
// once, for two minutes, in place of the app's code for this account. A
// refused passkey counts as a failed sign-in attempt of the account.
func (h *handlers) passkeyConfirm(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID := kit.UserID(r)
	c := takeCeremony(kit.Session(r))
	user, err := h.authn.UserByID(ctx, userID)
	if err != nil || user == nil {
		kit.ServerError(w, r, h.log, "Passkey confirmation error:", err)
		return
	}
	lockout, err := h.authn.CheckBruteForce(ctx, user.Username, kit.ClientIP(r))
	if err != nil {
		kit.ServerError(w, r, h.log, "Passkey confirmation error:", err)
		return
	}
	if lockout.Blocked {
		h.refuseLockedOut(w, r, lockout, h.sessions.ClientMeta(r, ""))
		return
	}
	rp, err := h.passkeyRP(r)
	if err != nil {
		unavailable(w, r)
		return
	}
	answer := credentialOf(r)
	if answer == nil {
		failPasskey(w, r, http.StatusBadRequest, "passkey_not_accepted", "auth.passkey_not_accepted")
		return
	}
	if _, err := h.passkeyStore().FinishSignIn(ctx, rp, c, passkeys.PurposeConfirm, userID, answer); err != nil {
		if !errors.Is(err, passkeys.ErrCeremony) {
			kit.ServerError(w, r, h.log, "Passkey confirmation error:", err)
			return
		}
		h.recordAttempt(r, user.Username, false)
		// 400, not 401: the person is still signed in
		h.log.Warn("Passkey not accepted:", err.Error())
		failPasskey(w, r, http.StatusBadRequest, "passkey_not_accepted", "auth.passkey_not_accepted")
		return
	}
	proof, err := h.authn.IssuePasskeyProof(ctx, userID)
	if err != nil {
		kit.ServerError(w, r, h.log, "Passkey confirmation error:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, proofAnswer{Success: true, Data: proofData{Proof: proof, ExpiresIn: int(authn.PasskeyProofLifetime.Seconds())}})
}
