package authn

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// WithClientAddress returns ctx naming the address a sign-in comes from
// (the browser's, or the client's). Authenticate passes it on to the API
// server with the checks it asks the API server for, whose limits count
// failed sign-ins per address: without it they count the console's own
// address, and every sign-in that reaches them shares one budget.
func WithClientAddress(ctx context.Context, ip string) context.Context {
	return api.WithSignInAddress(ctx, ip)
}

// WithOwnAudit returns ctx for a sign-in whose failure the caller writes to
// the audit log. The API server, when Authenticate asks it, marks its own
// record of the failure, so the sign-in counts once.
func WithOwnAudit(ctx context.Context) context.Context {
	return api.WithSignInRecorded(ctx)
}

// The providers an account can belong to.
const (
	providerLocal = "local"
	providerLDAP  = "ldap"
	providerOIDC  = "oidc"
	providerSAML  = "saml"
	// providerSCIM: made by SCIM provisioning (console/scim); SAML and
	// OIDC sign it in as their own
	providerSCIM = "scim"
)

// FailureUsernameCollision is the failure code of a sign-in whose password
// belongs to a directory or single sign-on account of the same name as a
// local account.
const FailureUsernameCollision = "username_collision"

// FailureProOnly is the failure code of a sign-in with the right password
// for an account of the role "pro".
const FailureProOnly = "pro_only"

// FailureTooManyAttempts is the failure code of a sign-in the signal
// server refused for too many failed sign-ins from the address, without
// looking at the password.
const FailureTooManyAttempts = "too_many_attempts"

// FailureAccountDisabled is the failure code of a sign-in with the right
// credentials for an account that is disabled.
const FailureAccountDisabled = "account_disabled"

// FailureDirectoryTimeout is the failure code of a sign-in whose directory
// (LDAP) did not answer before the sign-in's deadline. No account was made
// for it.
const FailureDirectoryTimeout = "directory_timeout"

// FailureUnavailable is the failure code of a sign-in the signal server
// could not check: it answered with a server error or not at all. That
// says nothing about the password.
const FailureUnavailable = "sign_in_unavailable"

// UnavailableMessage is the answer of the desktop client's and the API's
// sign-ins for it.
const UnavailableMessage = "The server could not check the sign-in. Try again in a moment."

// FailurePasswordSignInOff is a password sign-in while a super admin has
// turned password sign-in off for everyone (PasswordSignInOffKey, A286).
// The password is not looked at.
const FailurePasswordSignInOff = "password_signin_off"

// PasswordSignInOffKey is the server_config key of that switch: "true"
// turns password sign-in off. The server's command line turns it back on
// (neodesk-server password-sign-in on).
const PasswordSignInOffKey = "password_signin_off"

// PasswordSignInOffMessage is the answer of the desktop client's and the
// API's sign-ins while it is off.
const PasswordSignInOffMessage = "Password sign-in is turned off on this server. Sign in with single sign-on or a passkey in the web console (Sign in with NeoDesk in the desktop app)."

// rolePro marks accounts for the RustDesk desktop client only. They sign in
// to the client API (AuthenticateClient), never to the console.
const rolePro = "pro"

// User is the account a sign-in answers with. Its JSON is what the route
// keeps in the session while the second factor is pending.
type User struct {
	ID       store.Int64String
	Username string
	Role     store.NullString
	// PreferredLanguage is NULL when the account has none.
	PreferredLanguage store.NullString
	// TOTPRequired says the sign-in is not finished: the second factor is
	// due.
	TOTPRequired bool
	// TOTPSetupRequired says the sign-in is not finished either: two-factor
	// sign-in is mandatory (TwoFactorRequired) and this local account has
	// none, so it sets it up first. It is not part of the JSON.
	TOTPSetupRequired bool
	// PasswordChangeRequired says the local account must choose a new
	// password before it gets a session (an admin required it, or gave it
	// a temporary password). It is not part of the JSON.
	PasswordChangeRequired bool
	// PasskeySetupRequired says the account's role must sign in with a
	// passkey (PasskeyRequiredFor) and it has none: it adds one before it
	// gets a session. It is not part of the JSON.
	PasskeySetupRequired bool
	// nullPartialToken adds "goPartialToken": null to the JSON. The answer
	// for a local account with two-factor sign-in carries it, and sessions
	// that wait for the second factor store it.
	nullPartialToken bool
}

// MarshalJSON writes {id, username, role, preferred_language,
// totpRequired} and, for a local account with two-factor sign-in,
// "goPartialToken": null.
func (u User) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`{"id":`)
	for i, field := range []struct {
		name  string
		value interface{ MarshalJSON() ([]byte, error) }
	}{
		{"", u.ID},
		{"username", store.NullString{String: u.Username, Valid: true}},
		{"role", u.Role},
		{"preferred_language", u.PreferredLanguage},
	} {
		if i > 0 {
			b.WriteString(`,"` + field.name + `":`)
		}
		raw, err := field.value.MarshalJSON()
		if err != nil {
			return nil, err
		}
		b.Write(raw)
	}
	fmt.Fprintf(&b, `,"totpRequired":%t`, u.TOTPRequired)
	if u.nullPartialToken {
		b.WriteString(`,"goPartialToken":null`)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Outcome is the answer of Authenticate: an account, a refusal with a
// code, or a plain refusal (both empty).
type Outcome struct {
	// User is the account that signed in, nil when sign-in was refused.
	User *User
	// Failure is the code of a refusal that has its own answer:
	// FailureUsernameCollision, FailureProOnly, FailureAccountDisabled,
	// FailureDirectoryTimeout, FailureUnavailable, FailurePasswordSignInOff
	// or FailureTooManyAttempts.
	// Empty otherwise.
	Failure string
}

// IsFailure reports whether the outcome is a refusal with a code.
func (o Outcome) IsFailure() bool { return o.Failure != "" }

// normalizeAuthProvider returns "ldap", "oidc", "saml" or "local" for the
// provider of an account or of the signal server's answer. Anything
// unknown is "local".
func normalizeAuthProvider(provider string) string {
	if provider == "" {
		return providerLocal
	}
	switch value := asciiLower(jsTrim(provider)); value {
	case providerLDAP, providerOIDC, providerSAML, providerSCIM:
		return value
	}
	return providerLocal
}

func isExternalAuthProvider(provider string) bool {
	p := normalizeAuthProvider(provider)
	return p == providerLDAP || p == providerOIDC || p == providerSAML || p == providerSCIM
}

// goAccept is what the signal server answered to a sign-in it accepted.
type goAccept struct {
	// role is the role it reports, empty when it sent none.
	role string
	// provider is its auth_provider, empty when it sent none.
	provider string
	// username is the account it signed in, empty when it sent none: a
	// directory names it by the entry, not by what was typed.
	username string
	// requires2FA says it asks for a second factor.
	requires2FA bool
	// passkeyDue says the credentials are right and the account signs in
	// with a passkey, or adds one first. The server names no role then.
	passkeyDue bool
	// disabled says the credentials are right and the account is
	// disabled: the server signs nobody in.
	disabled bool
	// timedOut says the directory did not answer before the sign-in's
	// deadline: the server signed nobody in and made no account.
	timedOut bool
	// rateLimited says the server refused to check the credentials: too
	// many failed sign-ins from the address.
	rateLimited bool
	// unavailable says the server failed or did not answer.
	unavailable bool
}

// secondStepDue reports whether the server accepted the credentials and
// signed nobody in, since another step is due. Its answer names no role.
func (a *goAccept) secondStepDue() bool { return a.requires2FA || a.passkeyDue }

// tryGoServerAuth asks the signal server to check the credentials. It
// returns nil when the server refuses them.
func (s *Service) tryGoServerAuth(ctx context.Context, username, password string) *goAccept {
	answer := s.goAPI.TryGoServerAuth(ctx, username, password)
	if answer == nil {
		return nil
	}
	if answer.Bool("rate_limited") {
		return &goAccept{rateLimited: true}
	}
	if answer.Bool("unavailable") {
		return &goAccept{unavailable: true}
	}
	accept := &goAccept{requires2FA: answer.Bool("requires2fa"), passkeyDue: answer.Bool("passkey_due"), disabled: answer.Bool("account_disabled"), timedOut: answer.Bool("directory_timeout")}
	if role, ok := answer.Get("role").(string); ok {
		accept.role = role
	}
	if provider, ok := answer.Get("auth_provider").(string); ok {
		accept.provider = provider
	}
	if name, ok := answer.Get("username").(string); ok {
		accept.username = strings.TrimSpace(name)
	}
	return accept
}

// ssoStatus says which single sign-on the signal server has on.
type ssoStatus struct{ ldap, oidc, any bool }

func (s *Service) goSSOStatus(ctx context.Context) ssoStatus {
	status := s.goAPI.GetGoSSOStatus(ctx)
	return ssoStatus{ldap: status.Bool("ldap"), oidc: status.Bool("oidc"), any: status.Bool("any")}
}

// inferAuthProvider is the provider of a new account the signal server
// accepted: the one it names, else the one single sign-on that is on, else
// "local".
func inferAuthProvider(accept *goAccept, sso ssoStatus) string {
	if accept != nil && accept.provider != "" {
		return normalizeAuthProvider(accept.provider)
	}
	if sso.ldap && !sso.oidc {
		return providerLDAP
	}
	if sso.oidc && !sso.ldap {
		return providerOIDC
	}
	return providerLocal
}

// unusablePasswordHash is the hash of a random password nobody knows, for
// accounts that sign in elsewhere.
func (s *Service) unusablePasswordHash(ctx context.Context) (string, error) {
	random, err := s.randomHex(32)
	if err != nil {
		return "", err
	}
	return s.HashPassword(ctx, random)
}

// syncLocalUserFromGo brings the local row in line with what the signal
// server said about the account: provider, role, and the password hash
// when password is given for a local account. An account that turns into
// a directory or single sign-on account gets an unusable hash. A provider
// the answer does not name stays as the row has it, and an answer that asks
// for a second factor or a passkey changes nothing: it names no role.
// It returns the account as it is afterwards.
func (s *Service) syncLocalUserFromGo(ctx context.Context, local *Account, accept *goAccept, password string) (*Account, error) {
	if accept.secondStepDue() {
		return local, nil
	}
	localProvider := normalizeAuthProvider(local.AuthProvider.String)
	provider := localProvider
	if accept.provider != "" {
		provider = normalizeAuthProvider(accept.provider)
	}
	role := accept.role
	if role == "" {
		role = local.Role.String
	}
	var change userSync
	if provider != localProvider {
		change.authProvider = &provider
	}
	if role != "" && role != local.Role.String {
		change.role = &role
	}
	switch {
	case password != "" && provider == providerLocal:
		hash, err := s.HashPassword(ctx, password)
		if err != nil {
			return nil, err
		}
		change.passwordHash = &hash
	case provider != providerLocal && provider != localProvider:
		hash, err := s.unusablePasswordHash(ctx)
		if err != nil {
			return nil, err
		}
		change.passwordHash = &hash
	}
	if change.empty() {
		return local, nil
	}
	if err := syncUserFromGo(ctx, s.db, local.ID.V, change); err != nil {
		return nil, err
	}
	s.log.Info(fmt.Sprintf("[AUTH] Synced '%s' from Go (provider=%s, role=%s)", logName(local.Username), provider, roleText(role, local)))

	updated := *local
	if change.role != nil {
		updated.Role = nullText{String: *change.role, Valid: true}
	}
	switch {
	case change.authProvider != nil:
		updated.AuthProvider = nullText{String: *change.authProvider, Valid: true}
	case local.AuthProvider.String == "":
		updated.AuthProvider = nullText{String: providerLocal, Valid: true}
	}
	return &updated, nil
}

// roleText is how a role prints in a log line: a row without a role
// printed "null".
func roleText(role string, local *Account) string {
	if role == "" && !local.Role.Valid {
		return "null"
	}
	return role
}

// provisionLocalUserFromGo gives a user the signal server accepted a local
// row, with the server's role (else "viewer") and provider. A local
// account gets the hash of the password it signed in with, any other an
// unusable hash. A directory or single sign-on account is named as the
// signal server names it: the name in its answer, else the typed name
// lower-cased and without spaces at the ends.
func (s *Service) provisionLocalUserFromGo(ctx context.Context, username, password string, accept *goAccept, sso ssoStatus) (*Account, error) {
	provider := inferAuthProvider(accept, sso)
	if provider != providerLocal {
		username = strings.ToLower(strings.TrimSpace(username))
		// The server's name for the account, which its own sign-in made a
		// row of: one account, whatever the User name attribute is
		if accept.username != "" {
			username = accept.username
		}
	}
	role := accept.role
	if role == "" {
		role = "viewer"
	}
	var hash string
	var err error
	if provider == providerLocal {
		hash, err = s.HashPassword(ctx, password)
	} else {
		hash, err = s.unusablePasswordHash(ctx)
	}
	if err != nil {
		return nil, err
	}

	user, err := getUserByUsername(ctx, s.db, username)
	if err != nil {
		return nil, err
	}
	if user != nil {
		return s.syncLocalUserFromGo(ctx, user, accept, "")
	}
	if createErr := createUser(ctx, s.db, username, hash, role, provider); createErr != nil {
		// The signal server shares the table and may have made the row in
		// the meantime.
		user, err = getUserByUsername(ctx, s.db, username)
		if err != nil {
			return nil, err
		}
		if user == nil {
			return nil, createErr
		}
		return s.syncLocalUserFromGo(ctx, user, accept, "")
	}

	user, err = getUserByUsername(ctx, s.db, username)
	if err != nil || user == nil {
		return nil, err
	}
	if !user.AuthProvider.Valid || user.AuthProvider.String != provider || !user.Role.Valid || user.Role.String != role {
		if err := syncUserFromGo(ctx, s.db, user.ID.V, userSync{authProvider: &provider, role: &role}); err != nil {
			return nil, err
		}
		user.AuthProvider = nullText{String: provider, Valid: true}
		user.Role = nullText{String: role, Valid: true}
	}
	return user, nil
}

// directoryAccountOf returns the directory account the signal server's
// answer names, nil when it names none or none that exists here.
func (s *Service) directoryAccountOf(ctx context.Context, accept *goAccept) (*Account, error) {
	if accept.username == "" {
		return nil, nil
	}
	user, err := getUserByUsername(ctx, s.db, accept.username)
	if err != nil || user == nil || normalizeAuthProvider(user.AuthProvider.String) != providerLDAP {
		return nil, err
	}
	return user, nil
}

// authSuccessFromUser builds the answer for an account whose credentials
// were accepted. accept is the signal server's answer when it was the one
// that accepted.
func authSuccessFromUser(user *Account, accept *goAccept) *User {
	result := &User{
		ID:                user.ID,
		Username:          user.Username,
		Role:              user.Role,
		PreferredLanguage: user.PreferredLanguage.OrNull(),
	}
	if user.TOTPEnabled.True() {
		result.TOTPRequired = true
		result.nullPartialToken = accept == nil
		return result
	}
	result.TOTPRequired = accept != nil && accept.requires2FA
	return result
}

// finish turns accepted credentials into the outcome and notes the
// sign-in on the row unless the second factor is still due. A disabled
// account is the failure FailureAccountDisabled.
//
// A pro account gets its outcome too, which only AuthenticateClient hands
// on. As on the signal server's port (api, twoFactorSetupDue and
// passkeyDue) the rules that make an account set up a second factor leave
// it out, because the set-up happens in the console; a second factor it has
// and a new password it must choose count. Nothing is noted on its row
// here: the client API does that once the sign-in is complete.
func (s *Service) finish(ctx context.Context, user *Account, accept *goAccept) (Outcome, error) {
	if s.ended(ctx, user) {
		s.log.Info(fmt.Sprintf("[AUTH] Login refused: '%s' is disabled", logName(user.Username)))
		return Outcome{Failure: FailureAccountDisabled}, nil
	}
	result := authSuccessFromUser(user, accept)
	if user.Role.Valid && user.Role.String == rolePro {
		if normalizeAuthProvider(user.AuthProvider.String) == providerLocal {
			policy, err := s.AccountPolicy(ctx, user.ID.V)
			if err != nil {
				return Outcome{}, err
			}
			result.PasswordChangeRequired = policy.MustChangePassword
		}
		return Outcome{User: result}, nil
	}
	// A passkey is a second factor like the app (passkey.go), and a role
	// that must use one adds one first
	factors, err := s.secondFactorsOf(ctx, user)
	if err != nil {
		return Outcome{}, err
	}
	if factors.Passkeys > 0 {
		result.TOTPRequired = true
	}
	result.PasskeySetupRequired = factors.PasskeyRequired && factors.Passkeys == 0
	if accept != nil && accept.passkeyDue && !result.TOTPRequired && !result.PasskeySetupRequired {
		// The server asks for a passkey the row knows nothing of (a change
		// at this moment): nobody signs in without it
		s.log.Warn(fmt.Sprintf("[AUTH] Login refused: the server asks for a passkey of '%s' and none is due here", logName(user.Username)))
		return Outcome{Failure: FailureUnavailable}, nil
	}
	if normalizeAuthProvider(user.AuthProvider.String) == providerLocal {
		policy, err := s.AccountPolicy(ctx, user.ID.V)
		if err != nil {
			return Outcome{}, err
		}
		result.PasswordChangeRequired = policy.MustChangePassword
		if !result.TOTPRequired {
			required := policy.TwoFactorRequired
			if !required {
				if required, err = s.TwoFactorRequired(ctx); err != nil {
					return Outcome{}, err
				}
			}
			// The passkey the role asks for is the second factor then
			result.TOTPSetupRequired = required && !result.PasskeySetupRequired
		}
	}
	if !result.TOTPRequired && !result.TOTPSetupRequired && !result.PasswordChangeRequired && !result.PasskeySetupRequired {
		if err := touchLastLogin(ctx, s.db, user.ID.V); err != nil {
			return Outcome{}, err
		}
	}
	return Outcome{User: result}, nil
}

// Authenticate checks a user name and a password.
//
//   - An account bound to single sign-on (provider "oidc") cannot sign in
//     with a password.
//   - A directory account (provider "ldap") is checked by the signal
//     server every time, and its role and provider are copied from the
//     server's answer. An answer that asks for a second factor or a
//     passkey changes nothing on the row. The account is the one the answer names, when
//     that is another directory account than the typed name's.
//   - A local account is checked against its stored hash. When that fails
//     the signal server is asked, because it may hold a newer hash; if it
//     accepts through a directory or single sign-on, or if the directory
//     alone accepts the password, the outcome is the failure
//     FailureUsernameCollision. A hash the password fits stays as it is,
//     whatever its form.
//   - A name that differs from a directory account's only in letter case
//     or in spaces at the ends signs in to that account: the directory
//     compares names in lower case. For any other account such a name is
//     refused.
//   - An unknown user is refused, unless single sign-on is on or
//     Settings.AutoCreate is set and the signal server accepts the
//     credentials: then a local row is made, for a directory or single
//     sign-on account under the name lower-cased and trimmed. While a
//     second factor is due no row is made: the account is the one the
//     answer names.
//
// An account with the role "pro" is refused: with FailureProOnly when its
// credentials were accepted, plainly otherwise (AuthenticateClient takes
// it). So is a disabled account,
// with FailureAccountDisabled. The outcome's user has
// TOTPRequired set when the second factor is due, TOTPSetupRequired
// when two-factor sign-in is mandatory (for every local account, or for
// this one) and the local account has none yet, and
// PasswordChangeRequired when the local account must choose a new
// password first; only otherwise is the sign-in noted on the row
// (last_login).
//
// Authenticate does not look at lockouts and does not record the attempt:
// CheckBruteForce and RecordAttempt are separate calls.
//
// The signal server's check of the credentials has one deadline
// (api.SignInDeadline): the console's call waits that long, and the signal
// server stops waiting for the directory before it. A directory that took
// too long is the failure FailureDirectoryTimeout, and nothing was made
// for it. A signal server that failed or did not answer is the failure
// FailureUnavailable; for a local account it changes nothing, since the
// password did not fit the stored hash. Once the signal server accepted,
// the console finishes the sign-in also when the request goes away: the
// account may exist there already.
func (s *Service) Authenticate(ctx context.Context, username, password string) (Outcome, error) {
	outcome, err := s.checkCredentials(ctx, username, password)
	if err == nil && outcome.User.isPro() {
		outcome = Outcome{Failure: FailureProOnly}
	}
	if err == nil && outcome.Failure != FailurePasswordSignInOff {
		s.countSignIn(outcome)
	}
	return outcome, err
}

// AuthenticateClient is Authenticate for the sign-in of the client API
// (POST /api/login), which gives an access token and no console session.
// It is the one sign-in that takes a pro account.
func (s *Service) AuthenticateClient(ctx context.Context, username, password string) (Outcome, error) {
	outcome, err := s.checkCredentials(ctx, username, password)
	if err == nil && outcome.Failure != FailurePasswordSignInOff {
		s.countSignIn(outcome)
	}
	return outcome, err
}

// isPro reports whether the account is for the client API only.
func (u *User) isPro() bool {
	return u != nil && u.Role.Valid && u.Role.String == rolePro
}

// checkCredentials checks the name and the password, unless password
// sign-in is off. Its outcome can hold a pro account.
func (s *Service) checkCredentials(ctx context.Context, username, password string) (Outcome, error) {
	if off, err := s.PasswordSignInOff(ctx); err != nil {
		return Outcome{}, err
	} else if off {
		return Outcome{Failure: FailurePasswordSignInOff}, nil
	}
	return s.authenticate(ctx, username, password)
}

// authenticate is checkCredentials with password sign-in on.
func (s *Service) authenticate(ctx context.Context, username, password string) (Outcome, error) {
	if jsTrim(username) == "" {
		quoted, _ := store.NullString{String: username, Valid: true}.MarshalJSON()
		s.log.Info("[AUTH] Rejected authenticate() with empty/invalid username: " + string(quoted))
		return Outcome{}, nil
	}

	sso := s.goSSOStatus(ctx)
	user, err := getUserByUsername(ctx, s.db, username)
	if err != nil {
		return Outcome{}, err
	}
	if user == nil {
		// A directory compares names in lower case: another spelling of a
		// directory account's name is that account
		if user, err = directoryAccountNamed(ctx, s.db, username); err != nil {
			return Outcome{}, err
		}
	}
	if user == nil {
		// Another spelling of any other account would sign in as a second
		// account
		other, err := otherSpellingExists(ctx, s.db, username)
		if err != nil {
			return Outcome{}, err
		}
		if other {
			s.log.Info(fmt.Sprintf("[AUTH] Login failed: '%s' is another spelling of an existing account", logName(username)))
			return Outcome{}, nil
		}
		return s.authenticateUnknown(ctx, username, password, sso)
	}

	switch normalizeAuthProvider(user.AuthProvider.String) {
	case providerOIDC, providerSAML, providerSCIM:
		s.log.Info(fmt.Sprintf("[AUTH] Login failed: '%s' is an SSO account (password login not allowed)", logName(username)))
		return Outcome{}, nil
	case providerLDAP:
		accept := s.tryGoServerAuth(ctx, username, password)
		if accept == nil {
			s.log.Info(fmt.Sprintf("[AUTH] Login failed: LDAP credentials rejected for '%s'", logName(username)))
			return Outcome{}, nil
		}
		if accept.rateLimited {
			s.log.Info(fmt.Sprintf("[AUTH] Login refused: too many failed sign-ins for '%s' at the server", logName(username)))
			return Outcome{Failure: FailureTooManyAttempts}, nil
		}
		if accept.timedOut {
			return s.directoryTimeout(username), nil
		}
		if accept.unavailable {
			return s.unavailable(username), nil
		}
		ctx = context.WithoutCancel(ctx)
		if accept.disabled {
			s.log.Info(fmt.Sprintf("[AUTH] Login refused: '%s' is disabled", logName(username)))
			return Outcome{Failure: FailureAccountDisabled}, nil
		}
		if named, err := s.directoryAccountOf(ctx, accept); err != nil {
			return Outcome{}, err
		} else if named != nil {
			user = named
		}
		s.log.Info(fmt.Sprintf("[AUTH] Go server accepted LDAP login for '%s' — syncing local account", logName(username)))
		user, err = s.syncLocalUserFromGo(ctx, user, accept, "")
		if err != nil {
			return Outcome{}, err
		}
		return s.finish(ctx, user, accept)
	}
	return s.authenticateLocal(ctx, user, username, password, sso)
}

// authenticateLocal is the sign-in of a local account.
func (s *Service) authenticateLocal(ctx context.Context, user *Account, username, password string, sso ssoStatus) (Outcome, error) {
	hashType := "unknown"
	switch {
	case isPBKDF2Hash(user.PasswordHash.String):
		hashType = "PBKDF2"
	case strings.HasPrefix(user.PasswordHash.String, "$2"):
		hashType = "bcrypt"
	}
	s.log.Info(fmt.Sprintf("[AUTH] Verifying password for '%s' (hash type: %s, length: %d)",
		logName(username), hashType, utf16Len(user.PasswordHash.String)))

	if !user.PasswordHash.Valid {
		return Outcome{}, errNoHash
	}
	valid, err := s.VerifyPassword(ctx, password, user.PasswordHash.String)
	if err != nil {
		return Outcome{}, err
	}

	if !valid {
		accept := s.tryGoServerAuth(ctx, username, password)
		// The local password was wrong; a server that would not or could
		// not check it changes nothing about that, and the attempt counts
		if accept != nil && (accept.rateLimited || accept.unavailable) {
			accept = nil
		}
		if accept != nil && !accept.timedOut {
			ctx = context.WithoutCancel(ctx)
		}
		switch {
		case accept != nil && accept.timedOut:
			return s.directoryTimeout(username), nil
		case accept != nil && accept.disabled:
			s.log.Info(fmt.Sprintf("[AUTH] Login refused: '%s' is disabled", logName(username)))
			return Outcome{Failure: FailureAccountDisabled}, nil
		case accept != nil:
			// A local account is never turned into a directory or single
			// sign-on account by a sign-in.
			if isExternalAuthProvider(accept.provider) {
				s.log.Info(fmt.Sprintf("[AUTH] Login blocked: username collision for local '%s' (Go provider=%s)",
					logName(username), normalizeAuthProvider(accept.provider)))
				return Outcome{Failure: FailureUsernameCollision}, nil
			}
			s.log.Info(fmt.Sprintf("[AUTH] Go server accepted password for local '%s' — syncing hash", logName(username)))
			user, err = s.syncLocalUserFromGo(ctx, user, accept, password)
			if err != nil {
				return Outcome{}, err
			}
		case sso.ldap && s.goAPI.TryLDAPVerifyOnGo(ctx, username, password):
			s.log.Info(fmt.Sprintf("[AUTH] Login blocked: username collision for local '%s' (LDAP credentials valid)", logName(username)))
			return Outcome{Failure: FailureUsernameCollision}, nil
		default:
			s.log.Info(fmt.Sprintf("[AUTH] Login failed: password mismatch for '%s' (hash type: %s)", logName(username), hashType))
			return Outcome{}, nil
		}
	} else {
		s.log.Info(fmt.Sprintf("[AUTH] Login successful for '%s'", logName(username)))
	}
	return s.finish(ctx, user, nil)
}

// authenticateUnknown is the sign-in of a name without a local row.
func (s *Service) authenticateUnknown(ctx context.Context, username, password string, sso ssoStatus) (Outcome, error) {
	// The compare keeps an unknown name as slow as a wrong password.
	if _, err := s.VerifyPassword(ctx, password, s.dummy); err != nil {
		return Outcome{}, err
	}

	if s.set.AutoCreate || sso.any {
		if accept := s.tryGoServerAuth(ctx, username, password); accept != nil && accept.timedOut {
			return s.directoryTimeout(username), nil
		} else if accept != nil && accept.unavailable {
			return s.unavailable(username), nil
		} else if accept != nil && accept.rateLimited {
			s.log.Info(fmt.Sprintf("[AUTH] Login refused: too many failed sign-ins for '%s' at the server", logName(username)))
			return Outcome{Failure: FailureTooManyAttempts}, nil
		} else if accept != nil && accept.disabled {
			return Outcome{Failure: FailureAccountDisabled}, nil
		} else if accept != nil {
			ctx = context.WithoutCancel(ctx)
			if accept.secondStepDue() {
				// The account has a second factor or needs a passkey, so it
				// exists: under the name the server gives it, never under
				// the typed one
				named, err := s.directoryAccountOf(ctx, accept)
				if err != nil {
					return Outcome{}, err
				}
				if named == nil {
					s.log.Warn(fmt.Sprintf("[AUTH] Login failed: the server asks for the second factor of '%s' and names no account that exists here", logName(username)))
					return Outcome{}, nil
				}
				return s.finish(ctx, named, accept)
			}
			reason := "OIDC enabled on Go server"
			switch {
			case s.set.AutoCreate:
				reason = "NEODESK_AUTH_AUTOCREATE=true"
			case sso.ldap && sso.oidc:
				reason = "LDAP+OIDC enabled on Go server"
			case sso.ldap:
				reason = "LDAP enabled on Go server"
			}
			s.log.Info(fmt.Sprintf("[AUTH] Go server accepted credentials for '%s' — provisioning local user (%s)", logName(username), reason))
			created, err := s.provisionLocalUserFromGo(ctx, username, password, accept, sso)
			if err != nil {
				return Outcome{}, err
			}
			if created != nil {
				return s.finish(ctx, created, accept)
			}
		}
	}
	s.log.Info(fmt.Sprintf("[AUTH] Login failed: user '%s' not found in database", logName(username)))
	return Outcome{}, nil
}

// directoryTimeout is the outcome of a sign-in whose directory did not
// answer in time.
func (s *Service) directoryTimeout(username string) Outcome {
	s.log.Info(fmt.Sprintf("[AUTH] Login failed: the directory did not answer for '%s' in time", logName(username)))
	return Outcome{Failure: FailureDirectoryTimeout}
}

// unavailable is the outcome of a sign-in the signal server could not
// check.
func (s *Service) unavailable(username string) Outcome {
	s.log.Warn(fmt.Sprintf("[AUTH] Login failed: the server could not check the sign-in of '%s'", logName(username)))
	return Outcome{Failure: FailureUnavailable}
}

// logName is a user name as the sign-in log lines print it: shortened to
// its first and last character, so the log does not hold the account
// names people sign in with.
func logName(username string) string { return auditlog.RedactUsername(username) }
