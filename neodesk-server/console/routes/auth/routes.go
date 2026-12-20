package auth

import (
	"context"
	"net/http"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/lifecycle"
	"github.com/neodeskapp/neodesk/neodesk-server/console/passwordlinks"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securitymail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
)

// housekeepingInterval is how often expired access tokens and old sign-in
// attempts are deleted.
const housekeepingInterval = time.Hour

type handlers struct {
	d        *kit.Deps
	log      *kit.Logger
	authn    *authn.Service
	sessions *session.Manager
	// guestCookie is the cookie of a guest link. A sign-in clears it.
	guestCookie string
	now         func() time.Time
	// appVersion is the product version, read once at start.
	appVersion string
	// links are the links that set a password (invites, resets by mail).
	links *passwordlinks.Store
	// notices mail the person about changes to how their account signs in.
	notices *securitymail.Notices
	// resetBudget counts the reset requests of each address.
	resetBudget *addressBudget
	// life holds address changes that wait for their confirmation and
	// the accounts' end dates.
	life *lifecycle.Store
	// syncPicture brings the account's profile picture in line with the
	// "picture" of a single sign-on. It returns at once and works in the
	// background. nil skips it.
	syncPicture func(userID int64, exchange *goapi.Object)
}

func newHandlers(d *kit.Deps) *handlers {
	h := &handlers{
		d:           d,
		log:         d.Log.Child("AUTH"),
		authn:       d.Authn,
		sessions:    d.Sessions,
		guestCookie: "nd.guest",
		now:         time.Now,
		appVersion:  d.Config.Version,
		links:       passwordlinks.New(d.Store, nil),
		notices:     securitymail.New(d),
		resetBudget: &addressBudget{},
		life:        lifecycle.New(d.Store, nil),
	}
	if d.Config.HTTPS {
		h.guestCookie = "neodesk.guest"
	}
	if d.Avatars != nil {
		h.syncPicture = func(userID int64, exchange *goapi.Object) { d.Avatars.StartOIDCSync(userID, exchange) }
	}
	return h
}

// Register adds the group's routes, and the hourly clean-up of what
// sign-in leaves behind.
func Register(d *kit.Deps) {
	h := newHandlers(d)
	r := d.Router
	// Every step of a sign-in checks the console network restriction
	// first (allowedNetwork, network.go); the OIDC callback checks it for
	// the console's own sign-ins only, as NeoDesk Desktop's come back
	// there too
	r.Post("/api/auth/login", h.login, d.Limits.Login.Middleware, h.allowedNetwork("password", answerJSON))
	r.Post("/api/auth/logout", h.logout)
	r.Get("/api/auth/verify", h.verify, d.RequireAuth)
	r.Get("/api/auth/sessions", h.sessionList, d.RequireAuth)
	// Signed-in devices: the account's own sessions (A239)
	r.Get("/api/users/me/sessions", h.ownDevices, d.RequireAuth)
	r.Delete("/api/users/me/sessions/{id}", h.endOwnDevice, d.RequireAuth)
	r.Post("/api/users/me/sessions/end-others", h.endOtherDevices, d.RequireAuth)
	r.Post("/api/auth/password", h.changePassword, d.RequireAuth, d.Limits.PasswordChange.Middleware)
	r.Get("/logout", h.logoutPage)
	r.Post("/logout", h.logoutForm)
	r.Get("/api/auth/oidc/status", h.oidcStatus)
	r.Get("/api/auth/oidc/authorize", h.oidcAuthorize, h.allowedNetwork("oidc", answerPage))
	r.Get("/api/auth/oidc/callback", h.oidcCallback)
	r.Get("/api/oidc/callback", h.oidcCallback)
	r.Get("/api/auth/oidc/session", h.oidcSession, h.allowedNetwork("oidc", answerPage))
	r.Post("/api/auth/totp/verify", h.totpVerify, d.Limits.TOTPVerify.Middleware, h.allowedNetwork("second factor", answerJSON))
	r.Post("/api/auth/totp/setup", h.totpSetup, d.RequireAuth)
	r.Post("/api/auth/totp/enable", h.totpEnable, d.RequireAuth)
	r.Post("/api/auth/totp/disable", h.totpDisable, d.RequireAuth)
	r.Get("/api/auth/totp/status", h.totpStatus, d.RequireAuth)
	r.Post("/api/auth/totp/recovery-codes", h.totpRecoveryCodes, d.RequireAuth, d.Limits.TOTPVerify.Middleware)
	r.Post("/api/auth/totp/required/setup", h.requiredSetup, d.Limits.TOTPVerify.Middleware, h.allowedNetwork("second factor set-up", answerJSON))
	r.Post("/api/auth/totp/required/enable", h.requiredEnable, d.Limits.TOTPVerify.Middleware, h.allowedNetwork("second factor set-up", answerJSON))
	r.Post("/api/auth/password/required", h.requiredPassword, d.Limits.TOTPVerify.Middleware, h.allowedNetwork("password change", answerJSON))
	r.Get("/api/auth/login-page", h.loginPage)
	r.Get("/api/setup/status", h.setupStatus)
	r.Post("/api/setup", h.completeSetup, d.Limits.Login.Middleware)
	r.Post("/api/auth/password-link/lookup", h.passwordLinkLookup, passwordLinkLimit(d)...)
	r.Post("/api/auth/password-link/redeem", h.passwordLinkRedeem, passwordLinkLimit(d)...)
	r.Post("/api/auth/email-change/lookup", h.emailChangeLookup, passwordLinkLimit(d)...)
	r.Post("/api/auth/email-change/confirm", h.emailChangeConfirm, passwordLinkLimit(d)...)
	r.Get("/api/auth/password-reset/available", h.passwordResetAvailable)
	r.Post("/api/auth/password-reset/request", h.passwordResetRequest, passwordLinkLimit(d)...)
	// Passkeys and security keys (passkey.go)
	r.Get("/api/auth/passkeys", h.passkeyListRoute, d.RequireAuth)
	r.Post("/api/auth/passkeys/register/options", h.passkeyRegisterOptions, d.Limits.TOTPVerify.Middleware, h.allowedNetwork("passkey", answerJSON))
	r.Post("/api/auth/passkeys/register", h.passkeyRegister, d.Limits.TOTPVerify.Middleware, h.allowedNetwork("passkey", answerJSON))
	r.Patch("/api/auth/passkeys/{id}", h.passkeyRename, d.RequireAuth)
	r.Delete("/api/auth/passkeys/{id}", h.passkeyRemove, d.RequireAuth)
	r.Post("/api/auth/passkeys/signin/options", h.passkeySignInOptions, d.Limits.Login.Middleware, h.allowedNetwork("passkey", answerJSON))
	r.Post("/api/auth/passkeys/signin", h.passkeySignIn, d.Limits.Login.Middleware, h.allowedNetwork("passkey", answerJSON))
	r.Post("/api/auth/passkeys/confirm/options", h.passkeyConfirmOptions, d.RequireAuth, d.Limits.TOTPVerify.Middleware)
	r.Post("/api/auth/passkeys/confirm", h.passkeyConfirm, d.RequireAuth, d.Limits.TOTPVerify.Middleware)
	// SAML 2.0 (saml.go)
	r.Get("/api/auth/saml/status", h.samlStatus)
	r.Get("/api/auth/saml/login", h.samlLogin, d.Limits.Login.Middleware, h.allowedNetwork("saml", answerPage))
	r.Get("/api/auth/saml/test", h.samlTest, d.RequireAuth, d.RequirePermission("server.config"))
	r.Post("/api/auth/saml/acs", h.samlACS, d.Limits.Login.Middleware, h.allowedNetwork("saml", answerPage))
	r.Get("/api/auth/saml/metadata", h.samlMetadata)

	// The Node console runs the same clean-up while it is still there. Both
	// delete by a rule on time, so a second run finds nothing left to do.
	d.Jobs.Add("sign-in housekeeping", func(ctx context.Context) { h.housekeeping(ctx, housekeepingInterval) })
}

// passwordLinkLimit is the rate limit of the password link routes.
func passwordLinkLimit(d *kit.Deps) []kit.Middleware {
	if d.Limits == nil || d.Limits.PasswordLink == nil {
		return nil
	}
	return []kit.Middleware{d.Limits.PasswordLink.Middleware}
}

// housekeeping deletes access tokens that are expired or revoked and
// sign-in attempts older than a day, once every interval until ctx ends,
// on the instance that holds the lease.
func (h *handlers) housekeeping(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !h.d.Held(kit.LeaseSignInHousekeeping) {
				continue
			}
			h.authn.CleanupHousekeeping(ctx)
		}
	}
}

// serverError answers 500 with the request language's text for a server
// error, which is what most failures of these routes answer.
func (h *handlers) serverError(w http.ResponseWriter, r *http.Request, what string, err error) {
	h.log.Error(what, err)
	kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "errors.server_error", nil))
}

// audit writes an audit entry for an account (0 for none) with the
// client's address.
func (h *handlers) audit(r *http.Request, userID int64, action, details string) error {
	return h.d.Audit.Write(r.Context(), userID, action, details, kit.ClientIP(r))
}
