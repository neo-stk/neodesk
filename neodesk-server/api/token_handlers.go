package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/renamed"
)

// generateSecureToken creates a cryptographically secure random token.
func generateSecureToken(length int) (string, error) {
	bytes := make([]byte, length)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes)[:length], nil
}

// hashToken creates a SHA256 hash of a token for storage.
func hashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// DeviceTokenRequest is the JSON body for creating a device token.
type DeviceTokenRequest struct {
	Name      string `json:"name"`
	MaxUses   int    `json:"max_uses"`           // 0 = unlimited, 1 = single-use (default)
	ExpiresIn int    `json:"expires_in_seconds"` // Seconds until expiration (0 = no expiration)
	Note      string `json:"note"`
	// FolderID and OrgID are where a device that enrolls with the token
	// goes: a folder (device group) and an organization, whose policies
	// then apply to it. 0 and "" are none.
	FolderID int64  `json:"folder_id"`
	OrgID    string `json:"org_id"`
	// Kind is "device" (or left out) for a token of one computer, or
	// "rollout" for one of many computers (A278), which needs max_uses
	// (the number of computers) and expires_in_seconds.
	Kind string `json:"kind"`
}

// DeviceTokenResponse is the JSON response for a device token.
// Note: The plain token is only returned once upon creation.
type DeviceTokenResponse struct {
	ID          int64       `json:"id"`
	Token       string      `json:"token,omitempty"` // Plain token (only on create)
	TokenPrefix string      `json:"token_prefix"`    // First 8 chars for display
	Name        string      `json:"name"`
	PeerID      string      `json:"peer_id,omitempty"`
	Status      string      `json:"status"`
	MaxUses     int         `json:"max_uses"`
	UseCount    int         `json:"use_count"`
	CreatedAt   httpx.Time  `json:"created_at"`
	ExpiresAt   *httpx.Time `json:"expires_at,omitempty"`
	RevokedAt   *httpx.Time `json:"revoked_at,omitempty"`
	LastUsedAt  *httpx.Time `json:"last_used_at,omitempty"`
	CreatedBy   string      `json:"created_by,omitempty"`
	Note        string      `json:"note,omitempty"`
	FolderID    int64       `json:"folder_id,omitempty"`
	OrgID       string      `json:"org_id,omitempty"`
	// Kind is "rollout" for a token of many computers, left out for a
	// token of one computer: max_uses is then the number of computers
	// that may join and use_count the number that joined.
	Kind string `json:"kind,omitempty"`
}

// toResponse converts a db.DeviceToken to a DeviceTokenResponse.
func toDeviceTokenResponse(t *db.DeviceToken, includePlainToken bool) *DeviceTokenResponse {
	resp := &DeviceTokenResponse{
		ID:          t.ID,
		TokenPrefix: t.Token, // Token field stores prefix after retrieval
		Name:        t.Name,
		PeerID:      t.PeerID,
		Status:      t.Status,
		MaxUses:     t.MaxUses,
		UseCount:    t.UseCount,
		CreatedAt:   t.CreatedAt,
		ExpiresAt:   t.ExpiresAt,
		RevokedAt:   t.RevokedAt,
		LastUsedAt:  t.LastUsedAt,
		CreatedBy:   t.CreatedBy,
		Note:        t.Note,
		FolderID:    t.FolderID,
		OrgID:       t.OrgID,
	}
	if t.IsRollout() {
		resp.Kind = db.TokenKindRollout
	}
	if includePlainToken {
		resp.Token = t.Token
	}
	return resp
}

// createdTokenResponse is the answer for a token just created: the row as a
// later read shows it (the stored creation time and the eight-character
// prefix), with the plain token, which is only ever shown here.
func (s *Server) createdTokenResponse(id int64, plainToken string) (*DeviceTokenResponse, error) {
	stored, err := s.db.GetDeviceToken(id)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, fmt.Errorf("token %d not found after its insert", id)
	}
	resp := toDeviceTokenResponse(stored, false)
	resp.Token = plainToken
	return resp, nil
}

// handleListDeviceTokens returns all device tokens.
// GET /api/tokens
func (s *Server) handleListDeviceTokens(w http.ResponseWriter, r *http.Request) {
	includeRevoked := r.URL.Query().Get("include_revoked") == "true"

	tokens, err := s.db.ListDeviceTokens(includeRevoked)
	if err != nil {
		log.Printf("[API] ListDeviceTokens: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	var resp []*DeviceTokenResponse
	for _, t := range tokens {
		resp = append(resp, toDeviceTokenResponse(t, false))
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"tokens": resp,
		"count":  len(resp),
	})
}

// errNegativeUses refuses a Uses allowed below 0: 0 is no limit, a
// negative limit means nothing.
const errNegativeUses = "Uses allowed must be a whole number of 0 or more"

// errNegativeExpiry refuses a lifetime below 0: only 0 is a token without
// an end.
const errNegativeExpiry = "expires_in_seconds must be a whole number of 0 or more"

// The bounds of a rollout token (A278): how many computers may join with
// it, and how long it can be open. Both are required.
const (
	rolloutMaxComputers = 100000
	rolloutMaxLifetime  = 365 * 24 * 60 * 60
)

var (
	errRolloutLimit  = fmt.Sprintf("A rollout token needs max_uses, the number of computers that may join, from 1 to %d", rolloutMaxComputers)
	errRolloutExpiry = fmt.Sprintf("A rollout token needs expires_in_seconds from 1 to %d (a year)", rolloutMaxLifetime)
	errTokenKind     = `kind must be "device" or "rollout"`
)

// tokenKind reads the kind of a token to create: "" and "device" are a
// token of one computer.
func tokenKind(kind string) (string, bool) {
	switch strings.TrimSpace(kind) {
	case "", db.TokenKindDevice:
		return db.TokenKindDevice, true
	case db.TokenKindRollout:
		return db.TokenKindRollout, true
	}
	return "", false
}

// handleCreateDeviceToken creates a new device enrollment token.
// POST /api/tokens
func (s *Server) handleCreateDeviceToken(w http.ResponseWriter, r *http.Request) {
	var req DeviceTokenRequest
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}
	if refused := renamed.InJSON(renamed.DeviceToken, raw); refused != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": refused})
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	// MaxUses: 0 = unlimited (bundle enrollment tokens). Ad-hoc admin tokens
	// should pass max_uses explicitly (typically 1 for single-use invites).
	if req.MaxUses < 0 {
		http.Error(w, errNegativeUses, http.StatusBadRequest)
		return
	}
	kind, ok := tokenKind(req.Kind)
	if !ok {
		http.Error(w, errTokenKind, http.StatusBadRequest)
		return
	}
	if kind != db.TokenKindRollout && req.ExpiresIn < 0 {
		http.Error(w, errNegativeExpiry, http.StatusBadRequest)
		return
	}
	if kind == db.TokenKindRollout {
		if req.MaxUses < 1 || req.MaxUses > rolloutMaxComputers {
			http.Error(w, errRolloutLimit, http.StatusBadRequest)
			return
		}
		if req.ExpiresIn < 1 || req.ExpiresIn > rolloutMaxLifetime {
			http.Error(w, errRolloutExpiry, http.StatusBadRequest)
			return
		}
	}
	req.OrgID = strings.TrimSpace(req.OrgID)
	if !s.tokenPlacementOK(w, r, req.FolderID, req.OrgID) {
		return
	}

	// Generate secure token (32 chars)
	plainToken, err := generateSecureToken(32)
	if err != nil {
		http.Error(w, "Failed to generate token", http.StatusInternalServerError)
		return
	}

	// Calculate expiration
	var expiresAt *time.Time
	if req.ExpiresIn > 0 {
		exp := time.Now().Add(time.Duration(req.ExpiresIn) * time.Second)
		expiresAt = &exp
	}

	// Get creator from context
	creator := actorOf(r)
	if user, ok := r.Context().Value(ctxKeyUser).(*db.User); ok && user != nil && creator == "" {
		creator = user.Username
	}

	token := &db.DeviceToken{
		Token:     plainToken,
		TokenHash: hashToken(plainToken),
		Name:      req.Name,
		Status:    db.TokenStatusPending,
		MaxUses:   req.MaxUses,
		UseCount:  0,
		ExpiresAt: httpx.TimePtr(expiresAt),
		CreatedBy: creator,
		Note:      req.Note,
		FolderID:  req.FolderID,
		OrgID:     req.OrgID,
		Kind:      kind,

		CreatedByToken: tokenOf(r),
	}

	if err := s.db.CreateDeviceToken(token); err != nil {
		log.Printf("[API] CreateDeviceToken: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// Return the token as stored, with the plain token (only time it's visible)
	resp, err := s.createdTokenResponse(token.ID, plainToken)
	if err != nil {
		log.Printf("[API] GetDeviceToken (create) %d: %v", token.ID, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(resp)
}

// handleGetDeviceToken returns a single device token by ID.
// GET /api/tokens/{id}
func (s *Server) handleGetDeviceToken(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, "Invalid token ID", http.StatusBadRequest)
		return
	}

	token, err := s.db.GetDeviceToken(id)
	if err != nil {
		log.Printf("[API] GetDeviceToken %d: %v", id, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	if token == nil {
		http.Error(w, "Token not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(toDeviceTokenResponse(token, false))
}

// handleUpdateDeviceToken updates a device token.
// PUT /api/tokens/{id}
func (s *Server) handleUpdateDeviceToken(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, "Invalid token ID", http.StatusBadRequest)
		return
	}

	token, err := s.db.GetDeviceToken(id)
	if err != nil {
		log.Printf("[API] GetDeviceToken (update) %d: %v", id, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	if token == nil {
		http.Error(w, "Token not found", http.StatusNotFound)
		return
	}

	// A field the body leaves out keeps its value; a note of "" clears the
	// note, max_uses 0 lifts the limit, folder_id 0 and org_id "" take the
	// folder and the organization away.
	var req struct {
		Name     string  `json:"name"`
		MaxUses  *int    `json:"max_uses"`
		Note     *string `json:"note"`
		FolderID *int64  `json:"folder_id"`
		OrgID    *string `json:"org_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	if req.Name != "" {
		token.Name = req.Name
	}
	if req.MaxUses != nil && *req.MaxUses < 0 {
		http.Error(w, errNegativeUses, http.StatusBadRequest)
		return
	}
	// A rollout token keeps a limit: 0 would make it endless
	if req.MaxUses != nil && token.IsRollout() && (*req.MaxUses < 1 || *req.MaxUses > rolloutMaxComputers) {
		http.Error(w, errRolloutLimit, http.StatusBadRequest)
		return
	}
	if req.MaxUses != nil {
		token.MaxUses = *req.MaxUses
	}
	if req.Note != nil {
		token.Note = *req.Note
	}
	folder, org := token.FolderID, token.OrgID
	if req.FolderID != nil {
		folder = *req.FolderID
	}
	if req.OrgID != nil {
		org = strings.TrimSpace(*req.OrgID)
	}
	if (folder != token.FolderID || org != token.OrgID) && !s.tokenPlacementOK(w, r, folder, org) {
		return
	}
	token.FolderID, token.OrgID = folder, org

	if err := s.db.UpdateDeviceToken(token); err != nil {
		log.Printf("[API] UpdateDeviceToken %d: %v", token.ID, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(toDeviceTokenResponse(token, false))
}

// handleRevokeDeviceToken revokes a device token.
// DELETE /api/tokens/{id}
func (s *Server) handleRevokeDeviceToken(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, "Invalid token ID", http.StatusBadRequest)
		return
	}

	token, err := s.db.GetDeviceToken(id)
	if err != nil {
		log.Printf("[API] GetDeviceToken (revoke) %d: %v", id, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	if token == nil {
		http.Error(w, "Token not found", http.StatusNotFound)
		return
	}

	if err := s.db.RevokeDeviceToken(id); err != nil {
		log.Printf("[API] RevokeDeviceToken %d: %v", id, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	s.credentialsEnded(token.PeerID)

	// Audit log
	if s.auditLog != nil {
		s.auditLog.Log("token_revoked", s.eventActor(r), "token:"+strconv.FormatInt(id, 10), map[string]string{
			"token_id":   strconv.FormatInt(id, 10),
			"token_name": token.Name,
			"peer_id":    token.PeerID,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"message": "Token revoked",
	})
}

// BulkTokenRequest is the JSON body for bulk token generation.
type BulkTokenRequest struct {
	Count      int    `json:"count"`              // Number of tokens to generate
	NamePrefix string `json:"name_prefix"`        // Prefix for token names
	MaxUses    int    `json:"max_uses"`           // Max uses per token
	ExpiresIn  int    `json:"expires_in_seconds"` // Seconds until expiration
	FolderID   int64  `json:"folder_id"`          // Folder of the devices, 0 for none
	OrgID      string `json:"org_id"`             // Organization of the devices, "" for none
}

// handleBulkGenerateTokens generates multiple device tokens at once.
// POST /api/tokens/generate-bulk
func (s *Server) handleBulkGenerateTokens(w http.ResponseWriter, r *http.Request) {
	var req BulkTokenRequest
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}
	if refused := renamed.InJSON(renamed.DeviceToken, raw); refused != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": refused})
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	if req.Count < 1 || req.Count > 100 {
		http.Error(w, "Count must be between 1 and 100", http.StatusBadRequest)
		return
	}

	if req.MaxUses < 0 {
		http.Error(w, errNegativeUses, http.StatusBadRequest)
		return
	}
	if req.ExpiresIn < 0 {
		http.Error(w, errNegativeExpiry, http.StatusBadRequest)
		return
	}
	if req.MaxUses == 0 {
		req.MaxUses = 1
	}
	req.OrgID = strings.TrimSpace(req.OrgID)
	if !s.tokenPlacementOK(w, r, req.FolderID, req.OrgID) {
		return
	}

	// Calculate expiration
	var expiresAt *time.Time
	if req.ExpiresIn > 0 {
		exp := time.Now().Add(time.Duration(req.ExpiresIn) * time.Second)
		expiresAt = &exp
	}

	// Get creator from context
	creator := actorOf(r)
	if user, ok := r.Context().Value(ctxKeyUser).(*db.User); ok && user != nil && creator == "" {
		creator = user.Username
	}

	var tokens []*DeviceTokenResponse
	for i := 0; i < req.Count; i++ {
		plainToken, err := generateSecureToken(32)
		if err != nil {
			http.Error(w, "Failed to generate token", http.StatusInternalServerError)
			return
		}

		name := req.NamePrefix
		if name == "" {
			name = "Device"
		}
		name = name + "-" + strconv.Itoa(i+1)

		token := &db.DeviceToken{
			Token:     plainToken,
			TokenHash: hashToken(plainToken),
			Name:      name,
			Status:    db.TokenStatusPending,
			MaxUses:   req.MaxUses,
			UseCount:  0,
			ExpiresAt: httpx.TimePtr(expiresAt),
			CreatedBy: creator,
			FolderID:  req.FolderID,
			OrgID:     req.OrgID,

			CreatedByToken: tokenOf(r),
		}

		if err := s.db.CreateDeviceToken(token); err != nil {
			log.Printf("[API] CreateDeviceToken (batch): %v", err)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}

		resp, err := s.createdTokenResponse(token.ID, plainToken)
		if err != nil {
			log.Printf("[API] GetDeviceToken (batch) %d: %v", token.ID, err)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		tokens = append(tokens, resp)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"tokens": tokens,
		"count":  len(tokens),
	})
}

// handleBindTokenToPeer pre-binds a token to a specific peer ID.
// This allows the token to be validated when the device registers.
// POST /api/tokens/{id}/bind
func (s *Server) handleBindTokenToPeer(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, "Invalid token ID", http.StatusBadRequest)
		return
	}

	var req struct {
		PeerID string `json:"peer_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}
	if req.PeerID == "" {
		http.Error(w, "peer_id required", http.StatusBadRequest)
		return
	}

	// Validate peer ID format
	if len(req.PeerID) < 6 || len(req.PeerID) > 16 {
		http.Error(w, "Peer ID must be 6-16 characters", http.StatusBadRequest)
		return
	}

	token, err := s.db.GetDeviceToken(id)
	if err != nil {
		log.Printf("[API] GetDeviceToken (bind) %d: %v", id, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	if token == nil {
		http.Error(w, "Token not found", http.StatusNotFound)
		return
	}
	if token.Status == db.TokenStatusRevoked {
		http.Error(w, "Token has been revoked", http.StatusConflict)
		return
	}
	if token.IsRollout() {
		http.Error(w, "A rollout token is for many computers and can't be bound to one", http.StatusConflict)
		return
	}
	if token.PeerID != "" && token.PeerID != req.PeerID {
		http.Error(w, "Token already bound to different peer", http.StatusConflict)
		return
	}

	// Bind token to peer ID
	bound, err := s.bindDeviceToken(token.TokenHash, req.PeerID)
	if err != nil {
		log.Printf("[API] BindTokenToPeer %d -> %s: %v", id, req.PeerID, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	if !bound {
		// Expired or revoked, or a device took it in the meantime
		http.Error(w, "Token is not new any more", http.StatusConflict)
		return
	}

	// Audit log
	if s.auditLog != nil {
		s.auditLog.Log("token_bound", s.eventActor(r), req.PeerID, map[string]string{
			"token_id":   strconv.FormatInt(id, 10),
			"token_name": token.Name,
			"peer_id":    req.PeerID,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":  true,
		"message":  "Token bound to peer",
		"token_id": id,
		"peer_id":  req.PeerID,
	})
}

// handleGetEnrollmentMode returns the current enrollment mode configuration
// and where it comes from (source: environment, database or
// configuration, as config.ResolveEnrollmentMode decides at the start).
// GET /api/enrollment/mode
func (s *Server) handleGetEnrollmentMode(w http.ResponseWriter, r *http.Request) {
	mode := s.cfg.EnrollmentMode
	if mode == "" {
		mode = "open"
	}
	// A stored mode that can't be read counts as none, as at the start
	stored, _ := s.db.GetConfig("enrollment_mode")
	_, source := config.ResolveEnrollmentMode(mode, stored, s.cfg.EnrollmentModeEnvOverride)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"mode":         mode,
		"description":  getEnrollmentModeDescription(mode),
		"env_override": s.cfg.EnrollmentModeEnvOverride,
		"source":       source,
	})
}

// handleSetEnrollmentMode updates the enrollment mode.
// PUT /api/enrollment/mode
func (s *Server) handleSetEnrollmentMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	mode := req.Mode
	if mode != "open" && mode != "managed" && mode != "locked" {
		http.Error(w, "Invalid mode (open, managed, locked)", http.StatusBadRequest)
		return
	}
	// The environment sets the mode at every start: a change here would
	// be undone by the next one (BUGS L386)
	if s.cfg.EnrollmentModeEnvOverride {
		http.Error(w, "The enrollment mode is set by ENROLLMENT_MODE_ENV_OVERRIDE in the server's environment", http.StatusConflict)
		return
	}

	// Store in database config
	if err := s.db.SetConfig("enrollment_mode", mode); err != nil {
		log.Printf("[API] SetConfig enrollment_mode=%s: %v", mode, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// Update runtime config
	s.cfg.EnrollmentMode = mode

	// Audit log
	if s.auditLog != nil {
		s.auditLog.Log("enrollment_mode_changed", s.eventActor(r), "enrollment_mode", map[string]string{
			"new_mode": mode,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":     true,
		"mode":        mode,
		"description": getEnrollmentModeDescription(mode),
	})
}

func getEnrollmentModeDescription(mode string) string {
	switch mode {
	case "open":
		return "All devices can register (backward compatible)"
	case "managed":
		return "New devices need to be pre-approved or have a valid token"
	case "locked":
		return "Only devices with a valid token binding can register"
	default:
		return "Unknown mode"
	}
}
