package authn

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/passkeys"
)

// Passkeys and security keys (console/passkeys) count wherever the code
// of the authenticator app counts:
//
//   - An account with a passkey has a second factor, like one with the
//     app: its password sign-in asks for one of them (SecondFactorDue).
//   - Where a signed-in person confirms a sensitive action with a code of
//     the app (Sign in as, new recovery codes, the actions that ask for a
//     fresh second factor), a passkey works too: the browser runs a
//     confirmation with the passkey, the console hands out a proof that
//     works once for a short time (IssuePasskeyProof), and the proof goes
//     where the code would go. VerifyTOTPCode accepts it.
//   - An admin can require a phishing-resistant factor for roles
//     (PasskeyRequiredRolesKey): accounts of those roles sign in with a
//     passkey, and the app's code is refused for them.

// PasskeyProofPrefix starts every proof, so a proof is never taken for a
// code of the app and the other way round.
const PasskeyProofPrefix = "passkey:"

// PasskeyProofLifetime is how long a proof works after the passkey
// confirmed the person.
const PasskeyProofLifetime = 2 * time.Minute

// The keys in the server's configuration (server_config).
const (
	// PasskeySignInKey: "false" turns the sign-in with a passkey and no
	// password off (Settings, Sign-in). Passkeys stay a second factor.
	PasskeySignInKey = "passkey_signin"
	// PasskeyRequiredRolesKey: a JSON list of the roles whose accounts
	// must sign in with a passkey or security key.
	PasskeyRequiredRolesKey = "passkey_required_roles"
)

// The answer of a desktop client's or the API's password sign-in for an
// account that signs in with a passkey: those sign-ins can't ask for one.
const (
	PasskeyDueCode    = "passkey_required"
	PasskeyDueMessage = "This account signs in with a passkey or security key. Sign in through the web console instead (Sign in with NeoDesk in the desktop app)."
)

func passkeyProofKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "passkeyproof:" + hex.EncodeToString(sum[:])
}

// IssuePasskeyProof returns a proof that the account's person confirmed
// with a passkey just now. It works once, for PasskeyProofLifetime, and
// only for this account.
func (s *Service) IssuePasskeyProof(ctx context.Context, userID int64) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := PasskeyProofPrefix + base64.RawURLEncoding.EncodeToString(raw)
	if err := s.kv.Set(ctx, passkeyProofKey(token), strconv.FormatInt(userID, 10), PasskeyProofLifetime); err != nil {
		return "", fmt.Errorf("store the passkey proof: %w", err)
	}
	return token, nil
}

// usePasskeyProof takes a proof: true when it was issued for the account
// and not used yet. A proof of another account is used up all the same.
func (s *Service) usePasskeyProof(ctx context.Context, userID int64, token string) (bool, error) {
	if len(token) > 100 {
		return false, nil
	}
	owner, ok, err := s.kv.Take(ctx, passkeyProofKey(token))
	if err != nil || !ok {
		return false, err
	}
	return owner == strconv.FormatInt(userID, 10), nil
}

// IsPasskeyProof reports whether a code is a passkey proof rather than a
// code of the app.
func IsPasskeyProof(code string) bool { return strings.HasPrefix(code, PasskeyProofPrefix) }

// PasskeyCount is the number of passkeys of the account.
func (s *Service) PasskeyCount(ctx context.Context, userID int64) (int, error) {
	return passkeys.Count(ctx, s.db, userID)
}

// configValue reads a key of the server's configuration; "" when it is
// not set or the table does not exist.
func (s *Service) configValue(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRow(ctx, `SELECT value FROM server_config WHERE key = ?`, key).Scan(&value)
	switch {
	case err == nil:
		return value, nil
	case errors.Is(err, sql.ErrNoRows), noTable(s.db, err):
		return "", nil
	}
	return "", fmt.Errorf("read %s: %w", key, err)
}

// ServerConfig reads a key of the server's configuration; "" when it is
// not set.
func (s *Service) ServerConfig(ctx context.Context, key string) (string, error) {
	return s.configValue(ctx, key)
}

// AccountEnded reports whether the account may not sign in: disabled, or
// past its end date.
func (s *Service) AccountEnded(ctx context.Context, user *Account) bool { return s.ended(ctx, user) }

// PasswordSignInOff reports whether a super admin turned password
// sign-in off for everyone.
func (s *Service) PasswordSignInOff(ctx context.Context) (bool, error) {
	v, err := s.configValue(ctx, PasswordSignInOffKey)
	return v == "true", err
}

// PasskeySignInAllowed reports whether a passkey may sign in without a
// password. It is on unless an admin turned it off.
func (s *Service) PasskeySignInAllowed(ctx context.Context) (bool, error) {
	v, err := s.configValue(ctx, PasskeySignInKey)
	return v != "false", err
}

// ParsePasskeyRoles reads the stored list of roles: known roles only, in
// the order given, each once. Text that is not a JSON list is no role.
func ParsePasskeyRoles(value string) []string {
	var list []string
	out := []string{}
	if json.Unmarshal([]byte(value), &list) != nil {
		return out
	}
	seen := map[string]bool{}
	for _, role := range list {
		if !PasskeyRoleChoice(role) || seen[role] {
			continue
		}
		seen[role] = true
		out = append(out, role)
	}
	return out
}

// PasskeyRoleChoice reports whether a role may be named in the list: the
// console's roles that sign in to it, the custom roles included.
func PasskeyRoleChoice(role string) bool { return auth.PasskeyRoleChoice(role) }

// PasskeyRequiredRoles returns the roles that must sign in with a passkey.
func (s *Service) PasskeyRequiredRoles(ctx context.Context) ([]string, error) {
	v, err := s.configValue(ctx, PasskeyRequiredRolesKey)
	if err != nil {
		return nil, err
	}
	return ParsePasskeyRoles(v), nil
}

// PasskeyRequiredFor reports whether accounts of the role must sign in
// with a passkey. The old role "admin" is the super admin.
func (s *Service) PasskeyRequiredFor(ctx context.Context, role string) (bool, error) {
	roles, err := s.PasskeyRequiredRoles(ctx)
	if err != nil {
		return false, err
	}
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

// SecondFactors is what an account can give as its second factor.
type SecondFactors struct {
	// TOTP: the authenticator app.
	TOTP bool `json:"totp"`
	// Passkeys is the number of passkeys and security keys.
	Passkeys int `json:"passkeys"`
	// Recovery: unused recovery codes are left.
	Recovery bool `json:"recovery"`
	// PasskeyRequired: the account's role must use a passkey; once it has
	// one, the app's code does not count.
	PasskeyRequired bool `json:"passkey_required"`
}

// Any reports whether the account has a second factor.
func (f SecondFactors) Any() bool { return f.Passkeys > 0 || f.TOTP }

// TOTPAccepted reports whether the app's code is taken.
func (f SecondFactors) TOTPAccepted() bool { return f.TOTP && !(f.PasskeyRequired && f.Passkeys > 0) }

// Methods lists the ways the account can give its second factor now, in
// the order the sign-in page offers them.
func (f SecondFactors) Methods() []string {
	out := []string{}
	if f.Passkeys > 0 {
		out = append(out, "passkey")
	}
	if f.TOTPAccepted() {
		out = append(out, "totp")
	}
	if f.Recovery {
		out = append(out, "recovery")
	}
	return out
}

// SecondFactorsOf returns what the account can give as its second factor.
func (s *Service) SecondFactorsOf(ctx context.Context, userID int64) (SecondFactors, error) {
	user, err := getUserByID(ctx, s.db, userID)
	if err != nil || user == nil {
		return SecondFactors{}, err
	}
	return s.secondFactorsOf(ctx, user)
}

func (s *Service) secondFactorsOf(ctx context.Context, user *Account) (SecondFactors, error) {
	var f SecondFactors
	var err error
	f.TOTP = user.TOTPEnabled.True() && user.TOTPSecret.String != ""
	if f.Passkeys, err = s.PasskeyCount(ctx, user.ID.V); err != nil {
		return f, err
	}
	if f.PasskeyRequired, err = s.PasskeyRequiredFor(ctx, user.Role.String); err != nil {
		return f, err
	}
	var codes []any
	f.Recovery = (f.TOTP || f.Passkeys > 0) && json.Unmarshal([]byte(user.TOTPRecoveryCodes.String), &codes) == nil && len(codes) > 0
	return f, nil
}

// NewRecoveryCodes gives the account 8 new recovery codes and returns
// them, for an account that just got its first second factor with a
// passkey (the app's set-up makes them in VerifyAndEnableTOTP). Only the
// hashes are stored.
func (s *Service) NewRecoveryCodes(ctx context.Context, userID int64) ([]string, error) {
	codes, err := auth.GenerateRecoveryCodesFrom(s.rand)
	if err != nil {
		return nil, fmt.Errorf("recovery codes: %w", err)
	}
	hashes, err := auth.HashRecoveryCodesCost(codes, s.recoveryCost)
	if err != nil {
		return nil, fmt.Errorf("hash the recovery codes: %w", err)
	}
	if err := setRecoveryCodes(ctx, s.db, userID, hashes); err != nil {
		return nil, err
	}
	return codes, nil
}
