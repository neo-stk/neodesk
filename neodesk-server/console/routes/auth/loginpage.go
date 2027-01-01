package auth

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/attestation"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// loginPageAnswer is the answer of GET /api/auth/login-page, with the keys
// in the order the web app has always received them.
type loginPageAnswer struct {
	Success    bool   `json:"success"`
	CSRFToken  string `json:"csrf_token"`
	AppName    string `json:"app_name"`
	AppVersion string `json:"app_version"`
	// DesktopMode is set by the old desktop mode's cookie, which still
	// asks for the compact sign-in.
	DesktopMode bool `json:"desktop_mode"`
	// SignedIn says whether this browser has a console session: error
	// pages then keep the console shell.
	SignedIn    bool             `json:"signed_in"`
	Branding    *branding.Object `json:"branding"`
	Languages   []*i18n.Object   `json:"languages"`
	Attestation *branding.Object `json:"attestation"`
	// RememberOff hides "Remember me" when SESSION_REMEMBER_MAX_AGE=0
	// turned it off; left out while it is on.
	RememberOff bool `json:"remember_me_off,omitempty"`
	// SetupNeeded is true only on a fresh VM appliance where
	// NEODESK_SETUP_CODE_FILE is set and no user account exists yet.
	SetupNeeded bool `json:"setup_needed,omitempty"`
}

// loginPage answers GET /api/auth/login-page: what the sign-in page shows
// before anyone is signed in. The CSRF token for the sign-in requests,
// name, version and branding of the console, the languages and the
// capacity badge. No user data.
func (h *handlers) loginPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s := h.d.Branding
	badge := attestation.SignInBadge(ctx, attestation.StoreSettings(h.d.Store), s.GetBranding().Text("app_name"), func(key string) string { return kit.T(r, key, nil) })
	desktop, _ := kit.Cookie(r, "neodesk_desktop_mode")
	user := kit.User(r)
	setupNeeded, _ := h.authn.SetupNeeded(ctx)
	answer := loginPageAnswer{
		Success:     true,
		CSRFToken:   kit.CSRFToken(r),
		AppName:     s.AppName(branding.ConsoleName),
		AppVersion:  h.appVersion,
		DesktopMode: desktop == "true",
		SignedIn:    kit.UserID(r) != 0 && (user == nil || user.Role != "pro"),
		Branding:    s.SignInBranding(),
		Languages:   h.d.I18n.Bundle.Listed(),
		Attestation: badge,
		RememberOff: h.d.Sessions.Policy().RememberMs == 0,
		SetupNeeded: setupNeeded,
	}
	w.Header().Set("Cache-Control", "no-store")
	kit.JSON(w, r, http.StatusOK, answer)
}
