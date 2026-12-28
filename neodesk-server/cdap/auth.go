package cdap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// handleAuth reads the initial "auth" message from the client, validates
// credentials, and returns a DeviceConn on success.
func (g *Gateway) handleAuth(ctx context.Context, conn *websocket.Conn, clientIP string) (*DeviceConn, error) {
	msg, err := readMessage(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("read auth message: %w", err)
	}
	if msg.Type != "auth" {
		return nil, fmt.Errorf("expected 'auth' message, got '%s'", msg.Type)
	}

	var payload AuthPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return nil, fmt.Errorf("invalid auth payload: %w", err)
	}

	// Rate limit check for this IP
	if g.limiter != nil && !g.limiter.Allow(clientIP) {
		g.auditAction("cdap_auth_ratelimited", clientIP, map[string]string{
			"method": payload.Method,
		})
		return nil, fmt.Errorf("rate limit exceeded")
	}

	var username, role string
	var signedIn func() (string, error)

	switch payload.Method {
	case "user_password":
		u, r, authErr := g.authUserPassword(ctx, payload, clientIP)
		if authErr != nil {
			return nil, authErr
		}
		username, role, signedIn = u, r, g.accountSignedIn(u, time.Now())

	case "api_key":
		u, r, authErr := g.authAPIKey(payload, clientIP)
		if authErr != nil {
			return nil, authErr
		}
		username, role, signedIn = u, r, g.keySignedIn(payload.Key)

	case "device_token":
		u, r, authErr := g.authDeviceToken(payload, clientIP)
		if authErr != nil {
			return nil, authErr
		}
		username, role, signedIn = u, r, g.tokenSignedIn(payload.Token, payload.DeviceID)

	default:
		return nil, fmt.Errorf("unsupported auth method: %s", payload.Method)
	}

	// A device token registers its own device. An account or an API key
	// names the device it registers, which enrolls a device: that needs
	// enrollment.approve.
	if payload.Method != "device_token" {
		if err := g.mayEnroll(role); err != nil {
			g.auditAction("cdap_auth_failed", clientIP, map[string]string{
				"username": username,
				"method":   payload.Method,
				"reason":   "no enrollment.approve",
			})
			return nil, err
		}
	}

	// Generate session token
	sessionID, _ := auth.GenerateRandomString(16)

	// The token of this connection, for its token_refresh. It is no sign-in
	// to the API.
	token, err := g.jwt.GenerateCDAP(username, role)
	if err != nil {
		return nil, fmt.Errorf("generate token: %w", err)
	}

	dc := &DeviceConn{
		ID:                payload.DeviceID,
		Username:          username,
		Role:              role,
		ClientIP:          clientIP,
		conn:              conn,
		Token:             token,
		TokenExpiry:       time.Now().Add(g.jwt.Expiry()),
		SessionID:         sessionID,
		signedIn:          signedIn,
		ConnectedAt:       time.Now(),
		LastHeartbeat:     time.Now(),
		HeartbeatInterval: 15, // default, updated after manifest registration
	}

	// Send auth_result
	result := AuthResult{
		Success:      true,
		Token:        token,
		Role:         role,
		DeviceID:     payload.DeviceID,
		SessionToken: sessionID,
	}
	if err := sendMessage(ctx, conn, "auth_result", result); err != nil {
		return nil, fmt.Errorf("send auth_result: %w", err)
	}

	g.auditAction("cdap_auth_success", clientIP, map[string]string{
		"device_id": payload.DeviceID,
		"username":  username,
		"role":      role,
		"method":    payload.Method,
	})

	log.Printf("[cdap] Authenticated %s (user=%s, role=%s, method=%s, ip=%s)",
		payload.DeviceID, username, role, payload.Method, clientIP)

	return dc, nil
}

var errNoEnroll = errors.New("registering a device with this sign-in needs the enrollment.approve permission")

// mayEnroll refuses a role that does not hold enrollment.approve, as the
// permission check decides it; no check or a failed lookup refuses.
func (g *Gateway) mayEnroll(role string) error {
	pc := g.perms.Load()
	if pc == nil {
		return errNoEnroll
	}
	ok, err := pc.RoleHasPermission(role, auth.PermEnrollmentApprove)
	if err != nil {
		log.Printf("[cdap] permission lookup for role %q failed: %v", role, err)
		return errNoEnroll
	}
	if !ok {
		return errNoEnroll
	}
	return nil
}

// Failed password sign-ins: after maxFailedSignIns within
// failedSignInWindow for an account, or from an address, every sign-in of
// it is refused until the window has moved on, as the API's login limits.
const (
	maxFailedSignIns   = 5
	failedSignInWindow = 5 * time.Minute
)

// authUserPassword signs an account in with its password, by the API's rules
// (SetPasswordSignIn).
func (g *Gateway) authUserPassword(ctx context.Context, p AuthPayload, clientIP string) (string, string, error) {
	if p.Username == "" || p.Password == "" {
		return "", "", fmt.Errorf("username and password required")
	}
	account, address := "user:"+strings.ToLower(p.Username), "ip:"+clientIP
	if g.signins.IsBlocked(account) || g.signins.IsBlocked(address) {
		g.auditAction("cdap_auth_failed", clientIP, map[string]string{
			"username": p.Username,
			"reason":   "too many failed sign-ins",
		})
		return "", "", fmt.Errorf("too many failed sign-ins, try again later")
	}
	signIn := g.passwordSignIn
	if signIn == nil {
		return "", "", fmt.Errorf("password sign-in is not available on this port")
	}
	user, wrong, err := signIn(ctx, p.Username, p.Password, p.TOTPCode, clientIP)
	if err != nil {
		if wrong {
			g.signins.Allow(account)
			g.signins.Allow(address)
		}
		g.auditAction("cdap_auth_failed", clientIP, map[string]string{
			"username": p.Username,
			"reason":   err.Error(),
		})
		return "", "", err
	}
	return user.Username, user.Role, nil
}

// errSignedOut is a credential that no longer signs in.
var errSignedOut = errors.New("the sign-in of this connection has ended")

// accountSignedIn is DeviceConn.signedIn for an account's password: the
// account still exists, isn't disabled and has the credentials it had at
// since, the end of the sign-in (which may store the password's hash anew).
func (g *Gateway) accountSignedIn(username string, since time.Time) func() (string, error) {
	return func() (string, error) {
		user, err := g.db.GetUser(username)
		if err != nil {
			return "", err
		}
		if user == nil || user.Disabled || since.Unix() < user.CredentialsChangedAt {
			return "", errSignedOut
		}
		return user.Role, g.mayEnroll(user.Role)
	}
}

// keySignedIn is DeviceConn.signedIn for an API key.
func (g *Gateway) keySignedIn(key string) func() (string, error) {
	hash := hashCredential(key)
	return func() (string, error) {
		apiKey, err := g.db.GetAPIKeyByHash(hash)
		if err != nil {
			return "", err
		}
		if apiKey == nil || !apiKey.ExpiresAt.IsZero() && apiKey.ExpiresAt.Before(time.Now()) {
			return "", errSignedOut
		}
		return apiKey.Role, g.mayEnroll(apiKey.Role)
	}
}

// tokenSignedIn is DeviceConn.signedIn for a device token.
func (g *Gateway) tokenSignedIn(token, deviceID string) func() (string, error) {
	hash := hashCredential(token)
	return func() (string, error) {
		dt, err := g.db.GetDeviceTokenByHash(hash)
		if err != nil {
			return "", err
		}
		if dt == nil || dt.Status != db.TokenStatusActive || dt.PeerID != deviceID ||
			!dt.ExpiresAt.IsZero() && dt.ExpiresAt.Before(time.Now()) {
			return "", errSignedOut
		}
		return auth.RoleDevice, nil
	}
}

func hashCredential(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}

// authAPIKey verifies an API key.
func (g *Gateway) authAPIKey(p AuthPayload, clientIP string) (string, string, error) {
	if p.Key == "" {
		return "", "", fmt.Errorf("api key required")
	}

	h := sha256.Sum256([]byte(p.Key))
	keyHash := hex.EncodeToString(h[:])

	apiKey, err := g.db.GetAPIKeyByHash(keyHash)
	if err != nil || apiKey == nil {
		g.auditAction("cdap_auth_failed", clientIP, map[string]string{
			"reason": "invalid api key",
		})
		return "", "", fmt.Errorf("invalid API key")
	}

	// GHSA-7j6j-h4qf-86mq: the REST path enforced API key expiry but this CDAP
	// path did not, so an expired key kept authenticating agents forever. Match
	// the REST behaviour (api/auth_handlers.go) exactly.
	if !apiKey.ExpiresAt.IsZero() && apiKey.ExpiresAt.Before(time.Now()) {
		g.auditAction("cdap_auth_failed", clientIP, map[string]string{
			"reason": "api key expired",
		})
		return "", "", fmt.Errorf("API key expired")
	}

	// Touch last_used
	g.db.TouchAPIKey(apiKey.ID)

	return fmt.Sprintf("apikey:%s", apiKey.Name), apiKey.Role, nil
}

// authDeviceToken verifies a device enrollment token.
func (g *Gateway) authDeviceToken(p AuthPayload, clientIP string) (string, string, error) {
	if p.Token == "" {
		return "", "", fmt.Errorf("device token required")
	}
	if p.DeviceID == "" {
		return "", "", fmt.Errorf("device_id required for device token authentication")
	}

	h := sha256.Sum256([]byte(p.Token))
	tokenHash := hex.EncodeToString(h[:])

	dt, err := g.db.ValidateToken(tokenHash)
	if err != nil || dt == nil {
		g.auditAction("cdap_auth_failed", clientIP, map[string]string{
			"reason": "invalid device token",
		})
		return "", "", fmt.Errorf("invalid or expired device token")
	}

	// A CDAP device token is a device-scoped credential, not a general
	// enrollment capability. It must already be active and bound to the exact
	// device claiming it; otherwise a stolen/pre-issued token could be used to
	// impersonate an arbitrary device.
	if dt.Status != db.TokenStatusActive || dt.PeerID == "" || dt.PeerID != p.DeviceID {
		g.auditAction("cdap_auth_failed", clientIP, map[string]string{
			"device_id": p.DeviceID,
			"reason":    "device token not bound to requested device",
		})
		return "", "", fmt.Errorf("device token is not bound to this device")
	}
	peerInfo, err := g.db.GetPeer(p.DeviceID)
	if err != nil || peerInfo == nil || peerInfo.Disabled || peerInfo.Banned || peerInfo.SoftDeleted {
		g.auditAction("cdap_auth_failed", clientIP, map[string]string{
			"device_id": p.DeviceID,
			"reason":    "device not enrolled or unavailable",
		})
		return "", "", fmt.Errorf("device is not enrolled or available")
	}

	// Increment usage
	if err := g.db.IncrementTokenUse(tokenHash); err != nil {
		return "", "", fmt.Errorf("record device token use: %w", err)
	}

	return "device:" + p.DeviceID, auth.RoleDevice, nil
}

// auditAction logs a CDAP action to the audit log.
func (g *Gateway) auditAction(action, target string, details map[string]string) {
	if g.auditLog == nil {
		return
	}
	if details == nil {
		details = make(map[string]string)
	}
	details["source"] = "cdap"
	g.auditLog.Log(audit.Action(action), "cdap", target, details)
}

// readMessage reads a single CDAP protocol message from a bare websocket connection.
func readMessage(ctx context.Context, conn *websocket.Conn) (*Message, error) {
	typ, data, err := conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageText {
		return nil, fmt.Errorf("expected text frame, got %v", typ)
	}
	var msg Message
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	return &msg, nil
}
