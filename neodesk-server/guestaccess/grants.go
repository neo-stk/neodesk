// Package guestaccess implements temporary Guest Access Links for NeoDesk Viewer (/remote).
// Grants store a multi-device peer allowlist with TTL; raw tokens are never persisted
// (SHA-256 hash only in server_config under guest_access_<hash>).
package guestaccess

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

const configPrefix = "gal_"

// MaxTTLMinutes caps link lifetime (24h).
const MaxTTLMinutes = 24 * 60

// DefaultTTLMinutes used when caller passes <= 0.
const DefaultTTLMinutes = 60

// MaxLabelLength is how many characters a link's label may have, as many
// as the console's form takes.
const MaxLabelLength = 120

// UseLimitReached is the error of a link whose uses are all counted.
const UseLimitReached = "guest link use limit reached"

// ErrUnread is the error of a link the server could not check, because the
// database failed. It says nothing about the link.
var ErrUnread = errors.New("guest link could not be checked")

// Grant is the persisted grant payload (JSON in server_config).
type Grant struct {
	ID        string   `json:"id"`
	PeerIDs   []string `json:"peer_ids"`
	CreatedBy string   `json:"created_by"`
	// CreatedByID is the id of the account that made the link, 0 for
	// none. The console holds a guest's sessions to that account's client
	// features.
	CreatedByID int64 `json:"created_by_id,omitempty"`
	// CreatedByToken is the public id of the console API token the link
	// was made with, "" for none: the end of that token ends the link.
	CreatedByToken string      `json:"created_by_token,omitempty"`
	Label          string      `json:"label,omitempty"`
	ViewOnly       bool        `json:"view_only"`
	ExpiresAt      httpx.Time  `json:"expires_at"`
	CreatedAt      httpx.Time  `json:"created_at"`
	RevokedAt      *httpx.Time `json:"revoked_at,omitempty"`
	MaxUses        int         `json:"max_uses,omitempty"`
	UseCount       int         `json:"use_count,omitempty"`
	TokenPrefix    string      `json:"token_prefix,omitempty"`
	// Record asks for the link's sessions to be recorded where the
	// device's recording rule is "on request" (A297)
	Record bool `json:"record,omitempty"`
}

// PublicGrant is safe metadata returned by validate (no secrets).
type PublicGrant struct {
	ID          string     `json:"id"`
	Valid       bool       `json:"valid"`
	PeerIDs     []string   `json:"peer_ids"`
	ViewOnly    bool       `json:"view_only"`
	ExpiresAt   httpx.Time `json:"expires_at"`
	Label       string     `json:"label,omitempty"`
	CreatedBy   string     `json:"created_by,omitempty"`
	CreatedByID int64      `json:"created_by_id,omitempty"`
	Record      bool       `json:"record,omitempty"`
}

// Store persists grants via the server config KV.
type Store struct {
	DB db.Database
	// Maker returns which of the devices the account with the id may still
	// give a guest, none for one that is gone or may make no links any more.
	// A link ends with what its maker may do; nil asks nothing, and nothing
	// is asked for a link without a maker's account.
	Maker func(makerID int64, peerIDs []string) ([]string, error)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	// 48 hex chars (192 bits) — keeps config keys short
	return hex.EncodeToString(sum[:24])
}

func newToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func newID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func normalizePeerIDs(ids []string) ([]string, error) {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if len(id) < 3 || len(id) > 64 {
			return nil, fmt.Errorf("invalid peer id length")
		}
		for _, c := range id {
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
				return nil, fmt.Errorf("invalid peer id characters")
			}
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("at least one peer_id required")
	}
	return out, nil
}

func (s *Store) configKey(tokenHash string) string {
	return configPrefix + tokenHash
}

// Create issues a new guest access link for the account createdBy with
// the id createdByID (0 for none), made with the console API token
// createdByToken ("" for none). Returns the raw token once.
func (s *Store) Create(peerIDs []string, createdBy string, createdByID int64, ttlMinutes int, viewOnly bool, label string, maxUses int, createdByToken string) (rawToken string, grant *Grant, err error) {
	if s == nil || s.DB == nil {
		return "", nil, fmt.Errorf("guest access store not configured")
	}
	peers, err := normalizePeerIDs(peerIDs)
	if err != nil {
		return "", nil, err
	}
	if utf8.RuneCountInString(strings.TrimSpace(label)) > MaxLabelLength {
		return "", nil, fmt.Errorf("label can be at most %d characters long", MaxLabelLength)
	}
	if ttlMinutes <= 0 {
		ttlMinutes = DefaultTTLMinutes
	}
	if ttlMinutes > MaxTTLMinutes {
		ttlMinutes = MaxTTLMinutes
	}
	if maxUses < 0 {
		maxUses = 0
	}
	token, err := newToken()
	if err != nil {
		return "", nil, err
	}
	id, err := newID()
	if err != nil {
		return "", nil, err
	}
	now := time.Now().UTC()
	g := &Grant{
		ID:             id,
		PeerIDs:        peers,
		CreatedBy:      createdBy,
		CreatedByID:    createdByID,
		CreatedByToken: createdByToken,
		Label:          strings.TrimSpace(label),
		ViewOnly:       viewOnly,
		ExpiresAt:      httpx.TimeOf(now.Add(time.Duration(ttlMinutes) * time.Minute)),
		CreatedAt:      httpx.TimeOf(now),
		MaxUses:        maxUses,
		TokenPrefix:    token[:8],
	}
	b, err := json.Marshal(g)
	if err != nil {
		return "", nil, err
	}
	if err := s.DB.SetConfig(s.configKey(hashToken(token)), string(b)); err != nil {
		return "", nil, err
	}
	return token, g, nil
}

func (s *Store) loadByHash(tokenHash string) (*Grant, error) {
	raw, err := s.DB.GetConfig(s.configKey(tokenHash))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnread, err)
	}
	if raw == "" {
		return nil, fmt.Errorf("invalid or expired guest link")
	}
	var g Grant
	if err := json.Unmarshal([]byte(raw), &g); err != nil {
		return nil, fmt.Errorf("invalid guest grant")
	}
	return &g, nil
}

func (g *Grant) allowsPeer(peerID string) bool {
	peerID = strings.TrimSpace(peerID)
	for _, id := range g.PeerIDs {
		if id == peerID {
			return true
		}
	}
	return false
}

// holds checks everything of a link but its uses: that it was not taken back,
// has not expired, reaches the device (peerID, "" for any) and that its maker
// may still give it out. For any device the link keeps only those its maker
// still may give.
func (s *Store) holds(g *Grant, peerID string) error {
	if g.RevokedAt != nil {
		return fmt.Errorf("guest link revoked")
	}
	if time.Now().UTC().After(g.ExpiresAt.Time) {
		return fmt.Errorf("guest link expired")
	}
	devices := g.PeerIDs
	if peerID != "" {
		if !g.allowsPeer(peerID) {
			return fmt.Errorf("guest link does not allow this device")
		}
		devices = []string{strings.TrimSpace(peerID)}
	}
	if s.Maker == nil || g.CreatedByID <= 0 {
		return nil
	}
	devices, err := s.Maker(g.CreatedByID, devices)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnread, err)
	}
	if len(devices) == 0 {
		return fmt.Errorf("the account that made this guest link may not give it out any more")
	}
	if peerID == "" {
		g.PeerIDs = devices
	}
	return nil
}

// usedUp is the error of a link whose uses are all counted. It comes after
// holds: a session that was counted goes on with a link that is used up.
func (g *Grant) usedUp() error {
	if g.MaxUses > 0 && g.UseCount >= g.MaxUses {
		return errors.New(UseLimitReached)
	}
	return nil
}

// Validate checks token (and optional peerID membership). peerID empty = list-only validate.
func (s *Store) Validate(token, peerID string) (*Grant, error) {
	if s == nil || s.DB == nil {
		return nil, fmt.Errorf("guest access store not configured")
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, fmt.Errorf("missing guest token")
	}
	tokenHash := hashToken(token)
	g, err := s.loadByHash(tokenHash)
	if err != nil {
		return nil, err
	}
	if err := s.holds(g, peerID); err != nil {
		if strings.Contains(err.Error(), "expired") {
			_ = s.DB.DeleteConfig(s.configKey(tokenHash))
		}
		return nil, err
	}
	if err := g.usedUp(); err != nil {
		return nil, err
	}
	return g, nil
}

// StillHolds reports whether a session on the link for the device may go on:
// the link holds, whatever its uses, or it could not be checked right now.
func (s *Store) StillHolds(token, peerID string) bool {
	g, err := s.loadByHash(hashToken(strings.TrimSpace(token)))
	if err == nil {
		err = s.holds(g, peerID)
	}
	return err == nil || errors.Is(err, ErrUnread)
}

// Consume atomically reserves one successful session opening for a peer.
// The compare-and-swap loop is required because grant payloads are stored as
// JSON in a shared config row and both SQLite and PostgreSQL may serve
// concurrent WebSocket upgrades.
func (s *Store) Consume(token, peerID string) (*Grant, error) {
	return s.consume(token, peerID, true)
}

func (s *Store) consume(token, peerID string, enforcePeer bool) (*Grant, error) {
	token = strings.TrimSpace(token)
	peerID = strings.TrimSpace(peerID)
	if token == "" {
		return nil, fmt.Errorf("missing guest token")
	}
	if enforcePeer && peerID == "" {
		return nil, fmt.Errorf("missing guest peer")
	}

	tokenHash := hashToken(token)
	key := s.configKey(tokenHash)
	for attempt := 0; attempt < 8; attempt++ {
		raw, err := s.DB.GetConfig(key)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnread, err)
		}
		if raw == "" {
			return nil, fmt.Errorf("invalid or expired guest link")
		}
		var g Grant
		if err := json.Unmarshal([]byte(raw), &g); err != nil {
			return nil, fmt.Errorf("invalid guest grant")
		}
		checked := g
		if err := s.holds(&checked, peerID); err != nil {
			return nil, err
		}
		if err := g.usedUp(); err != nil {
			return nil, err
		}
		g.UseCount++
		replacement, err := json.Marshal(&g)
		if err != nil {
			return nil, err
		}
		swapped, err := s.DB.CompareAndSwapConfig(key, raw, string(replacement))
		if err != nil {
			return nil, err
		}
		if swapped {
			return &g, nil
		}
		time.Sleep(time.Millisecond)
	}
	return nil, fmt.Errorf("guest link update conflicted")
}

// Touch increments use_count after a successful session open (legacy helper).
func (s *Store) Touch(token string) error {
	_, err := s.consume(token, "", false)
	return err
}

// listLive reads the stored grants and deletes the rows of grants past
// their end, revoked or not: nothing reads them again but Validate, which
// answers the same without the row. It returns the other rows. A row
// that cannot be read is kept; a delete that fails is left for the next
// read.
func (s *Store) listLive() ([]db.ServerConfig, error) {
	entries, err := s.DB.ListConfigByPrefix(configPrefix)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	live := entries[:0]
	for _, e := range entries {
		var g Grant
		if err := json.Unmarshal([]byte(e.Value), &g); err == nil && now.After(g.ExpiresAt.Time) {
			_ = s.DB.DeleteConfig(e.Key)
			continue
		}
		live = append(live, e)
	}
	return live, nil
}

// RevokeByID marks a grant revoked. Returns true if found.
func (s *Store) RevokeByID(id, createdBy string, admin bool) (bool, error) {
	for attempt := 0; attempt < 8; attempt++ {
		entries, err := s.listLive()
		if err != nil {
			return false, err
		}
		for _, e := range entries {
			var g Grant
			if err := json.Unmarshal([]byte(e.Value), &g); err != nil {
				continue
			}
			if g.ID != id {
				continue
			}
			if !admin && createdBy != "" && g.CreatedBy != createdBy {
				return false, fmt.Errorf("forbidden")
			}
			now := time.Now().UTC()
			g.RevokedAt = httpx.TimePtr(&now)
			replacement, err := json.Marshal(&g)
			if err != nil {
				return false, err
			}
			swapped, err := s.DB.CompareAndSwapConfig(e.Key, e.Value, string(replacement))
			if err != nil {
				return false, err
			}
			if swapped {
				return true, nil
			}
		}
	}
	return false, nil
}

// ListActive returns non-revoked, non-expired grants (optionally filtered by creator).
func (s *Store) ListActive(createdBy string, admin bool) ([]*Grant, error) {
	entries, err := s.listLive()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	out := make([]*Grant, 0)
	for _, e := range entries {
		var g Grant
		if err := json.Unmarshal([]byte(e.Value), &g); err != nil {
			continue
		}
		if g.RevokedAt != nil || now.After(g.ExpiresAt.Time) {
			continue
		}
		if !admin && createdBy != "" && g.CreatedBy != createdBy {
			continue
		}
		cp := g
		out = append(out, &cp)
	}
	return out, nil
}

// ToPublic builds the public validate response.
func ToPublic(g *Grant) PublicGrant {
	return PublicGrant{
		ID:          g.ID,
		Valid:       true,
		PeerIDs:     append([]string(nil), g.PeerIDs...),
		ViewOnly:    g.ViewOnly,
		ExpiresAt:   g.ExpiresAt,
		Label:       g.Label,
		CreatedBy:   g.CreatedBy,
		CreatedByID: g.CreatedByID,
		Record:      g.Record,
	}
}

// SetRecord sets whether the link's sessions are recorded on request.
func (s *Store) SetRecord(token string, record bool) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("guest access store not configured")
	}
	key := hashToken(token)
	g, err := s.loadByHash(key)
	if err != nil {
		return err
	}
	if g == nil {
		return fmt.Errorf("guest access link not found")
	}
	g.Record = record
	b, err := json.Marshal(g)
	if err != nil {
		return err
	}
	return s.DB.SetConfig(s.configKey(key), string(b))
}
