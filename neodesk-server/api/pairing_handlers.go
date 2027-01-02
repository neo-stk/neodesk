package api

// Short-code pairing (host + 6 characters).
//
// A device owner types the server host and a short code shown by an operator instead of
// copying a long config string or scanning a QR code. The code is a one-time credential
// for *configuration*, not for access: redeeming it returns the same data a manual setup
// would, and the device still goes through normal enrollment (bans, rejects, pending
// approval, key proof). It never grants a role, an account token or a session.
//
// Threat model notes:
//   - 6 Crockford Base32 characters = 30 bits. With a 10-minute TTL, single use and a
//     per-IP limiter, online guessing is not viable; a wrong code cannot burn a different
//     valid one.
//   - Only sha256(code) is stored. A database leak does not reveal usable codes.
//   - Error responses are identical for "unknown" and "expired" codes so a prober cannot
//     tell whether a code ever existed.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

const (
	pairingCodePrefix  = "pairing_code_"
	pairingCodeLen     = 6
	pairingCodeTTL     = 10 * time.Minute
	pairingCodeMaxUses = 1
	pairingCodeMaxLive = 50
	// Crockford Base32 without 0/O/1/I/L/U: unambiguous when read aloud or typed from a
	// screenshot. 32 symbols, so 6 chars is exactly 30 bits.
	pairingAlphabet = "23456789ABCDEFGHJKMNPQRSTVWXYZ"
)

// pairingRecord is what persists under `pairing_code_<hash>`. A code of
// the pairing routes has no kind; join and support codes (onboard_codes.go)
// carry their kind and the fields after it.
type pairingRecord struct {
	ID        string `json:"id"`
	Label     string `json:"label,omitempty"`
	CreatedAt string `json:"created_at"`
	ExpiresAt string `json:"expires_at"`
	CreatedBy string `json:"created_by,omitempty"`
	UsesLeft  int    `json:"uses_left"`

	Kind        string `json:"kind,omitempty"`
	MaxUses     int    `json:"max_uses,omitempty"`
	Name        string `json:"name,omitempty"`
	FolderID    int64  `json:"folder_id,omitempty"`
	Email       string `json:"email,omitempty"`
	CreatedByID int64  `json:"created_by_id,omitempty"`
	// CreatedByToken is the public id of the console API token the code
	// was made with: the end of that token ends the code.
	CreatedByToken string `json:"created_by_token,omitempty"`
}

// normalizePairingCode upper-cases and drops separators. The alphabet deliberately
// excludes 0/O/1/I/L/U, so there is nothing to fold them to: a code never contains them
// and folding would invent a character that cannot exist.
func normalizePairingCode(code string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(code)) {
		switch r {
		case ' ', '-', '\t':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func validPairingCodeFormat(code string) bool {
	normalized := normalizePairingCode(code)
	if len(normalized) != pairingCodeLen {
		return false
	}
	for _, r := range normalized {
		if !strings.ContainsRune(pairingAlphabet, r) {
			return false
		}
	}
	return true
}

func pairingCodeHash(code string) string {
	sum := sha256.Sum256([]byte(normalizePairingCode(code)))
	return hex.EncodeToString(sum[:])
}

// generateCodeOfLength makes a code of n symbols. It samples crypto/rand with
// rejection so the distribution is uniform (256 is not a multiple of 32, so a
// plain modulo would bias the first symbols).
func generateCodeOfLength(n int) (string, error) {
	const alphabetLen = len(pairingAlphabet)
	const maxAcceptable = 256 - (256 % alphabetLen)
	out := make([]byte, 0, n)
	buf := make([]byte, n*2)
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			return "", fmt.Errorf("pairing code entropy: %w", err)
		}
		for _, value := range buf {
			if int(value) >= maxAcceptable {
				continue
			}
			out = append(out, pairingAlphabet[int(value)%alphabetLen])
			if len(out) == n {
				break
			}
		}
	}
	return string(out), nil
}

func (s *Server) loadPairingRecord(hash string) *pairingRecord {
	raw, err := s.db.GetConfig(pairingCodePrefix + hash)
	if err != nil || raw == "" {
		return nil
	}
	var record pairingRecord
	if json.Unmarshal([]byte(raw), &record) != nil {
		return nil
	}
	return &record
}

func (s *Server) storePairingRecord(hash string, record *pairingRecord) error {
	return s.storePairingRecordContext(context.Background(), hash, record)
}

// storePairingRecordContext stores a record and stops waiting for the
// database when ctx ends.
func (s *Server) storePairingRecordContext(ctx context.Context, hash string, record *pairingRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return s.db.SetConfigContext(ctx, pairingCodePrefix+hash, string(data))
}

func (s *Server) deletePairingRecord(hash string) error {
	return s.db.DeleteConfig(pairingCodePrefix + hash)
}

type pairingEntry struct {
	Hash   string
	Record pairingRecord
}

func (s *Server) pairingRecords() ([]pairingEntry, error) {
	configs, err := s.db.ListConfigByPrefix(pairingCodePrefix)
	if err != nil {
		return nil, err
	}
	out := make([]pairingEntry, 0, len(configs))
	for _, cfg := range configs {
		var record pairingRecord
		if json.Unmarshal([]byte(cfg.Value), &record) != nil {
			continue
		}
		out = append(out, pairingEntry{Hash: strings.TrimPrefix(cfg.Key, pairingCodePrefix), Record: record})
	}
	return out, nil
}

// prunePairingRecords deletes expired/spent codes of every kind and caps the number of
// live pairing codes, so an operator cannot fill server_config and old codes stop being
// redeemable. Join and support codes have their own cap (onboardMaxLive).
func (s *Server) prunePairingRecords() {
	_ = s.prunePairingRecordsContext(context.Background())
}

// pairingRecordDone says a record can't be used any more: expired, used
// up, or with no readable expiry. The prune deletes it, and nothing counts
// it as open.
func pairingRecordDone(record pairingRecord, now time.Time) bool {
	expires, err := time.Parse(time.RFC3339, record.ExpiresAt)
	return err != nil || now.After(expires) || record.UsesLeft <= 0
}

// prunePairingRecordsContext is prunePairingRecords in one statement that
// stops waiting when ctx ends, and returns its error: a lock that outlasts
// the wait ends a code's creation at once instead of taking its time, and
// the next call prunes again.
func (s *Server) prunePairingRecordsContext(ctx context.Context) error {
	now := time.Now().UTC()
	var live []pairingEntry
	var drop []string
	entries, err := s.pairingRecords()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if pairingRecordDone(entry.Record, now) {
			drop = append(drop, pairingCodePrefix+entry.Hash)
			continue
		}
		if entry.Record.Kind != "" {
			continue
		}
		live = append(live, entry)
	}
	if excess := len(live) - (pairingCodeMaxLive - 1); excess > 0 {
		sort.Slice(live, func(i, j int) bool {
			return live[i].Record.CreatedAt < live[j].Record.CreatedAt
		})
		for i := 0; i < excess && i < len(live); i++ {
			drop = append(drop, pairingCodePrefix+live[i].Hash)
		}
	}
	return s.db.DeleteConfigKeys(ctx, drop)
}

// connectionEndpoints builds the connection bundle a paired client needs. Derived from the
// same config as /api/health so the panel and the client see identical values.
func (s *Server) connectionEndpoints(r *http.Request) map[string]any {
	host := strings.TrimSpace(s.publicHost(r))
	signalPort := 21116
	relayPort := 21117
	apiPort := 21114
	relayServers := ""
	if s.cfg != nil {
		if s.cfg.SignalPort > 0 {
			signalPort = s.cfg.SignalPort
		}
		if s.cfg.RelayPort > 0 {
			relayPort = s.cfg.RelayPort
		}
		if s.cfg.APIPort > 0 {
			apiPort = s.cfg.APIPort
		}
		relayServers = strings.Join(s.cfg.GetRelayServers(), ",")
	}
	// The API address has the scheme the request came with: https over TLS
	// or behind a trusted proxy that says so, http otherwise.
	scheme := "http"
	if r != nil && r.TLS != nil {
		scheme = "https"
	} else if r != nil {
		if proto := strings.TrimSpace(s.forwardedHeader(r, "X-Forwarded-Proto")); proto != "" {
			scheme = strings.ToLower(proto)
		}
	}
	return map[string]any{
		"host":          host,
		"signal":        hostPort(host, signalPort),
		"relay":         hostPort(host, relayPort),
		"ws_signal":     hostPort(host, signalPort+2),
		"ws_relay":      hostPort(host, signalPort+3),
		"api":           fmt.Sprintf("%s://%s", scheme, hostPort(host, apiPort)),
		"relay_servers": relayServers,
	}
}

func hostPort(host string, port int) string {
	if host == "" {
		return ""
	}
	return host + ":" + strconv.Itoa(port)
}

// publicHost prefers a configured public host over the request host, because behind a
// reverse proxy the request host may be an internal name. Uses the rendezvous server list,
// which operators already populate for clients.
func (s *Server) publicHost(r *http.Request) string {
	if s.cfg != nil {
		for _, candidate := range strings.Split(s.cfg.RendezvousServers, ",") {
			if value := strings.TrimSpace(candidate); value != "" {
				return stripHostPort(value)
			}
		}
	}
	if r == nil {
		return ""
	}
	host := r.Host
	if forwarded := s.forwardedHeader(r, "X-Forwarded-Host"); forwarded != "" {
		host = strings.TrimSpace(strings.Split(forwarded, ",")[0])
	}
	return stripHostPort(host)
}

func stripHostPort(value string) string {
	value = strings.TrimSpace(value)
	if strings.Contains(value, "://") {
		value = strings.SplitN(value, "://", 2)[1]
	}
	if i := strings.IndexAny(value, "/?#"); i >= 0 {
		value = value[:i]
	}
	if strings.HasPrefix(value, "[") {
		if end := strings.Index(value, "]"); end > 0 {
			return value[:end+1]
		}
		return value
	}
	// An IPv6 address without brackets has no port; it gets the brackets,
	// so a port can follow
	if strings.Count(value, ":") > 1 {
		return "[" + value + "]"
	}
	if i := strings.LastIndex(value, ":"); i > 0 {
		if _, err := strconv.Atoi(value[i+1:]); err == nil {
			return value[:i]
		}
	}
	return value
}

func (s *Server) serverPublicKey() string {
	if s.keyPair == nil {
		return ""
	}
	return s.keyPair.PublicKeyBase64()
}

// handleCreatePairingCode mints a one-time code. Admin/operator only.
// POST /api/pairing/codes
func (s *Server) handleCreatePairingCode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Label string `json:"label"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	s.prunePairingRecords()

	label := clipBrandingField(body.Label, 64)
	now := time.Now().UTC()
	var code, hash string
	// A collision would silently invalidate someone's code, so retry instead of assuming.
	for attempt := 0; attempt < 5; attempt++ {
		generated, err := generateCodeOfLength(pairingCodeLen)
		if err != nil {
			http.Error(w, "failed to generate pairing code", http.StatusInternalServerError)
			return
		}
		candidate := pairingCodeHash(generated)
		if s.loadPairingRecord(candidate) == nil {
			code, hash = generated, candidate
			break
		}
	}
	if code == "" {
		http.Error(w, "failed to allocate a unique pairing code", http.StatusInternalServerError)
		return
	}

	record := &pairingRecord{
		ID:        hash[:16],
		Label:     label,
		CreatedAt: httpx.ISOTime(now),
		ExpiresAt: httpx.ISOTime(now.Add(pairingCodeTTL)),
		CreatedBy: actorFromCtx(r),
		UsesLeft:  pairingCodeMaxUses,

		CreatedByToken: tokenOf(r),
	}
	if err := s.storePairingRecord(hash, record); err != nil {
		http.Error(w, "failed to store pairing code", http.StatusInternalServerError)
		return
	}
	if s.auditLog != nil {
		// The code itself is never logged: an audit trail containing codes is a code leak.
		s.auditLog.Log("pairing_code_created", s.eventActor(r), record.CreatedBy, map[string]string{
			"id": record.ID, "label": label,
		})
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"success":            true,
		"code":               code,
		"id":                 record.ID,
		"label":              label,
		"host":               s.publicHost(r),
		"expires_at":         httpx.StoredTime(record.ExpiresAt),
		"expires_in_seconds": int(pairingCodeTTL.Seconds()),
	})
}

// handleListPairingCodes returns active codes without their plaintext.
// GET /api/pairing/codes
func (s *Server) handleListPairingCodes(w http.ResponseWriter, r *http.Request) {
	s.prunePairingRecords()
	entries, err := s.pairingRecords()
	if err != nil {
		writeInternalError(w, err, "list pairing codes")
		return
	}
	items := make([]map[string]any, 0)
	for _, entry := range entries {
		if entry.Record.Kind != "" {
			continue
		}
		items = append(items, map[string]any{
			"id":         entry.Record.ID,
			"label":      entry.Record.Label,
			"created_at": httpx.StoredTime(entry.Record.CreatedAt),
			"expires_at": httpx.StoredTime(entry.Record.ExpiresAt),
			"created_by": entry.Record.CreatedBy,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i]["created_at"].(httpx.Time).Before(items[j]["created_at"].(httpx.Time).Time)
	})
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "codes": items, "count": len(items)})
}

// handleDeletePairingCode revokes a code before it is used.
// DELETE /api/pairing/codes/{id}
func (s *Server) handleDeletePairingCode(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.Error(w, "id required", http.StatusBadRequest)
		return
	}
	entries, err := s.pairingRecords()
	if err != nil {
		writeInternalError(w, err, "find a pairing code to revoke")
		return
	}
	i := slices.IndexFunc(entries, func(e pairingEntry) bool { return e.Record.ID == id && e.Record.Kind == "" })
	if i >= 0 {
		if err := s.deletePairingRecord(entries[i].Hash); err != nil {
			writeInternalError(w, err, "revoke a pairing code")
			return
		}
	}
	if i < 0 {
		http.Error(w, "pairing code not found", http.StatusNotFound)
		return
	}
	if s.auditLog != nil {
		s.auditLog.Log("pairing_code_revoked", s.eventActor(r), id, map[string]string{"id": id})
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "id": id})
}

// pairingReject is the single response for every unusable code, so a prober cannot
// distinguish "never existed" from "expired" or "already used".
func pairingReject(w http.ResponseWriter) {
	writeJSON(w, http.StatusUnauthorized, map[string]any{
		"success": false,
		"error":   "invalid_or_expired",
	})
}

// lookupPairingCode verifies a code without spending it. Returns nil after writing the
// rejection response. Join and support codes are redeemed through the console only.
func (s *Server) lookupPairingCode(w http.ResponseWriter, code string) *pairingRecord {
	if !validPairingCodeFormat(code) {
		pairingReject(w)
		return nil
	}
	hash := pairingCodeHash(code)
	record := s.loadPairingRecord(hash)
	if record == nil || record.Kind != "" {
		pairingReject(w)
		return nil
	}
	expires, err := time.Parse(time.RFC3339, record.ExpiresAt)
	if err != nil || time.Now().UTC().After(expires) {
		_ = s.deletePairingRecord(hash) // the prune does it otherwise
		pairingReject(w)
		return nil
	}
	if record.UsesLeft <= 0 {
		pairingReject(w)
		return nil
	}
	return record
}

// consumePairingCode spends one use of a code before the caller acts on it, so two
// concurrent redeem requests, also on two instances, cannot both succeed with the last one.
func (s *Server) consumePairingCode(w http.ResponseWriter, code string) *pairingRecord {
	record := s.lookupPairingCode(w, code)
	if record == nil {
		return nil
	}
	record, err := s.spendPairingUse(pairingCodeHash(code))
	if err != nil {
		log.Printf("[API] The use of a pairing code was not stored: %v", err)
		http.Error(w, "failed to update pairing code", http.StatusInternalServerError)
		return nil
	}
	if record == nil {
		pairingReject(w)
	}
	return record
}

// spendPairingUse takes one use of the stored code and returns the record as
// it is then, nil when no use was left. It writes only over the record it
// read, so each use goes to one request.
func (s *Server) spendPairingUse(hash string) (*pairingRecord, error) {
	key := pairingCodePrefix + hash
	for {
		raw, err := s.db.GetConfig(key)
		if err != nil || raw == "" {
			return nil, err
		}
		var record pairingRecord
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			return nil, err
		}
		if record.UsesLeft <= 0 {
			return nil, nil
		}
		record.UsesLeft--
		next, err := json.Marshal(&record)
		if err != nil {
			return nil, err
		}
		spent, err := s.db.CompareAndSwapConfig(key, raw, string(next))
		if err != nil {
			return nil, err
		}
		if spent {
			if record.UsesLeft == 0 {
				_ = s.deletePairingRecord(hash) // a code without a use left is refused
			}
			return &record, nil
		}
		// Another request took a use, or the code was revoked: look again
	}
}

// handlePairingConfigPreview lets the client show the server it is about to join without
// registering a device. Public and rate-limited; still requires a valid code.
// POST /api/pairing/config
func (s *Server) handlePairingConfigPreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	record := s.lookupPairingCode(w, body.Code)
	if record == nil {
		return
	}
	branding := s.loadBrandingConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"success":     true,
		"server_name": branding.CompanyName,
		"version":     s.version,
		"connection":  s.connectionEndpoints(r),
		"branding":    branding,
		"server_key":  s.serverPublicKey(),
		"expires_at":  record.ExpiresAt,
	})
}

// handlePairingRedeem configures a device from a short code.
// POST /api/pairing/redeem
//
// Delegates admission to the enrollment rules: bans, soft-deletes, rejections, UUID
// conflicts, pending approval and device-key proof all keep applying. This endpoint only
// saves the operator from typing four long values.
func (s *Server) handlePairingRedeem(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code       string `json:"code"`
		DeviceID   string `json:"device_id"`
		UUID       string `json:"uuid"`
		Hostname   string `json:"hostname"`
		Platform   string `json:"platform"`
		Version    string `json:"version"`
		DeviceType string `json:"device_type"`
		PublicKey  string `json:"public_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	enrollment := &EnrollmentRequest{
		DeviceID:   body.DeviceID,
		UUID:       body.UUID,
		Hostname:   body.Hostname,
		Platform:   body.Platform,
		Version:    body.Version,
		DeviceType: body.DeviceType,
		PublicKey:  body.PublicKey,
	}
	if reason := checkEnrollmentFields(enrollment); reason != "" {
		http.Error(w, reason, http.StatusBadRequest)
		return
	}

	record := s.consumePairingCode(w, body.Code)
	if record == nil {
		return
	}

	if s.auditLog != nil {
		s.auditLog.Log("pairing_code_redeemed", s.eventActor(r), body.DeviceID, map[string]string{
			"id": record.ID, "label": record.Label,
		})
	}

	resp := s.enrollPairedDevice(r, enrollment)
	if resp.Status == "approved" {
		s.noteTokenAdmission(record.CreatedByToken, body.DeviceID, admittedByPairingCode)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":    resp.Status == "approved" || resp.Status == "pending",
		"id":         record.ID,
		"enrollment": resp,
		"connection": s.connectionEndpoints(r),
		"branding":   s.loadBrandingConfig(),
		"server_key": s.serverPublicKey(),
	})
}

// enrollPairedDevice runs standard enrollment for a redeemed code.
//
// It calls the same helpers as handleDeviceRegister so the pairing response can carry the
// connection bundle in one round trip instead of duplicating admission logic.
func (s *Server) enrollPairedDevice(r *http.Request, req *EnrollmentRequest) EnrollmentResponse {
	unchecked := func(err error) EnrollmentResponse {
		log.Printf("[API] Pairing of %s could not be checked: %v", req.DeviceID, err)
		return EnrollmentResponse{
			Status: "rejected", DeviceID: req.DeviceID, Error: enrollmentUncheckedCode,
			Message: "The server could not check this device right now",
		}
	}
	refusal, err := s.keptOut(req.DeviceID)
	if err != nil {
		return unchecked(err)
	}
	if refusal != "" {
		return EnrollmentResponse{Status: "rejected", DeviceID: req.DeviceID, Message: refusal}
	}

	mode := s.cfg.EnrollmentMode
	if mode == "" {
		mode = "open"
	}

	existing, err := s.db.GetPeer(req.DeviceID)
	if err != nil {
		return unchecked(err)
	}
	if existing != nil {
		if req.UUID != "" && existing.UUID != "" && !sameDeviceUUID(existing.UUID, req.UUID) {
			return EnrollmentResponse{
				Status: "rejected", DeviceID: req.DeviceID, Error: "identity_conflict",
				Message: "Device ID is already registered to a different machine",
			}
		}
		// Never rotate the bound key through an unauthenticated pairing request.
		if req.PublicKey != "" {
			if incoming, err := canonicalizeDevicePublicKey(req.PublicKey); err == nil {
				bound, err := s.loadNdMgmtPublicKey(req.DeviceID)
				if errors.Is(err, errDeviceKeyUnread) {
					return unchecked(err)
				}
				if err == nil {
					if base64.StdEncoding.EncodeToString(bound) != incoming {
						return EnrollmentResponse{
							Status: "rejected", DeviceID: req.DeviceID,
							Message: "public_key does not match enrolled device identity",
						}
					}
				}
			}
		}
		syncMode, _ := s.db.GetConfig("device_sync_mode_" + req.DeviceID)
		if syncMode == "" {
			syncMode = "standard"
		}
		displayName, _ := s.db.GetConfig("device_display_name_" + req.DeviceID)
		resp := s.buildEnrollmentResponse("approved", req.DeviceID, syncMode, displayName)
		// As at a registration: a known device that proves its key and holds
		// no working device token gets a new one; one that holds it keeps it.
		if !s.hasEnrollmentCredential(req.DeviceID, enrollmentTokenCandidates(r, ""), true) {
			s.issuePairedDeviceToken(r, req, &resp, true)
		}
		return resp
	}

	if mode != "open" {
		// managed / locked: keep the operator in the loop. The code proves operator intent
		// but not that this particular machine should be admitted.
		if mode == "locked" {
			return EnrollmentResponse{
				Status: "rejected", DeviceID: req.DeviceID,
				Message: "Enrollment is locked - a valid enrollment token is required",
			}
		}
		news, err := s.storePendingDevice(req, s.remoteIP(r))
		if errors.Is(err, errWaitingFull) {
			return EnrollmentResponse{
				Status: "rejected", DeviceID: req.DeviceID, Error: errWaitingFull.Error(),
				Message: "Too many computers wait for approval on this server",
			}
		} else if errors.Is(err, errWaitingUnread) {
			return unchecked(err)
		} else if err != nil {
			return EnrollmentResponse{
				Status: "rejected", DeviceID: req.DeviceID, Error: "identity_conflict",
				Message: "Device ID is already pending for a different machine",
			}
		}
		if news {
			s.announceWaiting(req, s.remoteIP(r))
		}
		return EnrollmentResponse{
			Status: "pending", DeviceID: req.DeviceID, HeartbeatSec: 5,
			Message: "Waiting for operator approval",
		}
	}

	if err := s.createPeerFromEnrollment(req, s.remoteIP(r), true, false); errors.Is(err, db.ErrPeerIDFormer) {
		// The ID is one another device had: it waits for approval like any
		// other new device. The pairing code was already spent above, as in the
		// managed branch, so waiting costs nothing more; a full or conflicting
		// queue is answered the same way as there.
		news, serr := s.storePendingDevice(req, s.remoteIP(r))
		if errors.Is(serr, errWaitingFull) {
			return EnrollmentResponse{
				Status: "rejected", DeviceID: req.DeviceID, Error: errWaitingFull.Error(),
				Message: "Too many computers wait for approval on this server",
			}
		} else if errors.Is(serr, errWaitingUnread) {
			return unchecked(serr)
		} else if serr != nil {
			return EnrollmentResponse{
				Status: "rejected", DeviceID: req.DeviceID, Error: "identity_conflict",
				Message: "Device ID is already pending for a different machine",
			}
		}
		if news {
			s.announceWaiting(req, s.remoteIP(r))
		}
		return EnrollmentResponse{
			Status: "pending", DeviceID: req.DeviceID, HeartbeatSec: 5,
			Message: "Waiting for operator approval",
		}
	} else if err != nil {
		return EnrollmentResponse{
			Status: "rejected", DeviceID: req.DeviceID, Message: "Failed to enroll device",
		}
	}
	resp := s.buildEnrollmentResponse("approved", req.DeviceID, "standard", "")
	s.issuePairedDeviceToken(r, req, &resp, false)
	if s.auditLog != nil {
		s.auditLog.Log("device_enrolled", s.eventActor(r), req.DeviceID, map[string]string{
			"mode": "pairing", "hostname": req.Hostname,
		})
	}
	return resp
}

// issuePairedDeviceToken gives a device that redeemed a code its device
// token when the request proves the device's key (the X-ND-Enrollment
// headers, signed for POST /api/pairing/redeem), the way a registration
// does; without a proof the answer says so and the device gets its token
// at its next signed registration. known is whether the device was
// enrolled before.
func (s *Server) issuePairedDeviceToken(r *http.Request, req *EnrollmentRequest, resp *EnrollmentResponse, known bool) {
	if !s.authorizeEnrollmentTokenIssue(r, req.DeviceID, req.PublicKey, "", known) {
		resp.Message = "Device identity proof is required to issue a device token"
		return
	}
	token, err := s.issueEnrollmentDeviceToken(req.DeviceID)
	if err != nil {
		log.Printf("[API] Failed to issue a device token for paired device %s: %v", req.DeviceID, err)
		return
	}
	resp.DeviceToken = token
}
