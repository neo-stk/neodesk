package authn

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Access tokens of the RustDesk client API: 32 random bytes as 64
// lower-case hex characters. A row keeps only the token's SHA-256, by
// which every lookup finds it.

// accessTokenLength is the length a presented token must have, in UTF-16
// units.
const accessTokenLength = 64

// HashAccessToken is the hash an access token is stored and looked up by:
// the SHA-256 of its UTF-8 bytes in lower-case hex.
func HashAccessToken(token string) string {
	return store.HashAccessToken(toWellFormed(token))
}

// GenerateSignInToken issues an account's token for a sign-in of a client.
// It first revokes the user's tokens with the same client UUID (the client
// id plays no part in that; an empty UUID revokes the tokens that have
// none). The token lasts TokenExpiryDays days. It is an account's token
// whatever client id it stores: it never proves a device.
func (s *Service) GenerateSignInToken(ctx context.Context, userID int64, clientID, clientUUID, ip string) (string, error) {
	if err := revokeUserClientTokens(ctx, s.db, userID, clientUUID); err != nil {
		return "", err
	}
	return s.IssueAccessToken(ctx, userID, clientID, clientUUID, ip)
}

// IssueDeviceToken issues a device token: a token the console gives a
// device it admitted (an approved registration, a join with an invite, an
// agent template, the proof of its key), bound to its id, which the device
// guards (RequireDeviceToken, VerifyDeviceWSAuth) accept. It is stored in
// device_tokens the way the API server stores the one it issues at an
// enrollment (created_by "system"), on behalf of no account, so deleting
// an account ends none. It ends the device tokens the device had, the
// console's and the server's. The row keeps only the token's hash and its
// first eight characters, and note says where it was issued. The token
// does not expire by time: a delete, a ban, a change of the device's id
// and the next token issued for the device end it. A database without the
// signal server's device_tokens issues none: the token is "".
func (s *Service) IssueDeviceToken(ctx context.Context, deviceID, note string) (string, error) {
	if !IsDeviceID(deviceID) {
		return "", fmt.Errorf("device token: %q is no device id", deviceID)
	}
	token, err := s.randomHex(32)
	if err != nil {
		return "", fmt.Errorf("device token: %w", err)
	}
	if err := revokeDeviceTokens(ctx, s.db, deviceID); err != nil {
		return "", err
	}
	if err := createServerDeviceToken(ctx, s.db, deviceID, token, note); err != nil {
		if missingTable(s.db, err) {
			return "", nil
		}
		return "", err
	}
	return token, nil
}

// RevokeDeviceTokens revokes the device tokens issued for the device, for
// a device that is banned or removed. The tokens of accounts stay.
func (s *Service) RevokeDeviceTokens(ctx context.Context, deviceID string) error {
	if err := revokeDeviceTokens(ctx, s.db, deviceID); err != nil {
		return err
	}
	if f, _ := s.onDeviceTokensRevoked.Load().(func(string)); f != nil {
		f(deviceID)
	}
	return nil
}

// OnDeviceTokensRevoked names what happens after RevokeDeviceTokens: the
// console tells its chat, which closes the device's sockets (L539).
func (s *Service) OnDeviceTokensRevoked(f func(deviceID string)) {
	s.onDeviceTokensRevoked.Store(f)
}

// TokenExpiryDays is how many days a new account's token lasts.
func (s *Service) TokenExpiryDays() int { return int(s.tokenDays.Load()) }

// SetTokenExpiryDays changes how long new accounts' tokens last, from the
// text of the setting as API_TOKEN_EXPIRY_DAYS is read: its whole number,
// or 7 when it has none or the number is 0.
func (s *Service) SetTokenExpiryDays(text string) {
	s.tokenDays.Store(int64(intOr(text, DefaultTokenExpiryDays)))
}

// DefaultTokenExpiryDays is how long a token lasts when neither the
// Session duration nor API_TOKEN_EXPIRY_DAYS says.
const DefaultTokenExpiryDays = 7

// TokenExpiryEnv is the variable of TokenExpiryDays.
const TokenExpiryEnv = "API_TOKEN_EXPIRY_DAYS"

// ValidTokenExpiryDays reports whether text is a Session duration the
// Sign-in tab saves: a whole number of days from 1 to 365.
func ValidTokenExpiryDays(text string) bool {
	n, err := strconv.Atoi(strings.TrimSpace(text))
	return err == nil && n >= 1 && n <= 365
}

// SessionDurationKey is the server setting the Session duration of the
// Sign-in tab is saved in.
const SessionDurationKey = "client_session_expiry_days"

// TokenLifetimeDays is how many days a token issued now lasts: the Session
// duration saved on the Sign-in tab, read from the server's settings at
// each issue, as the API port reads it; TokenExpiryDays
// (API_TOKEN_EXPIRY_DAYS, or the last save) only while nothing valid is
// saved. Reading it at the start alone left the console's client API at
// its environment's 7 days after a restart (L354).
func (s *Service) TokenLifetimeDays(ctx context.Context) int {
	days, _ := s.TokenLifetimeSaved(ctx)
	return days
}

// TokenLifetimeSaved is TokenLifetimeDays and whether the saved Session
// duration decides it (else TokenExpiryDays does).
func (s *Service) TokenLifetimeSaved(ctx context.Context) (days int, saved bool) {
	var value string
	if err := s.db.QueryRow(ctx, `SELECT value FROM server_config WHERE key = ?`, SessionDurationKey).Scan(&value); err == nil && ValidTokenExpiryDays(value) {
		n, _ := strconv.Atoi(strings.TrimSpace(value))
		return n, true
	}
	return s.TokenExpiryDays(), false
}

// IssueAccessToken issues an account's token for a sign-in and revokes
// none. It is for a sign-in whose request names no client UUID at all:
// nothing is revoked, and the token is stored with an empty UUID.
func (s *Service) IssueAccessToken(ctx context.Context, userID int64, clientID, clientUUID, ip string) (string, error) {
	expires := s.now().Add(time.Duration(s.TokenLifetimeDays(ctx)) * 24 * time.Hour)
	return s.issue(ctx, TokenKindAccount, userID, clientID, clientUUID, ip, expires)
}

// issue stores a new token of the kind that expires at expires and returns
// it.
func (s *Service) issue(ctx context.Context, kind string, userID int64, clientID, clientUUID, ip string, expires time.Time) (string, error) {
	token, err := s.randomHex(32)
	if err != nil {
		return "", fmt.Errorf("access token: %w", err)
	}
	if err := createAccessToken(ctx, s.db, kind, token, userID, clientID, clientUUID, s.expiryText(expires), ip); err != nil {
		return "", err
	}
	return token, nil
}

// TokenUser is the account behind an access token.
type TokenUser struct {
	ID         store.Int64String `json:"id"`
	Username   string            `json:"username"`
	Role       store.NullString  `json:"role"`
	ClientID   store.NullString  `json:"clientId"`
	ClientUUID store.NullString  `json:"clientUuid"`
}

// ValidateAccessToken returns the account a token belongs to and notes the
// use on the token. It is nil for a token that is not 64 characters long,
// unknown, revoked or expired, for a device token, which is no account's
// sign-in, and for a token whose account is gone or disabled.
func (s *Service) ValidateAccessToken(ctx context.Context, token string) (*TokenUser, error) {
	if httpx.JSLength(toWellFormed(token)) != accessTokenLength {
		return nil, nil
	}
	record, err := getAccessToken(ctx, s.db, token)
	if err != nil || record == nil || record.IsDeviceToken() {
		return nil, err
	}
	user, err := getUserByID(ctx, s.db, record.UserID.V)
	if err != nil || user == nil || s.AccountEnded(ctx, user) {
		return nil, err
	}
	if err := s.noteTokenUse(ctx, token, record); err != nil {
		return nil, err
	}
	return &TokenUser{
		ID:         user.ID,
		Username:   user.Username,
		Role:       user.Role,
		ClientID:   record.ClientID,
		ClientUUID: record.ClientUUID,
	}, nil
}

// The server settings of the client sessions besides the Session
// duration (SessionDurationKey), which the API port applies too
// (api/client_sessions.go): Extend session on activity, and the Maximum
// session lifetime in days from the sign-in.
const (
	SessionSlidingKey = "client_session_sliding"
	SessionMaxDaysKey = "client_session_max_days"
	// DefaultSessionMaxDays is the Maximum session lifetime when none is
	// saved
	DefaultSessionMaxDays = 30
)

// sessionSliding reports whether a client's use extends its session:
// the saved Extend session on activity, on when none is saved.
func (s *Service) sessionSliding(ctx context.Context) (bool, error) {
	value, err := s.ServerConfig(ctx, SessionSlidingKey)
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "0", "false", "no", "off":
		return false, nil
	}
	return true, nil
}

// sessionMaxDays is the saved Maximum session lifetime, 1 to 365 days,
// else DefaultSessionMaxDays.
func (s *Service) sessionMaxDays(ctx context.Context) (int, error) {
	value, err := s.ServerConfig(ctx, SessionMaxDaysKey)
	if err != nil {
		return 0, err
	}
	if ValidTokenExpiryDays(value) {
		n, _ := strconv.Atoi(strings.TrimSpace(value))
		return n, nil
	}
	return DefaultSessionMaxDays, nil
}

// noteTokenUse notes the use of an account's token. With Extend session on
// activity on, as the API port does for its client sessions, the token
// then lasts the Session duration from now, but no longer than the Maximum
// session lifetime from its sign-in; with it off only the use is noted.
func (s *Service) noteTokenUse(ctx context.Context, token string, record *AccessToken) error {
	sliding, err := s.sessionSliding(ctx)
	if err != nil {
		return err
	}
	if !sliding {
		return touchAccessToken(ctx, s.db, token)
	}
	maxDays, err := s.sessionMaxDays(ctx)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	created, ok := record.CreatedAt.Instant()
	if !ok {
		created = now
	}
	expires := now.Add(time.Duration(s.TokenLifetimeDays(ctx)) * 24 * time.Hour)
	if deadline := created.Add(time.Duration(maxDays) * 24 * time.Hour); expires.After(deadline) {
		expires = deadline
	}
	return slideAccessToken(ctx, s.db, token, s.expiryText(expires))
}

// RevokeClientTokens revokes the user's tokens with the client UUID when
// both the client id and the UUID are given, and all of the user's tokens
// otherwise.
func (s *Service) RevokeClientTokens(ctx context.Context, userID int64, clientID, clientUUID string) error {
	if clientID != "" && clientUUID != "" {
		return revokeUserClientTokens(ctx, s.db, userID, clientUUID)
	}
	return revokeAllUserTokens(ctx, s.db, userID)
}

// RevokeClientUUIDTokens revokes the user's tokens with this client UUID,
// an empty one included. The client API's sign-in revokes this way for a
// UUID the request names in any form (db.revokeUserClientTokens).
func (s *Service) RevokeClientUUIDTokens(ctx context.Context, userID int64, clientUUID string) error {
	return revokeUserClientTokens(ctx, s.db, userID, clientUUID)
}

// LookupAccessToken returns the row of a live access token, found by the
// token's hash, or nil. The device routes that check tokens themselves use
// it.
func (s *Service) LookupAccessToken(ctx context.Context, token string) (*AccessToken, error) {
	return getAccessToken(ctx, s.db, token)
}

// TouchAccessToken notes the use of a token on its row.
func (s *Service) TouchAccessToken(ctx context.Context, token string) error {
	return touchAccessToken(ctx, s.db, token)
}
