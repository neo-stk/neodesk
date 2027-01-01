package auth

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securitymail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session/cookie"
	"github.com/neodeskapp/neodesk/neodesk-server/console/stepup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The fields a session carries between the password and the second factor.
const (
	pendingUserID = "pendingTotpUserId"
	pendingUser   = "pendingTotpUser"
	pendingMeta   = "pendingClientMeta"
	// pendingSince is when the password step was passed, in milliseconds
	// since 1970.
	pendingSince = "pendingTotpAt"
	// pendingFailures counts the wrong codes given since the password
	// step.
	pendingFailures = "pendingTotpFailures"
	partialToken    = "goPartialToken"
)

// secondFactorWindow is how long the code may take after the password
// step, and maxWrongCodes how many wrong codes end the wait.
const (
	secondFactorWindow = 5 * time.Minute
	maxWrongCodes      = 5
)

// clientMeta is what a sign-in records about the client. The fingerprint
// is the body's client_fingerprint, else its fingerprint, else the header
// X-Client-Fingerprint.
func (h *handlers) clientMeta(r *http.Request, body middleware.JSONObject) session.Meta {
	for _, key := range []string{"client_fingerprint", "fingerprint"} {
		if v := body.Get(key); v.Truthy() {
			text := jsString(v)
			if text == "" {
				// A value that counts but has no text (an empty list) is
				// no fingerprint, and the header is not asked either
				text = " "
			}
			return h.sessions.ClientMeta(r, text)
		}
	}
	return h.sessions.ClientMeta(r, "")
}

// returnPath is where the page goes after sign-in: the path the body's
// "return" names when it is a path of this console, else the start page.
func returnPath(body middleware.JSONObject) string {
	if raw, ok := body.Get("return").Str(); ok {
		if path, safe := httpx.SafeReturnPath(raw); safe {
			return path
		}
	}
	return "/"
}

// account is the account a sign-in establishes a session for, with every
// value in the JSON form the session stores.
type account struct {
	// id is the users row id as a number.
	id int64
	// ID, Username, Role and PreferredLanguage are the JSON of the
	// session's user. A nil one is left out.
	ID                json.RawMessage
	Username          json.RawMessage
	Role              json.RawMessage
	PreferredLanguage json.RawMessage
	username          string
	role              string
	language          string
}

// sessionUser is the "user" field of a session.
type sessionUser struct {
	ID                json.RawMessage `json:"id,omitempty"`
	Username          json.RawMessage `json:"username,omitempty"`
	Role              json.RawMessage `json:"role,omitempty"`
	PreferredLanguage json.RawMessage `json:"preferred_language"`
}

func mustJSON(v any) json.RawMessage {
	raw, err := httpx.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("auth: value cannot be written as JSON: %v", err))
	}
	return raw
}

// accountOf is the account as a password sign-in answered it.
func accountOf(user *authn.User) account {
	return newAccount(user.ID, user.Username, user.Role, user.PreferredLanguage)
}

func newAccount(id store.Int64String, username string, role, language store.NullString) account {
	language = language.OrNull()
	return account{
		id: id.V, username: username, role: role.String, language: language.String,
		ID: mustJSON(id), Username: mustJSON(username), Role: mustJSON(role), PreferredLanguage: mustJSON(language),
	}
}

// establish gives the request a new session and signs the account in on
// it. It answers which of the account's other sessions the limit ended.
//
// The session's userId and user are written in the JSON form the account's
// values have: an id is text where the users table has 64-bit ids, and a
// role can be null.
//
// A request from outside the console network restriction gets no session
// (errOutsideNetwork): the routes refuse it before, this is the last check.
func (h *handlers) establish(r *http.Request, who account, meta session.Meta) (session.Established, error) {
	if inside, err := h.inNetwork(r); err != nil || !inside {
		if err == nil {
			err = errOutsideNetwork
		}
		return session.Established{}, err
	}
	sess := kit.Session(r)
	if err := sess.Regenerate(); err != nil {
		return session.Established{}, fmt.Errorf("regenerate the session: %w", err)
	}
	user := session.User{ID: who.id, Username: who.username, Role: who.role, PreferredLanguage: who.language}
	est, err := sess.Establish(user, meta)
	if err != nil {
		return session.Established{}, fmt.Errorf("establish the session: %w", err)
	}
	if who.ID != nil {
		sess.Set("userId", who.ID)
	}
	sess.Set("user", sessionUser{ID: who.ID, Username: who.Username, Role: who.Role, PreferredLanguage: who.PreferredLanguage})
	h.keepBrowserLanguage(r, who.id)
	return est, nil
}

// keepBrowserLanguage notes the language the browser asks for at a
// sign-in: the account's mails are written in it until the person picks a
// language (people.MailLanguage). A failure is logged; the sign-in goes on.
func (h *handlers) keepBrowserLanguage(r *http.Request, userID int64) {
	if h.d.I18n == nil || h.d.I18n.Bundle == nil || h.d.Store == nil {
		return
	}
	if err := people.SetBrowserLanguage(r.Context(), h.d.Store, userID, h.d.I18n.Bundle.BrowserLanguage(r)); err != nil {
		h.log.Warn("Browser language:", err)
	}
}

// auditEnded writes the audit entries of the sessions a sign-in ended:
// with one session per account the old session_replaced entry (how is
// "New login", "2FA login" or "OIDC login"), with a limit of several one
// session_limit entry for each session the limit ended.
func (h *handlers) auditEnded(r *http.Request, userID int64, est session.Established, meta session.Meta, how string) error {
	if len(est.Ended) == 0 {
		return nil
	}
	if est.Limit.Max == 1 {
		return h.audit(r, userID, "session_replaced", fmt.Sprintf("%s replaced %d prior session(s); newIp=%s", how, len(est.Ended), meta.IP))
	}
	for _, d := range est.Ended {
		details := fmt.Sprintf("Sign-in from %s ended the least recently used session %s (%s) at the limit of %d sessions per account",
			meta.IP, d.Short(), d.Describe(), est.Limit.Max)
		if err := h.audit(r, userID, "session_limit", details); err != nil {
			return err
		}
	}
	return nil
}

// clearGuestCookie makes the browser forget the cookie of a guest link.
func (h *handlers) clearGuestCookie(w http.ResponseWriter, r *http.Request) {
	cookie.Clear(w, h.guestCookie, cookie.Attributes{Path: "/", HTTPOnly: true, Secure: h.d.Sessions.SecureCookie(r), SameSite: "lax"})
	// Every sign-in passes here: the reason the last session ended is old news
	h.d.Sessions.ClearEndedNotice(w, r)
}

// replacedNote is the end of a sign-in's audit text when the sign-in ended
// other sessions of the account.
func replacedNote(replaced int) string {
	if replaced == 0 {
		return ""
	}
	return fmt.Sprintf("; replaced=%d prior session(s)", replaced)
}

// signedIn is the answer to a finished sign-in.
type signedIn struct {
	Success  bool           `json:"success"`
	User     signedInUser   `json:"user"`
	Redirect string         `json:"redirect"`
	Session  signedInPolicy `json:"session"`
}

type signedInUser struct {
	Username json.RawMessage `json:"username,omitempty"`
	Role     json.RawMessage `json:"role,omitempty"`
}

type signedInPolicy struct {
	ReplacedPriorSessions int   `json:"replaced_prior_sessions"`
	IdleTimeoutMs         int64 `json:"idle_timeout_ms"`
	MaxAgeMs              int64 `json:"max_age_ms"`
}

func (h *handlers) signedInAnswer(r *http.Request, who account, replaced int, body middleware.JSONObject) signedIn {
	policy := kit.Session(r).Policy()
	return signedIn{
		Success:  true,
		User:     signedInUser{Username: who.Username, Role: who.Role},
		Redirect: returnPath(body),
		Session:  signedInPolicy{ReplacedPriorSessions: replaced, IdleTimeoutMs: policy.IdleTimeoutMs, MaxAgeMs: policy.MaxAgeMs},
	}
}

// sessionFailure answers a sign-in whose session could not be set up or
// whose bookkeeping failed: always in English. The sign-in failed, so it
// leaves no session.
func (h *handlers) sessionFailure(w http.ResponseWriter, r *http.Request, what string, err error) {
	h.log.Error(what, err)
	if err := kit.Session(r).Destroy(); err != nil {
		h.log.Warn("Ending the session of a failed sign-in failed:", err)
	}
	kit.Fail(w, r, http.StatusInternalServerError, sessionFailureText)
}

// sessionFailureText is the answer of sessionFailure, in English whatever
// the request language.
const sessionFailureText = "Server error"

// login answers POST /api/auth/login with the body {username, password,
// remember?, return?, client_fingerprint? or fingerprint?}. remember is
// "Remember me": the session lasts the policy's RememberMs
// (session.Policy.For) and its cookie outlives the browser.
//
// A user name that is not text is refused as a missing one (400). Before
// the password is looked at, a lockout of the account and too many failed
// attempts from the address refuse the sign-in (429). Every attempt that
// reaches the password check is recorded.
func (h *handlers) login(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	if refuseOldNames(w, r, body) {
		return
	}
	username, password := body.Get("username"), body.Get("password")
	meta := h.clientMeta(r, body)
	// "Remember me" lasts through the steps after the password
	meta.Remember = body.Get("remember").Truthy()

	name, nameIsText := username.Str()
	if !nameIsText || !username.Truthy() || !password.Truthy() || tooLong(username) || tooLong(password) {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.invalid_credentials", nil))
		return
	}

	lockout, err := h.authn.CheckBruteForceFor(r.Context(), name, kit.ClientIP(r))
	if err != nil {
		kit.ServerError(w, r, h.log, "Login error:", err)
		return
	}
	if lockout.Blocked {
		h.refuseLockedOut(w, r, lockout, meta)
		return
	}

	outcome, err := h.authenticate(r, username, password)
	if err != nil {
		kit.ServerError(w, r, h.log, "Login error:", err)
		return
	}
	client := "; ip=" + meta.IP + "; ua=" + cutUTF16(meta.UserAgent, 160)

	// Accounts for NeoDesk Desktop only: the password was right, so the
	// attempt counts as a success, but the console is not theirs.
	if outcome.Failure == authn.FailureProOnly {
		h.recordAttempt(r, name, true)
		h.auditRefused(r, "Account for the desktop app only: "+auditlog.RedactUsername(jsString(username))+client)
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "auth.pro_only_account", nil))
		return
	}

	// A disabled account learns that it is disabled once its password was
	// right; a wrong one gets the plain refusal below
	if outcome.Failure == authn.FailureAccountDisabled {
		h.recordAttempt(r, name, false)
		if err := h.audit(r, 0, "login_failed", "Account disabled: "+auditlog.RedactUsername(jsString(username))+client); err != nil {
			kit.ServerError(w, r, h.log, "Login error:", err)
			return
		}
		refuseDisabled(w, r)
		return
	}

	// A super admin turned password sign-in off (A286): single sign-on and
	// passkeys still sign in
	if outcome.Failure == authn.FailurePasswordSignInOff {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "auth.saml_password_signin_off", nil), authn.FailurePasswordSignInOff)
		return
	}

	// The directory did not answer in time: not a wrong password, so it
	// does not count towards a lockout
	if outcome.Failure == authn.FailureDirectoryTimeout {
		if err := h.audit(r, 0, "login_failed", "Directory timeout: "+auditlog.RedactUsername(jsString(username))+client); err != nil {
			kit.ServerError(w, r, h.log, "Login error:", err)
			return
		}
		kit.FailCode(w, r, http.StatusGatewayTimeout, kit.T(r, "auth.directory_timeout", nil), authn.FailureDirectoryTimeout)
		return
	}

	// The signal server failed or did not answer: no verdict on the
	// password either, so it does not count towards a lockout
	if outcome.Failure == authn.FailureUnavailable {
		h.auditRefused(r, "Password not checked, server error: "+auditlog.RedactUsername(jsString(username))+client)
		kit.FailCode(w, r, http.StatusServiceUnavailable, kit.T(r, "errors.server_error_message", nil), authn.FailureUnavailable)
		return
	}

	// The signal server would not check the password: too many failed
	// sign-ins from the address. No verdict, so no attempt is recorded
	if outcome.Failure == authn.FailureTooManyAttempts {
		kit.Fail(w, r, http.StatusTooManyRequests, kit.T(r, "auth.too_many_attempts", nil))
		return
	}

	if outcome.IsFailure() || outcome.User == nil {
		h.recordAttempt(r, name, false)
		details := "Username: " + jsString(username) + client
		if outcome.IsFailure() {
			details = "Username collision: " + auditlog.RedactUsername(jsString(username)) + client
		}
		if err := h.audit(r, 0, "login_failed", details); err != nil {
			kit.ServerError(w, r, h.log, "Login error:", err)
			return
		}
		if outcome.Failure == authn.FailureUsernameCollision {
			kit.FailCode(w, r, http.StatusConflict, kit.T(r, "auth.username_collision", nil), "username_collision")
			return
		}
		kit.Fail(w, r, http.StatusUnauthorized, kit.T(r, "auth.invalid_credentials", nil))
		return
	}

	user := outcome.User
	// The sign-in of an account with a second factor counts as a success
	// only once the code is right (finishSecondFactor): until then the
	// failed attempts before it, and wrong codes, keep counting
	if !user.TOTPRequired && !user.TOTPSetupRequired && !user.PasswordChangeRequired && !user.PasskeySetupRequired {
		h.recordAttempt(r, name, true)
	}
	// A new password first, then the set-up of a second factor; an account
	// with a second factor gives its code before the new password
	if user.PasswordChangeRequired && !user.TOTPRequired {
		h.beginPasswordChange(w, r, accountOf(user), meta)
		return
	}
	if user.TOTPSetupRequired {
		h.beginRequiredSetup(w, r, user, meta)
		return
	}

	if user.TOTPRequired {
		// The pending account goes into a new session: a session id that
		// someone planted before the sign-in must not carry it.
		sess := kit.Session(r)
		if err := sess.Regenerate(); err != nil {
			h.sessionFailure(w, r, "Session regeneration error (2FA):", err)
			return
		}
		sess.Set(pendingUserID, user.ID)
		sess.Set(pendingUser, user)
		sess.Set(pendingMeta, meta)
		sess.Set(pendingSince, h.now().UnixMilli())
		factors, err := h.authn.SecondFactorsOf(r.Context(), user.ID.V)
		if err != nil {
			kit.ServerError(w, r, h.log, "Login error:", err)
			return
		}
		// the password was right; the second factor is the next step
		if err := h.audit(r, user.ID.V, "login_second_factor", "Password accepted, second factor due"+client); err != nil {
			h.log.Warn("Audit entry of a sign-in step failed:", err)
		}
		due := secondFactorDue{Success: true, TOTPRequired: true}
		// Without a passkey the methods are the app's code and a recovery
		// code, what the answer always meant: it stays as it was
		if factors.Passkeys > 0 {
			due.Methods = factors.Methods()
		}
		kit.JSON(w, r, http.StatusOK, due)
		return
	}

	who := accountOf(user)
	// A role that must sign in with a passkey adds one first
	if user.PasskeySetupRequired {
		h.holdForPasskeySetup(w, r, who, meta)
		return
	}
	est, err := h.establish(r, who, meta)
	replaced := len(est.Ended)
	if err != nil {
		h.sessionFailure(w, r, "Session establish error:", err)
		return
	}
	h.signedInNotes(w, r, who.id, meta)

	fingerprint := meta.Fingerprint
	if fingerprint == "" {
		fingerprint = "none"
	}
	err = h.audit(r, who.id, "login", "User logged in"+client+"; fingerprint="+fingerprint+replacedNote(replaced))
	if err == nil {
		err = h.auditEnded(r, who.id, est, meta, "New login")
	}
	if err != nil {
		h.sessionFailure(w, r, "Session establish error:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, h.signedInAnswer(r, who, replaced, body))
}

type secondFactorDue struct {
	Success      bool `json:"success"`
	TOTPRequired bool `json:"totp_required"`
	// Methods are the ways the account can give its second factor:
	// "passkey", "totp", "recovery" (authn.SecondFactors.Methods), for an
	// account with a passkey. Without it the page offers the app's code
	// and a recovery code.
	Methods []string `json:"methods,omitempty"`
}

// authenticate checks the credentials of a sign-in with a user name that
// is text. A password that is not text is refused like a wrong one.
func (h *handlers) authenticate(r *http.Request, username, password middleware.Value) (authn.Outcome, error) {
	name, _ := username.Str()
	pass, passIsText := password.Str()
	if !passIsText {
		return authn.Outcome{}, nil
	}
	return h.authn.Authenticate(authn.WithOwnAudit(authn.WithClientAddress(r.Context(), kit.ClientIP(r))), name, pass)
}

// recordAttempt notes a sign-in attempt for the lockout counters. A
// failure to note it changes no answer.
func (h *handlers) recordAttempt(r *http.Request, name string, success bool) {
	if err := h.authn.RecordAttemptFor(r.Context(), name, kit.ClientIP(r), success); err != nil {
		h.log.Warn("Recording the sign-in attempt failed:", err)
	}
}

// accountLocked is the answer to a sign-in that a lockout refused.
type accountLocked struct {
	Success    bool   `json:"success"`
	Error      string `json:"error"`
	Code       string `json:"code"`
	RetryAfter int64  `json:"retry_after"`
}

// lockoutRetryFallback is the wait in seconds for a lockout whose end
// could not be read as a time.
const lockoutRetryFallback = 60

// refuseLockedOut answers a sign-in that a lockout of the account or of
// the address refused: an audit entry, the seconds to wait in Retry-After
// and in the body, and 429.
func (h *handlers) refuseLockedOut(w http.ResponseWriter, r *http.Request, lockout authn.BruteForce, meta session.Meta) {
	if err := h.audit(r, 0, "login_blocked", "Account/IP locked; ip="+meta.IP); err != nil {
		h.log.Warn("Audit entry of a blocked sign-in failed:", err)
	}
	retry := int64(lockoutRetryFallback)
	if !lockout.RetryUnknown {
		retry = lockout.RetryAfter
	}
	w.Header().Set("Retry-After", strconv.FormatInt(retry, 10))
	kit.JSON(w, r, http.StatusTooManyRequests, accountLocked{
		Error: kit.T(r, "auth.too_many_attempts", nil), Code: "account_locked", RetryAfter: retry,
	})
}

// totpVerify answers POST /api/auth/totp/verify with the body {code?,
// recovery_code?, return?}: the second step of a sign-in, on the session
// the password step left the account in.
func (h *handlers) totpVerify(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	if refuseOldNames(w, r, body) {
		return
	}
	code, recoveryCode := body.Get("code"), body.Get("recovery_code")
	sess := kit.Session(r)

	var rawID, rawUser json.RawMessage
	sess.Get(pendingUserID, &rawID)
	sess.Get(pendingUser, &rawUser)
	if !jsonTruthy(rawID) || !jsonTruthy(rawUser) {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_session_expired", nil))
		return
	}
	if !h.pendingInTime(sess) {
		endPending(sess)
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_session_expired", nil))
		return
	}
	userID := jsonInt(rawID)
	who := pendingAccount(rawUser)

	// Wrong codes are failed attempts of the account at the address: its
	// lockout there ends the waiting sign-in
	lockout, err := h.authn.CheckBruteForce(r.Context(), who.username, kit.ClientIP(r))
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP verify error:", err)
		return
	}
	if lockout.Blocked {
		endPending(sess)
		h.refuseLockedOut(w, r, lockout, h.sessions.ClientMeta(r, ""))
		return
	}

	// A session that carries a partial token of the signal server lets the
	// signal server check the code. No sign-in stores one.
	var token json.RawMessage
	if sess.Get(partialToken, &token); jsonTruthy(token) {
		given := ""
		for _, v := range []middleware.Value{code, recoveryCode} {
			if v.Truthy() {
				given = jsString(v)
				break
			}
		}
		var partial string
		_ = json.Unmarshal(token, &partial)
		answer, _ := h.d.GoAPI.VerifyTOTPViaGo(r.Context(), partial, given).(*goapi.Object)
		switch {
		case answer == nil:
			// No local check instead: it would skip the signal server's
			// two-factor policy and its limits whenever the server is down.
			h.log.Error("Go server unreachable during delegated 2FA, refusing the local check")
			if err := h.audit(r, userID, "totp_unavailable", "Delegated 2FA unavailable (Go unreachable)"); err != nil {
				h.log.Warn("Audit entry of an unavailable 2FA check failed:", err)
			}
			kit.FailCode(w, r, http.StatusServiceUnavailable, kit.T(r, "auth.totp_temporarily_unavailable", nil), "totp_backend_unavailable")
			return
		case answer.Bool("rejected") && answer.Bool("rateLimited"):
			kit.Fail(w, r, http.StatusTooManyRequests, kit.T(r, "auth.totp_rate_limited", nil))
			return
		case answer.Bool("rejected"):
			h.wrongCode(r, sess, who)
			if err := h.audit(r, userID, "totp_failed", "Go server rejected TOTP"); err != nil {
				kit.ServerError(w, r, h.log, "TOTP verify error:", err)
				return
			}
			kit.Fail(w, r, http.StatusUnauthorized, kit.T(r, "auth.totp_invalid_code", nil))
			return
		case answer.Bool("token"):
			h.finishSecondFactor(w, r, who, "totp (Go delegated)")
			return
		}
	}

	verified, method := false, "totp"
	switch {
	case recoveryCode.Truthy():
		method = "recovery"
		verified, err = h.verifyRecoveryCode(r, userID, recoveryCode)
	case code.Truthy():
		// A code that is not text is never the right one: the empty text
		// stands in for it
		text, _ := code.Str()
		verified, err = h.authn.VerifyTOTPCode(r.Context(), userID, text)
	}
	if h.refusedCodes(w, r, userID, err) {
		return
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP verify error:", err)
		return
	}
	h.authn.CountSecondFactor(verified)
	if !verified {
		h.wrongCode(r, sess, who)
		if err := h.audit(r, userID, "totp_failed", "Method: "+method); err != nil {
			kit.ServerError(w, r, h.log, "TOTP verify error:", err)
			return
		}
		kit.Fail(w, r, http.StatusUnauthorized, kit.T(r, "auth.totp_invalid_code", nil))
		return
	}
	if method == "recovery" {
		// The last code is gone: the person makes new ones on Your account
		if left, err := h.authn.RecoveryCodesLeft(r.Context(), userID); err == nil && left == 0 {
			h.notices.TwoFactorChanged(r.Context(), userID, securitymail.RecoveryCodesUsedUp)
		}
	}
	h.finishSecondFactor(w, r, who, method+" (local)")
}

// refusedCodes answers 429 when err says that the account gave too many
// wrong codes (authn.TooManyCodes), and reports whether it did. A waiting
// sign-in stays: a passkey or a recovery code can still finish it.
func (h *handlers) refusedCodes(w http.ResponseWriter, r *http.Request, userID int64, err error) bool {
	limit := authn.TooManyCodes(err)
	if !limit.Blocked {
		return false
	}
	if err := h.audit(r, userID, "totp_failed", limit.Reason); err != nil {
		h.log.Warn("Audit entry of a refused code failed:", err)
	}
	user, err := h.authn.UserByID(r.Context(), userID)
	if err != nil || user == nil {
		kit.ServerError(w, r, h.log, "TOTP verify error:", err)
		return true
	}
	stepup.Refuse(w, r, h.authn, user, stepup.CodesRefused(limit))
	return true
}

// verifyRecoveryCode checks a recovery code of any JSON type. A code that
// is not text is never the right one.
func (h *handlers) verifyRecoveryCode(r *http.Request, userID int64, code middleware.Value) (bool, error) {
	text, ok := code.Str()
	if !ok {
		return false, nil
	}
	return h.authn.VerifyRecoveryCode(r.Context(), userID, text)
}

// pendingAccount reads the account a session waits for the second factor
// of, from the user the password step stored.
func pendingAccount(rawUser json.RawMessage) account {
	var fields struct {
		ID                json.RawMessage `json:"id"`
		Username          json.RawMessage `json:"username"`
		Role              json.RawMessage `json:"role"`
		PreferredLanguage json.RawMessage `json:"preferred_language"`
	}
	// A stored user that is no object has no fields
	_ = json.Unmarshal(rawUser, &fields)
	who := account{
		id: jsonInt(fields.ID),
		ID: fields.ID, Username: fields.Username, Role: fields.Role,
		PreferredLanguage: json.RawMessage("null"),
	}
	_ = json.Unmarshal(fields.Username, &who.username)
	_ = json.Unmarshal(fields.Role, &who.role)
	if jsonTruthy(fields.PreferredLanguage) {
		who.PreferredLanguage = fields.PreferredLanguage
		_ = json.Unmarshal(fields.PreferredLanguage, &who.language)
	}
	return who
}

// jsonTruthy is JavaScript's truth of a stored JSON value.
func jsonTruthy(raw json.RawMessage) bool {
	text := strings.TrimSpace(string(raw))
	switch text {
	case "", "null", "false", `""`:
		return false
	}
	if text[0] == '-' || (text[0] >= '0' && text[0] <= '9') {
		var f float64
		return json.Unmarshal(raw, &f) != nil || f != 0
	}
	return true
}

// jsonInt reads a users row id from JSON: a number, or a text of digits
// where the table has 64-bit ids. Anything else is 0, which no account has.
func jsonInt(raw json.RawMessage) int64 {
	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(number.String()), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// refuseDisabled answers a sign-in of a disabled account.
func refuseDisabled(w http.ResponseWriter, r *http.Request) {
	kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "auth.account_disabled", nil), authn.FailureAccountDisabled)
}

// finishSecondFactor signs the pending account in once its second factor
// was accepted: a new session, the sign-in noted on the account, the audit
// entries and the answer of a finished sign-in. An account that was
// disabled or deleted while it waited for the code is refused.
func (h *handlers) finishSecondFactor(w http.ResponseWriter, r *http.Request, who account, method string) {
	body := kit.Body(r)
	current, err := h.authn.UserByID(r.Context(), who.id)
	if err != nil {
		kit.ServerError(w, r, h.log, "TOTP verify error:", err)
		return
	}
	switch {
	case current == nil:
		endPending(kit.Session(r))
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "auth.totp_session_expired", nil))
		return
	case current.Disabled.True():
		meta := h.clientMeta(r, body)
		h.auditRefused(r, "Account disabled: "+auditlog.RedactUsername(who.username)+"; ip="+meta.IP+"; ua="+cutUTF16(meta.UserAgent, 160))
		endPending(kit.Session(r))
		refuseDisabled(w, r)
		return
	}
	// The client's details are those of the password step
	var meta session.Meta
	var rawMeta json.RawMessage
	if kit.Session(r).Get(pendingMeta, &rawMeta); !jsonTruthy(rawMeta) || json.Unmarshal(rawMeta, &meta) != nil {
		meta = h.clientMeta(r, body)
	}
	// An account that must choose a new password does that now, with its
	// second factor given
	if due, err := h.passwordChangeDue(r, who.id); err != nil {
		kit.ServerError(w, r, h.log, "TOTP verify error:", err)
		return
	} else if due {
		h.recordAttempt(r, who.username, true)
		endPending(kit.Session(r))
		h.beginPasswordChange(w, r, who, meta)
		return
	}
	// A role that must sign in with a passkey adds one now, with its
	// second factor given
	if due, err := h.passkeySetupDueFor(r, who.id); err != nil {
		kit.ServerError(w, r, h.log, "TOTP verify error:", err)
		return
	} else if due {
		endPending(kit.Session(r))
		h.holdForPasskeySetup(w, r, who, meta)
		return
	}

	est, err := h.establish(r, who, meta)
	replaced := len(est.Ended)
	if err != nil {
		h.sessionFailure(w, r, "TOTP session regeneration error:", err)
		return
	}
	h.recordAttempt(r, who.username, true)
	h.signedInNotes(w, r, who.id, meta)

	err = h.authn.TouchLastLogin(r.Context(), who.id)
	if err == nil {
		details := "User logged in (2FA: " + method + "); ip=" + meta.IP + "; ua=" + cutUTF16(meta.UserAgent, 160) + replacedNote(replaced)
		err = h.audit(r, who.id, "login", details)
	}
	if err == nil {
		err = h.auditEnded(r, who.id, est, meta, "2FA login")
	}
	if err != nil {
		h.sessionFailure(w, r, "TOTP post-auth bookkeeping error:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, h.signedInAnswer(r, who, replaced, body))
}

// pendingInTime reports whether the password step of the waiting sign-in
// was passed less than secondFactorWindow ago. A wait without that time
// is over.
func (h *handlers) pendingInTime(sess *session.Session) bool {
	var since int64
	if !sess.Get(pendingSince, &since) || since == 0 {
		return false
	}
	return h.now().UnixMilli()-since <= secondFactorWindow.Milliseconds()
}

// wrongCode notes a refused code of the waiting sign-in: in the session
// (countWrongCode) and as a failed attempt of the account at the address.
func (h *handlers) wrongCode(r *http.Request, sess *session.Session, who account) {
	countWrongCode(sess)
	h.recordAttempt(r, who.username, false)
}

// countWrongCode notes a refused code of the waiting sign-in. The
// maxWrongCodes-th ends the wait, so the next code needs the password
// again.
func countWrongCode(sess *session.Session) {
	var failures int
	sess.Get(pendingFailures, &failures)
	if failures++; failures >= maxWrongCodes {
		endPending(sess)
		return
	}
	sess.Set(pendingFailures, failures)
}

// endPending drops the waiting sign-in from the session.
func endPending(sess *session.Session) {
	for _, key := range []string{pendingUserID, pendingUser, pendingMeta, pendingSince, pendingFailures, partialToken} {
		sess.Delete(key)
	}
}
