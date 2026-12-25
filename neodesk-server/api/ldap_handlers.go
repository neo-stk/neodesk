// LDAP configuration API handlers for the NeoDesk server.
// Endpoints for managing LDAP/AD authentication provider settings.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/renamed"
)

// loadLDAPConfig reads the LDAP settings from the server_config table.
func (s *Server) loadLDAPConfig() (*auth.LDAPConfig, error) {
	stored, err := s.readSettings("ldap.")
	if err != nil {
		return nil, err
	}
	return ldapConfigOf(stored), nil
}

// ldapConfigOf are the LDAP settings as they are stored, with the defaults
// for what is empty or was never saved.
func ldapConfigOf(stored storedSettings) *auth.LDAPConfig {
	cfg := &auth.LDAPConfig{
		Port:           389,
		UserFilter:     "(sAMAccountName={{username}})",
		UserAttrID:     "sAMAccountName",
		UserAttrEmail:  "mail",
		UserAttrName:   "displayName",
		GroupFilter:    "(member={{dn}})",
		GroupAttrName:  "cn",
		DefaultRole:    "viewer",
		ConnTimeoutSec: 10,
		// A directory that was never saved with the switch creates accounts
		AllowSignup: true,
	}
	stored.flag("ldap.enabled", &cfg.Enabled)
	stored.text("ldap.host", &cfg.Host)
	stored.number("ldap.port", &cfg.Port)
	stored.flag("ldap.use_tls", &cfg.UseTLS)
	stored.flag("ldap.start_tls", &cfg.StartTLS)
	stored.flag("ldap.skip_tls_verify", &cfg.SkipTLSVerify)
	stored.text("ldap.bind_dn", &cfg.BindDN)
	stored.text("ldap.bind_password", &cfg.BindPassword)
	stored.text("ldap.base_dn", &cfg.BaseDN)
	stored.text("ldap.user_filter", &cfg.UserFilter)
	stored.text("ldap.user_attr_id", &cfg.UserAttrID)
	stored.text("ldap.user_attr_email", &cfg.UserAttrEmail)
	stored.text("ldap.user_attr_name", &cfg.UserAttrName)
	stored.text("ldap.group_base_dn", &cfg.GroupBaseDN)
	stored.text("ldap.group_filter", &cfg.GroupFilter)
	stored.text("ldap.group_attr_name", &cfg.GroupAttrName)
	stored.text("ldap.default_role", &cfg.DefaultRole)
	stored.text("ldap.group_role_map", &cfg.GroupRoleMap)
	stored.flag("ldap.direct_bind", &cfg.DirectBind)
	stored.text("ldap.direct_bind_dn", &cfg.DirectBindDN)
	stored.number("ldap.conn_timeout_sec", &cfg.ConnTimeoutSec)
	if cfg.ConnTimeoutSec <= 0 {
		cfg.ConnTimeoutSec = 10
	}
	stored.flag("ldap.allow_signup", &cfg.AllowSignup)
	trimLDAPAccount(cfg)
	return cfg
}

// trimLDAPAccount takes the spaces around the host and the bind DN off, so
// that the settings mean the same server and account wherever they are read.
func trimLDAPAccount(cfg *auth.LDAPConfig) {
	cfg.Host, cfg.BindDN = strings.TrimSpace(cfg.Host), strings.TrimSpace(cfg.BindDN)
}

// ldapSettings are the entries of the server_config table that hold cfg.
func ldapSettings(cfg *auth.LDAPConfig) storedSettings {
	return storedSettings{
		"ldap.enabled":          strconv.FormatBool(cfg.Enabled),
		"ldap.host":             cfg.Host,
		"ldap.port":             strconv.Itoa(cfg.Port),
		"ldap.use_tls":          strconv.FormatBool(cfg.UseTLS),
		"ldap.start_tls":        strconv.FormatBool(cfg.StartTLS),
		"ldap.skip_tls_verify":  strconv.FormatBool(cfg.SkipTLSVerify),
		"ldap.bind_dn":          cfg.BindDN,
		"ldap.bind_password":    cfg.BindPassword,
		"ldap.base_dn":          cfg.BaseDN,
		"ldap.user_filter":      cfg.UserFilter,
		"ldap.user_attr_id":     cfg.UserAttrID,
		"ldap.user_attr_email":  cfg.UserAttrEmail,
		"ldap.user_attr_name":   cfg.UserAttrName,
		"ldap.group_base_dn":    cfg.GroupBaseDN,
		"ldap.group_filter":     cfg.GroupFilter,
		"ldap.group_attr_name":  cfg.GroupAttrName,
		"ldap.default_role":     cfg.DefaultRole,
		"ldap.group_role_map":   cfg.GroupRoleMap,
		"ldap.direct_bind":      strconv.FormatBool(cfg.DirectBind),
		"ldap.direct_bind_dn":   cfg.DirectBindDN,
		"ldap.conn_timeout_sec": strconv.Itoa(cfg.ConnTimeoutSec),
		"ldap.allow_signup":     strconv.FormatBool(cfg.AllowSignup),
	}
}

// handleGetLDAPConfig returns the current LDAP configuration (password masked).
// GET /api/auth/ldap/config
func (s *Server) handleGetLDAPConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.loadLDAPConfig()
	if err != nil {
		writeSettingsUnread(w, err)
		return
	}

	// Mask bind password in response
	maskedCfg := *cfg
	if maskedCfg.BindPassword != "" {
		maskedCfg.BindPassword = auth.HiddenSecret
	}

	writeJSON(w, http.StatusOK, maskedCfg)
}

// handleSaveLDAPConfig saves the LDAP configuration.
// PUT /api/auth/ldap/config
//
// A save changes the fields the body names and keeps the others as they
// are stored. The masked bind password, a missing one or null keep the
// stored password, but only for the server and the account it was entered
// for: settings that would send it elsewhere are refused
// (auth.CheckKeptBindPassword), settings for another server or account that
// send none clear it. An empty password clears it too.
func (s *Server) handleSaveLDAPConfig(w http.ResponseWriter, r *http.Request) {
	current, err := s.loadLDAPConfig()
	if err != nil {
		writeSettingsUnread(w, err)
		return
	}
	cfg := *current
	cfg.BindPassword = auth.HiddenSecret
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}
	if refused := renamed.InJSON(renamed.LDAP, raw); refused != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": refused})
		return
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}
	trimLDAPAccount(&cfg)
	if cfg.BindPassword == auth.HiddenSecret {
		if err := auth.CheckKeptBindPassword(current, &cfg); err != nil {
			writeSettingError(w, http.StatusBadRequest, err)
			return
		}
		cfg.BindPassword = current.BindPassword
		if !auth.SameLDAPAccount(current, &cfg) {
			// A password is stored only beside the server and the account it
			// was entered for, also while nothing sends it
			cfg.BindPassword = ""
		}
	}

	// A directory that is on must have settings a sign-in can use: a
	// broken filter or role map line is refused with its field, not saved
	// to fail every sign-in later
	if cfg.Enabled {
		if err := auth.CheckLDAPConfig(&cfg, false); err != nil {
			writeSettingError(w, http.StatusBadRequest, err)
			return
		}
	}

	// Set defaults
	if cfg.Port == 0 {
		if cfg.UseTLS {
			cfg.Port = 636
		} else {
			cfg.Port = 389
		}
	}
	if cfg.ConnTimeoutSec <= 0 {
		cfg.ConnTimeoutSec = 10
	}

	stored := ldapSettings(&cfg)
	if err := s.db.SetConfigValues(stored); err != nil {
		log.Printf("[LDAP] Failed to save config: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to save configuration"})
		return
	}

	// The provider takes the settings as a restart loads them, with the
	// defaults for empty fields: an empty Group filter is the default
	// filter now and after a restart alike
	if s.ldapProvider != nil {
		s.ldapProvider.UpdateConfig(ldapConfigOf(stored))
	}

	log.Printf("[LDAP] Configuration saved (enabled=%v, host=%s, port=%d)", cfg.Enabled, cfg.Host, cfg.Port)

	if s.auditLog != nil {
		s.auditLog.Log("ldap_config_updated", s.eventActor(r), "ldap", map[string]string{
			"enabled": strconv.FormatBool(cfg.Enabled),
			"host":    cfg.Host,
			"port":    strconv.Itoa(cfg.Port),
		})
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// writeSettingError answers a refused directory or single sign-on
// setting: its reason and its field.
func writeSettingError(w http.ResponseWriter, status int, err *auth.SettingError) {
	writeJSON(w, status, map[string]string{"error": err.Error(), "field": err.Field})
}

// handleLDAPVerifyCredentials checks username/password against LDAP only.
// Used by the Node.js console to detect local/SSO username collisions when a
// local account already exists but the user signs in with IdP credentials.
// POST /api/auth/ldap/verify
func (s *Server) handleLDAPVerifyCredentials(w http.ResponseWriter, r *http.Request) {
	clientIP := s.signInIP(r)
	if s.signInBlocked(clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "Too many login attempts. Please try again later.",
		})
		return
	}

	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}
	if body.Username == "" || body.Password == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Username and password required"})
		return
	}

	userKey := "user:" + strings.ToLower(body.Username)
	if s.signInBlocked(userKey) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "Too many login attempts. Please try again later.",
		})
		return
	}

	// Every check but one the directory accepts counts against the address
	if s.ldapProvider == nil || !s.ldapProvider.IsEnabled() {
		s.countFailedSignIn(clientIP, userKey)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "LDAP is not enabled"})
		return
	}

	dirCtx, cancel := directoryContext(r.Context())
	defer cancel()
	result, err := s.ldapAuthenticate(dirCtx, body.Username, body.Password)
	if errors.Is(err, errDirectoryTimeout) {
		writeDirectoryTimeout(w)
		return
	}
	if err != nil {
		log.Printf("[LDAP] Verify error for %s: %v", body.Username, err)
		s.countFailedSignIn(clientIP, userKey)
		writeJSON(w, http.StatusOK, map[string]any{"authenticated": false})
		return
	}

	authenticated := result != nil && result.Authenticated
	if !authenticated {
		s.countFailedSignIn(clientIP, userKey)
	}
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": authenticated})
}

// handleTestLDAPConnection tests the LDAP connection with current or provided config.
// POST /api/auth/ldap/test
func (s *Server) handleTestLDAPConnection(w http.ResponseWriter, r *http.Request) {
	var cfg auth.LDAPConfig
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}
	if refused := renamed.InJSON(renamed.LDAP, raw); refused != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": refused})
		return
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	trimLDAPAccount(&cfg)

	// A masked or empty password stands for the stored one, but only for the
	// stored server and account: a test against another one must bring its
	// own password, or the stored one would go there.
	if kept := cfg.BindPassword; kept == auth.HiddenSecret || kept == "" {
		cfg.BindPassword = ""
		stored, err := s.loadLDAPConfig()
		if err != nil {
			writeSettingsUnread(w, err)
			return
		}
		if auth.SameLDAPAccount(stored, &cfg) {
			cfg.BindPassword = stored.BindPassword
		} else if err := auth.CheckKeptBindPassword(stored, &cfg); err != nil && kept == auth.HiddenSecret {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error(), "field": err.Field})
			return
		}
	}

	// The test refuses what a save would refuse before it connects, so a
	// broken filter never tests as successful
	if err := auth.CheckLDAPConfig(&cfg, true); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error(), "field": err.Field})
		return
	}

	if cfg.Port == 0 {
		if cfg.UseTLS {
			cfg.Port = 636
		} else {
			cfg.Port = 389
		}
	}
	if cfg.ConnTimeoutSec <= 0 {
		cfg.ConnTimeoutSec = 10
	}

	provider := auth.NewLDAPProvider(&cfg)
	// Force enabled for test
	testCfg := cfg
	testCfg.Enabled = true
	provider.UpdateConfig(&testCfg)

	if err := provider.TestConnection(); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"success": false,
			"error":   err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "Connection successful",
	})
}
