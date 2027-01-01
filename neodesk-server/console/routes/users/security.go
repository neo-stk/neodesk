package users

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/passkeys"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/lifecycle"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securitymail"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The sign-in security of other accounts (permission user.security): a
// temporary password, a new password required at the next sign-in, the
// end of a lockout, two-factor sign-in required of one account, reset or
// turned off, and recovery codes made unusable. Each is audited about the
// account, and the person gets a mail when their credentials changed
// (securitymail). An admin's own account is changed on Your account.

// denial is a refusal of a change of an account's sign-in security: the
// status and the text of the answer.
type denial struct {
	status int
	text   string
}

// deny answers a denial.
func deny(w http.ResponseWriter, r *http.Request, d *denial) {
	fail(w, r, d.status, d.text)
}

// err is the denial as the reply of a route.
func (d *denial) err() error { return say(d.status, d.text) }

// securityRefusal is securityDenial as the reply of a route, nil when
// the caller may make the change.
func (h *handlers) securityRefusal(r *http.Request, user *account, own bool) error {
	d, err := h.securityDenial(r, user, own)
	if err != nil || d == nil {
		return err
	}
	return d.err()
}

// securityTarget reads the account of the path for a change of its
// sign-in security: it must exist, be one the caller may change
// (mayChange) and, unless own is allowed, not be the caller's own.
func (h *handlers) securityTarget(w http.ResponseWriter, r *http.Request, own bool) (*account, bool) {
	userID, ok := pathID(r)
	if !ok {
		invalidID(w, r)
		return nil, false
	}
	user, err := accountByID(r.Context(), h.d.Store, userID)
	if err != nil {
		kit.ServerError(w, r, h.log, "Account security error:", err)
		return nil, false
	}
	if user == nil {
		failKey(w, r, http.StatusNotFound, "users.not_found")
		return nil, false
	}
	if d, err := h.securityDenial(r, user, own); err != nil {
		kit.ServerError(w, r, h.log, "Account security error:", err)
		return nil, false
	} else if d != nil {
		deny(w, r, d)
		return nil, false
	}
	return user, true
}

// securityDenial refuses a change of the account's sign-in security, nil
// when the caller may make it.
func (h *handlers) securityDenial(r *http.Request, user *account, own bool) (*denial, error) {
	if !own && isSessionAccount(r, user.ID.V) {
		return &denial{http.StatusBadRequest, kit.T(r, "users.security_own", nil)}, nil
	}
	ok, err := h.mayChange(r, user)
	if err != nil {
		return nil, err
	}
	if !ok {
		return &denial{http.StatusForbidden, "Cannot assign a role higher than your own"}, nil
	}
	return nil, nil
}

// externalPassword refuses a password feature for an account that signs
// in with a directory or single sign-on, naming it; nil for a local
// account.
func externalPassword(r *http.Request, user *account) *denial {
	if isLocalAccount(user) {
		return nil
	}
	return &denial{http.StatusBadRequest, kit.T(r, "users.external_password", kit.Vars("provider", providerName(r, user)))}
}

// providerName is how the console names the account's provider.
func providerName(r *http.Request, user *account) string {
	provider, _ := providerOf(user)
	switch provider {
	case "ldap":
		return kit.T(r, "users.provider_ldap", nil)
	case "oidc", "saml", "scim":
		return kit.T(r, "users.provider_oidc_name", nil)
	}
	return provider
}

// ---- Temporary password ----

// temporaryAlphabet is what a made-up temporary password is written with:
// no letters or digits that look alike.
const temporaryAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"

// newTemporaryPassword is four groups of four random characters joined
// by dashes, about 92 bits.
func newTemporaryPassword() (string, error) {
	var b strings.Builder
	max := big.NewInt(int64(len(temporaryAlphabet)))
	for i := 0; i < 16; i++ {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(temporaryAlphabet[n.Int64()])
	}
	return b.String(), nil
}

type temporaryAnswer struct {
	Success bool `json:"success"`
	Data    struct {
		Password string `json:"password"`
	} `json:"data"`
}

// temporaryPassword answers POST /api/users/{id}/temporary-password with
// the body {password?}: the account gets the password, or one made up
// when none is given, and must choose a new one at its next sign-in. The
// answer holds the password, to be shown this once. Every session and
// access token of the account ends, and a reset link sent before stops
// working. Not for the caller's own account, nor for a directory or
// single sign-on account.
func (h *handlers) temporaryPassword(w http.ResponseWriter, r *http.Request) {
	user, ok := h.securityTarget(w, r, false)
	if !ok {
		return
	}
	if d := externalPassword(r, user); d != nil {
		deny(w, r, d)
		return
	}
	ctx := r.Context()
	given := member(kit.Body(r), "password")
	password := ""
	switch {
	case given.IsUndefined() || given.IsNull() || given.IsString() && given.Str() == "":
		var err error
		if password, err = newTemporaryPassword(); err != nil {
			kit.ServerError(w, r, h.log, "Temporary password error:", err)
			return
		}
	case !given.IsString():
		failKey(w, r, http.StatusBadRequest, "users.password_required")
		return
	default:
		if refusal := passwordRefusal(r, given); refusal != nil {
			sent(w, r, refusal)
			return
		}
		password = given.Str()
	}
	hash, err := h.d.Authn.HashPassword(ctx, password)
	if err == nil {
		err = updatePasswordHash(ctx, h.d.Store, user.ID.V, hash)
	}
	if err == nil {
		h.d.Authn.FirstPasswordReset(user.username())
		err = h.d.Authn.SetMustChangePassword(ctx, user.ID.V, true)
	}
	if err == nil {
		err = h.endSessions(r, user.ID.V, false)
	}
	if err == nil {
		err = h.links.Revoke(ctx, user.ID.V)
	}
	if err == nil {
		err = h.d.LogAccountAction(r, user.ID.V, "temporary_password_set", "Set a temporary password for user: "+user.username())
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "Temporary password error:", err)
		return
	}
	h.notices.PasswordChanged(ctx, user.ID.V, securitymail.PasswordTemporary)
	out := temporaryAnswer{Success: true}
	out.Data.Password = password
	goapipath.WriteJSON(w, r, http.StatusOK, out)
}

// ---- New password at the next sign-in, for several accounts ----

// requirePasswordChange answers POST /api/users/require-password-change
// with the body {ids, required?, dry_run?}: each local account of the list
// must choose a new password at its next sign-in (required true, the
// default), or no longer (false). Its sessions go on until then. The
// answer says for each id what happened, in the order given (bulk.go):
// changed, unchanged, or refused with the reason (an unknown account, one
// the caller may not change, the caller's own, a directory or single
// sign-on account).
func (h *handlers) requirePasswordChange(w http.ResponseWriter, r *http.Request) {
	required, ok := bulkFlag(w, r, "required", true)
	if !ok {
		return
	}
	var policies map[int64]authn.AccountPolicy
	h.runBulk(w, r, bulkAction{
		what:       "Require password change",
		ownChecked: true,
		prepare: func(r *http.Request) error {
			var err error
			policies, err = h.d.Authn.AccountPolicies(r.Context())
			return err
		},
		check: func(r *http.Request, user *account, _ *bulkRun) (bool, error) {
			if err := h.securityRefusal(r, user, false); err != nil {
				return false, err
			}
			if d := externalPassword(r, user); d != nil {
				return false, d.err()
			}
			return policies[user.ID.V].MustChangePassword != required, nil
		},
		apply: func(r *http.Request, user *account, _ *bulkRun) error {
			if err := h.d.Authn.SetMustChangePassword(r.Context(), user.ID.V, required); err != nil {
				return err
			}
			action, details := "password_change_required", "Required a new password at the next sign-in of user: "
			if !required {
				action, details = "password_change_requirement_removed", "No longer requires a new password of user: "
			}
			return h.d.LogAccountAction(r, user.ID.V, action, details+user.username())
		},
	})
}

// ---- Unlock ----

// unlock answers POST /api/users/{id}/unlock: the account's lockouts
// after failed sign-ins end, at every address. The answer says in
// was_locked whether it was locked.
func (h *handlers) unlock(w http.ResponseWriter, r *http.Request) {
	user, ok := h.securityTarget(w, r, true)
	if !ok {
		return
	}
	ctx := r.Context()
	locks, err := h.d.Authn.AccountLocks(ctx)
	if err != nil {
		kit.ServerError(w, r, h.log, "Unlock error:", err)
		return
	}
	wasLocked := len(locks[user.username()]) > 0
	cleared, err := h.d.Authn.Unlock(ctx, user.username())
	if err == nil {
		details := "Unlocked user: " + user.username()
		if cleared > 0 {
			details += "; cleared " + jsbind.NumberString(float64(cleared)) + " failed sign-in(s)"
		}
		err = h.d.LogAccountAction(r, user.ID.V, "user_unlocked", details)
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "Unlock error:", err)
		return
	}
	goapipath.WriteJSON(w, r, http.StatusOK, struct {
		Success bool `json:"success"`
		Data    any  `json:"data"`
	}{true, map[string]bool{"was_locked": wasLocked}})
}

// ---- Two-factor sign-in ----

// setTwoFactorRequired answers PUT /api/users/{id}/two-factor-required
// with the body {required}: true makes the local account set up two-factor
// sign-in at its next sign-in when it has none, false leaves that to the
// server-wide switch. Its sessions go on.
func (h *handlers) setTwoFactorRequired(w http.ResponseWriter, r *http.Request) {
	user, ok := h.securityTarget(w, r, false)
	if !ok {
		return
	}
	var required bool
	switch member(kit.Body(r), "required").JSON() {
	case "true":
		required = true
	case "false":
	default:
		fail(w, r, http.StatusBadRequest, "Invalid value for required")
		return
	}
	if err := externalTwoFactor(r, user); err != nil {
		sent(w, r, err)
		return
	}
	if err := h.applyTwoFactorRequired(r, user, required); err != nil {
		kit.ServerError(w, r, h.log, "Two-factor requirement error:", err)
		return
	}
	goapipath.WriteJSON(w, r, http.StatusOK, done{Success: true})
}

// externalTwoFactor refuses a two-factor rule for an account that signs
// in with a directory or single sign-on, naming it; nil for a local one.
func externalTwoFactor(r *http.Request, user *account) error {
	if isLocalAccount(user) {
		return nil
	}
	return say(http.StatusBadRequest, kit.T(r, "users.external_two_factor", kit.Vars("provider", providerName(r, user))))
}

// applyTwoFactorRequired sets the account's own two-factor rule and notes
// it in the audit log about the account.
func (h *handlers) applyTwoFactorRequired(r *http.Request, user *account, required bool) error {
	if err := h.d.Authn.SetTwoFactorRequiredFor(r.Context(), user.ID.V, required); err != nil {
		return err
	}
	action, details := "two_factor_required", "Requires two-factor sign-in of user: "
	if !required {
		action, details = "two_factor_requirement_removed", "No longer requires two-factor sign-in of user: "
	}
	return h.d.LogAccountAction(r, user.ID.V, action, details+user.username())
}

// resetTwoFactor answers POST /api/users/{id}/two-factor/reset: the
// account's secret and recovery codes go, its sessions end and its access
// tokens are revoked. Where two-factor sign-in is required of the account
// (server-wide or for it), it sets it up again at its next sign-in
// (set_up_again in the answer); else it signs in with its password alone
// until it turns it on again, which is turning it off.
func (h *handlers) resetTwoFactor(w http.ResponseWriter, r *http.Request) {
	user, ok := h.securityTarget(w, r, false)
	if !ok {
		return
	}
	has, err := h.d.Authn.HasTwoFactor(r.Context(), user.ID.V)
	if err != nil {
		kit.ServerError(w, r, h.log, "Two-factor reset error:", err)
		return
	}
	if !has {
		failKey(w, r, http.StatusBadRequest, "users.two_factor_none")
		return
	}
	again, err := h.d.Authn.TwoFactorDue(r.Context(), user.ID.V, isLocalAccount(user))
	if err == nil {
		err = h.clearTwoFactor(r, user, again)
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "Two-factor reset error:", err)
		return
	}
	goapipath.WriteJSON(w, r, http.StatusOK, struct {
		Success bool `json:"success"`
		Data    any  `json:"data"`
	}{true, map[string]bool{"set_up_again": again}})
}

// clearTwoFactor deletes the account's secret, recovery codes and
// passkeys, ends its sessions and access tokens, audits it about the
// account and mails the person: a reset when the account must set it up
// again, else turning it off.
func (h *handlers) clearTwoFactor(r *http.Request, user *account, again bool) error {
	if err := h.d.Authn.DisableTOTP(r.Context(), user.ID.V); err != nil {
		return err
	}
	removed, err := passkeys.RemoveAll(r.Context(), h.d.Store, user.ID.V)
	if err != nil {
		return err
	}
	if removed > 0 {
		details := fmt.Sprintf("Removed %d passkeys of user: %s", removed, user.username())
		if removed == 1 {
			details = "Removed 1 passkey of user: " + user.username()
		}
		if err := h.d.LogAccountAction(r, user.ID.V, "passkey_removed_by_admin", details); err != nil {
			return err
		}
	}
	if err := h.endSessions(r, user.ID.V, false); err != nil {
		return err
	}
	action, details, change := "totp_disabled_by_admin", "Turned off two-factor sign-in for user: ", securitymail.TwoFactorOffByAdmin
	if again {
		action, details, change = "two_factor_reset", "Reset two-factor sign-in for user: ", securitymail.TwoFactorReset
	}
	if err := h.d.LogAccountAction(r, user.ID.V, action, details+user.username()); err != nil {
		return err
	}
	h.notices.TwoFactorChanged(r.Context(), user.ID.V, change)
	return nil
}

// invalidateRecoveryCodes answers POST
// /api/users/{id}/recovery-codes/invalidate: the account's recovery codes
// stop working, its sessions end and its access tokens are revoked. The
// person makes new codes on Your account with their authenticator; nobody
// else ever sees them.
func (h *handlers) invalidateRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	user, ok := h.securityTarget(w, r, false)
	if !ok {
		return
	}
	// Recovery codes come with an authenticator app or a passkey
	has, err := h.d.Authn.HasTwoFactor(r.Context(), user.ID.V)
	if err != nil {
		kit.ServerError(w, r, h.log, "Recovery codes error:", err)
		return
	}
	if !has {
		failKey(w, r, http.StatusBadRequest, "users.two_factor_none")
		return
	}
	err = h.d.Authn.InvalidateRecoveryCodes(r.Context(), user.ID.V)
	if err == nil {
		err = h.endSessions(r, user.ID.V, false)
	}
	if err == nil {
		err = h.d.LogAccountAction(r, user.ID.V, "recovery_codes_invalidated", "Made the recovery codes of user "+user.username()+" stop working")
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "Recovery codes error:", err)
		return
	}
	h.notices.TwoFactorChanged(r.Context(), user.ID.V, securitymail.RecoveryCodesInvalidate)
	goapipath.WriteJSON(w, r, http.StatusOK, done{Success: true})
}

// clearSignOnLink answers DELETE /api/users/{id}/signon-link: a single
// sign-on account no longer belongs to its person at the provider
// (db.SignOnLink), for one the provider made anew. The next single sign-on
// its name or address fits gets the account, so its sessions end and its
// access tokens are revoked, also when the link is gone already: a request
// before may have stopped halfway. An account that never signs in with
// single sign-on stays as it is.
func (h *handlers) clearSignOnLink(w http.ResponseWriter, r *http.Request) {
	user, ok := h.securityTarget(w, r, false)
	if !ok {
		return
	}
	cleared, err := lifecycle.ClearSignOnLink(r.Context(), h.d.Store, user.ID.V)
	if signsOn := slices.Contains([]string{db.AuthProviderOIDC, db.AuthProviderSCIM, db.AuthProviderSAML}, user.AuthProvider.Value().Str()); err == nil && (cleared || signsOn) {
		if err = h.endSessions(r, user.ID.V, false); err == nil {
			err = h.d.LogAccountAction(r, user.ID.V, lifecycle.LinkCleared, "Cleared the single sign-on link of user: "+user.username())
		}
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "Single sign-on link error:", err)
		return
	}
	goapipath.WriteJSON(w, r, http.StatusOK, done{Success: true})
}

// ---- What the list says about sign-in security ----

// lockInfo is a lockout of an account at one address.
type lockInfo struct {
	IP       string `json:"ip"`
	Until    string `json:"until"`
	Failures int    `json:"failures"`
}

// signInState is what the users list says about an account's sign-in.
type signInState struct {
	// Locked says failed sign-ins locked the account (at one address or
	// more) until LockedUntil; Locks has each.
	Locked      bool       `json:"locked"`
	LockedUntil *string    `json:"locked_until"`
	Locks       []lockInfo `json:"locks"`
	// MustChangePassword: the next sign-in asks for a new password.
	MustChangePassword bool `json:"must_change_password"`
	// TwoFactorRequired is the account's own rule; TwoFactorState is
	// "on" (an authenticator app or a passkey), "off" or "required"
	// (required, by the account's rule or the server's switch, and not
	// set up yet).
	TwoFactorRequired bool   `json:"two_factor_required"`
	TwoFactorState    string `json:"two_factor_state"`
	// TwoFactorDue says a policy requires two-factor sign-in of the
	// account (its rule, or the switch for a local account): a reset makes
	// it set it up again rather than turning it off.
	TwoFactorDue bool `json:"two_factor_due"`
	// PasswordResetUntil is until when a reset link sent by mail works.
	PasswordResetUntil *string `json:"password_reset_until"`
}

// signInFacts is what signInStateOf needs, read once for the list.
type signInFacts struct {
	locks    map[string][]authn.Lock
	policies map[int64]authn.AccountPolicy
	resets   map[int64]time.Time
	// passkeys counts the passkeys of each account that has one
	passkeys map[int64]int
	// everyone says the server-wide switch requires two-factor sign-in
	// of local accounts
	everyone bool
}

func (h *handlers) readSignInFacts(r *http.Request) (signInFacts, error) {
	ctx := r.Context()
	var f signInFacts
	var err error
	if f.locks, err = h.d.Authn.AccountLocks(ctx); err != nil {
		return f, err
	}
	if f.policies, err = h.d.Authn.AccountPolicies(ctx); err != nil {
		return f, err
	}
	if f.resets, err = h.links.Resets(ctx); err != nil {
		return f, err
	}
	if f.passkeys, err = passkeys.New(h.d.Store, nil).Counts(ctx); err != nil {
		return f, err
	}
	f.everyone, err = h.d.Authn.TwoFactorRequired(ctx)
	return f, err
}

func (f signInFacts) of(a *account) signInState {
	out := signInState{Locks: []lockInfo{}, TwoFactorState: "off"}
	for _, l := range f.locks[a.username()] {
		out.Locks = append(out.Locks, lockInfo{IP: l.IP, Until: httpx.ISOTime(l.Until), Failures: l.Failures})
	}
	if len(out.Locks) > 0 {
		out.Locked = true
		out.LockedUntil = &out.Locks[0].Until
	}
	policy := f.policies[a.ID.V]
	local := isLocalAccount(a)
	out.MustChangePassword = local && policy.MustChangePassword
	out.TwoFactorRequired = local && policy.TwoFactorRequired
	out.TwoFactorDue = local && (policy.TwoFactorRequired || f.everyone)
	switch {
	case totpOn(a.TOTPEnabled) || f.passkeys[a.ID.V] > 0:
		// a passkey is a second factor too: the account's menu offers
		// Reset and Turn off for it (#669)
		out.TwoFactorState = "on"
	case local && (policy.TwoFactorRequired || f.everyone):
		out.TwoFactorState = "required"
	}
	if until, ok := f.resets[a.ID.V]; ok {
		text := until.Format(time.RFC3339)
		out.PasswordResetUntil = &text
	}
	return out
}

type userPasskeysAnswer struct {
	Success bool               `json:"success"`
	Data    []passkeys.Passkey `json:"data"`
}

// userPasskeys answers GET /api/users/{id}/passkeys: the passkeys and
// security keys of an account, by name, with when they were added and
// last used. Nothing secret is in them. "Reset two-factor sign-in"
// removes them.
func (h *handlers) userPasskeys(w http.ResponseWriter, r *http.Request) {
	userID, ok := pathID(r)
	if !ok {
		invalidID(w, r)
		return
	}
	user, err := accountByID(r.Context(), h.d.Store, userID)
	if err != nil {
		kit.ServerError(w, r, h.log, "Account passkeys error:", err)
		return
	}
	if user == nil {
		failKey(w, r, http.StatusNotFound, "users.not_found")
		return
	}
	list, err := passkeys.New(h.d.Store, nil).List(r.Context(), user.ID.V)
	if err != nil {
		kit.ServerError(w, r, h.log, "Account passkeys error:", err)
		return
	}
	goapipath.WriteJSON(w, r, http.StatusOK, userPasskeysAnswer{Success: true, Data: list})
}
