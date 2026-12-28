// Auth handlers implement user authentication, user management,
// API key management, and TOTP 2FA endpoints for the NeoDesk API.
package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Context keys for authenticated request metadata.
type contextKey string

const (
	ctxKeyRole     contextKey = "role"
	ctxKeyUsername contextKey = "username"
	ctxKeyUser     contextKey = "user"    // Full db.User object
	ctxKeyOrgID    contextKey = "org_id"  // Organization ID (empty for global users)
	ctxKeyAPIKey   contextKey = "api_key" // set when an API key, not a person, signed the request
)

// viaAPIKey reports whether the request's credential was an API key on the
// listener. The console's calls in this process are not: the console checks
// the signed-in person before it calls.
func viaAPIKey(r *http.Request) bool {
	byKey, _ := r.Context().Value(ctxKeyAPIKey).(bool)
	return byKey
}

// requirePerson refuses an API key: accounts, role permissions, API keys
// and second factors change only for a signed-in person, whom the routes
// then hold to the role rules (mayGiveRole). A key has no person who could
// be held to them, and the console's own key would otherwise let anyone
// who read it make a super admin (L387).
func (s *Server) requirePerson(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if viaAPIKey(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "An API key cannot change accounts, role permissions or API keys. Sign in as a person to do this."})
			return
		}
		handler(w, r)
	}
}

// requireSuperAdmin lets the roles through that hold every permission: a
// super admin, an API key made with that role, which only a super admin
// can give, and the console calling in this process, which checks the
// signed-in person before. It guards the settings that decide who signs
// in and with which role, and the config route, which writes any of them.
// It goes behind requirePermission.
func requireSuperAdmin(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !auth.IsSuperAdminRole(getRoleFromCtx(r)) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only super admins can use this route"})
			return
		}
		handler(w, r)
	}
}

// mayGiveRole reports whether the caller may give an account or an API key
// the role target: the role boundary of auth.CanAssignRole, and every
// permission target holds in effect, overrides included, the caller holds
// too. No account gives more than it has.
func (s *Server) mayGiveRole(r *http.Request, target string) bool {
	caller := getRoleFromCtx(r)
	if !auth.CanAssignRole(caller, target) {
		return false
	}
	if auth.IsSuperAdminRole(caller) {
		return true
	}
	for _, p := range auth.AllPermissions {
		held, err := s.RoleHasPermission(target, p)
		if err != nil {
			log.Printf("api: permission lookup failed for role %q permission %q: %v", target, p, err)
			return false
		}
		if held && !s.roleHolds(caller, p) {
			return false
		}
	}
	return true
}

// getRoleFromCtx returns the authenticated user's role from the request context.
func getRoleFromCtx(r *http.Request) string {
	if v, ok := r.Context().Value(ctxKeyRole).(string); ok {
		return v
	}
	return ""
}

// getUsernameFromCtx returns the authenticated username from the request context.
func getUsernameFromCtx(r *http.Request) string {
	if v, ok := r.Context().Value(ctxKeyUsername).(string); ok {
		return v
	}
	return ""
}

// getOrgIDFromCtx returns the org ID embedded in the JWT token (empty for global users).
func getOrgIDFromCtx(r *http.Request) string {
	if v, ok := r.Context().Value(ctxKeyOrgID).(string); ok {
		return v
	}
	return ""
}

// requireRole wraps a handler to enforce minimum role permissions.
func (s *Server) requireRole(role string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userRole := getRoleFromCtx(r)
		if !auth.HasPermission(userRole, role) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Insufficient permissions"})
			return
		}
		handler(w, r)
	}
}

// requirePanelAdmin allows super_admin, legacy admin, and global_admin.
// Matches Node.js requireAdmin (web-nodejs/middleware/auth.js).
func (s *Server) requirePanelAdmin(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userRole := getRoleFromCtx(r)
		if auth.IsSuperAdminRole(userRole) || userRole == auth.RoleGlobalAdmin {
			handler(w, r)
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Insufficient permissions"})
	}
}

// resolvePermission applies the persisted role override, if present, before
// falling back to the built-in role map. The bool pair is
// (granted, hasOverride). Database failures are returned to the caller so
// authorization never silently falls back to a permissive default.
func (s *Server) resolvePermission(role, permission string) (bool, bool, error) {
	if s.db == nil {
		return auth.RoleHasPermission(role, permission), false, nil
	}

	overrides, err := s.db.ListRolePermissions(role)
	if err != nil {
		return false, false, err
	}
	for _, override := range overrides {
		if override != nil && override.Permission == permission {
			return override.Granted, true, nil
		}
	}
	// An override under an older name (chat.access) counts for the
	// permissions it stands for
	for _, override := range overrides {
		if override != nil && slices.Contains(auth.LegacyPermissions[override.Permission], permission) {
			return override.Granted, true, nil
		}
	}
	return auth.RoleHasPermission(role, permission), false, nil
}

// RoleHasPermission reports whether role holds perm as requirePermission
// decides it: never for device credentials or a permission pro may not
// hold, always for super admins, else the stored override or the built-in
// map. A failed override lookup is returned as the error. The MeshCentral
// gateway asks it for the actions of /control.ashx.
func (s *Server) RoleHasPermission(role, perm string) (bool, error) {
	if auth.IsDeviceRole(role) || (auth.IsProRole(role) && auth.ProRoleBlocksPermission(perm)) {
		return false, nil
	}
	if auth.IsSuperAdminRole(role) {
		return true, nil
	}
	granted, _, err := s.resolvePermission(role, perm)
	if err != nil {
		return false, err
	}
	return granted, nil
}

// roleHolds is RoleHasPermission with a failed override lookup counted as
// not held.
func (s *Server) roleHolds(role, perm string) bool {
	granted, err := s.RoleHasPermission(role, perm)
	if err != nil {
		log.Printf("api: permission lookup failed for role %q permission %q: %v", role, perm, err)
		return false
	}
	return granted
}

// requirePermission wraps a handler to enforce a specific granular permission.
// Checks custom DB overrides first, then falls back to default role permissions.
func (s *Server) requirePermission(perm string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userRole := getRoleFromCtx(r)

		// Device credentials authenticate an agent to its own protocol only.
		// Never honor DB permission overrides for this internal role.
		if auth.IsDeviceRole(userRole) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Device credentials cannot access this endpoint"})
			return
		}

		if auth.IsProRole(userRole) && auth.ProRoleBlocksPermission(perm) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Insufficient permissions"})
			return
		}

		// Super admin (and legacy admin) always has all permissions
		if auth.IsSuperAdminRole(userRole) {
			handler(w, r)
			return
		}

		// Check DB-stored custom permission overrides first. Do not treat a
		// database failure as "no override": that would fail open for roles
		// whose defaults grant the permission.
		if s.db != nil {
			granted, overridden, err := s.resolvePermission(userRole, perm)
			if err != nil {
				log.Printf("api: permission lookup failed for role %q permission %q: %v", userRole, perm, err)
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{
					"error": "Permission service unavailable",
				})
				return
			}
			if overridden {
				if granted {
					handler(w, r)
					return
				}
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Insufficient permissions"})
				return
			}
		}

		// Fall back to built-in default role permissions
		if auth.RoleHasPermission(userRole, perm) {
			handler(w, r)
			return
		}

		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Insufficient permissions"})
	}
}

// permitted answers whether the caller holds perm as requirePermission
// decides it. When it does not, the refusal has been written.
func (s *Server) permitted(w http.ResponseWriter, r *http.Request, perm string) bool {
	ok := false
	s.requirePermission(perm, func(http.ResponseWriter, *http.Request) { ok = true })(w, r)
	return ok
}

// requireAnyPermission lets a caller in that holds at least one of perms,
// as requirePermission decides each. A handler behind it asks the one it
// needs once it knows which.
func (s *Server) requireAnyPermission(perms []string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		role := getRoleFromCtx(r)
		for _, perm := range perms {
			granted, err := s.RoleHasPermission(role, perm)
			if err != nil {
				log.Printf("api: permission lookup failed for role %q permission %q: %v", role, perm, err)
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Permission service unavailable"})
				return
			}
			if granted {
				handler(w, r)
				return
			}
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Insufficient permissions"})
	}
}

// requireOrgMembership wraps a handler to enforce that the authenticated user
// belongs to the organization identified by the URL path parameter.
// Global admins bypass the check. Org-scoped users must match their JWT org_id.
func (s *Server) requireOrgMembership(paramName string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userRole := getRoleFromCtx(r)

		// Super admin, legacy admin, and global_admin can access any org
		if auth.IsSuperAdminRole(userRole) || userRole == auth.RoleGlobalAdmin {
			handler(w, r)
			return
		}

		// Get the org ID from the URL path parameter
		targetOrgID := r.PathValue(paramName)
		if targetOrgID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Organization ID required"})
			return
		}

		if s.inOrg(r, targetOrgID) {
			handler(w, r)
			return
		}

		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Not a member of this organization"})
	}
}

// refuseOrgSignIn refuses a caller signed in at /api/org/login, an
// organization's client sign-in: it reads only its organization and the
// address book (DECISIONS A169), not the members, invitations, devices,
// settings, stored passwords or policies, whatever organization role it
// has stored. Server accounts pass on to handler.
// orgSignInOr lets an organization sign-in through to the handler (which
// keeps it to its own organization) and asks any other caller the
// permission, as the console's route for the same data does.
func (s *Server) orgSignInOr(perm string, handler http.HandlerFunc) http.HandlerFunc {
	checked := s.requirePermission(perm, handler)
	return func(w http.ResponseWriter, r *http.Request) {
		if getRoleFromCtx(r) == orgTokenRole {
			handler(w, r)
			return
		}
		checked(w, r)
	}
}

// requireAdminRole lets the four admin roles through, as the console's
// RequireAdmin does: super admins, administrators, server admins and
// global admins.
func (s *Server) requireAdminRole(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !auth.IsServerLevel(getRoleFromCtx(r)) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Insufficient permissions"})
			return
		}
		handler(w, r)
	}
}

func refuseOrgSignIn(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if getRoleFromCtx(r) == orgTokenRole {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "An organization sign-in reads only its organization and the address book"})
			return
		}
		handler(w, r)
	}
}

// callerOrgUser is the caller's organization user row in orgID: the row an
// organization token was issued for, or the membership of a server account,
// which is linked to it by its id. nil when the caller is no member. A row
// without a link is an organization's own sign-in. An API key is no member
// of any.
func (s *Server) callerOrgUser(r *http.Request, orgID string) *db.OrgUser {
	username := getUsernameFromCtx(r)
	if username == "" || orgID == "" || viaAPIKey(r) {
		return nil
	}
	if own := getOrgIDFromCtx(r); own != "" {
		if own != orgID {
			return nil
		}
		u, err := s.db.GetOrgUserByUsername(orgID, strings.TrimPrefix(username, orgTokenSubject(orgID, "")))
		if err != nil {
			return nil
		}
		return u
	}
	user, ok := r.Context().Value(ctxKeyUser).(*db.User)
	if !ok || user == nil {
		var err error
		if user, err = s.db.GetUser(username); err != nil || user == nil {
			return nil
		}
	}
	if user.ID <= 0 {
		return nil
	}
	u, err := s.db.GetOrgUserByServerUserID(orgID, user.ID)
	if err != nil {
		return nil
	}
	return u
}

// inOrg reports whether the caller belongs to the organization: a token of
// it, or a server account that is a member.
func (s *Server) inOrg(r *http.Request, orgID string) bool {
	if own := getOrgIDFromCtx(r); own != "" {
		return own == orgID
	}
	return s.callerOrgUser(r, orgID) != nil
}

// requireOrgManager lets through super admins, global admins and members
// whose organization role is owner or admin in the organization of the path
// value paramName.
func (s *Server) requireOrgManager(paramName string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		role := getRoleFromCtx(r)
		if auth.IsSuperAdminRole(role) || role == auth.RoleGlobalAdmin {
			handler(w, r)
			return
		}
		if u := s.callerOrgUser(r, r.PathValue(paramName)); u != nil && (u.Role == db.OrgRoleOwner || u.Role == db.OrgRoleAdmin) {
			handler(w, r)
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only an owner or admin of this organization may do this"})
	}
}

// requireConsoleCaller lets through only the console: a request that came
// through InternalHandler or one that the panel trust statement
// authenticated.
func (s *Server) requireConsoleCaller(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if arrivedInternally(r) || s.viaPanelTrust(r) {
			handler(w, r)
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only the console may call this endpoint"})
	}
}

// viaPanelTrust reports whether authenticateRequest took the request's
// credential from the panel trust statement. It does whenever this holds,
// and a statement that fails verification ends the request with 401.
func (s *Server) viaPanelTrust(r *http.Request) bool {
	return r.Header.Get(PanelTrustHeader) != "" && s.panelTrustEnabled() && s.panelTrustPeerAllowed(r)
}

// canReadDeviceOrg reports whether the caller may read data for a device that
// belongs to orgID.
//
// Devices without an organisation are server-level and visible to any caller
// that already passed the route's permission check. For org-bound devices only
// server admins, global admins and members of that organisation may read.
// (audit M8, 2026-11-13)
func (s *Server) canReadDeviceOrg(r *http.Request, orgID string) bool {
	if orgID == "" {
		return true
	}
	userRole := getRoleFromCtx(r)
	if auth.IsSuperAdminRole(userRole) || userRole == auth.RoleGlobalAdmin {
		return true
	}
	return s.inOrg(r, orgID)
}

// --- Login Handlers ---

// handleLogin authenticates a user with username+password and returns a JWT token.
// If TOTP is enabled, returns a partial token requiring 2FA completion.
// POST /api/auth/login
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	// Per-IP login rate limiting (S8). Only failed sign-ins count: people
	// behind one office address sign in all day (L352)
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

	// SECURITY (audit fix H-03, 2026-04-10): per-username rate limiting in
	// addition to per-IP. Defeats credential-stuffing from a rotating IP pool
	// hammering a single high-value account (e.g. "admin").
	userKey := signInAccountKey(body.Username)
	if s.signInBlocked(userKey) {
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
		s.countFailedSignIn(clientIP, userKey)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "This account uses single sign-on. Please log in with your identity provider."})
		return
	case passwordLoginInvalid:
		s.countFailedSignIn(clientIP, userKey)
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

	// If TOTP is enabled, issue a short-lived partial token that requires 2FA completion.
	// H4: Use 5-minute TTL instead of the default 24h to limit brute-force window.
	if user.TOTPEnabled {
		partialToken, err := s.jwtManager.GenerateWithTTL(user.Username, "__2fa_pending__", 5*time.Minute)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Token generation failed"})
			return
		}
		notePending2FA(r)
		// The account's name and provider, as with a token: a directory
		// may name the account other than it was typed
		writeJSON(w, http.StatusOK, map[string]any{
			"requires_2fa":  true,
			"partial_token": partialToken,
			"username":      user.Username,
			"auth_provider": providerOf(user),
		})
		return
	}

	// No 2FA — issue full token
	token, err := s.jwtManager.Generate(user.Username, user.Role)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Token generation failed"})
		return
	}

	_ = s.db.UpdateUserLogin(user.ID)
	writeLoginSuccess(w, user, token)
}

// signInAccountKey is the limiter's key for a user name: one for every
// letter case and for spaces at the ends, since a directory signs all of
// them in to one account.
func signInAccountKey(username string) string {
	return "user:" + strings.ToLower(strings.TrimSpace(username))
}

// signInBlocked reports whether too many failed sign-ins came from an
// address, or for an account ("user:<name>"), in the limiter's window.
func (s *Server) signInBlocked(key string) bool {
	return s.loginLimiter != nil && s.loginLimiter.IsBlocked(key)
}

// countFailedSignIn counts a failed sign-in against an address and an
// account. Sign-ins that succeed are not counted.
func (s *Server) countFailedSignIn(keys ...string) {
	if s.loginLimiter == nil {
		return
	}
	for _, key := range keys {
		s.loginLimiter.Allow(key)
	}
}

func writeLoginSuccess(w http.ResponseWriter, user *db.User, token string, extra ...map[string]any) {
	provider := user.AuthProvider
	if provider == "" {
		provider = db.AuthProviderLocal
	}
	resp := map[string]any{
		"token":         token,
		"role":          user.Role,
		"username":      user.Username,
		"auth_provider": provider,
	}
	if len(extra) > 0 {
		for k, v := range extra[0] {
			resp[k] = v
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// writeCodeNotChecked answers a two-factor code that wasn't checked: 429
// for an account with too many wrong ones, 503 when their number can't be
// read.
func (s *Server) writeCodeNotChecked(w http.ResponseWriter, clientIP, username string, err error) {
	var refused *auth.TooManyCodes
	if !errors.As(err, &refused) {
		log.Printf("[auth] two-factor code of %q not checked: %v", username, err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "The code could not be checked. Please try again."})
		return
	}
	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionAuthLoginFailed, clientIP, username, map[string]string{"reason": "too_many_totp", "until": httpx.ISOTime(refused.Until)})
	}
	w.Header().Set("Retry-After", strconv.FormatInt(refused.RetryAfter, 10))
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": refused.Refusal()})
}

// handleLogin2FA completes a two-factor authentication login.
// POST /api/auth/login/2fa
func (s *Server) handleLogin2FA(w http.ResponseWriter, r *http.Request) {
	// Per-IP rate limiting for 2FA attempts (H3: prevent TOTP brute-force)
	clientIP := s.signInIP(r)
	if s.loginLimiter != nil && !s.loginLimiter.Allow(clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "Too many 2FA attempts. Please try again later.",
		})
		return
	}

	var body struct {
		PartialToken string `json:"partial_token"`
		Code         string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	claims, err := s.jwtManager.Validate(body.PartialToken)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid or expired partial token"})
		return
	}

	// H-03: per-username 2FA rate limiting (in addition to per-IP), apart
	// from the wrong passwords for the name
	if claims != nil && claims.Sub != "" {
		if s.loginLimiter != nil && !s.loginLimiter.Allow("2fa:"+signInAccountKey(claims.Sub)) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{
				"error": "Too many 2FA attempts. Please try again later.",
			})
			return
		}
	}
	if claims.Role != "__2fa_pending__" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Not a 2FA partial token"})
		return
	}

	user, err := s.db.GetUser(claims.Sub)
	if err != nil || user == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "User not found"})
		return
	}
	if issuedBeforeCredentialsChanged(claims, user) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid or expired partial token"})
		return
	}
	if user.Disabled {
		writeAccountDisabled(w)
		return
	}

	right := false
	if auth.IsTOTPCode(body.Code) {
		try, err := s.wrongCodes.Try(r.Context(), user.ID)
		if err != nil {
			s.writeCodeNotChecked(w, clientIP, user.Username, err)
			return
		}
		if right = auth.ValidateTOTP(user.TOTPSecret, body.Code); right {
			try.Right(r.Context())
		}
	}
	if !right {
		// H4: fall back to recovery code consumption (single-use).
		if user.TOTPRecoveryCodes != "" {
			newStore, matched, rcErr := auth.ConsumeRecoveryCode(user.TOTPRecoveryCodes, body.Code)
			if rcErr != nil {
				log.Printf("api: recovery code consume failed for user %d: %v", user.ID, rcErr)
			}
			if matched {
				user.TOTPRecoveryCodes = newStore
				if err := s.db.UpdateUser(user); err != nil {
					log.Printf("api: persist consumed recovery code failed for user %d: %v", user.ID, err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
					return
				}
				if s.auditLog != nil {
					s.auditLog.Log(audit.ActionAuthLogin, clientIP, user.Username, map[string]string{"2fa": "recovery_code"})
				}
				token, err := s.jwtManager.Generate(user.Username, user.Role)
				if err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Token generation failed"})
					return
				}
				_ = s.db.UpdateUserLogin(user.ID)
				writeLoginSuccess(w, user, token, map[string]any{"used_recovery_code": true})
				return
			}
		}

		if s.auditLog != nil {
			s.auditLog.Log(audit.ActionAuthLoginFailed, clientIP, claims.Sub, map[string]string{"reason": "invalid_totp"})
		}
		s.twoFactorFailed(r)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid TOTP code"})
		return
	}

	token, err := s.jwtManager.Generate(user.Username, user.Role)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Token generation failed"})
		return
	}

	_ = s.db.UpdateUserLogin(user.ID)

	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionAuthLogin, clientIP, user.Username, map[string]string{"2fa": "true"})
	}

	writeLoginSuccess(w, user, token)
}

// handleAuthMe returns current authenticated user info.
// GET /api/auth/me
func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	username := getUsernameFromCtx(r)
	user, err := s.db.GetUser(username)
	if err != nil || user == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "User not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":              user.ID,
		"username":        user.Username,
		"role":            user.Role,
		"totp_enabled":    user.TOTPEnabled,
		"is_server_admin": user.IsServerAdmin,
		"created_at":      user.CreatedAt,
		"last_login":      user.LastLogin,
	})
}

// --- User Management Handlers (admin only) ---

// handleListUsers returns all users without sensitive fields.
// GET /api/users
func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	// Detect RustDesk client group model request: sends ?accessible&status=1
	// and expects {total,data} envelope with UserPayload format.
	if r.URL.Query().Has("accessible") || r.URL.Query().Has("pageSize") {
		s.handleClientUsersList(w, r)
		return
	}

	users, err := s.db.ListUsers()
	if err != nil {
		log.Printf("api: list users failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	type userView struct {
		ID            int64      `json:"id"`
		Username      string     `json:"username"`
		Role          string     `json:"role"`
		AuthProvider  string     `json:"auth_provider"`
		TOTPEnabled   bool       `json:"totp_enabled"`
		IsServerAdmin bool       `json:"is_server_admin"`
		CreatedAt     httpx.Time `json:"created_at"`
		LastLogin     httpx.Time `json:"last_login"`
	}

	result := make([]userView, len(users))
	for i, u := range users {
		provider := u.AuthProvider
		if provider == "" {
			provider = db.AuthProviderLocal
		}
		result[i] = userView{
			ID: u.ID, Username: u.Username, Role: u.Role,
			AuthProvider: provider,
			TOTPEnabled:  u.TOTPEnabled, IsServerAdmin: u.IsServerAdmin,
			CreatedAt: u.CreatedAt, LastLogin: u.LastLogin,
		}
	}
	writeJSON(w, http.StatusOK, result)
}

// handleClientUsersList returns users in the {total,data} envelope format
// expected by the RustDesk Flutter client's group model (UserPayload format).
//
// Only return users that have at least one device assigned
// (peer.User matches username). Users without devices create misleading sidebar
// entries that lead to empty device lists when clicked.
func (s *Server) handleClientUsersList(w http.ResponseWriter, r *http.Request) {
	users, err := s.db.ListUsers()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"total": 0,
			"data":  []any{},
		})
		return
	}

	// Build set of usernames that have at least one peer assigned
	allPeers, _ := s.db.ListPeers(false)
	usersWithDevices := make(map[string]bool)
	for _, p := range allPeers {
		if p.User != "" {
			usersWithDevices[p.User] = true
		}
	}

	result := make([]map[string]any, 0, len(users))
	for _, u := range users {
		// Skip users that have no devices assigned — they create empty
		// sidebar entries in the RustDesk client
		if !usersWithDevices[u.Username] {
			continue
		}

		// Convert role to status int: 1=active (normal), 0=disabled
		statusInt := 1
		isAdmin := u.Role == "admin" || u.Role == "super_admin" || u.IsServerAdmin

		userGUID, _ := s.db.EnsureUserGUID(u.ID)

		result = append(result, map[string]any{
			"name":         u.Username,
			"display_name": u.Username,
			"guid":         userGUID,
			"email":        "",
			"note":         "",
			"status":       statusInt,
			"is_admin":     isAdmin,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"total": len(result),
		"data":  result,
	})
}

// handleUsersWithClientFallback detects RustDesk client requests (with
// ?accessible or ?pageSize) and returns the current user without requiring
// user.view permission. This prevents the client's group pull from failing
// for operator users. Admin panel requests fall through to the full
// permission-protected list handler.
// _getUsers() failure causes _getPeers() to never run.
func (s *Server) handleUsersWithClientFallback(w http.ResponseWriter, r *http.Request) {
	// RustDesk client sends ?accessible=&status=1&pageSize=100
	if r.URL.Query().Has("accessible") || r.URL.Query().Has("pageSize") {
		username := getUsernameFromCtx(r)
		role := getRoleFromCtx(r)

		// Pro accounts activate RustDesk PRO only — no device inventory sidebar.
		if auth.IsProRole(role) {
			writeJSON(w, http.StatusOK, map[string]any{
				"total": 0,
				"data":  []any{},
			})
			return
		}

		// If user has effective user.view permission, return full list.
		// This must include role_permissions denies; client requests are not a
		// bypass for the panel's full user directory.
		hasUserView := auth.IsSuperAdminRole(role)
		if !hasUserView {
			granted, _, err := s.resolvePermission(role, auth.PermUserView)
			hasUserView = err == nil && granted
		}
		if hasUserView {
			s.handleClientUsersList(w, r)
			return
		}

		// For operators without user.view: only include this user in the
		// sidebar if they have at least one device assigned. Otherwise
		// clicking the name shows an empty device list.
		// Returning {total:0, data:[]} still satisfies _getUsers() so _getPeers()
		// is called and all devices are shown under groups.
		allPeers, _ := s.db.ListPeers(false)
		hasDevices := false
		for _, p := range allPeers {
			if p.User == username {
				hasDevices = true
				break
			}
		}
		if !hasDevices {
			writeJSON(w, http.StatusOK, map[string]any{
				"total": 0,
				"data":  []any{},
			})
			return
		}

		statusInt := 1
		isAdmin := auth.IsSuperAdminRole(role)
		writeJSON(w, http.StatusOK, map[string]any{
			"total": 1,
			"data": []map[string]any{{
				"name":         username,
				"display_name": username,
				"email":        "",
				"note":         "",
				"status":       statusInt,
				"is_admin":     isAdmin,
			}},
		})
		return
	}

	// Admin panel request — require user.view permission
	s.requirePermission(auth.PermUserView, s.handleListUsers)(w, r)
}

// handleCreateUser creates a new user account.
// POST /api/users
func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}
	if body.Username == "" || body.Password == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Username and password required"})
		return
	}
	if err := auth.CheckNewPassword(body.Password); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if body.Role == "" {
		body.Role = auth.RoleViewer
	}
	if !auth.ValidRole(body.Role) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid role"})
		return
	}

	// Role boundary: the branched hierarchy, and no permission the caller
	// does not hold itself.
	if !s.mayGiveRole(r, body.Role) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cannot assign a role higher than your own"})
		return
	}

	hash, err := auth.HashPassword(body.Password)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Password hash failed"})
		return
	}

	user := &db.User{
		Username:     body.Username,
		PasswordHash: hash,
		Role:         body.Role,
		AuthProvider: db.AuthProviderLocal,
	}
	if err := s.db.CreateUser(user); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Username already exists or DB error"})
		return
	}

	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionUserCreated, s.eventActor(r), body.Username, map[string]string{"role": body.Role})
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id": user.ID, "username": user.Username, "role": user.Role,
	})
}

// mayChangeAccount reports whether the caller may change or delete the
// account: its own, or one whose role the caller could give (mayGiveRole).
func (s *Server) mayChangeAccount(r *http.Request, target *db.User) bool {
	if caller, ok := r.Context().Value(ctxKeyUser).(*db.User); ok && caller != nil && caller.ID == target.ID {
		return true
	}
	return s.mayGiveRole(r, target.Role)
}

// handleUpdateUser updates a user's password and/or role.
// PUT /api/users/{id}
func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid user ID"})
		return
	}

	user, err := s.db.GetUserByID(id)
	if err != nil || user == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
		return
	}
	if !s.mayChangeAccount(r, user) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cannot change an account with a role higher than your own"})
		return
	}

	var body struct {
		Username string `json:"username,omitempty"`
		Password string `json:"password,omitempty"`
		Role     string `json:"role,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	// Username change. Provider-managed accounts keep
	// the name the IdP/Directory issues, otherwise the next login would recreate
	// the old identity. The rename cascades to address books, org membership and
	// strategy assignments in one transaction.
	if newUsername := strings.TrimSpace(body.Username); newUsername != "" && newUsername != user.Username {
		provider := user.AuthProvider
		if provider == "" {
			provider = db.AuthProviderLocal
		}
		if provider != db.AuthProviderLocal {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "Username is managed by the identity provider for LDAP/OIDC accounts",
			})
			return
		}
		if !db.ValidUsername(newUsername) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid username"})
			return
		}
		if err := s.db.RenameUser(id, newUsername); err != nil {
			switch {
			case errors.Is(err, db.ErrUsernameTaken):
				writeJSON(w, http.StatusConflict, map[string]string{"error": "Username already exists"})
			case errors.Is(err, db.ErrInvalidUsername):
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid username"})
			default:
				log.Printf("api: rename user %d failed: %v", id, err)
				writeInternalError(w, err, "RenameUser")
			}
			return
		}
		if s.auditLog != nil {
			s.auditLog.Log(audit.ActionUserUpdated, s.eventActor(r), newUsername, map[string]string{
				"renamed_from": user.Username,
			})
		}
		user.Username = newUsername
	}

	if body.Password != "" {
		// LDAP/OIDC accounts have no usable local password. Setting
		// one here would re-open the dual-authentication hole, so reject it.
		provider := user.AuthProvider
		if provider == "" {
			provider = db.AuthProviderLocal
		}
		if provider != db.AuthProviderLocal {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Cannot set a local password on an LDAP/OIDC account"})
			return
		}
		if err := auth.CheckNewPassword(body.Password); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		hash, err := auth.HashPassword(body.Password)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Password hash failed"})
			return
		}
		user.PasswordHash = hash
	}
	if body.Role != "" {
		if !auth.ValidRole(body.Role) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid role"})
			return
		}

		callerUsername := getUsernameFromCtx(r)

		// Prevent self-demotion (admin cannot lower their own role).
		if user.Username == callerUsername && auth.RoleLevel(body.Role) < auth.RoleLevel(user.Role) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cannot demote yourself"})
			return
		}

		// Role boundary: the branched hierarchy, and no permission the
		// caller does not hold itself.
		if !s.mayGiveRole(r, body.Role) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cannot assign a role higher than your own"})
			return
		}

		// Prevent demoting the last super-admin/admin that can sign in.
		if auth.IsSuperAdminRole(user.Role) && !auth.IsSuperAdminRole(body.Role) {
			others, listErr := s.otherActiveSuperAdmins(user.ID)
			if listErr != nil {
				log.Printf("api: update user %d: list users for last-admin check failed: %v", user.ID, listErr)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
				return
			}
			if others == 0 {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "Cannot demote the last admin"})
				return
			}
		}

		// Prevent demoting a server admin unless caller is also a server admin.
		if user.IsServerAdmin {
			callerUser, _ := s.db.GetUser(callerUsername)
			if callerUser == nil || !callerUser.IsServerAdmin {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only server admins can modify other server admins"})
				return
			}
		}

		user.Role = body.Role
	}

	if err := s.db.UpdateUser(user); err != nil {
		log.Printf("api: update user %d failed: %v", user.ID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionUserUpdated, s.eventActor(r), user.Username, nil)
	}

	writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "id": user.ID})
}

// otherActiveSuperAdmins counts the accounts other than id with a super
// admin role that are not disabled: a disabled one can't sign in, so it
// doesn't keep the server administrable. (The web console's end dates are
// its own; it checks them itself.)
func (s *Server) otherActiveSuperAdmins(id int64) (int, error) {
	users, err := s.db.ListUsers()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, u := range users {
		if u.ID != id && auth.IsSuperAdminRole(u.Role) && !u.Disabled {
			n++
		}
	}
	return n, nil
}

// handleDeleteUser removes a user. Refuses to delete the last admin.
// DELETE /api/users/{id}
func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid user ID"})
		return
	}

	user, err := s.db.GetUserByID(id)
	if err != nil || user == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
		return
	}
	if !s.mayChangeAccount(r, user) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cannot delete an account with a role higher than your own"})
		return
	}

	// Prevent deleting the last super-admin/admin that can sign in.
	if auth.IsSuperAdminRole(user.Role) {
		others, listErr := s.otherActiveSuperAdmins(user.ID)
		if listErr != nil {
			log.Printf("api: delete user %d: list users for last-admin check failed: %v", id, listErr)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		if others == 0 {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Cannot delete the last admin user"})
			return
		}
	}

	// Prevent deleting a server admin unless caller is also a server admin.
	if user.IsServerAdmin {
		callerUsername := getUsernameFromCtx(r)
		callerUser, _ := s.db.GetUser(callerUsername)
		if callerUser == nil || !callerUser.IsServerAdmin {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only server admins can delete other server admins"})
			return
		}
	}

	if err := s.db.DeleteUser(id); err != nil {
		log.Printf("api: delete user %d failed: %v", id, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionUserDeleted, s.eventActor(r), user.Username, nil)
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// --- TOTP Handlers ---

// handleSetupTOTP generates a new TOTP secret for a user.
// The secret is NOT active until confirmed with a valid code.
// POST /api/users/{id}/totp/setup
func (s *Server) handleSetupTOTP(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid user ID"})
		return
	}

	user, err := s.db.GetUserByID(id)
	if err != nil || user == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
		return
	}

	if user.TOTPEnabled {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "TOTP already enabled"})
		return
	}

	secret := auth.GenerateTOTPSecret()
	user.TOTPSecret = secret
	// Not enabled yet — user must confirm with a valid code.
	user.TOTPEnabled = false

	if err := s.db.UpdateUser(user); err != nil {
		log.Printf("api: totp setup persist failed for user %d: %v", user.ID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"secret": secret,
		"uri":    auth.TOTPUri(secret, "NeoDesk", user.Username),
	})
}

// handleConfirmTOTP activates TOTP after verifying a valid code.
// POST /api/users/{id}/totp/confirm
func (s *Server) handleConfirmTOTP(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid user ID"})
		return
	}

	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	user, err := s.db.GetUserByID(id)
	if err != nil || user == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
		return
	}
	if user.TOTPSecret == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "TOTP not set up — call setup first"})
		return
	}

	if !auth.ValidateTOTP(user.TOTPSecret, body.Code) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid TOTP code"})
		return
	}

	user.TOTPEnabled = true

	// H4: generate one-shot recovery codes on enable and return them ONCE in
	// plaintext. Only bcrypt hashes are persisted. The user must save them
	// somewhere safe — there is no way to retrieve them later.
	plainCodes, err := auth.GenerateRecoveryCodes()
	if err != nil {
		log.Printf("api: totp recovery code gen failed for user %d: %v", user.ID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	hashed, err := auth.HashRecoveryCodes(plainCodes)
	if err != nil {
		log.Printf("api: totp recovery code hash failed for user %d: %v", user.ID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	user.TOTPRecoveryCodes = hashed

	if err := s.db.UpdateUser(user); err != nil {
		log.Printf("api: totp confirm persist failed for user %d: %v", user.ID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "totp_enabled",
		"recovery_codes": plainCodes,
	})
}

// handleDisableTOTP removes TOTP for a user.
// DELETE /api/users/{id}/totp
func (s *Server) handleDisableTOTP(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid user ID"})
		return
	}

	user, err := s.db.GetUserByID(id)
	if err != nil || user == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
		return
	}

	user.TOTPSecret = ""
	user.TOTPEnabled = false
	user.TOTPRecoveryCodes = ""
	if err := s.db.UpdateUser(user); err != nil {
		log.Printf("api: totp disable persist failed for user %d: %v", user.ID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "totp_disabled"})
}

// --- API Key Handlers ---

// handleListAPIKeys returns all API keys (hashes are not exposed).
// GET /api/keys
func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.db.ListAPIKeys()
	if err != nil {
		log.Printf("api: list api keys failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	type keyView struct {
		ID        int64      `json:"id"`
		KeyPrefix string     `json:"key_prefix"`
		Name      string     `json:"name"`
		Role      string     `json:"role"`
		CreatedAt httpx.Time `json:"created_at"`
		ExpiresAt httpx.Time `json:"expires_at"`
		LastUsed  httpx.Time `json:"last_used"`
	}

	result := make([]keyView, len(keys))
	for i, k := range keys {
		result[i] = keyView{
			ID: k.ID, KeyPrefix: k.KeyPrefix, Name: k.Name, Role: k.Role,
			CreatedAt: k.CreatedAt, ExpiresAt: k.ExpiresAt, LastUsed: k.LastUsed,
		}
	}
	writeJSON(w, http.StatusOK, result)
}

// givesSomeRole reports whether a caller of role may give at least one
// role (auth.CanAssignRole). An API key can be given every role an account
// can, the custom roles included.
func givesSomeRole(role string) bool {
	for _, target := range auth.AssignableRoles() {
		if auth.CanAssignRole(role, target) {
			return true
		}
	}
	return false
}

// handleCreateAPIKey generates a new API key. The plaintext key is returned ONCE.
// A key acts with its role, so a caller that may give no role, such as
// server_admin, lists and deletes keys but creates none: it gets 403
// before the body is read.
// POST /api/keys
func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	if !givesSomeRole(getRoleFromCtx(r)) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "This role can list and delete API keys but not create them"})
		return
	}
	var body struct {
		Name      string `json:"name"`
		Role      string `json:"role"`
		ExpiresIn int    `json:"expires_in_days,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}
	if body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Name required"})
		return
	}
	if body.ExpiresIn < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expires_in_days must be a whole number of 0 or more"})
		return
	}
	if body.Role == "" {
		body.Role = auth.RoleViewer
	}
	if !auth.ValidRole(body.Role) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid role"})
		return
	}
	// A key acts with its role, so it takes only a role the caller could
	// give an account.
	if !s.mayGiveRole(r, body.Role) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cannot create a key with this role"})
		return
	}

	// Generate a random 32-byte (64 hex char) API key
	plainKey, err := auth.GenerateRandomString(32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Key generation failed"})
		return
	}

	hash := sha256.Sum256([]byte(plainKey))
	keyHash := hex.EncodeToString(hash[:])

	key := &db.APIKey{
		KeyHash:   keyHash,
		KeyPrefix: plainKey[:8],
		Name:      body.Name,
		Role:      body.Role,
	}
	if body.ExpiresIn > 0 {
		exp := time.Now().UTC().Add(time.Duration(body.ExpiresIn) * 24 * time.Hour).Format("2006-01-02 15:04:05")
		key.ExpiresAt = httpx.StoredTime(exp)
	}

	if err := s.db.CreateAPIKey(key); err != nil {
		log.Printf("api: create api key %q failed: %v", body.Name, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionAPIKeyCreated, s.eventActor(r), body.Name, map[string]string{"role": body.Role})
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":         key.ID,
		"key":        plainKey, // returned once only
		"prefix":     key.KeyPrefix,
		"name":       key.Name,
		"role":       key.Role,
		"expires_at": key.ExpiresAt,
	})
}

// handleDeleteAPIKey revokes an API key by ID.
// DELETE /api/keys/{id}
func (s *Server) handleDeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid key ID"})
		return
	}

	if err := s.db.DeleteAPIKey(id); err != nil {
		log.Printf("api: delete api key %d failed: %v", id, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionAPIKeyRevoked, s.eventActor(r), fmt.Sprintf("key:%d", id), nil)
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

// hashAPIKey computes a SHA-256 digest used only as a stable lookup index for API keys.
// Keys are high-entropy random tokens — this is not password storage.
func hashAPIKey(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

// orgTokenRole is the server role of a caller signed in at /api/org/login.
// It is no role of the server's role map, so it holds no server permission
// and no role level: such a caller reaches the routes of its own
// organization (by the org scope) and the routes that ask no permission.
const orgTokenRole = "org_user"

// orgTokenSubject is the username a caller signed in at /api/org/login acts
// as. It cannot be the name of a server account, so nothing keyed by the
// username (address books, memberships, the user row) mixes the two.
func orgTokenSubject(orgID, username string) string {
	return "org:" + orgID + ":" + username
}

// orgTokenPrincipal resolves an organization token: the organization user
// must still exist, and the organization role never becomes a server role.
func (s *Server) orgTokenPrincipal(claims *auth.Claims) (username, role string, ok bool, err error) {
	if s.db == nil {
		return "", "", false, nil
	}
	if u, err := s.db.GetOrgUserByUsername(claims.OrgID, claims.Sub); err != nil || u == nil {
		return "", "", false, unread(err)
	}
	// A restore of a backup ends every sign-in before it
	ended, err := s.db.GetConfig(db.SignInsEndedKey)
	if at, _ := strconv.ParseInt(ended, 10, 64); err != nil || claims.Iat < at {
		return "", "", false, unread(err)
	}
	return orgTokenSubject(claims.OrgID, claims.Sub), orgTokenRole, true, nil
}

// unread is the error of a read a sign-in is checked by, nil for a row that
// does not exist. A check that could not be made refuses the request like a
// wrong credential, but must not be answered like one: the apps forget
// their sign-in on a 401.
func unread(err error) error {
	if err == nil || db.IsNoRows(err) {
		return nil
	}
	return err
}

// serverTokenPrincipal resolves a server sign-in token to the account it
// names as the account is now: a renamed or deleted account's token stops
// working, so does one issued before the account's password or second
// factor changed and one of a disabled account, and the role is the stored
// one, not the claim. A device token keeps its device role, which
// authMiddleware refuses.
func (s *Server) serverTokenPrincipal(claims *auth.Claims) (username, role string, ok bool, err error) {
	if auth.IsDeviceRole(claims.Role) {
		return claims.Sub, claims.Role, true, nil
	}
	if s.db == nil {
		return "", "", false, nil
	}
	user, err := s.db.GetUser(claims.Sub)
	if err != nil || user == nil || user.Disabled || !auth.ValidRole(user.Role) || issuedBeforeCredentialsChanged(claims, user) {
		return "", "", false, unread(err)
	}
	return user.Username, user.Role, true, nil
}

// issuedBeforeCredentialsChanged reports whether the token was issued
// before the account's password or second factor last changed. Both times
// are whole seconds, so a token of the same second stays good.
func issuedBeforeCredentialsChanged(claims *auth.Claims, user *db.User) bool {
	return user.CredentialsChangedAt > 0 && claims.Iat < user.CredentialsChangedAt
}

// authenticateRequest extracts and validates credentials from a request.
// Returns (username, role, orgID, ok); orgID is set only for an
// organization token.
// Auth order: Bearer JWT → X-API-Key (scoped DB lookup).
func (s *Server) authenticateRequest(r *http.Request) (username, role, orgID string, ok bool) {
	username, role, orgID, _, ok, _ = s.authenticate(r)
	return username, role, orgID, ok
}

// authenticate is authenticateRequest that also says whether the
// credential was an API key rather than a person's sign-in. An error is a
// credential that could not be checked, with ok false.
func (s *Server) authenticate(r *http.Request) (username, role, orgID string, byKey, ok bool, err error) {
	username, role, orgID, ok, err = s.authenticatePerson(r)
	if ok || err != nil || r.Header.Get("X-API-Key") == "" {
		return username, role, orgID, false, ok, err
	}
	if r.Header.Get(PanelTrustHeader) != "" && s.panelTrustEnabled() && s.panelTrustPeerAllowed(r) {
		// A panel trust statement that failed is no reason to try the key
		return "", "", "", false, false, nil
	}
	if bearer := r.Header.Get("Authorization"); len(bearer) > 7 && strings.EqualFold(bearer[:7], "Bearer ") && isOpaqueClientToken(strings.TrimSpace(bearer[7:])) {
		return "", "", "", false, false, nil
	}
	username, role, ok, err = s.apiKeyPrincipal(r.Header.Get("X-API-Key"))
	return username, role, "", ok, ok, err
}

// apiKeyPrincipal resolves an X-API-Key value to the key's name and role.
func (s *Server) apiKeyPrincipal(apiKey string) (username, role string, ok bool, err error) {
	keyHash := hashAPIKey(apiKey)
	k, err := s.db.GetAPIKeyByHash(keyHash)
	if err != nil || k == nil {
		return "", "", false, unread(err)
	}
	if !k.ExpiresAt.IsZero() && k.ExpiresAt.Before(time.Now()) {
		return "", "", false, nil
	}
	// Update last_used in background
	go func() { _ = s.db.TouchAPIKey(k.ID) }()
	return "apikey:" + k.Name, k.Role, true, nil
}

// authenticatePerson checks the credentials that stand for a person or a
// client: the panel trust statement and a bearer token.
func (s *Server) authenticatePerson(r *http.Request) (username, role, orgID string, ok bool, err error) {
	// 0. Panel trust bridge — a statement signed by the Node console for a
	//    signed-in operator. Only accepted on the loopback hop (unless the
	//    operator explicitly allows remote panel hosts) and only when the
	//    bridge has a secret; the role still comes from the database when the
	//    account exists, so a stale or forged claim cannot raise privileges.
	if r.Header.Get(PanelTrustHeader) != "" && s.panelTrustEnabled() && s.panelTrustPeerAllowed(r) {
		claim, err := s.verifyPanelTrust(r)
		if err != nil {
			log.Printf("[panel-trust] rejected %s %q: %v", r.Method, redactPathSegment(r.URL.Path), err)
			return "", "", "", false, nil
		}
		role := s.resolvePanelRole(claim)
		if role == "" {
			return "", "", "", false, nil
		}
		return claim.Subject, role, "", true, nil
	}

	// 1. Bearer token — opaque client session (RustDesk desktop) or JWT (panel/API)
	if bearer := r.Header.Get("Authorization"); len(bearer) > 7 && strings.EqualFold(bearer[:7], "Bearer ") {
		token := strings.TrimSpace(bearer[7:])
		if isOpaqueClientToken(token) {
			username, role, ok, err := s.clientSessionPrincipal(token)
			return username, role, "", ok, err
		}
		if s.jwtManager != nil {
			claims, err := s.jwtManager.Validate(token)
			if err == nil && claims.Role != "__2fa_pending__" {
				if claims.OrgID != "" {
					username, role, ok, err := s.orgTokenPrincipal(claims)
					return username, role, claims.OrgID, ok, err
				}
				username, role, ok, err := s.serverTokenPrincipal(claims)
				return username, role, "", ok, err
			}
		}
	}

	// 2. The X-API-Key header follows in authenticate (query param removed:
	// query transport leaks keys in logs/proxies)
	return "", "", "", false, nil
}

// redactPathSegment masks high-cardinality identifiers in URL paths so that
// device IDs / user IDs do not leak verbatim into access logs (audit fix L-04).
// Currently rewrites:
//   - /api/peers/{id}/...     -> /api/peers/<id>/...
//   - /api/cdap/devices/{id}/ -> /api/cdap/devices/<id>/
//   - /ws/nd-mgmt/{id}        -> /ws/nd-mgmt/<id>
func redactPathSegment(p string) string {
	for _, prefix := range []string{"/api/peers/", "/api/cdap/devices/", "/ws/nd-mgmt/", "/api/tokens/", "/api/users/", "/api/orgs/"} {
		if !strings.HasPrefix(p, prefix) {
			continue
		}
		rest := p[len(prefix):]
		slash := strings.IndexByte(rest, '/')
		if slash < 0 {
			return prefix + "<id>"
		}
		return prefix + "<id>" + rest[slash:]
	}
	return p
}

// authMiddleware replaces the old apiKeyMiddleware.
// It authenticates every request and attaches role + username to the context.
// Public endpoints are excluded from authentication.
//
// The routes behind metricsGuard (outside.go metricsPaths) pass on
// unchecked: the guard lets METRICS_PUBLIC, METRICS_IP_ALLOWLIST and
// METRICS_TOKEN through and checks everyone else with
// authMiddlewareStrict and metrics.view. Asking for credentials here
// first turned the allowlist and METRICS_PUBLIC away.
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	strict := s.authMiddlewareStrict(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if metricsPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		strict.ServeHTTP(w, r)
	})
}

// authMiddlewareStrict is authMiddleware for every path, the metrics
// routes included.
func (s *Server) authMiddlewareStrict(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Log incoming HTTP requests. SECURITY (audit fix L-04, 2026-04-10):
		//   - skip noisy public probes (heartbeat / sysinfo / metrics / health)
		//   - redact /peers/{id} segments so device IDs do not leak into logs
		path := r.URL.Path
		if path != "/api/heartbeat" && path != "/api/sysinfo" && path != "/api/sysinfo_ver" &&
			path != "/metrics" && path != "/api/health" {
			log.Printf("[api] %s %q from %s", r.Method, redactPathSegment(path), s.remoteIP(r))
		}

		// Limit every request body to 1,048,576 bytes (S10), a cap no text
		// names
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

		// MeshCentral compatibility — binary agent auth on the WebSocket itself (no JWT).
		if path == "/agent.ashx" || path == "/meshrelay.ashx" ||
			path == "/neocore.js" || path == "/meshcore.js" {
			next.ServeHTTP(w, r)
			return
		}
		// control.ashx uses x-meshauth / Bearer inside handleControlWS.
		if path == "/control.ashx" {
			next.ServeHTTP(w, r)
			return
		}

		// Public endpoints — no auth required.
		//
		// SECURITY (audit H1/H5, 2026-11-13):
		//   - `/metrics` is NOT public. It is served by metricsGuard, which
		//     enforces METRICS_IP_ALLOWLIST or a valid API key. Listing it here
		//     bypassed that guard entirely, so anyone on the Internet could read
		//     fleet size, relay sessions, goroutines and memory.
		//   - `/api/auth/ldap/verify` is NOT public either: it is a credential
		//     oracle for the customer's directory. Panel-trust/loopback only.
		if path == "/api/health" ||
			path == "/api/auth/login" || path == "/api/auth/login/2fa" ||
			path == "/api/server/pubkey" ||
			path == "/api/login" || path == "/api/login-options" || path == "/api/logout" ||
			path == "/api/oidc/auth" || path == "/api/oidc/auth-query" || path == "/api/oidc/callback" ||
			path == "/api/heartbeat" || path == "/api/sysinfo" || path == "/api/sysinfo_ver" ||
			path == "/api/telemetry/key" ||
			(path == "/api/branding" && r.Method == http.MethodGet) ||
			path == "/api/server-key" || path == "/api/server-key/fingerprint" ||
			path == "/api/software" || path == "/api/software/client-download-link" ||
			path == "/api/audit/conn" && r.Method == http.MethodPost ||
			path == "/api/audit/file" && r.Method == http.MethodPost ||
			path == "/api/audit/alarm" && r.Method == http.MethodPost ||
			path == "/api/billing/activity" && r.Method == http.MethodPost ||
			path == "/api/org/login" ||
			path == "/api/auth/oidc/status" || path == "/api/auth/oidc/authorize" || path == "/api/auth/oidc/callback" ||
			path == "/api/auth/oidc/session" || path == "/api/auth/oidc/exchange" || path == "/api/auth/sso/status" ||
			strings.HasPrefix(path, "/ws/nd-mgmt/") ||
			path == "/api/devices/register" || path == "/api/devices/register/status" ||
			path == "/api/devices/deploy" ||
			path == "/api/devices/self/access-policy" || path == "/api/devices/self/help-request" ||
			path == "/api/devices/self/totp" ||
			path == "/api/guest/access-links/validate" ||
			path == "/api/guest/access-links/peers" ||
			// a device redeems its pairing code before it has a credential;
			// the routes have their own rate limit (BUGS L379)
			(path == "/api/pairing/redeem" || path == "/api/pairing/config") && r.Method == http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}

		// HTTPS enforcement
		if s.cfg.ForceHTTPS && r.TLS == nil {
			if s.forwardedHeader(r, "X-Forwarded-Proto") != "https" {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "HTTPS required"})
				return
			}
		}

		username, role, orgID, byKey, ok, err := s.authenticate(r)
		if err != nil {
			log.Printf("[api] a sign-in could not be checked: %v", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Sign-in service unavailable"})
			return
		}
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid or missing credentials"})
			return
		}
		if auth.IsDeviceRole(role) {
			// Device JWTs are issued for the CDAP session only. The REST device
			// self-service endpoints validate a bound device token explicitly,
			// rather than treating a device as an operator-level API principal.
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Device credentials cannot access this endpoint"})
			return
		}

		ctx := context.WithValue(r.Context(), ctxKeyRole, role)
		ctx = context.WithValue(ctx, ctxKeyUsername, username)

		if orgID != "" {
			ctx = context.WithValue(ctx, ctxKeyOrgID, orgID)
		}
		if byKey {
			ctx = context.WithValue(ctx, ctxKeyAPIKey, true)
		}

		// Load the server account for handlers that need it. An
		// organization token stands for an organization user, never for
		// a server account.
		if role != orgTokenRole {
			if user, err := s.db.GetUser(username); err == nil && user != nil {
				ctx = context.WithValue(ctx, ctxKeyUser, user)
			}
		}

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
