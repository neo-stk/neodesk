// OIDC/OAuth2 configuration and callback API handlers for the NeoDesk server.
// Endpoints for managing OIDC provider settings and handling the authorization code flow.
package api

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
)

// loadOIDCConfig reads the OIDC settings from the server_config table, with
// the defaults for what is empty or was never saved.
func (s *Server) loadOIDCConfig() (*auth.OIDCConfig, error) {
	stored, err := s.readSettings("oidc.")
	if err != nil {
		return nil, err
	}
	cfg := &auth.OIDCConfig{
		Scopes:        "openid profile email",
		ClaimUsername: "preferred_username",
		ClaimEmail:    "email",
		ClaimName:     "name",
		ClaimGroups:   "groups",
		DefaultRole:   "viewer",
		AllowSignup:   true,
		AutoDiscovery: true,
		UsePKCE:       true,
	}
	stored.flag("oidc.enabled", &cfg.Enabled)
	stored.flag("oidc.prefer_sso", &cfg.PreferSSO)
	stored.text("oidc.display_name", &cfg.DisplayName)
	stored.text("oidc.button_icon", &cfg.ButtonIcon)
	stored.text("oidc.issuer_url", &cfg.IssuerURL)
	stored.text("oidc.client_id", &cfg.ClientID)
	stored.text("oidc.client_secret", &cfg.ClientSecret)
	stored.text("oidc.redirect_url", &cfg.RedirectURL)
	stored.text("oidc.panel_url", &cfg.PanelURL)
	stored.text("oidc.scopes", &cfg.Scopes)
	stored.flag("oidc.use_pkce", &cfg.UsePKCE)
	stored.flag("oidc.auto_discovery", &cfg.AutoDiscovery)
	stored.text("oidc.authorization_url", &cfg.AuthorizationURL)
	stored.text("oidc.token_url", &cfg.TokenURL)
	stored.text("oidc.userinfo_url", &cfg.UserinfoURL)
	stored.text("oidc.claim_username", &cfg.ClaimUsername)
	stored.text("oidc.claim_email", &cfg.ClaimEmail)
	stored.text("oidc.claim_name", &cfg.ClaimName)
	stored.text("oidc.claim_groups", &cfg.ClaimGroups)
	stored.text("oidc.default_role", &cfg.DefaultRole)
	stored.text("oidc.group_role_map", &cfg.GroupRoleMap)
	stored.flag("oidc.allow_signup", &cfg.AllowSignup)
	stored.text("oidc.allowed_private_cidrs", &cfg.AllowedPrivateCIDRs)
	return cfg, nil
}

// oidcSettings are the entries of the server_config table that hold cfg.
func oidcSettings(cfg *auth.OIDCConfig) storedSettings {
	return storedSettings{
		"oidc.enabled":               strconv.FormatBool(cfg.Enabled),
		"oidc.prefer_sso":            strconv.FormatBool(cfg.PreferSSO),
		"oidc.display_name":          cfg.DisplayName,
		"oidc.button_icon":           cfg.ButtonIcon,
		"oidc.issuer_url":            cfg.IssuerURL,
		"oidc.client_id":             cfg.ClientID,
		"oidc.client_secret":         cfg.ClientSecret,
		"oidc.redirect_url":          cfg.RedirectURL,
		"oidc.panel_url":             cfg.PanelURL,
		"oidc.scopes":                cfg.Scopes,
		"oidc.use_pkce":              strconv.FormatBool(cfg.UsePKCE),
		"oidc.auto_discovery":        strconv.FormatBool(cfg.AutoDiscovery),
		"oidc.authorization_url":     cfg.AuthorizationURL,
		"oidc.token_url":             cfg.TokenURL,
		"oidc.userinfo_url":          cfg.UserinfoURL,
		"oidc.claim_username":        cfg.ClaimUsername,
		"oidc.claim_email":           cfg.ClaimEmail,
		"oidc.claim_name":            cfg.ClaimName,
		"oidc.claim_groups":          cfg.ClaimGroups,
		"oidc.default_role":          cfg.DefaultRole,
		"oidc.group_role_map":        cfg.GroupRoleMap,
		"oidc.allow_signup":          strconv.FormatBool(cfg.AllowSignup),
		"oidc.allowed_private_cidrs": cfg.AllowedPrivateCIDRs,
	}
}

// resolvePanelBaseURL returns the Node.js console origin for OIDC session redirects.
// Priority: oidc.panel_url (DB) → PANEL_PUBLIC_URL → PUBLIC_URL env vars.
func resolvePanelBaseURL(cfg *auth.OIDCConfig) string {
	if cfg != nil {
		if base := auth.NormalizePanelBaseURL(cfg.PanelURL); base != "" && auth.IsValidPanelBaseURL(base) {
			return base
		}
	}
	for _, key := range []string{"PANEL_PUBLIC_URL", "PUBLIC_URL"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			base := auth.NormalizePanelBaseURL(v)
			if auth.IsValidPanelBaseURL(base) {
				return base
			}
		}
	}
	return ""
}

// oidcLoginRedirectURL builds a redirect to the panel login page with an OIDC error code.
func oidcLoginRedirectURL(cfg *auth.OIDCConfig, errCode string) string {
	panelBase := resolvePanelBaseURL(cfg)
	if panelBase != "" {
		return panelBase + "/login?error=" + url.QueryEscape(errCode)
	}
	return "/login?error=" + url.QueryEscape(errCode)
}

// handleGetOIDCConfig returns the current OIDC configuration.
// GET /api/auth/oidc/config
func (s *Server) handleGetOIDCConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.loadOIDCConfig()
	if err != nil {
		writeSettingsUnread(w, err)
		return
	}

	// Mask client secret for display
	if cfg.ClientSecret != "" {
		cfg.ClientSecret = auth.HiddenSecret
	}

	writeJSON(w, http.StatusOK, cfg)
}

// handleSaveOIDCConfig saves the OIDC configuration.
// PUT /api/auth/oidc/config
//
// A save changes the fields the body names and keeps the others as they
// are stored: a body with only panel_url leaves the issuer, the client
// and its secret alone. The masked secret, a missing one or null keep the
// stored secret, but only for the address it was entered for
// (auth.CheckKeptClientSecret); an empty one clears it.
func (s *Server) handleSaveOIDCConfig(w http.ResponseWriter, r *http.Request) {
	existing, err := s.loadOIDCConfig()
	if err != nil {
		writeSettingsUnread(w, err)
		return
	}
	cfg := *existing
	cfg.ClientSecret = auth.HiddenSecret
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	if cfg.ClientSecret == auth.HiddenSecret {
		if err := auth.CheckKeptClientSecret(existing, &cfg); err != nil {
			writeSettingError(w, http.StatusBadRequest, err)
			return
		}
		cfg.ClientSecret = existing.ClientSecret
	}

	// Settings a sign-in can't work with are refused with their field:
	// an issuer that is no address or that the server may not reach, no
	// endpoints without Auto-discovery, unknown roles
	if err := auth.CheckOIDCConfig(r.Context(), &cfg); err != nil {
		writeSettingError(w, http.StatusBadRequest, err)
		return
	}

	if err := s.db.SetConfigValues(oidcSettings(&cfg)); err != nil {
		log.Printf("[OIDC] Failed to save config: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to save configuration"})
		return
	}

	// Update the live provider
	if s.oidcProvider != nil {
		s.oidcProvider.UpdateConfig(&cfg)
	}

	log.Printf("[OIDC] Configuration updated (enabled=%v, issuer=%s)", cfg.Enabled, cfg.IssuerURL)

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleOIDCLoginOptions returns OIDC status for the login page.
// GET /api/auth/oidc/status
// Public endpoint — used by login page to show/hide SSO button. With an
// icon for the button set, button_icon is that icon as a data URL; the
// answer names nothing else of the settings.
func (s *Server) handleOIDCLoginStatus(w http.ResponseWriter, r *http.Request) {
	if s.oidcProvider == nil || !s.oidcProvider.IsEnabled() {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"enabled": false,
		})
		return
	}

	preferSSO := false
	icon := ""
	if s.db != nil {
		cfg, err := s.loadOIDCConfig()
		if err != nil {
			// The button works without its icon
			log.Printf("[OIDC] %v", err)
			cfg = &auth.OIDCConfig{}
		}
		preferSSO = cfg.PreferSSO
		// A stored icon is checked again: only an image leaves here
		if checked, err := auth.NormalizeButtonIcon(cfg.ButtonIcon); err == nil {
			icon = checked
		}
	}
	answer := map[string]interface{}{
		"enabled":      true,
		"display_name": s.oidcProvider.GetDisplayName(),
		"prefer_sso":   preferSSO,
	}
	if icon != "" {
		answer["button_icon"] = icon
	}
	writeJSON(w, http.StatusOK, answer)
}

// handleSSOStatus reports whether any SSO provider (LDAP, OIDC) is enabled.
// GET /api/auth/sso/status
// Public endpoint — Node.js console queries this (cached) so it can delegate
// unknown-user logins to the Go server's LDAP/OIDC flow without requiring the
// admin to set NEODESK_AUTH_AUTOCREATE manually.
func (s *Server) handleSSOStatus(w http.ResponseWriter, r *http.Request) {
	ldapEnabled := s.ldapProvider != nil && s.ldapProvider.IsEnabled()
	oidcEnabled := s.oidcProvider != nil && s.oidcProvider.IsEnabled()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ldap_enabled": ldapEnabled,
		"oidc_enabled": oidcEnabled,
		"any_enabled":  ldapEnabled || oidcEnabled,
	})
}

// handleOIDCAuthorize starts the OIDC authorization code flow.
// GET /api/auth/oidc/authorize
// Public endpoint — redirects user to the IdP's authorization page.
func (s *Server) handleOIDCAuthorize(w http.ResponseWriter, r *http.Request) {
	if s.oidcProvider == nil || !s.oidcProvider.IsEnabled() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "OIDC is not enabled"})
		return
	}

	// Only accept relative paths to prevent open-redirect via the IdP round-trip.
	// The return address waits in the pending state until the IdP answers.
	returnURL := r.URL.Query().Get("return_url")
	if len(returnURL) > 2048 || !auth.IsRelativeReturnURL(returnURL) {
		returnURL = "/"
	}

	authURL, _, err := s.oidcProvider.BuildAuthURL(returnURL)
	if err != nil {
		log.Printf("[OIDC] Failed to build auth URL: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to initiate OIDC login"})
		return
	}

	http.Redirect(w, r, authURL, http.StatusFound)
}

// handleOIDCCallback handles the IdP callback with the authorization code.
// GET /api/auth/oidc/callback and GET /api/oidc/callback
// Public endpoint — exchanges code for tokens, creates/updates user.
// Panel flow issues a one-time panel auth code; client flow asks the person
// first (client_oidc_confirm.go).
func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if s.oidcProvider == nil || !s.oidcProvider.IsEnabled() {
		http.Error(w, "OIDC is not enabled", http.StatusBadRequest)
		return
	}

	// The answer of the page a desktop client's sign-in ends with
	if r.URL.Query().Has(clientConfirmParam) {
		s.answerClientSignIn(w, r)
		return
	}

	stateParam := r.URL.Query().Get("state")
	cfg, err := s.loadOIDCConfig()
	if err != nil {
		// Whether a new person may get an account is one of the settings
		log.Printf("[OIDC] Sign-in refused: %v", err)
		if s.oidcProvider.PeekClientPending(stateParam) != nil {
			s.oidcProvider.FailClientPending(stateParam)
			s.writeClientOIDCResultPage(w, false, clientOIDCErrorMessage("oidc_error"))
			return
		}
		http.Redirect(w, r, oidcLoginRedirectURL(nil, "oidc_error"), http.StatusFound)
		return
	}

	// Check for error from IdP
	if errCode := r.URL.Query().Get("error"); errCode != "" {
		errDesc := r.URL.Query().Get("error_description")
		log.Printf("[OIDC] IdP returned error: %q: %q", errCode, errDesc)
		if pending := s.oidcProvider.PeekClientPending(stateParam); pending != nil {
			s.oidcProvider.FailClientPending(stateParam)
			s.writeClientOIDCResultPage(w, false, clientOIDCErrorMessage("oidc_denied"))
			return
		}
		http.Redirect(w, r, oidcLoginRedirectURL(cfg, "oidc_denied"), http.StatusFound)
		return
	}

	code := r.URL.Query().Get("code")
	state := stateParam

	if code == "" || state == "" {
		if pending := s.oidcProvider.PeekClientPending(state); pending != nil {
			s.oidcProvider.FailClientPending(state)
			s.writeClientOIDCResultPage(w, false, clientOIDCErrorMessage("oidc_invalid"))
			return
		}
		http.Redirect(w, r, oidcLoginRedirectURL(cfg, "oidc_invalid"), http.StatusFound)
		return
	}

	// Prefer client branch when a desktop poll session exists for this state
	// (covers races before ExchangeCode copies Flow onto the result).
	isClientPending := s.oidcProvider.PeekClientPending(state) != nil

	// Exchange code for tokens and user info
	result, err := s.oidcProvider.ExchangeCode(r.Context(), code, state)
	if err != nil {
		log.Printf("[OIDC] Code exchange failed: %v", err)
		if isClientPending {
			s.oidcProvider.FailClientPending(state)
			s.writeClientOIDCResultPage(w, false, clientOIDCErrorMessage("oidc_failed"))
			return
		}
		http.Redirect(w, r, oidcLoginRedirectURL(cfg, "oidc_failed"), http.StatusFound)
		return
	}

	if result.Flow == auth.OIDCFlowClient || isClientPending {
		if result.State == "" {
			result.State = state
		}
		s.finishClientOIDCCallback(w, r, result, cfg)
		return
	}

	loginErr := func(code string) {
		http.Redirect(w, r, oidcLoginRedirectURL(cfg, code), http.StatusFound)
	}

	user, errCode := s.oidcSignOn(r, result, cfg, "oidc")
	if errCode != "" {
		loginErr(errCode)
		return
	}

	// Audit log
	if s.auditLog != nil {
		// The browser's address: the console names it for its in-process
		// call (WithSignInAddress), else the request's (L357)
		s.auditLog.Log(audit.ActionAuthLogin, s.signInIP(r), user.Username, map[string]string{"method": "oidc"})
	}

	_ = s.db.UpdateUserLogin(user.ID)

	// Issue JWT token
	token, err := s.jwtManager.Generate(user.Username, user.Role)
	if err != nil {
		log.Printf("[OIDC] Failed to generate JWT for %s: %v", user.Username, err)
		loginErr("oidc_error")
		return
	}

	// Return URL was captured from OAuth state inside ExchangeCode.
	returnURL := result.ReturnURL
	if !auth.IsRelativeReturnURL(returnURL) {
		returnURL = "/"
	}

	// Store a one-time auth code that the panel will exchange via a
	// server-to-server POST to /api/auth/oidc/exchange. This prevents the
	// JWT from being exposed in the browser URL bar, Referer headers,
	// browser history, and access logs. The code carries the sign-in's
	// state, which the console compares with the state its cookie holds.
	authCode, err := s.oidcProvider.StoreAuthCodeForState(token, user.Username, user.Role, returnURL, result.Picture, result.State)
	if err != nil {
		log.Printf("[OIDC] Failed to store auth code for %s: %v", user.Username, err)
		loginErr("oidc_error")
		return
	}

	// Redirect to Node.js session handler with ONLY the auth code.
	// Use an absolute panel URL when configured so Docker / split-port
	// deployments reach the console (port 3375), not the Go API port.
	panelBase := resolvePanelBaseURL(cfg)
	callbackURL := auth.BuildOIDCSessionURL(panelBase, authCode)
	if panelBase == "" {
		log.Printf("[OIDC] Console address (PANEL_PUBLIC_URL) not set — session redirect uses relative path (may fail on split-port setups)")
	}

	http.Redirect(w, r, callbackURL, http.StatusFound)
}

// handleOIDCSessionRedirect forwards browser session requests from the Go API
// port to the Node.js panel. GET /api/auth/oidc/session (public).
func (s *Server) handleOIDCSessionRedirect(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	cfg, err := s.loadOIDCConfig()
	if err != nil {
		log.Printf("[OIDC] %v", err)
		http.Redirect(w, r, oidcLoginRedirectURL(nil, "oidc_error"), http.StatusFound)
		return
	}
	panelBase := resolvePanelBaseURL(cfg)

	if code == "" {
		http.Redirect(w, r, oidcLoginRedirectURL(cfg, "oidc_invalid"), http.StatusFound)
		return
	}

	if panelBase == "" {
		log.Printf("[OIDC] GET /api/auth/oidc/session on Go API but the console address (PANEL_PUBLIC_URL) is not set")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "The console address for single sign-on is not set: set Console address in Settings, Sign-in, Single sign-on (/settings?tab=sso)",
		})
		return
	}

	target := auth.BuildOIDCSessionURL(panelBase, code)
	http.Redirect(w, r, target, http.StatusFound)
}

// handleOIDCExchange exchanges a one-time auth code for the JWT + verified
// user identity. POST /api/auth/oidc/exchange (public, no auth — the code
// itself is the credential).
//
// Request body: {"code": "..."}
// Response:     {"token": "...", "username": "...", "role": "...", "return_url": "...", "picture": "...", "state": "..."}
//
// "state" is the OAuth state of the sign-in. The console's session route
// takes it in place of the code when the identity provider sent the
// browser to this server's port, so the console never saw the code.
//
// "picture" is the IdP's picture claim (an http(s) URL or a data:image URL,
// see auth.SanitizeOIDCPicture). It is always present and "" when the IdP
// sent none, so the console can tell "no picture" from an older server that
// does not send the field.
//
// Codes are single-use and expire after 60 seconds.
func (s *Server) handleOIDCExchange(w http.ResponseWriter, r *http.Request) {
	if s.oidcProvider == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "OIDC is not configured"})
		return
	}

	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Code == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}

	entry := s.oidcProvider.ConsumeAuthCode(req.Code)
	if entry == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired code"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"token":      entry.Token,
		"username":   entry.Username,
		"role":       entry.Role,
		"return_url": entry.ReturnURL,
		"picture":    entry.Picture,
		"state":      entry.State,
	})
}

// handleGetOIDCEnabled returns whether OIDC is enabled and the display name.
// GET /api/auth/oidc/enabled  (public, no auth)
func (s *Server) handleGetOIDCEnabled(w http.ResponseWriter, r *http.Request) {
	enabled := false
	displayName := "SSO"
	if s.oidcProvider != nil && s.oidcProvider.IsEnabled() {
		enabled = true
		displayName = s.oidcProvider.GetDisplayName()
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"enabled":      enabled,
		"display_name": displayName,
	})
}

// handleTestOIDCDiscovery tests OIDC discovery by fetching .well-known/openid-configuration.
// POST /api/auth/oidc/test
func (s *Server) handleTestOIDCDiscovery(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IssuerURL           string `json:"issuer_url"`
		AllowedPrivateCIDRs string `json:"allowed_private_cidrs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	if body.IssuerURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Issuer URL is required"})
		return
	}

	// Test by directly fetching the discovery document
	result, err := auth.TestOIDCDiscoveryWithPrivateCIDRs(r.Context(), body.IssuerURL, body.AllowedPrivateCIDRs)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": false,
			"error":   err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success":                true,
		"issuer":                 result.Issuer,
		"authorization_endpoint": result.AuthorizationEndpoint,
		"token_endpoint":         result.TokenEndpoint,
		"userinfo_endpoint":      result.UserinfoEndpoint,
	})
}
