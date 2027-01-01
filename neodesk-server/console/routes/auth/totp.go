package auth

import (
	"errors"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securitymail"
)

// totpCodeLength is the number of digits of a two-factor code.
const totpCodeLength = 6

type totpSetupAnswer struct {
	Success bool `json:"success"`
	*authn.TOTPSetup
}

// totpSetup answers POST /api/auth/totp/setup: a new secret for the
// signed-in account with its QR code. The secret is stored at once and
// replaces one from an unfinished set-up; two-factor sign-in stays off
// until totpEnable.
func (h *handlers) totpSetup(w http.ResponseWriter, r *http.Request) {
	userID := kit.UserID(r)
	enabled, err := h.authn.IsTOTPEnabled(r.Context(), userID)
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP setup error:", err)
		return
	}
	if enabled {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_already_enabled", nil))
		return
	}
	setup, err := h.authn.GenerateTOTPSetup(r.Context(), userID)
	var refusal authn.Refusal
	switch {
	case errors.As(err, &refusal):
		refuse(w, r, refusal)
	case err != nil:
		kit.ServerError(w, r, h.log, "TOTP setup error:", err)
	default:
		kit.JSON(w, r, http.StatusOK, totpSetupAnswer{Success: true, TOTPSetup: setup})
	}
}

type totpEnabledAnswer struct {
	Success       bool     `json:"success"`
	RecoveryCodes []string `json:"recovery_codes"`
}

// totpEnable answers POST /api/auth/totp/enable with the body {code}: the
// current code of the secret from totpSetup turns two-factor sign-in on.
// The answer holds the recovery codes, which are shown this once. The
// account's other sessions end and its access tokens are revoked.
func (h *handlers) totpEnable(w http.ResponseWriter, r *http.Request) {
	code := kit.Body(r).Get("code")
	if !code.Truthy() || !hasLength(code, totpCodeLength) {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_invalid_code", nil))
		return
	}
	// A list of six items passes the check above and is never the code:
	// the empty text stands in for it
	text, _ := code.Str()
	codes, err := h.authn.VerifyAndEnableTOTP(r.Context(), kit.UserID(r), text)
	var refusal authn.Refusal
	switch {
	case errors.As(err, &refusal):
		refuse(w, r, refusal)
		return
	case err == nil:
		// The account's other sessions signed in without the second factor
		err = h.endOtherSessions(r)
	}
	if err == nil {
		err = h.audit(r, kit.UserID(r), "totp_enabled", "2FA enabled")
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP enable error:", err)
		return
	}
	h.notices.TwoFactorChanged(r.Context(), kit.UserID(r), securitymail.TwoFactorOn)
	kit.JSON(w, r, http.StatusOK, totpEnabledAnswer{Success: true, RecoveryCodes: codes})
}

// disableWith is how an account proves itself to turn two-factor sign-in
// off: a local account with its password, a directory or single sign-on
// account, which has no password of the console's, with a current code.
func disableWith(user *authn.Account) string {
	if authn.IsExternalAccount(user) {
		return "code"
	}
	return "password"
}

// totpDisable answers POST /api/auth/totp/disable with the body
// {password} of a local account or {code} of a directory or single sign-on
// account: it turns two-factor sign-in off and deletes the secret and the
// recovery codes. A wrong password or code is a failed sign-in attempt of
// the account at the client's address, and the lockout that refuses the
// account's sign-in there refuses this too. A code works once. The
// account's other sessions end and its access tokens are revoked.
func (h *handlers) totpDisable(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	userID := kit.UserID(r)
	user, err := h.authn.UserByID(r.Context(), userID)
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP disable error:", err)
		return
	}
	if user == nil {
		if !body.Get("password").Truthy() {
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.password_required", nil))
			return
		}
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "users.not_found", nil))
		return
	}
	withCode := disableWith(user) == "code"
	password, code := body.Get("password"), body.Get("code")
	switch {
	case withCode && (!code.Truthy() || !hasLength(code, totpCodeLength)):
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_enter_code", nil))
		return
	case !withCode && !password.Truthy():
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.password_required", nil))
		return
	}
	ip := kit.ClientIP(r)
	lockout, err := h.authn.CheckBruteForce(r.Context(), user.Username, ip)
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP disable error:", err)
		return
	}
	if lockout.Blocked {
		h.refuseLockedOut(w, r, lockout, h.sessions.ClientMeta(r, ""))
		return
	}
	// A password or code that is not text is never the right one
	valid := false
	if withCode {
		text, _ := code.Str()
		valid, err = h.authn.VerifyTOTPCode(r.Context(), userID, text)
	} else if text, isText := password.Str(); isText {
		valid, err = h.authn.VerifyPassword(r.Context(), text, user.PasswordHash.String)
	}
	if h.refusedCodes(w, r, userID, err) {
		return
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP disable error:", err)
		return
	}
	if !valid {
		if err := h.authn.RecordAttempt(r.Context(), user.Username, ip, false); err != nil {
			kit.ServerError(w, r, h.log, "TOTP disable error:", err)
			return
		}
		// 400, not 401: the person is still signed in, and a 401 would
		// make the console end the session instead of saying what was wrong
		if withCode {
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_invalid_code", nil))
			return
		}
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.current_password_wrong", nil))
		return
	}
	if err = h.authn.DisableTOTP(r.Context(), userID); err == nil {
		// Turning the second factor off ends the account's other sessions,
		// as a new password does
		err = h.endOtherSessions(r)
	}
	if err == nil {
		err = h.audit(r, userID, "totp_disabled", "2FA disabled")
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP disable error:", err)
		return
	}
	h.notices.TwoFactorChanged(r.Context(), userID, securitymail.TwoFactorOff)
	kit.OK(w, r, nil)
}

// totpRecoveryCodes answers POST /api/auth/totp/recovery-codes with the
// body {code}: a current code of the signed-in account's second factor
// replaces its recovery codes with 8 new ones, which the answer holds and
// which are shown this once. A wrong code is a failed sign-in attempt of
// the account at the client's address, and its lockout there refuses
// this too.
func (h *handlers) totpRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	code := kit.Body(r).Get("code")
	if !code.Truthy() || !hasLength(code, totpCodeLength) && !passkeyProof(code) {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_invalid_code", nil))
		return
	}
	userID := kit.UserID(r)
	user, err := h.authn.UserByID(r.Context(), userID)
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP recovery codes error:", err)
		return
	}
	if user == nil {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "users.not_found", nil))
		return
	}
	ip := kit.ClientIP(r)
	lockout, err := h.authn.CheckBruteForce(r.Context(), user.Username, ip)
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP recovery codes error:", err)
		return
	}
	if lockout.Blocked {
		h.refuseLockedOut(w, r, lockout, h.sessions.ClientMeta(r, ""))
		return
	}
	// A code that is not text is never the right one
	text, _ := code.Str()
	codes, err := h.authn.RenewRecoveryCodes(r.Context(), userID, text)
	if h.refusedCodes(w, r, userID, err) {
		return
	}
	switch {
	case errors.Is(err, authn.ErrInvalidTOTPCode):
		if err := h.authn.RecordAttempt(r.Context(), user.Username, ip, false); err != nil {
			kit.ServerError(w, r, h.log, "TOTP recovery codes error:", err)
			return
		}
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_invalid_code", nil))
		return
	case errors.Is(err, authn.ErrTOTPNotSetUp):
		refuse(w, r, authn.ErrTOTPNotSetUp)
		return
	case err == nil:
		err = h.audit(r, userID, "totp_recovery_codes", "New recovery codes")
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP recovery codes error:", err)
		return
	}
	h.notices.TwoFactorChanged(r.Context(), userID, securitymail.RecoveryCodesRenewed)
	kit.JSON(w, r, http.StatusOK, totpEnabledAnswer{Success: true, RecoveryCodes: codes})
}

type totpStatusAnswer struct {
	Success bool `json:"success"`
	Enabled bool `json:"enabled"`
	// DisableWith is "password" or "code": what turns it off (disableWith).
	DisableWith string `json:"disable_with"`
}

// totpStatus answers GET /api/auth/totp/status: whether the signed-in
// account has two-factor sign-in on, and what turns it off. An account
// that is gone has it off.
func (h *handlers) totpStatus(w http.ResponseWriter, r *http.Request) {
	user, err := h.authn.UserByID(r.Context(), kit.UserID(r))
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP status error:", err)
		return
	}
	answer := totpStatusAnswer{Success: true, DisableWith: "password"}
	if user != nil {
		answer.Enabled, answer.DisableWith = user.TOTPEnabled.True(), disableWith(user)
	}
	kit.JSON(w, r, http.StatusOK, answer)
}

// passkeyProof reports whether a value of the body is a passkey proof,
// which counts where the app's code does (authn.VerifyTOTPCode).
func passkeyProof(v interface{ Str() (string, bool) }) bool {
	text, ok := v.Str()
	return ok && authn.IsPasskeyProof(text)
}
