package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/saml"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session/cookie"
)

// SAML 2.0 sign-in (console/saml). The browser goes to the identity
// provider with a signed request and comes back with a POST to the ACS
// address. That POST comes from the identity provider's site, so the
// session cookie (SameSite=Lax) is not sent with it: the request the
// console started is kept in the cluster's key-value store under a
// one-time nonce, and the nonce in a cookie of its own with
// SameSite=None, which browsers send only over HTTPS. SAML needs the
// console at an HTTPS address.

const (
	samlCookie     = "nd.saml"
	samlRequestKey = "saml-request:"
)

// The sign-in page's ?error= codes of SAML.
const (
	samlFailed    = "/login?error=saml_failed"
	samlCollision = "/login?error=username_collision"
	samlDisabled  = "/login?error=account_disabled"
	samlLinked    = "/login?error=sso_linked"
	samlNoAccount = "/login?error=saml_no_account"
)

// setAddress is the console's address an admin set (Console address in
// Single sign-on, PANEL_PUBLIC_URL, PUBLIC_URL, PANEL_PUBLIC_HOST), "" when
// none is.
func (h *handlers) setAddress(ctx context.Context) string {
	if v, _ := h.authn.ServerConfig(ctx, "oidc.panel_url"); strings.TrimSpace(v) != "" {
		return strings.TrimRight(strings.TrimSpace(v), "/")
	}
	if h.d.Mail != nil {
		return strings.TrimRight(h.d.Mail.GetPanelBaseURL(), "/")
	}
	return ""
}

// samlBase is the console's address for SAML: setAddress, else the address
// of the request.
func (h *handlers) samlBase(r *http.Request) string {
	if base := h.setAddress(r.Context()); base != "" {
		return base
	}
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
	return scheme + "://" + strings.TrimSpace(host)
}

func (h *handlers) samlService() *saml.Service { return saml.New(h.d.Store, h.d.KV, h.now) }

func nonceKey(nonce string) string {
	sum := sha256.Sum256([]byte(nonce))
	return samlRequestKey + hex.EncodeToString(sum[:])
}

// keptRequest is what the console keeps of a started sign-in.
type keptRequest struct {
	saml.Request
	// UserID is the administrator who started a test.
	UserID int64 `json:"user_id,omitempty"`
}

// beginSAML keeps the request and its nonce, and sends the browser to the
// identity provider.
func (h *handlers) beginSAML(w http.ResponseWriter, r *http.Request, purpose, returnTo string, userID int64) (string, error) {
	to, req, err := h.samlService().Begin(r.Context(), h.samlBase(r), purpose, returnTo)
	if err != nil {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	nonce := base64.RawURLEncoding.EncodeToString(raw)
	kept, _ := json.Marshal(keptRequest{Request: req, UserID: userID})
	if err := h.d.KV.Set(r.Context(), nonceKey(nonce), string(kept), saml.RequestLifetime); err != nil {
		return "", err
	}
	cookie.Set(w, samlCookie, nonce, cookie.Attributes{MaxAge: saml.RequestLifetime, Path: "/api/auth/saml", HTTPOnly: true, Secure: true, SameSite: "none"})
	return to.String(), nil
}

type samlStatusAnswer struct {
	Success     bool   `json:"success"`
	Enabled     bool   `json:"enabled"`
	DisplayName string `json:"display_name"`
	// ButtonIcon is the button's icon as a data URL, when one is set.
	ButtonIcon string `json:"button_icon,omitempty"`
	// PasswordSignIn: the password form works (A286).
	PasswordSignIn bool `json:"password_signin"`
}

// samlStatus answers GET /api/auth/saml/status: whether the sign-in page
// offers SAML, the button's name and icon, and whether the password form
// works.
func (h *handlers) samlStatus(w http.ResponseWriter, r *http.Request) {
	c, err := h.samlService().Load(r.Context())
	if err != nil {
		kit.ServerError(w, r, h.log, "SAML status error:", err)
		return
	}
	off, err := h.authn.PasswordSignInOff(r.Context())
	if err != nil {
		kit.ServerError(w, r, h.log, "SAML status error:", err)
		return
	}
	// A stored icon is checked again: only an image leaves here
	icon, _ := auth.NormalizeButtonIcon(c.ButtonIcon)
	kit.JSON(w, r, http.StatusOK, samlStatusAnswer{Success: true, Enabled: c.Enabled && c.MetadataXML != "", DisplayName: c.DisplayName, ButtonIcon: icon, PasswordSignIn: !off})
}

// samlLogin answers GET /api/auth/saml/login?return=: off to the
// identity provider, or back to the sign-in page when SAML is off.
func (h *handlers) samlLogin(w http.ResponseWriter, r *http.Request) {
	back, _ := httpx.SafeReturnPath(r.URL.Query().Get("return"))
	to, err := h.beginSAML(w, r, "signin", back, 0)
	if errors.Is(err, saml.ErrNotSetUp) {
		kit.Redirect(w, r, "/login?error=saml_off")
		return
	}
	if err != nil {
		h.log.Error("SAML start error:", err)
		kit.Redirect(w, r, samlFailed)
		return
	}
	kit.Redirect(w, r, to)
}

// samlTest answers GET /api/auth/saml/test: an administrator's test
// sign-in, also while SAML is off. The result goes to the settings page
// (GET /api/settings/saml/test); nobody is signed in by it.
func (h *handlers) samlTest(w http.ResponseWriter, r *http.Request) {
	to, err := h.beginSAML(w, r, "test", "", kit.UserID(r))
	if err != nil {
		h.keepTest(r.Context(), kit.UserID(r), nil, err)
		kit.Redirect(w, r, "/settings?tab=sso#saml-test")
		return
	}
	kit.Redirect(w, r, to)
}

// samlMetadata answers GET /api/auth/saml/metadata: the console's
// service provider metadata, for the identity provider.
func (h *handlers) samlMetadata(w http.ResponseWriter, r *http.Request) {
	meta, err := h.samlService().Metadata(r.Context(), h.samlBase(r))
	if err != nil {
		kit.ServerError(w, r, h.log, "SAML metadata error:", err)
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	w.Header().Set("Content-Disposition", `inline; filename="neodesk-saml-metadata.xml"`)
	_, _ = w.Write(meta)
}

// takeRequest returns the started request the nonce cookie names, once.
func (h *handlers) takeRequest(w http.ResponseWriter, r *http.Request) keptRequest {
	nonce, _ := cookie.Get(r, samlCookie)
	cookie.Clear(w, samlCookie, cookie.Attributes{Path: "/api/auth/saml", HTTPOnly: true, Secure: true, SameSite: "none"})
	var kept keptRequest
	if nonce == "" {
		return kept
	}
	if raw, ok, err := h.d.KV.Take(r.Context(), nonceKey(nonce)); err == nil && ok {
		_ = json.Unmarshal([]byte(raw), &kept)
	}
	return kept
}

// samlACS answers POST /api/auth/saml/acs with the identity provider's
// SAMLResponse: the checked person signs in (or, for an administrator's
// test, the result is kept for the settings page). Every refusal goes to
// the sign-in page with a code; the detail is in the log.
func (h *handlers) samlACS(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	kept := h.takeRequest(w, r)
	response, _ := kit.Body(r).Get("SAMLResponse").Str()
	id, err := h.samlService().Finish(ctx, h.samlBase(r), url.Values{"SAMLResponse": {response}}, kept.Request)
	meta := h.sessions.ClientMeta(r, "")
	client := "; ip=" + meta.IP + "; ua=" + cutUTF16(meta.UserAgent, 160)
	if kept.Purpose == "test" {
		h.keepTest(ctx, kept.UserID, id, err)
		if err == nil {
			_ = h.audit(r, kept.UserID, "saml_test", "SAML test sign-in worked for "+id.Username)
		}
		kit.Redirect(w, r, "/settings?tab=sso#saml-test")
		return
	}
	if err != nil {
		h.log.Warn("[SAML] Sign-in refused:", err.Error())
		_ = h.audit(r, 0, "login_failed", "SAML response refused"+client)
		kit.Redirect(w, r, samlFailed)
		return
	}
	c, err := h.samlService().Load(ctx)
	if err != nil {
		h.log.Error("SAML settings error:", err)
		kit.Redirect(w, r, samlFailed)
		return
	}
	user, err := h.authn.SAMLUser(ctx, id.Username, id.Role, id.RoleFromMap, c.AllowSignup, id.Link(h.setAddress(ctx)))
	switch {
	case errors.Is(err, authn.ErrUsernameCollision):
		h.auditRefused(r, "SAML username collision: "+auditlog.RedactUsername(id.Username)+client)
		kit.Redirect(w, r, samlCollision)
		return
	case errors.Is(err, authn.ErrLinkedToAnother):
		h.auditRefused(r, "Account linked to another id at the provider (SAML): "+auditlog.RedactUsername(id.Username)+client)
		kit.Redirect(w, r, samlLinked)
		return
	case errors.Is(err, authn.ErrAccountDisabled):
		h.auditRefused(r, "Account disabled (SAML): "+auditlog.RedactUsername(id.Username)+client)
		kit.Redirect(w, r, samlDisabled)
		return
	case errors.Is(err, authn.ErrNoAccount):
		_ = h.audit(r, 0, "login_failed", "SAML: no account for "+id.Username+client)
		kit.Redirect(w, r, samlNoAccount)
		return
	case err != nil || user == nil:
		h.log.Error("SAML account error:", err)
		kit.Redirect(w, r, samlFailed)
		return
	}
	if user.Role.String == "pro" {
		h.auditRefused(r, "Account for the desktop app only (SAML): "+auditlog.RedactUsername(user.Username)+client)
		kit.Redirect(w, r, samlFailed)
		return
	}
	if err := h.authn.SetProfileFromProvider(ctx, user.ID.V, id.Email, id.DisplayName); err != nil {
		h.log.Warn("[SAML] Profile not updated:", err.Error())
	}
	who := newAccount(user.ID, user.Username, user.Role, user.PreferredLanguage)
	sess := kit.Session(r)
	if err := sess.Regenerate(); err != nil {
		h.log.Error("SAML session error:", err)
		kit.Redirect(w, r, samlFailed)
		return
	}
	est, err := h.establish(r, who, meta)
	if err != nil {
		h.log.Error("SAML session establish error:", err)
		kit.Redirect(w, r, samlFailed)
		return
	}
	sess.Set("authMethod", "saml")
	h.signedInNotes(w, r, who.id, meta)
	err = h.authn.TouchLastLogin(ctx, who.id)
	if err == nil {
		err = h.audit(r, who.id, "login", "User logged in via SAML"+client+replacedNote(len(est.Ended)))
	}
	if err == nil {
		err = h.auditEnded(r, who.id, est, meta, "SAML login")
	}
	if err != nil {
		h.log.Error("SAML post-auth bookkeeping error:", err)
	}
	back := "/"
	if kept.Return != "" {
		back = kept.Return
	}
	kit.Redirect(w, r, back)
}

// keepTest keeps the result of an administrator's test.
func (h *handlers) keepTest(ctx context.Context, userID int64, id *saml.Identity, err error) {
	if kerr := h.samlService().KeepTest(ctx, userID, id, err); kerr != nil {
		h.log.Warn("[SAML] Test result not kept:", kerr.Error())
	}
}
