package api

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// configRequireTwoFactor is the server_config key of the switch that makes
// two-factor sign-in mandatory for local accounts (Settings, Sign-in,
// "Require two-factor sign-in" in the web console). Directory and single
// sign-on accounts are left to their provider. Pro license accounts are
// left out too: the web console, where the set-up happens, refuses them.
const configRequireTwoFactor = "require_two_factor"

// writeSignInRefusal answers a password sign-in whose credentials were
// right but which this API may not finish: the account must set up a
// second factor, choose a new password or use a passkey first, or the
// rules that say so could not be read. It reports whether it answered.
func (s *Server) writeSignInRefusal(w http.ResponseWriter, user *db.User) bool {
	for _, rule := range []struct {
		due   func(*db.User) (bool, error)
		write func(http.ResponseWriter)
	}{
		{s.twoFactorSetupDue, writeTwoFactorSetupDue},
		{s.passwordChangeDue, writePasswordChangeDue},
		{s.passkeyDue, func(w http.ResponseWriter) { writePasskeyDue(w, user) }},
	} {
		due, err := rule.due(user)
		if err != nil {
			log.Printf("[auth] Reading the sign-in rules of %s failed: %v", user.Username, err)
			writeSignInRulesUnread(w)
			return true
		}
		if due {
			rule.write(w)
			return true
		}
	}
	return false
}

// writeSignInRulesUnread answers a sign-in while the database does not
// give the rules it must follow. Nobody signs in without them.
func writeSignInRulesUnread(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error": "The server could not read its sign-in rules from the database. Try again in a moment.",
		"code":  signInRulesUnreadCode,
	})
}

const signInRulesUnreadCode = "sign_in_rules_unavailable"

// twoFactorSetupDue reports whether the account may not sign in here yet:
// the switch is on and it is a local account without two-factor sign-in.
// It sets it up at its next password sign-in to the web console; this API
// and NeoDesk Desktop have no step for that.
func (s *Server) twoFactorSetupDue(user *db.User) (bool, error) {
	if user == nil || user.TOTPEnabled || s.db == nil || auth.IsProRole(user.Role) {
		return false, nil
	}
	if provider := user.AuthProvider; provider != "" && provider != db.AuthProviderLocal {
		return false, nil
	}
	// A passkey is a second factor: the account has one. The web
	// console's admins can require it of one account
	rules, err := s.db.AccountSignInRules(user.ID)
	if err != nil {
		return false, err
	}
	if rules.Passkeys > 0 {
		return false, nil
	}
	if rules.TwoFactorRequired {
		return true, nil
	}
	value, err := s.db.GetConfig(configRequireTwoFactor)
	return value == "true", err
}

// passwordChangeDue reports whether the account may not sign in here yet:
// an admin of the web console required a new password of the local
// account (or gave it a temporary one), which it chooses at its next
// sign-in to the web console.
func (s *Server) passwordChangeDue(user *db.User) (bool, error) {
	if user == nil || s.db == nil {
		return false, nil
	}
	if provider := user.AuthProvider; provider != "" && provider != db.AuthProviderLocal {
		return false, nil
	}
	rules, err := s.db.AccountSignInRules(user.ID)
	return rules.MustChangePassword, err
}

// writePasswordChangeDue answers a sign-in that passwordChangeDue refuses.
func writePasswordChangeDue(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, map[string]string{
		"error": "This account must choose a new password. Sign in to the web console once to set it.",
		"code":  "password_change_required",
	})
}

// writeTwoFactorSetupDue answers a sign-in that twoFactorSetupDue refuses.
func writeTwoFactorSetupDue(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, map[string]string{
		"error": "Two-factor sign-in is required for this account. Sign in to the web console once to set it up.",
		"code":  "totp_setup_required",
	})
}

// configPasskeyRoles is the server_config key of the roles whose accounts
// must sign in with a passkey or security key (Settings, Sign-in, in the
// web console; console/authn PasskeyRequiredRolesKey).
const configPasskeyRoles = "passkey_required_roles"

// passkeyDue reports whether the account signs in with a passkey, which
// this API and the desktop client's password sign-in can't ask for: its
// only second factor is a passkey, or its role must use one. It signs in
// through the web console instead (the desktop app's Sign in with
// NeoDesk goes there).
func (s *Server) passkeyDue(user *db.User) (bool, error) {
	if user == nil || s.db == nil || auth.IsProRole(user.Role) {
		return false, nil
	}
	rules, err := s.db.AccountSignInRules(user.ID)
	if err != nil {
		return false, err
	}
	if rules.Passkeys > 0 && !user.TOTPEnabled {
		return true, nil
	}
	value, err := s.db.GetConfig(configPasskeyRoles)
	if err != nil || value == "" {
		return false, err
	}
	var roles []string
	if json.Unmarshal([]byte(value), &roles) != nil {
		return false, nil
	}
	role := user.Role
	if role == auth.RoleAdmin {
		role = auth.RoleSuperAdmin
	}
	for _, r := range roles {
		if r == role {
			return true, nil
		}
	}
	return false, nil
}

// writePasskeyDue answers a sign-in that passkeyDue refuses. It names the
// account, as the answer that asks for a code does: the web console, which
// asks this API to check a directory account's password, asks that account
// for its passkey.
func writePasskeyDue(w http.ResponseWriter, user *db.User) {
	writeJSON(w, http.StatusForbidden, map[string]string{
		"error":         "This account signs in with a passkey or security key. Sign in through the web console instead (Sign in with NeoDesk in the desktop app).",
		"code":          "passkey_required",
		"username":      user.Username,
		"auth_provider": providerOf(user),
	})
}

// providerOf is the provider an account belongs to; one without is local.
func providerOf(user *db.User) string {
	if user.AuthProvider == "" {
		return db.AuthProviderLocal
	}
	return user.AuthProvider
}
