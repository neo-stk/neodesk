package auth

import (
	"fmt"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/attestation"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// configuredAppName is the name the old console's configuration gave
// itself, the sign-in page's app_name when the branding has none.
const configuredAppName = "NeoDesk Console"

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
	languages, err := languageList(h.d.I18n.Bundle)
	if err != nil {
		h.d.WebUI.ServerError(w, r, err, http.StatusInternalServerError)
		return
	}
	desktop, _ := kit.Cookie(r, "neodesk_desktop_mode")
	user := kit.User(r)
	setupNeeded := false
	if h.authn != nil {
		setupNeeded, _ = h.authn.SetupNeeded(ctx)
	}
	answer := loginPageAnswer{
		Success:     true,
		CSRFToken:   kit.CSRFToken(r),
		AppName:     s.AppName(configuredAppName),
		AppVersion:  h.appVersion,
		DesktopMode: desktop == "true",
		SignedIn:    kit.UserID(r) != 0 && (user == nil || user.Role != "pro"),
		Branding:    s.SignInBranding(),
		Languages:   languages,
		Attestation: badge,
		RememberOff: h.d.Sessions.Policy().RememberMs == 0,
		SetupNeeded: setupNeeded,
	}
	w.Header().Set("Cache-Control", "no-store")
	kit.JSON(w, r, http.StatusOK, answer)
}

// languageList is every language as the sign-in page lists them: code,
// name, native name, flag and whether it is written right to left, sorted
// by the native name. It fails where sorting the list failed in
// JavaScript, on a name that is no text.
func languageList(bundle *i18n.Bundle) ([]*i18n.Object, error) {
	entries, err := bundle.AvailableList()
	if err != nil {
		return nil, fmt.Errorf("list the languages: %w", err)
	}
	out := make([]*i18n.Object, 0, len(entries))
	for _, entry := range entries {
		l := i18n.NewObject()
		for _, key := range []string{"code", "name", "native", "flag"} {
			// The bundle gives every language a code, and a name, native
			// name and flag that are not empty
			if v, ok := entry.Get(key); ok {
				l.Set(key, v)
			}
		}
		rtl, _ := entry.Get("rtl")
		l.Set("rtl", rtl == true)
		out = append(out, l)
	}
	return out, nil
}
