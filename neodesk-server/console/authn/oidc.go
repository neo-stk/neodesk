package authn

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Single sign-on. The signal server speaks the protocol with the identity
// provider and keeps state, nonce and code verifier; the console only
// passes the browser along (the route calls goapi for that). What is left
// here is the rule for the Redirect URL an administrator may save, the
// local account of a user who signed in that way, and the test for a
// client on the local network.

// The two paths the identity provider may send the browser back to.
const (
	oidcCallbackPath      = "/api/auth/oidc/callback"
	oidcShortCallbackPath = "/api/oidc/callback"
)

// OIDCRedirectURL is a Redirect URL as the settings accept it, or the
// reason it is refused.
type OIDCRedirectURL struct {
	OK bool
	// Reason says why not: "empty", "invalid" (no URL), "scheme" (not http
	// or https) or "path" (not one of the two callback paths).
	Reason string
	// Pathname is the callback path, without a trailing slash.
	Pathname string
	// Origin is scheme, host and port of the URL.
	Origin string
}

// ParseOIDCRedirectURL checks a Redirect URL for the single sign-on
// settings: an absolute http or https URL whose path, trailing slashes
// aside, is /api/auth/oidc/callback or /api/oidc/callback. The host can be
// the console's or the API's.
func ParseOIDCRedirectURL(raw string) OIDCRedirectURL {
	trimmed := jsTrim(toWellFormed(raw))
	if trimmed == "" {
		return OIDCRedirectURL{Reason: "empty"}
	}
	u, ok := parseAbsoluteURL(trimmed)
	if !ok {
		return OIDCRedirectURL{Reason: "invalid"}
	}
	if u.scheme != "http" && u.scheme != "https" {
		return OIDCRedirectURL{Reason: "scheme"}
	}
	pathname := strings.TrimRight(u.path, "/")
	if pathname != oidcCallbackPath && pathname != oidcShortCallbackPath {
		return OIDCRedirectURL{Reason: "path"}
	}
	return OIDCRedirectURL{OK: true, Pathname: pathname, Origin: u.origin()}
}

// IsValidOIDCRedirectURL reports whether raw passes ParseOIDCRedirectURL.
func IsValidOIDCRedirectURL(raw string) bool { return ParseOIDCRedirectURL(raw).OK }

// SuggestOIDCRedirectURL returns the Redirect URL for a console reached
// at panelOrigin ("https://host:5443"): its origin and
// /api/auth/oidc/callback. It is empty when panelOrigin is no http or
// https URL.
func SuggestOIDCRedirectURL(panelOrigin string) string {
	base := strings.TrimRight(jsTrim(toWellFormed(panelOrigin)), "/")
	if base == "" {
		return ""
	}
	u, ok := parseAbsoluteURL(base)
	if !ok || u.scheme != "http" && u.scheme != "https" {
		return ""
	}
	return u.origin() + oidcCallbackPath
}

// ErrUsernameCollision is the error of a single sign-on whose user name
// belongs to a local or directory account.
var ErrUsernameCollision = errors.New("the user name belongs to an account of another provider")

// ErrAccountDisabled is the error of a single sign-on of a disabled
// account.
var ErrAccountDisabled = errors.New("the account is disabled")

// ErrNoAccount is a single sign-on of a person without an account where
// accounts are not made at sign-in.
var ErrNoAccount = errors.New("no account and sign-up is off")

// OIDCUser returns the local account of a user the signal server signed in
// through single sign-on, with what the session should carry as the role.
// A user without a local row gets one with provider "oidc", the given role
// (else "viewer") and an unusable password. An existing single sign-on row
// gets the role (else it keeps its own). A row of another provider is
// never taken over: the error is ErrUsernameCollision, as for a name
// another account has in another letter case. A disabled account
// changes nothing: the error is ErrAccountDisabled. A failure to create or
// to update is logged, and the row is returned as it then is; the account
// is nil when there is still none.
func (s *Service) OIDCUser(ctx context.Context, username, role string) (*Account, error) {
	user, err := getUserByUsername(ctx, s.db, username)
	if err != nil {
		return nil, err
	}
	if user != nil && !ownProvider(user, providerOIDC) {
		s.log.Info(fmt.Sprintf("[OIDC] Login blocked: username collision for '%s' (provider=%s)",
			logName(username), normalizeAuthProvider(user.AuthProvider.String)))
		return nil, ErrUsernameCollision
	}
	if user != nil && s.ended(ctx, user) {
		s.log.Info(fmt.Sprintf("[OIDC] Login refused: '%s' is disabled", logName(username)))
		return nil, ErrAccountDisabled
	}
	if user == nil {
		hash, err := s.unusablePasswordHash(ctx)
		if err != nil {
			return nil, err
		}
		newRole := role
		if newRole == "" {
			newRole = "viewer"
		}
		if err := createUser(ctx, s.db, username, hash, newRole, providerOIDC); errors.Is(err, ErrUsernameCollision) {
			s.log.Info(fmt.Sprintf("[OIDC] Login blocked: '%s' differs from another account's name only in letter case", logName(username)))
			return nil, ErrUsernameCollision
		} else if err != nil {
			s.log.Error("[OIDC] Failed to auto-provision local user", username, err.Error())
		}
		return getUserByUsername(ctx, s.db, username)
	}
	var change userSync
	switch {
	case role != "":
		change.role = &role
	case user.Role.Valid:
		change.role = &user.Role.String
	}
	if err := syncUserFromGo(ctx, s.db, user.ID.V, change); err != nil {
		s.log.Warn("[OIDC] Failed to sync local user from Go", username, err.Error())
		return user, nil
	}
	updated, err := getUserByUsername(ctx, s.db, username)
	if err != nil {
		s.log.Warn("[OIDC] Failed to sync local user from Go", username, err.Error())
		return user, nil
	}
	return updated, nil
}

// SAMLUser returns the account a SAML sign-in names, made or updated as
// OIDCUser does: a new one with provider "saml" when allowSignup is set
// (ErrNoAccount otherwise), the role of the group map (roleFromMap) or,
// without a map, the default role for a new account and the account's own
// role for an existing one. A row of another provider is never taken over
// (ErrUsernameCollision); a disabled or ended account is refused
// (ErrAccountDisabled).
//
// The account linked to the person is theirs, whatever name comes with the
// sign-in. The name finds one that is not linked yet; it is linked then.
// One of somebody else is refused (ErrLinkedToAnother).
func (s *Service) SAMLUser(ctx context.Context, username, role string, roleFromMap, allowSignup bool, link db.SignOnLink) (*Account, error) {
	user, err := linkedAccount(ctx, s.db, link)
	if err == nil && user == nil {
		user, err = getUserByUsername(ctx, s.db, username)
	}
	if err != nil {
		return nil, err
	}
	if user != nil {
		username = user.Username
	}
	if user != nil && !ownProvider(user, providerSAML) {
		s.log.Info(fmt.Sprintf("[SAML] Login blocked: username collision for '%s' (provider=%s)",
			logName(username), normalizeAuthProvider(user.AuthProvider.String)))
		return nil, ErrUsernameCollision
	}
	if user != nil && s.ended(ctx, user) {
		return nil, ErrAccountDisabled
	}
	if user == nil {
		if !allowSignup {
			return nil, ErrNoAccount
		}
		hash, err := s.unusablePasswordHash(ctx)
		if err != nil {
			return nil, err
		}
		if role == "" {
			role = "viewer"
		}
		if err := createUser(ctx, s.db, username, hash, role, providerSAML); err != nil {
			return nil, fmt.Errorf("make the SAML account: %w", err)
		}
		if user, err = getUserByUsername(ctx, s.db, username); err != nil || user == nil {
			return nil, err
		}
		return user, s.linkSAML(ctx, user, link)
	}
	if err := s.linkSAML(ctx, user, link); err != nil {
		return nil, err
	}
	if roleFromMap && role != "" && (!user.Role.Valid || user.Role.String != role) {
		if err := syncUserFromGo(ctx, s.db, user.ID.V, userSync{role: &role}); err != nil {
			return nil, err
		}
		return getUserByUsername(ctx, s.db, username)
	}
	return user, nil
}

// SCIMUser makes an account for SCIM provisioning: the provider "scim",
// which SAML and OIDC sign in as their own, the role given, and no
// password that works. A name any account has already is
// ErrUsernameCollision: provisioning never takes over an account.
func (s *Service) SCIMUser(ctx context.Context, username, role string) (*Account, error) {
	user, err := getUserByUsername(ctx, s.db, username)
	if err != nil {
		return nil, err
	}
	if user != nil {
		return nil, ErrUsernameCollision
	}
	hash, err := s.unusablePasswordHash(ctx)
	if err != nil {
		return nil, err
	}
	if role == "" {
		role = "viewer"
	}
	if err := createUser(ctx, s.db, username, hash, role, providerSCIM); err != nil {
		return nil, fmt.Errorf("make the SCIM account: %w", err)
	}
	return getUserByUsername(ctx, s.db, username)
}

// ownProvider reports whether a single sign-on of the provider may sign
// the account in: an account of that provider, or one SCIM provisioning
// made (provider "scim"), which the identity provider signs in.
func ownProvider(user *Account, provider string) bool {
	p := normalizeAuthProvider(user.AuthProvider.String)
	return p == provider || p == providerSCIM
}

// SetProfileFromProvider stores the email address and display name a
// single sign-on reports in the account's profile, as the API server does
// for OIDC (db.UpdateUserFromProvider): empty values change nothing, and
// each is cut to 200 characters.
func (s *Service) SetProfileFromProvider(ctx context.Context, userID int64, email, displayName string) error {
	cut := func(v string) string {
		if r := []rune(v); len(r) > 200 {
			return string(r[:200])
		}
		return v
	}
	if email != "" {
		if _, err := s.db.Exec(ctx, `UPDATE users SET email = ? WHERE id = ?`, cut(email), userID); err != nil {
			return err
		}
	}
	if displayName != "" {
		if _, err := s.db.Exec(ctx, `UPDATE users SET first_name = ?, last_name = '' WHERE id = ?`, cut(displayName), userID); err != nil {
			return err
		}
	}
	return nil
}

// TouchLastLogin notes a finished sign-in on the account's row. Sign-in
// with a password does it itself when no second factor is due; the routes
// call it after the second factor and after single sign-on.
func (s *Service) TouchLastLogin(ctx context.Context, userID int64) error {
	return touchLastLogin(ctx, s.db, userID)
}

// UserByID returns the account with this id, or nil.
func (s *Service) UserByID(ctx context.Context, userID int64) (*Account, error) {
	return getUserByID(ctx, s.db, userID)
}

// IsExternalAccount reports whether the account signs in through the
// directory or single sign-on: it has no password of the console's.
func IsExternalAccount(user *Account) bool {
	return user != nil && isExternalAuthProvider(user.AuthProvider.String)
}

// UserByUsername returns the account with exactly this name, or nil.
func (s *Service) UserByUsername(ctx context.Context, username string) (*Account, error) {
	return getUserByUsername(ctx, s.db, username)
}

// IsPrivateClientIP reports whether a client address is on a private
// network: 10/8, 172.16/12, 192.168/16, 127/8, ::1, or an IPv6 address
// that starts with "fc" or "fd". An IPv4 address written as IPv6
// ("::ffff:10.0.0.1") counts as IPv4.
func IsPrivateClientIP(raw string) bool {
	ip := asciiLower(jsTrim(toWellFormed(raw)))
	ip = strings.TrimPrefix(ip, "::ffff:")
	if octets, ok := dottedQuad(ip); ok {
		return octets[0] == 10 ||
			octets[0] == 172 && octets[1] >= 16 && octets[1] <= 31 ||
			octets[0] == 192 && octets[1] == 168 ||
			octets[0] == 127
	}
	if !strings.Contains(ip, ":") {
		return false
	}
	if _, err := netip.ParseAddr(ip); err != nil {
		return false
	}
	return ip == "::1" || strings.HasPrefix(ip, "fc") || strings.HasPrefix(ip, "fd")
}

// dottedQuad reads four decimal numbers of 0 to 255 without leading
// zeros.
func dottedQuad(ip string) (octets [4]int, ok bool) {
	parts := strings.Split(ip, ".")
	if len(parts) != 4 {
		return octets, false
	}
	for i, part := range parts {
		if part == "" || len(part) > 3 || len(part) > 1 && part[0] == '0' || strings.Trim(part, "0123456789") != "" {
			return octets, false
		}
		n, _ := strconv.Atoi(part)
		if n > 255 {
			return octets, false
		}
		octets[i] = n
	}
	return octets, true
}
