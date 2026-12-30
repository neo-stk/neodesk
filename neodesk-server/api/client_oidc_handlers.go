// RustDesk desktop client OIDC endpoints (stock client protocol).
//
//	POST /api/oidc/auth       — start OAuth; returns {code, url}
//	GET  /api/oidc/auth-query — poll until access_token is ready
//	GET  /api/oidc/callback   — alias of /api/auth/oidc/callback (same Redirect URL);
//	                            asks the person before the token is ready (client_oidc_confirm.go)
package api

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/brandmode"
	"github.com/neodeskapp/neodesk/neodesk-server/console/poweredby"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/gate"
)

// maxClientOIDCBody caps the body of POST /api/oidc/auth: a device id, a
// uuid and three short device fields.
const maxClientOIDCBody = 4096

// handleClientOIDCAuth starts a browser sign-in for the stock RustDesk
// desktop client: op "NeoDesk" through the web console
// (console_device_login.go), any other op through the outside identity
// provider.
// POST /api/oidc/auth
func (s *Server) handleClientOIDCAuth(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Op         string `json:"op"`
		ID         string `json:"id"`
		UUID       string `json:"uuid"`
		DeviceInfo struct {
			Name string `json:"name"`
			OS   string `json:"os"`
			Type string `json:"type"`
		} `json:"deviceInfo"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxClientOIDCBody)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}
	// Each start keeps these fields in a pending entry until it expires.
	if len(body.ID) > 64 || len(body.UUID) > 128 || len(body.DeviceInfo.Name) > 128 ||
		len(body.DeviceInfo.OS) > 64 || len(body.DeviceInfo.Type) > 32 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Field too long"})
		return
	}
	if body.Op == consoleLoginOp {
		s.startConsoleLogin(w, r, body.ID, body.UUID, body.DeviceInfo.Name, body.DeviceInfo.OS, body.DeviceInfo.Type)
		return
	}
	if s.oidcProvider == nil || !s.oidcProvider.IsEnabled() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "OIDC is not enabled"})
		return
	}

	authURL, code, err := s.oidcProvider.BuildClientAuthURL(body.ID, body.UUID, auth.ClientDeviceInfo{
		Name: body.DeviceInfo.Name,
		OS:   body.DeviceInfo.OS,
		Type: body.DeviceInfo.Type,
		IP:   s.remoteIP(r),
	})
	if err != nil {
		log.Printf("[OIDC] client auth URL failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to initiate OIDC login"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"code": code,
		"url":  authURL,
	})
}

// handleClientOIDCAuthQuery is polled by the RustDesk client after browser
// SSO; a poll code of the console sign-in goes to pollConsoleLogin.
// GET /api/oidc/auth-query?code=&id=&uuid=
func (s *Server) handleClientOIDCAuthQuery(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	if strings.HasPrefix(code, consoleLoginCodePrefix) {
		s.pollConsoleLogin(w, r, code)
		return
	}
	if s.oidcProvider == nil || !s.oidcProvider.IsEnabled() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "OIDC is not enabled"})
		return
	}

	clientID := r.URL.Query().Get("id")
	clientUUID := r.URL.Query().Get("uuid")
	if code == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing code"})
		return
	}

	pending := s.oidcProvider.PeekClientPending(code)
	if pending == nil {
		// Stock client ignores this exact phrase and keeps polling.
		writeJSON(w, http.StatusOK, map[string]string{
			"error":   "No authed oidc is found",
			"message": "Authorization in progress",
		})
		return
	}

	// Declined in the browser: tell the matching device once, then end the
	// code. Require the same non-empty id/uuid as the authed path so only
	// the device that started the sign-in learns it was declined.
	if pending.Denied {
		if pending.ClientID != "" && (clientID == "" || pending.ClientID != clientID) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "device id mismatch"})
			return
		}
		if pending.ClientUUID != "" && (clientUUID == "" || pending.ClientUUID != clientUUID) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "device uuid mismatch"})
			return
		}
		s.oidcProvider.FailClientPending(code)
		writeJSON(w, http.StatusOK, map[string]string{"error": consoleLoginDeclinedMsg})
		return
	}

	if !pending.Authed {
		writeJSON(w, http.StatusOK, map[string]string{
			"error":   "No authed oidc is found",
			"message": "Authorization in progress",
		})
		return
	}

	// When the pending login bound a device, require matching non-empty id/uuid on
	// every poll (omitting params must not skip binding — token theft via leaked state).
	if pending.ClientID != "" {
		if clientID == "" || pending.ClientID != clientID {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "device id mismatch"})
			return
		}
	}
	if pending.ClientUUID != "" {
		if clientUUID == "" || pending.ClientUUID != clientUUID {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "device uuid mismatch"})
			return
		}
	}

	consumed := s.oidcProvider.ConsumeClientPending(code)
	if consumed == nil {
		writeJSON(w, http.StatusOK, map[string]string{
			"error":   "No authed oidc is found",
			"message": "Authorization in progress",
		})
		return
	}

	user, err := s.db.GetUser(consumed.Username)
	if err != nil || user == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "User not found"})
		return
	}
	if user.Disabled {
		writeAccountDisabled(w)
		return
	}

	clientIP := s.remoteIP(r)
	token, err := s.issueClientSession(user, consumed.ClientID, consumed.ClientUUID, clientIP)
	if err != nil {
		log.Printf("[OIDC] client session issue failed for %q: %v", user.Username, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Token generation failed"})
		return
	}

	_ = s.db.UpdateUserLogin(user.ID)
	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionAuthLogin, clientIP, user.Username, map[string]string{
			"method":    "oidc_client",
			"client_id": consumed.ClientID,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"type":         "access_token",
		"access_token": token,
		"user":         rustdeskUserPayload(user.Username, user.Role),
	})
}

// ensureOIDCUser finds or auto-provisions a local user from an OIDC result.
// On failure it returns an error code suitable for panel redirects / HTML pages.
// A disabled account is account_disabled and stays as it is.
func (s *Server) ensureOIDCUser(result *auth.OIDCResult, cfg *auth.OIDCConfig) (*db.User, string) {
	if result == nil || result.Username == "" {
		return nil, "oidc_error"
	}

	user, username, errCode := s.oidcAccount(result, cfg != nil && cfg.AllowSignup)
	result.Account = username
	if errCode != "" {
		return nil, errCode
	}

	if user == nil {
		if cfg == nil || !cfg.AllowSignup {
			log.Printf("[OIDC] User %s not found and auto-signup disabled", username)
			return nil, "oidc_no_account"
		}

		randomPass, err := auth.GenerateRandomString(32)
		if err != nil {
			log.Printf("[OIDC] Failed to generate random password: %v", err)
			return nil, "oidc_error"
		}
		hash, err := auth.HashPassword(randomPass)
		if err != nil {
			log.Printf("[OIDC] Failed to hash password: %v", err)
			return nil, "oidc_error"
		}

		role := result.Role
		if role == "" {
			role = auth.RoleViewer
		}

		newUser := &db.User{
			Username:     username,
			PasswordHash: hash,
			Role:         role,
			AuthProvider: db.AuthProviderOIDC,
		}
		if createErr := s.db.CreateUser(newUser); createErr != nil {
			log.Printf("[OIDC] Failed to create user %s: %v", username, createErr)
			return nil, "oidc_error"
		}

		user, _ = s.db.GetUser(username)
		if user == nil {
			return nil, "oidc_error"
		}
		log.Printf("[OIDC] Auto-provisioned user %s with role %s", username, role)
		if errCode := s.linkSignOn(user, result); errCode != "" {
			return nil, errCode
		}
		if err := s.storeSignOn(user, result); err != nil && result.NameFromAddress {
			// The next sign-in could not find the account without its address
			if err := s.db.DeleteUser(user.ID); err != nil {
				log.Printf("[OIDC] Removing the new account %s without its address failed: %v", username, err)
			}
			return nil, "oidc_error"
		}
		return user, ""
	}

	// A single sign-on never takes over a local or directory account of the
	// same name, like the password sign-in, which refuses such a name. An
	// account SCIM provisioning made is the provider's to sign in.
	if !signsInWithOIDC(user) {
		log.Printf("[OIDC] Refused sign-on as %q: the account signs in with %q", username, user.AuthProvider)
		return nil, "username_collision"
	}
	if user.Disabled {
		log.Printf("[OIDC] Refused sign-on as %q: the account is disabled", username)
		return nil, "account_disabled"
	}
	if errCode := s.linkSignOn(user, result); errCode != "" {
		return nil, errCode
	}

	changed := false
	// With a group map set the map decides the role at every sign-in, the
	// default role for a person in none of its groups included. Without
	// one the default role is only for provisioning and must not undo a
	// role chosen by a NeoDesk administrator on later logins.
	if result.RoleFromGroup && result.Role != "" && result.Role != user.Role {
		user.Role = result.Role
		changed = true
		log.Printf("[OIDC] Updated role for %s to %s", username, result.Role)
	}
	if changed {
		_ = s.db.UpdateUser(user)
	}
	_ = s.storeSignOn(user, result)
	return user, ""
}

// poweredBy reports whether this server's pages carry the "Powered by
// NeoDesk" badge: the console's answer when a console runs in this
// process, and for a server without one custom branding mode unless the
// server may hide the badge.
func (s *Server) poweredBy() bool {
	if shown, known := poweredby.Shown(); known {
		return shown
	}
	return s.brandingMode() == brandmode.Custom && !gate.HidePoweredBy()
}

// writeClientOIDCResultPage is the page a browser shows at the end of a
// desktop client's sign-in: dark, with the "Powered by NeoDesk" badge
// below its card when the server carries it.
func (s *Server) writeClientOIDCResultPage(w http.ResponseWriter, success bool, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	title := "Sign-in failed"
	if success {
		title = "Sign-in successful"
	}
	safeMsg := html.EscapeString(message)
	safeTitle := html.EscapeString(title)
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>%s</title>
<style>
body{font-family:system-ui,sans-serif;display:flex;align-items:center;justify-content:center;
min-height:100vh;margin:0;background:#0f1419;color:#e7ecf3}
.card{max-width:28rem;padding:2rem;border-radius:12px;background:#1a2332;text-align:center}
h1{font-size:1.25rem;margin:0 0 .75rem}p{margin:0;opacity:.85;line-height:1.5}
.wrap{display:flex;flex-direction:column;align-items:center}
</style></head><body><div class="wrap"><div class="card"><h1>%s</h1><p>%s</p></div>%s</div></body></html>`,
		safeTitle, safeTitle, safeMsg, poweredby.HTML(s.poweredBy(), "", poweredby.Dark))
}

func clientOIDCErrorMessage(code string) string {
	switch code {
	case "oidc_denied":
		return "Access was denied by the identity provider."
	case "oidc_invalid":
		return "Invalid OIDC response. Please try again from the RustDesk client."
	case "oidc_failed":
		return "OIDC authentication failed. Check client secret and redirect URL."
	case "oidc_no_account":
		return "Your account was not found and auto-provisioning is disabled."
	case errSignOnAddress, errSignOnLinked:
		return "An administrator has to confirm your account before you can sign in."
	case "username_collision":
		return "An account with this name exists and does not sign in through SSO."
	case "account_disabled":
		return "This account is disabled. Ask an administrator."
	default:
		return "An error occurred during SSO login."
	}
}

// finishClientOIDCCallback ends the desktop-client branch after code
// exchange with the question whether the app may be signed in.
func (s *Server) finishClientOIDCCallback(w http.ResponseWriter, r *http.Request, result *auth.OIDCResult, cfg *auth.OIDCConfig) {
	user, errCode := s.oidcSignOn(r, result, cfg, "oidc_client")
	if errCode != "" {
		s.oidcProvider.FailClientPending(result.State)
		s.writeClientOIDCResultPage(w, false, clientOIDCErrorMessage(errCode))
		return
	}

	s.askClientSignIn(w, r, result.State, user)
}
