// RustDesk Client API handlers.
// Provides RustDesk-compatible endpoints on the Go server's consolidated API port
// (default :21121, overridable via -api-port / API_PORT). When the RustDesk client
// has no explicit API Server URL, it may fall back to signal_port - 2 (21114).
//
// Endpoints:
//
//	POST /api/login          — RustDesk-compatible login (username/password + TOTP)
//	GET  /api/login-options   — Available authentication methods
//	POST /api/logout          — Invalidate session (no-op for stateless JWT)
//	GET  /api/currentUser     — Get current user info (Bearer token required)
//	POST /api/ab              — Get/update address book
//	GET  /api/ab              — Get address book
package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/heartbeatsize"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/sets"
	"github.com/neodeskapp/neodesk/neodesk-server/kxseen"

	"github.com/neodeskapp/neodesk/neodesk-server/addressbooks"
	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// tfaSession holds temporary state for a two-factor auth flow in progress.
type tfaSession struct {
	username   string
	role       string
	userID     int64
	clientID   string
	clientUUID string
	clientIP   string
	createdAt  time.Time
	// wrongCodes counts the wrong codes given for this session so far.
	wrongCodes int
}

type clientHeartbeatRequest struct {
	ID                string          `json:"id"`
	UUID              string          `json:"uuid"`
	CPU               float64         `json:"cpu"`
	Memory            float64         `json:"memory"`
	Disk              float64         `json:"disk"`
	ModifiedAt        int64           `json:"modified_at"`
	TelemetrySchema   int             `json:"telemetry_schema"`
	ProductSKU        string          `json:"product_sku"`
	Companion         *bool           `json:"companion"`
	FleetAdmin        *bool           `json:"fleet_admin"`
	ConnMode          string          `json:"conn_mode"`
	Capabilities      []string        `json:"capabilities"`
	EffectiveConnMode string          `json:"effective_conn_mode"`
	PolicyRevision    int64           `json:"policy_revision"`
	PolicyStatus      string          `json:"policy_status"`
	LastCommandID     string          `json:"last_command_id"`
	PolicyError       string          `json:"policy_error"`
	Telemetry         json.RawMessage `json:"telemetry"`
	TelemetryEnvelope json.RawMessage `json:"telemetry_envelope"`
	NeoDeskEnvelope   json.RawMessage `json:"neodesk_envelope"`
	// WaitsForAdministrator: see verifiedDeviceIdentity
	WaitsForAdministrator bool `json:"waits_for_administrator"`
	// Ver is the app's version number. Every stock RustDesk heartbeat
	// carries it; a NeoDesk app on a plain-http API address leaves it out
	// of the heartbeats it sends without an envelope (noteStockClient).
	Ver json.RawMessage `json:"ver"`
	// UptimeSeconds is how long the computer has been running; it counts
	// only inside the signed envelope (device_started.go). Nil when the
	// app doesn't say.
	UptimeSeconds *int64 `json:"uptime_seconds"`
	// DevicePassword is what the device reports about the password the
	// console set (device_passwords.go); counts only when verified
	DevicePassword *devicePasswordReport `json:"device_password"`
	// ShellUser and ShellRoot: a device without a desktop (product
	// neodesk-headless) names the account it was joined to run its shell
	// as, and whether it takes root from the console (A283). They count
	// only inside the signed envelope.
	ShellUser string `json:"shell_user"`
	ShellRoot bool   `json:"shell_root"`
	// HeadlessUpdate is how the update of NeoDesk Headless stands; it
	// counts only inside the signed envelope (headless_update.go).
	HeadlessUpdate json.RawMessage `json:"headless_update"`
	// CompanionKind, CompanionVersion and CompanionBundle: an installed
	// Companion that updates itself names its kind (generic or
	// embedded), the Companion version it runs and, embedded, its
	// profile. The answer carries companion_update (companion_updates.go).
	CompanionKind            string `json:"companion_kind"`
	CompanionVersion         string `json:"companion_version"`
	CompanionBundle          string `json:"companion_bundle"`
	CompanionPlatform        string `json:"companion_platform"`
	CompanionArch            string `json:"companion_arch"`
	CompanionFormat          string `json:"companion_format"`
	CompanionRolloutProtocol int    `json:"companion_rollout_protocol"`
	CompanionUpdateCheck     bool   `json:"companion_update_check"`
	CompanionFailedManifest  string `json:"companion_failed_manifest"`
	// Paused: the person stopped accepting connections on the computer.
	// It counts only inside the signed envelope (peer_paused.go).
	Paused bool `json:"paused"`
	// KxVersion is the newest key exchange version the app speaks. It
	// counts only inside the signed envelope (kx_minimum.go).
	KxVersion *uint32 `json:"kx_version"`
	// PacketKey names the hybrid key that packets for the device are sealed
	// to (device_packet_key.go).
	PacketKey *packetKeyReport `json:"packet_key"`
	// Conns are the app's own ids of its incoming connections, sent by
	// every NeoDesk and RustDesk client while it has some; an old
	// client's end-sessions action names them in disconnect (response.go)
	Conns []int32 `json:"conns"`
	// ResponseReport is the device's lasting response state; it counts
	// only inside the signed envelope (docs/device-response.md 6)
	ResponseReport json.RawMessage `json:"response_report"`
}

// classifyNeoDeskDevice is the device type of a NeoDesk app: the
// Companion (product neodesk-companion, or neodesk-support from before the
// rename) is stored and shown as "neodesk-support", the name the console
// and the stored rows have.
func classifyNeoDeskDevice(productSKU, connMode string) string {
	switch {
	case isCompanionSKU(productSKU):
		return "neodesk-support"
	case productSKU == "neodesk-desktop":
		// Incoming-only is a reversible desktop policy, not the Companion.
		return "neodesk"
	case productSKU == headlessSKU:
		// NeoDesk Headless, the service-only package for servers without a
		// desktop (A282)
		return headlessSKU
	}
	if connMode == "incoming-only" {
		return "neodesk-support"
	}
	if productSKU == "" {
		return ""
	}
	return "neodesk"
}

// tfaSessionStore holds the pending 2FA sessions in a KV (SetSharedKV), so
// the second step can land on another instance than the first. A session
// lives 5 minutes and is taken once; a wrong code puts it back, up to
// tfaMaxWrongCodes times, so the person can type the code again as in the
// web console. Each instance keeps at most 1000 of its own at a time.
type tfaSessionStore struct {
	kvHolder
	cap *cluster.LocalCap
}

// tfaSessionLifetime is how long a pending 2FA session lives.
const tfaSessionLifetime = 5 * time.Minute

// tfaMaxWrongCodes is how many wrong codes a pending 2FA session takes
// before it ends and the person signs in again.
const tfaMaxWrongCodes = 5

// tfaStored is a tfaSession as the KV holds it.
type tfaStored struct {
	Username   string     `json:"username"`
	Role       string     `json:"role"`
	UserID     int64      `json:"user_id"`
	ClientID   string     `json:"client_id"`
	ClientUUID string     `json:"client_uuid"`
	ClientIP   string     `json:"client_ip"`
	CreatedAt  httpx.Time `json:"created_at"`
	WrongCodes int        `json:"wrong_codes,omitempty"`
}

func newTFASessionStore() *tfaSessionStore {
	return &tfaSessionStore{cap: cluster.NewLocalCap(1000)}
}

func tfaKey(secret string) string { return "tfa:" + secret }

func (s *tfaSessionStore) put(secret string, sess *tfaSession) {
	now := time.Now()
	expires := sess.createdAt.Add(tfaSessionLifetime)
	if !expires.After(now) || !s.cap.Add(secret, now, expires) {
		return
	}
	raw, err := json.Marshal(tfaStored{
		Username: sess.username, Role: sess.role, UserID: sess.userID,
		ClientID: sess.clientID, ClientUUID: sess.clientUUID, ClientIP: sess.clientIP,
		CreatedAt: httpx.TimeOf(sess.createdAt), WrongCodes: sess.wrongCodes,
	})
	if err == nil {
		err = s.kv().Set(context.Background(), tfaKey(secret), string(raw), expires.Sub(now))
	}
	if err != nil {
		s.cap.Remove(secret)
		log.Printf("[api] keep a pending 2FA session: %v", err)
	}
}

func (s *tfaSessionStore) take(secret string) *tfaSession {
	s.cap.Remove(secret)
	raw, ok, err := s.kv().Take(context.Background(), tfaKey(secret))
	if err != nil {
		log.Printf("[api] read a pending 2FA session: %v", err)
		return nil
	}
	if !ok {
		return nil
	}
	var st tfaStored
	if json.Unmarshal([]byte(raw), &st) != nil {
		return nil
	}
	if time.Since(st.CreatedAt.Time) > tfaSessionLifetime {
		return nil // expired
	}
	return &tfaSession{
		username: st.Username, role: st.Role, userID: st.UserID,
		clientID: st.ClientID, clientUUID: st.ClientUUID, clientIP: st.ClientIP,
		createdAt: st.CreatedAt.Time, wrongCodes: st.WrongCodes,
	}
}

// wrongCode puts a session back after a wrong code, for the person to
// try again, until it has taken tfaMaxWrongCodes of them.
func (s *tfaSessionStore) wrongCode(secret string, sess *tfaSession) {
	sess.wrongCodes++
	if sess.wrongCodes < tfaMaxWrongCodes {
		s.put(secret, sess)
	}
}

// rustdeskUserPayload builds a user object in the format the RustDesk client expects.
// RustDesk 1.4.x requires `info` (UserInfo) with no serde default — omitting it makes
// auth-query success JSON fail to deserialize, so the client stays on "Waiting account auth".
func rustdeskUserPayload(username, role string) map[string]any {
	return map[string]any{
		"name":         username,
		"email":        "",
		"note":         "",
		"status":       1, // kNormal
		"grp":          "",
		"is_admin":     role == auth.RoleAdmin,
		"display_name": username,
		"info":         map[string]any{},
	}
}

// handleClientLogin processes RustDesk desktop client login requests.
// POST /api/login
//
// Request body (initial login):
//
//	{ "username": "...", "password": "...", "id": "DEVICE_ID", "uuid": "...", "type": "account" }
//
// Request body (2FA verification):
//
//	{ "verificationCode": "123456", "secret": "hex...", "id": "DEVICE_ID", "uuid": "..." }
//
// Response (success):
//
//	{ "type": "access_token", "access_token": "jwt...", "user": { "name": ..., "is_admin": ... } }
//
// Response (2FA required):
//
//	{ "type": "email_check", "tfa_type": "tfa_check", "secret": "hex..." }
//
// RustDesk 1.4.7+ expects email_check + tfa_type tfa_check (not type tfa_check).
func (s *Server) handleClientLogin(w http.ResponseWriter, r *http.Request) {
	clientIP := s.remoteIP(r)

	// Rate limiting
	if s.loginLimiter != nil && !s.loginLimiter.Allow(clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "Too many login attempts. Please try again later.",
		})
		return
	}

	var body struct {
		Username         string `json:"username"`
		Password         string `json:"password"`
		ID               string `json:"id"`   // RustDesk device ID
		UUID             string `json:"uuid"` // RustDesk device UUID
		Type             string `json:"type"` // "account" or "email_code"
		VerificationCode string `json:"verificationCode"`
		TfaCode          string `json:"tfaCode"`
		Secret           string `json:"secret"` // TFA session secret
		AutoLogin        bool   `json:"autoLogin"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		log.Printf("[api] /api/login: JSON decode error from %s: %v", clientIP, err)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	// Log the request's fields, without the password, the second-factor code
	// and all but the start of the device's uuid.
	log.Printf("[api] /api/login from %s: user=%q type=%q code_sent=%t secret_len=%d id=%q uuid=%q",
		clientIP, body.Username, body.Type, body.VerificationCode != "" || body.TfaCode != "", len(body.Secret), body.ID, deviceUUIDLogID(body.UUID))

	totpCode := body.VerificationCode
	if totpCode == "" {
		totpCode = body.TfaCode
	}

	// ── TFA verification step ──
	if totpCode != "" && body.Secret != "" {
		s.handleClientTFAVerify(w, clientIP, totpCode, body.Secret)
		return
	}

	// ── Initial login step ──
	if body.Username == "" || body.Password == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing credentials"})
		return
	}

	if s.loginLimiter != nil && !s.loginLimiter.Allow(signInAccountKey(body.Username)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "Too many login attempts. Please try again later.",
		})
		return
	}

	login := s.authenticatePasswordLoginContext(r.Context(), body.Username, body.Password, clientIP)
	switch login.Status {
	case passwordLoginInternal:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Internal error"})
		return
	case passwordLoginTimeout:
		writeDirectoryTimeout(w)
		return
	case passwordLoginOff:
		writePasswordSignInOff(w)
		return
	case passwordLoginRulesUnread:
		writeSignInRulesUnread(w)
		return
	case passwordLoginOIDC:
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "This account uses single sign-on. Please log in with your identity provider."})
		return
	case passwordLoginInvalid:
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid credentials"})
		return
	case passwordLoginDisabled:
		writeAccountDisabled(w)
		return
	}

	user := login.User
	if s.writeSignInRefusal(w, user) {
		return
	}

	// Check if TOTP 2FA is required
	if user.TOTPEnabled && user.TOTPSecret != "" {
		secret := make([]byte, 16)
		if _, err := rand.Read(secret); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Internal error"})
			return
		}
		tfaSecret := hex.EncodeToString(secret)

		s.clientTFASessions.put(tfaSecret, &tfaSession{
			username:   user.Username,
			role:       user.Role,
			userID:     user.ID,
			clientID:   body.ID,
			clientUUID: body.UUID,
			clientIP:   clientIP,
			createdAt:  time.Now(),
		})

		if s.auditLog != nil {
			s.auditLog.Log(audit.ActionAuthLoginFailed, clientIP, user.Username,
				map[string]string{"reason": "2fa_required", "client_id": body.ID})
		}

		notePending2FA(r)
		writeJSON(w, http.StatusOK, map[string]any{
			"type":     "email_check",
			"tfa_type": "tfa_check",
			"secret":   tfaSecret,
		})
		return
	}

	// No 2FA — issue client session token
	token, err := s.issueClientSession(user, body.ID, body.UUID, clientIP)
	if err != nil {
		log.Printf("[api] /api/login: issueClientSession failed for user=%q id=%q uuid=%q: %v",
			user.Username, body.ID, deviceUUIDLogID(body.UUID), err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Token generation failed"})
		return
	}

	_ = s.db.UpdateUserLogin(user.ID)

	auditFields := map[string]string{"client_id": body.ID}
	if login.AuthMethod != "" {
		auditFields["method"] = login.AuthMethod
	}
	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionAuthLogin, clientIP, user.Username, auditFields)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"type":         "access_token",
		"access_token": token,
		"user":         rustdeskUserPayload(user.Username, user.Role),
	})
}

// handleClientTFAVerify completes the TOTP step for a RustDesk client login.
func (s *Server) handleClientTFAVerify(w http.ResponseWriter, clientIP, totpCode, secret string) {
	if off, err := s.passwordSignInOff(); err != nil {
		log.Printf("[auth] Reading whether password sign-in is off failed: %v", err)
		writeSignInRulesUnread(w)
		return
	} else if off {
		writePasswordSignInOff(w)
		return
	}
	sess := s.clientTFASessions.take(secret)
	if sess == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid or expired TFA session"})
		return
	}

	// Validate TOTP code length (6 digits)
	if len(totpCode) != 6 {
		s.clientTFASessions.wrongCode(secret, sess)
		s.twoFactorFailed(nil)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid verification code"})
		return
	}

	user, err := s.db.GetUser(sess.username)
	if err != nil || user == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "User not found"})
		return
	}
	if user.Disabled {
		writeAccountDisabled(w)
		return
	}

	try, err := s.wrongCodes.Try(context.Background(), user.ID)
	if err != nil {
		// The code wasn't checked, so the waiting sign-in goes on
		s.clientTFASessions.put(secret, sess)
		s.writeCodeNotChecked(w, clientIP, user.Username, err)
		return
	}
	if !auth.ValidateTOTP(user.TOTPSecret, totpCode) {
		if s.auditLog != nil {
			s.auditLog.Log(audit.ActionAuthLoginFailed, clientIP, sess.username,
				map[string]string{"reason": "invalid_totp", "client_id": sess.clientID})
		}
		s.clientTFASessions.wrongCode(secret, sess)
		s.twoFactorFailed(nil)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid verification code"})
		return
	}

	try.Right(context.Background())

	token, err := s.issueClientSession(user, sess.clientID, sess.clientUUID, clientIP)
	if err != nil {
		log.Printf("[api] /api/login TFA: issueClientSession failed for user=%q id=%q uuid=%q: %v",
			user.Username, sess.clientID, deviceUUIDLogID(sess.clientUUID), err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Token generation failed"})
		return
	}

	_ = s.db.UpdateUserLogin(user.ID)

	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionAuthLogin, clientIP, user.Username,
			map[string]string{"client_id": sess.clientID, "method": "totp"})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"type":         "access_token",
		"access_token": token,
		"user":         rustdeskUserPayload(user.Username, user.Role),
	})
}

// handleClientLoginOptions returns available authentication methods.
// GET /api/login-options
// An empty string offers the password form. The "common-oidc/<JSON list>"
// entry lists the browser sign-ins that can work now. The password form is
// never a fallback: with password sign-in off and no browser sign-in the
// answer has no method and says why.
func (s *Server) handleClientLoginOptions(w http.ResponseWriter, r *http.Request) {
	options := make([]string, 0, 2)
	// Unread, the form is offered: its sign-in then says what failed
	passwordOff, _ := s.passwordSignInOff()
	if !passwordOff {
		options = append(options, "")
	}
	if browser := s.clientBrowserSignIns(r); browser != "" {
		options = append(options, "common-oidc/"+browser)
	}
	if len(options) == 0 {
		if s.clientSignInUnavailable.CompareAndSwap(false, true) {
			log.Print("[api] No client sign-in method is available. Turn password sign-in back on from the server with 'neodesk-server password-sign-in on'.")
		}
		writeJSON(w, http.StatusOK, struct {
			Methods []string `json:"methods"`
			Reason  string   `json:"reason"`
		}{Methods: options, Reason: configPasswordSignInOff})
		return
	}
	// A browser method inferred from a particular request's host does not
	// clear the notice. Otherwise alternating hosts could keep logging it.
	if s.clientSignInUnavailable.Load() && (!passwordOff || s.providerAvailable() ||
		(s.consoleLoginBaseFor(clientSignInOrigin{}) != "" && s.consoleCanSignIn(r.Context()))) {
		s.clientSignInUnavailable.Store(false)
	}
	writeJSON(w, http.StatusOK, options)
}

// clientBrowserSignIns is the list of browser sign-ins in the common-oidc
// entry of GET /api/login-options: the console sign-in "NeoDesk" when its
// address is known and its page has a way to sign in, then the outside
// identity provider when it is enabled and answers.
// The stock client reads only the first common-oidc entry, so the
// provider is in this list, not in an "oidc/<name>" entry of its own. A
// provider named NeoDesk is listed as "NeoDesk SSO", since the op
// "NeoDesk" is the console sign-in.
func (s *Server) clientBrowserSignIns(r *http.Request) string {
	type option struct {
		Name string `json:"name"`
		Icon string `json:"icon,omitempty"`
	}
	var list []option
	if s.consoleLoginBase(r) != "" && s.consoleCanSignIn(r.Context()) {
		list = append(list, option{Name: consoleLoginOp, Icon: neodeskMarkSVG})
	}
	if s.providerAvailable() {
		name := strings.TrimPrefix(s.oidcProvider.ClientLoginOptionToken(), "oidc/")
		if name == consoleLoginOp {
			name += " SSO"
		}
		list = append(list, option{Name: name})
	}
	if len(list) == 0 {
		return ""
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(list)
	return strings.TrimSuffix(b.String(), "\n")
}

// neodeskMarkSVG is the NeoDesk mark for dark backgrounds
// (lead/brand/mark-on-dark.svg), the icon of the console sign-in's button
// in NeoDesk Desktop.
const neodeskMarkSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="10 10 44 44" role="img" aria-label="NeoDesk"><title>NeoDesk</title><defs><clipPath id="ndk"><circle cx="38" cy="26" r="16"/></clipPath></defs><g><rect x="10" y="22" width="32" height="32" rx="10" fill="#58a6ff"/><circle cx="38" cy="26" r="16" fill="#a3e635"/><rect x="10" y="22" width="32" height="32" rx="10" fill="#3fd0c4" clip-path="url(#ndk)"/></g></svg>`

// handleClientLogout handles logout for RustDesk clients.
// POST /api/logout
func (s *Server) handleClientLogout(w http.ResponseWriter, r *http.Request) {
	s.revokeClientSessionToken(bearerTokenFromRequest(r))
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleClientCurrentUser returns the current user info from Bearer token.
// GET /api/currentUser
func (s *Server) handleClientCurrentUser(w http.ResponseWriter, r *http.Request) {
	username := getUsernameFromCtx(r)
	role := getRoleFromCtx(r)
	if username == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Not authenticated"})
		return
	}
	writeJSON(w, http.StatusOK, rustdeskUserPayload(username, role))
}

type clientAbPostBody struct {
	Data json.RawMessage `json:"data"`
}

// decodeClientAbPostBody parses RustDesk legacy address book POST envelopes.
// emptyBody is true when the client sent no JSON (Content-Length: 0), which
// RustDesk 1.4.x uses for /api/ab/personal legacy-mode probing.
func decodeClientAbPostBody(r *http.Request, endpoint, username string) (clientAbPostBody, bool, error) {
	var body clientAbPostBody
	err := json.NewDecoder(r.Body).Decode(&body)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return clientAbPostBody{}, true, nil
		}
		log.Printf("[api] %s JSON decode error for %s: %v (Content-Length: %s)",
			endpoint, username, err, r.Header.Get("Content-Length"))
		return clientAbPostBody{}, false, err
	}
	return body, false, nil
}

func abDataFieldPresent(data json.RawMessage) bool {
	if len(data) == 0 {
		return false
	}
	s := strings.TrimSpace(string(data))
	return s != "" && s != "null"
}

func normalizeAbDataField(data json.RawMessage) string {
	dataStr := string(data)
	if len(dataStr) > 0 && dataStr[0] == '"' {
		var unquoted string
		if err := json.Unmarshal(data, &unquoted); err == nil {
			dataStr = unquoted
		}
	}
	if strings.TrimSpace(dataStr) == "" || strings.TrimSpace(dataStr) == "null" {
		dataStr = "{}"
	}
	return dataStr
}

func normalizeAddressBookResponse(data string) string {
	if strings.TrimSpace(data) == "" || strings.TrimSpace(data) == "null" {
		return "{}"
	}
	return data
}

// handleClientAddressBook handles address book get/set for RustDesk clients.
// GET /api/ab — get legacy address book
// POST /api/ab — update legacy address book
func (s *Server) handleClientAddressBook(w http.ResponseWriter, r *http.Request) {
	username := getUsernameFromCtx(r)
	role := getRoleFromCtx(r)
	if username == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Not authenticated"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		data, err := s.personalABView(r, username, role)
		if err != nil {
			log.Printf("[api] GetAddressBook error for %s: %v", username, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Internal error"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": data, "licensed_devices": 0})

	case http.MethodPost:
		body, emptyBody, err := decodeClientAbPostBody(r, "POST /api/ab", username)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
			return
		}
		dataStr := "{}"
		if !emptyBody {
			dataStr = normalizeAbDataField(body.Data)
		}
		// Limit AB size to 512 KB
		if len(dataStr) > 512*1024 {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Address book too large"})
			return
		}
		// A change of one entry has the book from its read to its write
		defer addressbooks.LockPersonal(username)()
		if err := s.db.SaveAddressBook(username, "legacy", dataStr); err != nil {
			log.Printf("[api] SaveAddressBook error for %s: %v", username, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Internal error"})
			return
		}
		s.syncAddressBookTagsToPeers(r, "legacy", dataStr)
		log.Printf("[api] Saved legacy address book for %s (%d bytes)", username, len(dataStr))
		writeJSON(w, http.StatusOK, map[string]any{})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
	}
}

// handleClientAddressBookPersonal handles personal address book get/set.
// GET /api/ab/personal — get personal address book
// POST /api/ab/personal — update personal address book
func (s *Server) handleClientAddressBookPersonal(w http.ResponseWriter, r *http.Request) {
	username := getUsernameFromCtx(r)
	role := getRoleFromCtx(r)
	if username == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Not authenticated"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		data, err := s.db.GetAddressBook(username, "personal")
		if err != nil {
			log.Printf("[api] GetAddressBook(personal) error for %s: %v", username, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Internal error"})
			return
		}
		if !auth.IsProRole(role) {
			data = s.mergeAdminTagsIntoAB(data)
		}
		if data, err = s.applyDeviceScopeToAddressBook(r, username, role, data); err != nil {
			writeInternalError(w, err, "device scope")
			return
		}
		data = normalizeAddressBookResponse(data)
		writeJSON(w, http.StatusOK, map[string]any{"data": data})

	case http.MethodPost:
		body, emptyBody, err := decodeClientAbPostBody(r, "POST /api/ab/personal", username)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
			return
		}
		// The apps ask for their own book's GUID with an empty POST body
		// and then use the entry API (client_shared_ab.go) with it; a
		// server without that API would answer 404 (RustDesk PR #14813).
		if emptyBody || !abDataFieldPresent(body.Data) {
			writeJSON(w, http.StatusOK, map[string]any{"guid": addressbooks.PersonalGUID(username)})
			return
		}
		dataStr := normalizeAbDataField(body.Data)
		if len(dataStr) > 512*1024 {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Address book too large"})
			return
		}
		if err := s.db.SaveAddressBook(username, "personal", dataStr); err != nil {
			log.Printf("[api] SaveAddressBook(personal) error for %s: %v", username, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Internal error"})
			return
		}
		s.syncAddressBookTagsToPeers(r, "personal", dataStr)
		log.Printf("[api] Saved personal address book for %s (%d bytes)", username, len(dataStr))
		writeJSON(w, http.StatusOK, map[string]any{})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
	}
}

func normalizeClientTags(value any) []string {
	var raw []string
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			if tag, ok := item.(string); ok {
				raw = append(raw, tag)
			}
		}
	case []string:
		raw = append(raw, v...)
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		if strings.HasPrefix(strings.TrimSpace(v), "[") {
			var arr []string
			if err := json.Unmarshal([]byte(v), &arr); err == nil {
				raw = append(raw, arr...)
			} else {
				raw = strings.Split(v, ",")
			}
		} else {
			raw = strings.Split(v, ",")
		}
	default:
		return nil
	}

	seen := make(map[string]bool, len(raw))
	tags := make([]string, 0, len(raw))
	for _, tag := range raw {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		if len(tag) > 50 {
			tag = tag[:50]
		}
		if seen[tag] {
			continue
		}
		seen[tag] = true
		tags = append(tags, tag)
		if len(tags) >= 20 {
			break
		}
	}
	return tags
}

// syncAddressBookTagsToPeers copies the tags of the address book's entries
// onto the devices, for a caller that holds device.edit and only for the
// devices in its scope.
func (s *Server) syncAddressBookTagsToPeers(r *http.Request, abType, data string) {
	username, role := getUsernameFromCtx(r), getRoleFromCtx(r)
	if role == auth.RolePro || !s.roleHolds(role, auth.PermDeviceEdit) {
		return
	}

	var ab struct {
		Peers []map[string]any `json:"peers"`
	}
	if err := json.Unmarshal([]byte(data), &ab); err != nil || len(ab.Peers) == 0 {
		return
	}

	synced := 0
	seenPeers := make(map[string]bool, len(ab.Peers))
	for _, peer := range ab.Peers {
		id, _ := peer["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" || seenPeers[id] {
			continue
		}
		if _, hasTags := peer["tags"]; !hasTags {
			continue
		}
		seenPeers[id] = true
		if p, err := s.db.GetPeer(id); err != nil || p == nil {
			continue // no device of this server, or a removed one
		}
		if visible, err := s.deviceVisible(r, id); err != nil || !visible {
			continue
		}
		tags := strings.Join(normalizeClientTags(peer["tags"]), ",")
		if may, err := s.mayRetag(r, id, tags); err != nil || !may {
			continue
		}
		if err := s.db.UpdatePeerTags(id, tags); err != nil {
			log.Printf("[api] Address book tag sync failed for peer %s user=%s: %v", id, username, err)
			continue
		}
		synced++
	}
	if synced > 0 {
		log.Printf("[api] Synced %d peer tag set(s) from %s address book for %s", synced, abType, username)
	}
}

// clientPlatform returns the platform name RustDesk clients know a device's
// operating system by. The address book's icon depends on exactly these
// names: a client draws Windows for every other text, also for the
// "ubuntu / Linux 24.04 Ubuntu" a computer reports as its system. Empty when
// the text names none of them.
func clientPlatform(os string) string {
	first, _, _ := strings.Cut(os, " / ")
	switch first = strings.ToLower(strings.TrimSpace(first)); {
	case strings.HasPrefix(first, "windows"):
		return "Windows"
	case first == "macos", strings.HasPrefix(first, "mac os"), first == "darwin":
		return "Mac OS"
	case strings.HasPrefix(first, "android"):
		return "Android"
	case strings.Contains(strings.ToLower(os), "linux"):
		return "Linux"
	}
	return ""
}

// mergeAdminTagsIntoAB merges admin-set tags from the peers table into the
// address book data.  For each peer in the AB that also exists in the peers
// table with non-empty tags, the admin tags are added to the peer's tag list.
// The global tags[] array is also extended with any new admin tags.
// Peer hostname/platform/alias are enriched from the peers table if missing.
// This implements TAG sync and sysinfo enrichment.
//
// IMPORTANT: We use map[string]any for the top-level AB object to preserve
// ALL fields (including tag_colors, rule, etc.) that the RustDesk client
// sends/expects.  A typed struct would silently drop unknown fields on
// re-serialization, causing "type 'String' is not a subtype of type 'int'"
// errors in the Dart client when tag_colors disappears.
func (s *Server) mergeAdminTagsIntoAB(data string) string {
	if data == "" || data == "{}" {
		return data
	}

	// Unmarshal into a generic map to preserve ALL fields (tag_colors, etc.)
	var ab map[string]any
	if err := json.Unmarshal([]byte(data), &ab); err != nil {
		return data
	}

	// Extract peers array
	peersRaw, _ := ab["peers"].([]any)
	if len(peersRaw) == 0 {
		return data
	}
	peers := make([]map[string]any, 0, len(peersRaw))
	for _, p := range peersRaw {
		if pm, ok := p.(map[string]any); ok {
			peers = append(peers, pm)
		}
	}
	if len(peers) == 0 {
		return data
	}

	// Extract existing tags array
	var existingTags []string
	if tagsRaw, ok := ab["tags"].([]any); ok {
		for _, t := range tagsRaw {
			if ts, ok := t.(string); ok {
				existingTags = append(existingTags, ts)
			}
		}
	}

	// Collect all peer IDs from the AB
	ids := make([]string, 0, len(peers))
	for _, p := range peers {
		if id, ok := p["id"].(string); ok && id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return data
	}

	// Build maps of peer_id → admin tags and peer_id → sysinfo from the peers table
	adminTags := make(map[string][]string)
	peerInfo := make(map[string]*db.Peer)
	bannedPeers := make(map[string]bool)
	peerMap, err := s.db.GetPeersByIDs(ids)
	if err != nil {
		return data
	}
	for id, peer := range peerMap {
		if peer == nil {
			continue
		}
		// Track banned/deleted peers so they can be stripped from the AB
		if peer.Banned || peer.SoftDeleted {
			bannedPeers[id] = true
			continue
		}
		peerInfo[id] = peer
		if peer.Tags == "" {
			continue
		}
		tags := strings.Split(peer.Tags, ",")
		cleaned := make([]string, 0, len(tags))
		for _, t := range tags {
			t = strings.TrimSpace(t)
			if t != "" {
				cleaned = append(cleaned, t)
			}
		}
		if len(cleaned) > 0 {
			adminTags[id] = cleaned
		}
	}
	if len(adminTags) == 0 && len(peerInfo) == 0 {
		return data
	}

	// Build a set of existing global tags
	tagSet := sets.Of(existingTags...)

	// Merge admin tags and sysinfo into each peer; strip banned/deleted peers
	modified := false
	filtered := make([]map[string]any, 0, len(peers))
	for _, p := range peers {
		id, ok := p["id"].(string)
		if !ok || id == "" {
			filtered = append(filtered, p)
			continue
		}

		// Remove banned/deleted peers from the address book entirely
		if bannedPeers[id] {
			modified = true
			continue
		}
		filtered = append(filtered, p)

		// Enrich peer with sysinfo from peers table, so the client shows the OS icon and name
		if info, ok := peerInfo[id]; ok {
			if _, hasHostname := p["hostname"]; !hasHostname || p["hostname"] == "" {
				if info.Hostname != "" {
					p["hostname"] = info.Hostname
					modified = true
				}
			}
			// A client may have saved the reported text of an earlier answer
			// ("ubuntu / Linux 24.04 Ubuntu"): that is replaced as well
			saved, _ := p["platform"].(string)
			if saved == "" || strings.Contains(saved, " / ") {
				if platform := clientPlatform(info.OS); platform != "" && platform != saved {
					p["platform"] = platform
					modified = true
				}
			}
			if _, hasUsername := p["username"]; !hasUsername || p["username"] == "" {
				if info.User != "" {
					p["username"] = info.User
					modified = true
				}
			}
		}

		// Merge admin tags
		atags, hasAdminTags := adminTags[id]
		if !hasAdminTags {
			continue
		}
		// Get existing peer tags
		existing := make(map[string]bool)
		if arr, ok := p["tags"].([]any); ok {
			for _, v := range arr {
				if s, ok := v.(string); ok {
					existing[s] = true
				}
			}
		}
		// Add admin tags that aren't already present
		merged := make([]string, 0, len(existing)+len(atags))
		if arr, ok := p["tags"].([]any); ok {
			for _, v := range arr {
				if s, ok := v.(string); ok {
					merged = append(merged, s)
				}
			}
		}
		for _, t := range atags {
			if !existing[t] {
				merged = append(merged, t)
				existing[t] = true
			}
			// Add to global tags if new
			if !tagSet[t] {
				existingTags = append(existingTags, t)
				tagSet[t] = true
			}
		}
		p["tags"] = merged
		modified = true
	}

	if !modified {
		return data
	}

	// Write back the modified peers and tags into the original map
	// Use filtered list (banned/deleted peers removed)
	peersAny := make([]any, len(filtered))
	for i, p := range filtered {
		peersAny[i] = p
	}
	ab["peers"] = peersAny

	// Convert tags to []any
	tagsAny := make([]any, len(existingTags))
	for i, t := range existingTags {
		tagsAny[i] = t
	}
	ab["tags"] = tagsAny

	// Re-serialize — all other fields (tag_colors, rule, etc.) are preserved
	out, err := json.Marshal(ab)
	if err != nil {
		return data
	}
	return string(out)
}

// handleClientAddressBookTags returns tags from the legacy address book.
// GET /api/ab/tags
func (s *Server) handleClientAddressBookTags(w http.ResponseWriter, r *http.Request) {
	username := getUsernameFromCtx(r)
	role := getRoleFromCtx(r)
	if username == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Not authenticated"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"data": s.collectRustDeskTags(r, username, role)})
}

// handleClientGroupList returns panel device groups and folders (auth.db) for /api/group.
// Peer tags are exposed separately via /api/ab/tags and the tags field on /api/peers/list.
//
// GET  /api/group, /api/group/get
// POST /api/group/get
func (s *Server) handleClientGroupList(w http.ResponseWriter, r *http.Request) {
	if getUsernameFromCtx(r) == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Not authenticated"})
		return
	}

	built := s.buildRustDeskDeviceGroups(r)
	accessibleOnly := strings.Contains(r.URL.Path, "/device-group")
	payload := make([]map[string]any, 0, len(built))
	for i, g := range built {
		if accessibleOnly {
			// RustDesk GroupModel (/api/device-group/accessible) reads "name" only.
			payload = append(payload, rustDeskAccessibleDeviceGroupPayload(g, i))
		} else {
			payload = append(payload, rustDeskGroupPayload(g, i))
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"total": len(payload),
		"data":  payload,
		"msg":   "success",
	})
}

// handleClientGroupPeers returns all registered peers in the {total,data,msg}
// envelope expected by RustDesk PRO Flutter clients.  Peers are enriched with
// hostname, platform, and username from the peers table so the RustDesk client
// can display OS icons and system names.
//
// GET /api/peers/list
//
// Compatibility shim suggested by progloto.
func (s *Server) handleClientGroupPeers(w http.ResponseWriter, r *http.Request) {
	if getUsernameFromCtx(r) == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Not authenticated"})
		return
	}

	data, total := s.buildRustDeskPeerList(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"total": total,
		"data":  data,
		"msg":   "success",
	})
}

// handleClientHeartbeat accepts heartbeat pings from RustDesk clients.
// POST /api/heartbeat
// Request:  { "id": "DEVICE_ID", "uuid": "...", "modified_at": 0, ... }
// Response: { "modified_at": <i64 ms>, "strategy"?: { "config_options": {...} }, "sysinfo"?: true }
func (s *Server) handleClientHeartbeat(w http.ResponseWriter, r *http.Request) {
	// The ceiling of the address first, the one of the device once it is
	// known (L498)
	clientIP := s.remoteIP(r)
	if !s.allowClientAPIAddress(w, clientIP, "heartbeat") {
		return
	}

	var body clientHeartbeatRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, heartbeatsize.Sealed)).Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Request too large"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"modified_at": s.clientBrandingModifiedAt()})
		return
	}

	deviceID := body.ID
	if deviceID == "" {
		deviceID = body.UUID
	}
	if deviceID == "" || !peer.ValidID(deviceID) {
		writeJSON(w, http.StatusOK, map[string]any{"modified_at": s.clientBrandingModifiedAt()})
		return
	}

	// Verify peer exists
	peer, err := s.db.GetPeer(deviceID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"modified_at": s.clientBrandingModifiedAt()})
		return
	}
	if peer == nil {
		if isRootEnvelope(body.NeoDeskEnvelope) && s.pendingDevice(deviceID) {
			// Its service's key can be approved along with the computer
			s.answerRootChannel(w, deviceID, clientIP, body.NeoDeskEnvelope, func() bool { return false })
			return
		}
		answer := map[string]any{"modified_at": s.clientBrandingModifiedAt()}
		// A NeoDesk app learns that the server has no device under its
		// ID (deleted in the console, or never added), so it asks its
		// registration's status now instead of at its next check. The
		// status route answers the same to anyone.
		if len(body.NeoDeskEnvelope) > 0 {
			answer["enrollment"] = "unknown"
		}
		writeJSON(w, http.StatusOK, answer)
		return
	}
	// The device is known by the uuid it registered with: a heartbeat
	// without it, or with another, is answered as for an unknown device.
	// A heartbeat in the device's signed envelope proves more: it is
	// answered as for an unknown device when the envelope does not open,
	// and told that the device is banned only after it opened.
	if len(body.NeoDeskEnvelope) == 0 && !sameRegisteredUUID(peer.UUID, body.UUID) {
		writeJSON(w, http.StatusOK, map[string]any{"modified_at": s.clientBrandingModifiedAt()})
		return
	}
	// A plain heartbeat proves no more than knowing the id and uuid: it
	// counts under the id together with its address
	if len(body.NeoDeskEnvelope) == 0 && !s.allowClientAPIDevice(w, "plain|"+deviceID+"|"+clientIP, clientIP, "heartbeat") {
		return
	}
	banned := func() bool {
		if peer.Banned {
			writeJSON(w, http.StatusOK, map[string]any{"error": "BANNED", "modified_at": s.clientBrandingModifiedAt()})
		}
		return peer.Banned
	}
	if len(body.NeoDeskEnvelope) == 0 && banned() {
		return
	}
	// Anyone who knows the id and uuid can send a plain heartbeat, so a
	// plain one that says the computer is paused changes nothing
	if len(body.NeoDeskEnvelope) == 0 && body.Paused {
		writeJSON(w, http.StatusOK, map[string]any{"modified_at": s.clientBrandingModifiedAt()})
		return
	}
	var reply *telemetryReply
	var verifiedDeviceKey []byte
	envelopeVerified, packetKeyWanted := false, false
	if isRootEnvelope(body.NeoDeskEnvelope) {
		s.answerRootChannel(w, deviceID, clientIP, body.NeoDeskEnvelope, banned)
		return
	}
	if len(body.NeoDeskEnvelope) > 0 {
		opened, err := s.openTelemetryEnvelope(deviceID, body.NeoDeskEnvelope, heartbeatCall)
		if err == nil {
			sealedRejections.opened("NeoDesk heartbeat", deviceID)
		}
		if err != nil {
			sealedRejections.rejected("NeoDesk heartbeat", deviceID, err)
			answer := map[string]any{"modified_at": s.clientBrandingModifiedAt()}
			if errors.Is(err, errTelemetryKeyUnknown) {
				answer[telemetryKeyUnknownField] = true
			}
			writeJSON(w, http.StatusOK, answer)
			return
		}
		var inner clientHeartbeatRequest
		if err := json.Unmarshal(opened.Payload, &inner); err != nil || (inner.ID != "" && inner.ID != deviceID) {
			log.Printf("[api] NeoDesk heartbeat payload rejected for %s", deviceID)
			writeJSON(w, http.StatusOK, map[string]any{"modified_at": s.clientBrandingModifiedAt()})
			return
		}
		// The device signed it: it counts under its id wherever it sends from
		if !s.allowClientAPIDevice(w, "device|"+deviceID, clientIP, "heartbeat") {
			return
		}
		if banned() {
			return
		}
		body = inner
		reply = opened.Reply
		verifiedDeviceKey = opened.DevicePublicKey
		envelopeVerified = true
		// The app itself signed this heartbeat, so it is no longer gone from
		// the computer. On a managed Mac, though, root runs a stand-in copy
		// of the app that sends these same heartbeats while the real app is
		// gone, so clearing here would fight the service and make "Noticed
		// ..." start over every few minutes. So the heartbeat clears the mark
		// only on a device that no longer has a root service (it doesn't list
		// root_channel_v1); where a service runs, only its own report does.
		if !slices.Contains(body.Capabilities, CapRootChannel) {
			s.clearAppMissingOnHeartbeat(deviceID)
		}
		if body.CompanionUpdateCheck {
			s.answerCompanionUpdateCheck(w, r, deviceID, body, opened)
			return
		}
		// A paused computer reports only that, and gets no commands
		if body.Paused {
			s.markPeerPaused(deviceID, clientIP)
			paused := map[string]any{"modified_at": s.clientBrandingModifiedAt()}
			// A sealed answer to a device that takes the response state
			// carries it, paused or not (docs/device-response.md 5). A
			// background service gets its own
			if reply != nil && !s.hasRootService(deviceID) {
				state, err := s.responseStateWire(deviceID, verifiedDeviceKey)
				if err != nil {
					log.Printf("[response] state of %s: %v", deviceID, err)
					writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "response_state_unavailable"})
					return
				}
				if state != nil {
					paused["response_state"] = state
				}
			}
			s.writeHeartbeatResponse(w, deviceID, paused, reply, verifiedDeviceKey)
			return
		}
		s.rememberVerifiedIdentity(peer, body)
		s.unsealed.sealed(deviceID)
		s.noteSealedRecordings(deviceID, body.Capabilities)
		if body.UptimeSeconds != nil {
			s.noteDeviceStarted(deviceID, *body.UptimeSeconds, time.Now())
		}
		s.processConnectionModeAck(deviceID, body)
		s.processDevicePasswordReport(deviceID, body.DevicePassword)
		s.noteHeadlessUpdate(deviceID, body.ProductSKU, body.HeadlessUpdate)
		if body.KxVersion != nil {
			s.kxBook.Note(deviceID, *body.KxVersion, kxseen.SourceApp)
		}
		packetKeyWanted = s.notePacketKey(deviceID, verifiedDeviceKey, body.PacketKey)
	} else {
		s.rememberUnverifiedIdentity(peer, body)
		// Counts only for a device that sealed them before (reportsStalledOf),
		// and changes nothing but a note on its page: anyone can send one
		if s.hasSignedHeartbeats(deviceID) {
			s.unsealed.note(deviceID, time.Now())
		}
		s.noteStockClient(peer, body)
	}
	// Telemetry (snapshots and command results) counts only when the device
	// signed it: inside the verified envelope or in its own telemetry
	// envelope. A heartbeat without either stores cpu, memory and disk.
	telemetryVerified := envelopeVerified
	if len(body.TelemetryEnvelope) > 0 {
		decrypted, err := s.openTelemetryEnvelope(deviceID, body.TelemetryEnvelope, heartbeatCall)
		if err != nil {
			sealedRejections.rejected("telemetry", deviceID, err)
			body.Telemetry = nil
		} else {
			sealedRejections.opened("telemetry", deviceID)
			body.Telemetry = decrypted.Payload
			telemetryVerified = true
		}
	}
	if !telemetryVerified {
		body.Telemetry = nil
	}
	// Update peer status to ONLINE, unless the signal server refuses the
	// device's key: it takes no session then, so it is not online, also
	// while it has no live entry (L452)
	if !s.keyRefused(deviceID) {
		_ = s.db.UpdatePeerStatus(deviceID, "ONLINE", clientIP, "heartbeat")
		// HTTP heartbeats are also a liveness signal for NeoDesk clients that
		// do not maintain a UDP/WebSocket signal connection. Refresh the in-memory
		// peer map so the signal heartbeat cleaner does not mark them offline again.
		s.peers.TouchHeartbeat(deviceID)
	}

	// If the user logged in before the peer row existed, bind owner now.
	db.ApplyActiveSessionOwner(s.db, deviceID, body.UUID)

	// Save metrics if any values provided (values > 0)
	if body.CPU > 0 || body.Memory > 0 || body.Disk > 0 {
		if err := s.db.SavePeerMetric(deviceID, body.CPU, body.Memory, body.Disk); err != nil {
			log.Printf("[api] Failed to save peer metrics for %s: %v", deviceID, err)
		}
	}
	if len(body.Telemetry) > 0 {
		s.saveClientTelemetry(deviceID, body.Telemetry)
	}
	// The device's response state, and an old client's sessions an
	// end-sessions action ends (response.go)
	// Work of the device's root service goes over its own channel, and so
	// does the state it applies (root_channel.go)
	rootChannel := envelopeVerified && s.hasRootService(deviceID)
	if envelopeVerified && !rootChannel {
		s.noteResponseReport(deviceID, body.ResponseReport)
	}
	disconnect := s.noteConns(deviceID, body.Conns, envelopeVerified, s.hasSignedHeartbeats(deviceID))
	// A verified device gets the resources it has not applied with this
	// answer (fleet.resources)
	if envelopeVerified {
		s.fleetHeartbeat(deviceID)
	}

	serverModifiedAt := s.clientBrandingModifiedAt()
	resp := map[string]any{
		"modified_at": serverModifiedAt,
	}
	// pause_report tells the app that this server takes its paused
	// heartbeats (peer_paused.go).
	if envelopeVerified {
		resp["pause_report"] = true
	}
	// Commands carry their arguments: they are fetched only for an answer
	// that is sealed to the response key the device signed, and stay
	// queued otherwise
	if envelopeVerified && reply != nil {
		forRoot := false
		// A device with the channel gets root's work only there
		whose := everyCommand
		if rootChannel {
			whose = appCommand
			forRoot = len(s.telemetryCommandsForDevice(deviceID, rootCommand)) > 0
		}
		if commands := s.telemetryCommandsForDevice(deviceID, whose); len(commands) > 0 {
			resp["telemetry_commands"] = commands
		}
		// The device's lasting response state, sealed like the commands.
		// An answer to a device that takes it never goes out without it:
		// the device would count that as a silent server
		var state map[string]any
		if !rootChannel {
			state, err = s.responseStateWire(deviceID, verifiedDeviceKey)
		}
		if err != nil {
			log.Printf("[response] state of %s: %v", deviceID, err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "response_state_unavailable"})
			return
		}
		if state != nil {
			resp["response_state"] = state
		}
		if rootChannel && (forRoot || s.rootStateWaits(deviceID)) {
			resp["root_check"] = true
		}
	}
	// disconnect is the field every client obeys, plain or sealed
	if len(disconnect) > 0 {
		resp["disconnect"] = disconnect
	}

	// Request sysinfo if hostname is empty (never received)
	if peer.Hostname == "" {
		resp["sysinfo"] = true
	}

	// An administrator waits for a proof of the device's security chip
	// (#1465). It only brings the proof forward, so it needs no sealed
	// answer; the app hears of it at its next poll too.
	if now, err := NewDeviceProofs(s.db).provesNow(deviceID); err != nil {
		log.Printf("[attest] %s: %v", deviceID, err)
	} else if now {
		resp["prove_now"] = true
	}

	// The Companion's branding is fetched through NeoDesk's richer API. Do not
	// push generic RustDesk config_options to an incoming-only client: those
	// options can contain connection or lockdown settings that conflict with
	// its signed profile. Connection mode itself is never placed here.
	// What of the organization's policy is an option of the apps (updates,
	// idle time) goes to every NeoDesk app: Desktop
	// with its strategy, the Companion as a strategy of only these
	// options (policyOptions)
	updateOptions, strategyOptions, err := s.heartbeatOptions(deviceID, peer, body.Capabilities)
	withheld := s.withholdClientStrategy(deviceID, body, peer.DeviceType, envelopeVerified)
	branding := s.loadBrandingConfig()
	var dropped []string
	if err == nil && stockHeartbeat(body) && !withheld {
		var modifiedAt int64
		if dropped, modifiedAt = s.droppedStrategyOptions(deviceID, body.ModifiedAt, strategyOptions, branding.Profiles.RustDesk.ConfigOptions); len(dropped) > 0 {
			resp["modified_at"] = modifiedAt
		}
	}
	if err != nil {
		// Not known is not none. Without the member an app takes its settings
		// back from the server; one that is null it can't read, so it keeps
		// what it has, and its own modified_at asks again
		log.Printf("[api] strategy options of %s: %v", deviceID, err)
		resp["strategy"] = nil
		resp["modified_at"] = body.ModifiedAt
	} else if (body.ModifiedAt != serverModifiedAt || len(strategyOptions) > 0 || len(dropped) > 0) && !withheld {
		opts := mergeRustDeskStrategyOptions(
			branding.Profiles.RustDesk.ConfigOptions,
			strategyOptions,
		)
		for _, option := range dropped {
			opts[option] = ""
		}
		if len(opts) > 0 {
			resp["strategy"] = map[string]any{
				"config_options": opts,
			}
		}
	} else if withheld && len(updateOptions) > 0 {
		resp["strategy"] = map[string]any{
			"config_options": updateOptions,
		}
	}

	// An installed Companion learns of its update in the sealed answer
	// to its verified heartbeat
	if envelopeVerified && reply != nil {
		if update := s.companionUpdate(r.Context(), deviceID, verifiedDeviceKey, body); update != nil {
			resp["companion_update"] = update
		}
	}

	// This server compares the idle time with the alert rules and doesn't
	// store it; an app tells it to no other
	if reply != nil && slices.Contains(body.Capabilities, CapIdleTime) {
		resp["idle_time_taken"] = true
	}

	if packetKeyWanted && reply != nil {
		resp["packet_key_wanted"] = true
	}

	// connection_mode_command and access_policy are added only inside the
	// sealed envelope.
	s.writeHeartbeatResponse(w, deviceID, resp, reply, verifiedDeviceKey)
}

const maxStrategyPermissionKeyLength = 64

var rustDeskStrategyOptionKeys = map[string]struct{}{
	"enable-file-transfer":  {},
	"disable-clipboard":     {},
	"enable-clipboard":      {},
	"enable-audio":          {},
	"enable-tunnel":         {},
	"enable-camera":         {},
	"enable-remote-restart": {},
	"enable-block-input":    {},
	"enable-privacy-mode":   {},
	// The device audit file (device_audit_options.go); stock RustDesk
	// clients ignore them
	optionAuditFile:      {},
	optionAuditFileNames: {},
}

// Levels of an access rule for one device, from the weakest: a rule for a
// device group or user group, one for the device's user, one for the
// device itself. A stronger level's option wins (device over user over
// group, as the rule sheet says).
const (
	strategyLevelGroup = iota + 1
	strategyLevelUser
	strategyLevelDevice
)

// heartbeatOptions are the options a heartbeat's answer gives a device: those
// of the policy and the device audit file, which every NeoDesk app
// gets, and all of them with the device's access rules. The error is a read
// that failed: then nothing is known of what applies to the device.
func (s *Server) heartbeatOptions(deviceID string, peer *db.Peer, capabilities []string) (update, all map[string]string, err error) {
	if update, err = s.policyOptions(deviceID, capabilities); err != nil {
		return nil, nil, err
	}
	if all, err = s.clientStrategyConfigOptions(deviceID); err != nil {
		return nil, nil, err
	}
	// The device audit file's options go out like the update policy's:
	// also to the Companion, which writes the file too
	auditFile, err := s.deviceAuditOptions(deviceID, peer, all)
	if err != nil {
		return nil, nil, err
	}
	maps.Copy(update, auditFile)
	maps.Copy(all, update)
	return update, all, nil
}

// clientStrategyConfigOptions resolves the access rules the heartbeat hands
// a device: the enabled rules assigned to the device, to the account
// signed in on it, or to a device group it is in, and the rules whose Who
// and where fields (a user group, a device group) take in the device and
// its account. Options of the device's own rules win over its account's,
// which win over its groups' (L414). Only the RustDesk option keys pass,
// so the answer stays safe for stock RustDesk clients. A read that fails is
// an error, never a missing rule.
func (s *Server) clientStrategyConfigOptions(deviceID string) (map[string]string, error) {
	out := map[string]string{}
	if s == nil || s.db == nil {
		return out, nil
	}
	p, err := s.db.GetPeer(deviceID)
	if err != nil || p == nil {
		return out, err
	}
	peerKey, err := s.db.EnsurePeerGUID(p.ID)
	if err != nil {
		return nil, err
	}
	strategies, err := s.db.ListStrategies()
	if err != nil {
		return nil, err
	}
	deviceGroups, userKey, userGroups, err := s.strategyTargetsOf(p)
	if err != nil {
		return nil, err
	}
	var layers [strategyLevelDevice + 1]map[string]string
	for _, strategy := range strategies {
		if strategy == nil || !strategy.Enabled {
			continue
		}
		level := 0
		summary, err := s.db.GetStrategyAssignmentSummary(strategy.GUID)
		if err != nil {
			return nil, err
		}
		switch {
		case summary == nil:
		case containsString(summary.Peers, peerKey):
			level = strategyLevelDevice
		case userKey != "" && containsString(summary.Users, userKey):
			level = strategyLevelUser
		case anyIn(summary.Groups, deviceGroups):
			level = strategyLevelGroup
		}
		if level == 0 && (strategy.DeviceGroupGUID != "" || strategy.UserGroupGUID != "") &&
			(strategy.DeviceGroupGUID == "" || deviceGroups[strategy.DeviceGroupGUID]) &&
			(strategy.UserGroupGUID == "" || userGroups[strategy.UserGroupGUID]) {
			level = strategyLevelGroup
		}
		if level == 0 {
			continue
		}
		var permissions map[string]any
		if json.Unmarshal([]byte(strategy.Permissions), &permissions) != nil {
			continue
		}
		if layers[level] == nil {
			layers[level] = map[string]string{}
		}
		for key, raw := range permissions {
			if len(key) == 0 || len(key) > maxStrategyPermissionKeyLength {
				continue
			}
			if _, allowed := rustDeskStrategyOptionKeys[key]; !allowed {
				continue
			}
			value, ok := normalizeStrategyOptionValue(raw)
			if ok {
				layers[level][key] = value
			}
		}
	}
	for _, layer := range layers {
		for key, value := range layer {
			out[key] = value
		}
	}
	return out, nil
}

// strategyTargetsOf is what an access rule can name a device by besides
// its own key: the device groups it is a member of (stored members of a
// group, the tag groups of its tags and the field groups whose filter it
// meets, as panelGroupPeerIDs counts them),
// the assignment key of the account signed in on it, and that account's
// user groups. A device without an account has none of the last two.
func (s *Server) strategyTargetsOf(p *db.Peer) (deviceGroups map[string]bool, userKey string, userGroups map[string]bool, err error) {
	deviceGroups, userGroups = map[string]bool{}, map[string]bool{}
	if s.panelStore != nil {
		guids, err := s.panelStore.ListDeviceGroupGUIDsForPeer(p.ID)
		if err != nil {
			return nil, "", nil, err
		}
		for _, guid := range guids {
			deviceGroups[guid] = true
		}
		groups, err := s.panelStore.ListPanelDeviceGroups()
		if err != nil {
			return nil, "", nil, err
		}
		for _, g := range groups {
			if filter := strings.TrimSpace(g.TagFilter); g.SourceType == "tag" && filter != "" && strings.TrimSpace(p.Tags) != "" && peerHasTag(p, filter) {
				deviceGroups[g.GUID] = true
			}
			if g.SourceType == devicefields.GroupSource {
				member, err := s.fieldGroupMembers(context.Background(), g.TagFilter, []string{p.ID})
				if err != nil {
					return nil, "", nil, err
				}
				if len(member) == 1 {
					deviceGroups[g.GUID] = true
				}
			}
		}
	}
	username := strings.TrimSpace(p.User)
	if username == "" {
		return deviceGroups, "", userGroups, nil
	}
	u, err := s.db.GetUser(username)
	if err != nil {
		return nil, "", nil, err
	}
	if u != nil {
		if userKey, err = s.db.EnsureUserGUID(u.ID); err != nil {
			return nil, "", nil, err
		}
	}
	if s.panelStore != nil {
		id, err := s.panelStore.GetUserIDByUsername(username)
		if err != nil && !db.IsNoRows(err) {
			return nil, "", nil, err
		}
		if id > 0 {
			guids, err := s.panelStore.ListUserGroupGUIDsForUser(id)
			if err != nil {
				return nil, "", nil, err
			}
			for _, guid := range guids {
				userGroups[guid] = true
			}
		}
	}
	return deviceGroups, userKey, userGroups, nil
}

// anyIn reports whether one of values is in set.
func anyIn(values []string, set map[string]bool) bool {
	for _, v := range values {
		if set[v] {
			return true
		}
	}
	return false
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func normalizeStrategyOptionValue(value any) (string, bool) {
	switch v := value.(type) {
	case bool:
		if v {
			return "Y", true
		}
		return "N", true
	case string:
		if v == "Y" || v == "y" {
			return "Y", true
		}
		if v == "N" || v == "n" {
			return "N", true
		}
	}
	return "", false
}

func mergeRustDeskStrategyOptions(branding, strategy map[string]string) map[string]string {
	out := make(map[string]string, len(branding)+len(strategy))
	for key, value := range branding {
		out[key] = value
	}
	for key, value := range strategy {
		// Branding is an administrator hard lock. A strategy must never
		// replace an explicitly branded option with a weaker value.
		if _, exists := out[key]; exists {
			continue
		}
		out[key] = value
	}
	return out
}

// clientBrandingModifiedAt returns branding revision as Unix ms for heartbeat cursors.
func (s *Server) clientBrandingModifiedAt() int64 {
	cfg := s.loadBrandingConfig()
	if ms := brandingRevisionMillis(cfg); ms > 0 {
		return ms
	}
	// Stable non-zero when no branding saved yet so clients can latch a cursor.
	return 1
}

// handleClientSysinfo receives hardware/software info from RustDesk clients.
// POST /api/sysinfo
// Request:  { "id": "DEVICE_ID", "hostname": "...", "platform": "...", "os": "...", "version": "..." ... }
// Response: plain text "SYSINFO_UPDATED" (activates PRO mode in client),
//
//	"ID_NOT_FOUND" (client retries), or "ERROR".
func (s *Server) handleClientSysinfo(w http.ResponseWriter, r *http.Request) {
	// The address's ceiling of the client API (L498). The 429 makes a
	// client try again two minutes later; ID_NOT_FOUND, the answer before,
	// made it send sysinfo again with its next heartbeat.
	if !s.allowClientAPIAddress(w, s.remoteIP(r), "sysinfo") {
		return
	}

	var body struct {
		ID         string `json:"id"`
		UUID       string `json:"uuid"`
		Hostname   string `json:"hostname"`
		Platform   string `json:"platform"`
		OS         string `json:"os"`
		Version    string `json:"version"`
		ProductSKU string `json:"product_sku"`
		ConnMode   string `json:"conn_mode"`
		// PlatformAdditions: "nd_signin": 1 says the device's NeoDesk opens
		// sealed sign-ins (noteSealedSigninReport)
		PlatformAdditions json.RawMessage `json:"platform_additions"`
		// RustDesk's preset address book options (#487)
		PresetBook     string `json:"preset-address-book-name"`
		PresetTag      string `json:"preset-address-book-tag"`
		PresetAlias    string `json:"preset-address-book-alias"`
		PresetPassword string `json:"preset-address-book-password"`
		PresetNote     string `json:"preset-address-book-note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ID_NOT_FOUND")) //nolint:errcheck
		return
	}

	deviceID := body.ID
	if deviceID == "" {
		deviceID = body.UUID
	}
	if deviceID == "" || !peer.ValidID(deviceID) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ID_NOT_FOUND")) //nolint:errcheck
		return
	}

	// Verify peer exists, by the uuid it registered with
	peer, err := s.db.GetPeer(deviceID)
	if err == nil && peer == nil {
		// A waiting device: its request shows the name it sends here. The
		// answer stays ID_NOT_FOUND, so the client sends it again after
		// approval.
		osValue := body.Platform
		if osValue == "" {
			osValue = body.OS
		}
		s.notePendingSysinfo(deviceID, body.UUID, truncate(body.Hostname, 255), truncate(osValue, 255), truncate(body.Version, 64))
	}
	if err != nil || peer == nil || !sameRegisteredUUID(peer.UUID, body.UUID) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ID_NOT_FOUND")) //nolint:errcheck
		return
	}

	// A banned device, and one whose key the signal server refuses (the
	// machine that sends it may not be the device), is answered as unknown
	// and nothing is stored (L452)
	if peer.Banned || s.keyRefused(deviceID) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ID_NOT_FOUND")) //nolint:errcheck
		return
	}
	s.classifyPeerFromClient(peer, body.ProductSKU, body.ConnMode, false)

	// Use platform or os field (RustDesk client may send either)
	osValue := body.Platform
	if osValue == "" {
		osValue = body.OS
	}

	// Truncate fields to safe lengths
	hostname := truncate(body.Hostname, 255)
	osVal := truncate(osValue, 255)
	version := truncate(body.Version, 64)

	if err := s.db.UpdatePeerSysinfo(deviceID, hostname, osVal, version); err != nil {
		s.auditLog.Log(audit.ActionSysinfoError, deviceID, "sysinfo", map[string]string{"error": err.Error()})
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ERROR")) //nolint:errcheck
		return
	}

	s.auditLog.Log(audit.ActionSysinfoUpdated, deviceID, "sysinfo", map[string]string{
		"hostname": hostname,
		"os":       osVal,
		"version":  version,
	})
	s.noteSealedSigninReport(deviceID, body.PlatformAdditions)
	s.sharedABService().JoinPresetLogged(deviceID, addressbooks.Preset{Book: body.PresetBook, Tag: body.PresetTag,
		Alias: body.PresetAlias, Password: body.PresetPassword, Note: body.PresetNote}, func(format string, args ...any) {
		log.Printf("[api] "+format, args...)
	})

	w.Header().Set("Content-Type", "text/plain")
	w.Write([]byte("SYSINFO_UPDATED")) //nolint:errcheck
}

// handleClientSysinfoVer checks if sysinfo needs to be re-uploaded.
// POST /api/sysinfo_ver
// Returns a hash of existing sysinfo; empty response triggers full upload.
func (s *Server) handleClientSysinfoVer(w http.ResponseWriter, r *http.Request) {
	// The address's ceiling of the client API (L498)
	if !s.allowClientAPIAddress(w, s.remoteIP(r), "sysinfo_ver") {
		return
	}

	var body struct {
		ID   string `json:"id"`
		UUID string `json:"uuid"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("")) //nolint:errcheck
		return
	}

	deviceID := body.ID
	if deviceID == "" {
		deviceID = body.UUID
	}
	if deviceID == "" || !peer.ValidID(deviceID) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("")) //nolint:errcheck
		return
	}

	peer, err := s.db.GetPeer(deviceID)
	if err != nil || peer == nil || peer.Hostname == "" {
		// No sysinfo → trigger upload
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("")) //nolint:errcheck
		return
	}

	// Build a deterministic hash from stored sysinfo fields
	h := sha256.New()
	h.Write([]byte(peer.Hostname))
	h.Write([]byte(peer.OS))
	h.Write([]byte(peer.Version))
	hash := hex.EncodeToString(h.Sum(nil))[:16]

	w.Header().Set("Content-Type", "text/plain")
	w.Write([]byte(hash)) //nolint:errcheck
}

// pendingRegisterUUIDField is the field of a waiting request in which the
// signal server keeps the uuid of the device's first RegisterPk.
const pendingRegisterUUIDField = "register_uuid"

// notePendingSysinfo fills the empty name, system and version of a waiting
// request from a stock RustDesk client's system information, which it
// sends before it is approved. Only system information with the uuid of
// the request's RegisterPk counts; fields the request has stay as they are.
func (s *Server) notePendingSysinfo(deviceID, uuid, hostname, osValue, version string) {
	raw, err := s.db.GetConfig(pendingDevicePrefix + deviceID)
	if err != nil || raw == "" {
		return
	}
	request := map[string]any{}
	if json.Unmarshal([]byte(raw), &request) != nil {
		return
	}
	registered, _ := request[pendingRegisterUUIDField].(string)
	if !sameRegisteredUUID(registered, uuid) {
		return
	}
	changed := false
	for field, value := range map[string]string{"hostname": hostname, "platform": osValue, "version": version} {
		if current, _ := request[field].(string); strings.TrimSpace(current) == "" && strings.TrimSpace(value) != "" {
			request[field] = value
			changed = true
		}
	}
	if !changed {
		return
	}
	data, err := json.Marshal(request)
	if err != nil {
		return
	}
	if err := s.db.SetConfig(pendingDevicePrefix+deviceID, string(data)); err != nil {
		log.Printf("[API] Could not note the system information of waiting device %s: %v", deviceID, err)
	}
}

// truncate returns s capped at maxLen bytes.
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

// deviceUUIDLogID is the start of a device's uuid for log lines. The uuid
// binds the device's id together with its key, so a line names the device
// by its first eight characters only.
func deviceUUIDLogID(uuid string) string {
	if len(uuid) <= 8 {
		return uuid
	}
	return uuid[:8] + "…"
}
