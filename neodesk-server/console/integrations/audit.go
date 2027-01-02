package integrations

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/internal/failures"
)

// The audit feed turns the audit log into events: each entry, once it is
// sealed into the log's hash chain, becomes one event, in the chain's
// order. Sign-in steps become signin.* events, every other entry an
// audit.entry. The entry goes out as the table holds it: masked by
// auditlog.RedactDetails, with its chain number and hashes, so a SIEM
// that keeps them can tell later whether the log was rewritten.
//
// One instance hands the entries out (the audit-forward lease); the
// cursor in integration_cursors says how far it got, and each event's key
// (chain number and hash) keeps an entry from being queued twice when
// the lease moves. When no target wants an entry's type the entry is
// passed over, so a new target gets the entries from its start on.

const auditCursor = "audit"

// idleAdvance is how often the cursor moves on while no target wants an
// audit or sign-in event.
const idleAdvance = time.Minute

// auditBatch is how many entries one pass hands out.
const auditBatch = 200

// signInTypes are the audit actions of sign-in steps.
var signInTypes = map[string]Type{
	"login":             SignInSucceeded,
	"operator_login":    SignInSucceeded,
	"api_login_success": SignInSucceeded,
	// a client sign-in on a server that skips the second factor
	// (RUSTDESK_API_DISABLE_TOTP)
	"api_login_success_totp_bypassed": SignInSucceeded,
	"login_failed":                    SignInFailed,
	"api_login_failed":                SignInFailed,
	"api_login_banned_device":         SignInFailed,
	"login_blocked":                   SignInBlocked,
	"api_login_blocked":               SignInBlocked,
	"login_locked_out":                SignInLockedOut,
	"login_second_factor":             SignInSecondFactorRequired,
	"api_login_tfa_required":          SignInSecondFactorRequired,
	"totp_failed":                     SignInSecondFactorFailed,
	"api_tfa_failed":                  SignInSecondFactorFailed,
	"totp_unavailable":                SignInSecondFactorFailed,
}

// AuditType is the event type of an audit entry's action.
func AuditType(action string) Type {
	if t, ok := signInTypes[action]; ok {
		return t
	}
	return AuditEntry
}

// IsAuditType reports whether a type comes from the audit or sign-in feed.
func IsAuditType(t Type) bool {
	return t == AuditEntry || strings.HasPrefix(string(t), "signin.")
}

// SignIn is how a sign-in step happened, as far as the entry tells.
type SignIn struct {
	// Method is password, ldap, oidc, saml or passkey.
	Method string `json:"method"`
	// SecondFactor is totp, recovery or passkey when one was given or
	// failed, "" otherwise.
	SecondFactor string `json:"second_factor,omitempty"`
	// Channel is console (the web console), client (the desktop client's
	// account sign-in) or operator (NeoDesk Desktop's operator sign-in).
	Channel string `json:"channel"`
}

// signInOf reads how a sign-in step happened from its action, its details
// and the account's provider (users.auth_provider, "" when unknown).
func signInOf(action, details, provider string) SignIn {
	d := strings.ToLower(details)
	s := SignIn{Channel: "console", Method: "password"}
	switch {
	case strings.HasPrefix(action, "api_login"), action == "api_tfa_failed":
		s.Channel = "client"
	case action == "operator_login":
		s.Channel = "operator"
	}
	// The method is named before the first ": " or "; " ("SAML: no
	// account for ...", "User logged in via OIDC; ip=..."). What follows
	// can be a user name, an address or a browser, which may hold the
	// same letters ("User: samlee").
	head := d
	if i := strings.IndexAny(head, ":;"); i >= 0 {
		head = head[:i]
	}
	switch {
	case strings.Contains(head, "saml"):
		s.Method = "saml"
	case strings.Contains(head, "oidc"):
		s.Method = "oidc"
	case strings.Contains(head, "passkey"):
		s.Method = "passkey"
	case provider == "ldap" || strings.HasPrefix(head, "directory"):
		s.Method = "ldap"
	}
	for _, marker := range []string{"(2fa: ", "method: "} {
		if i := strings.Index(d, marker); i >= 0 {
			rest := d[i+len(marker):]
			end := strings.IndexAny(rest, ");, ")
			if end < 0 {
				end = len(rest)
			}
			switch f := rest[:end]; f {
			case "totp", "recovery", "passkey":
				s.SecondFactor = f
			}
		}
	}
	if s.SecondFactor == "" && (action == "totp_failed" || action == "api_tfa_failed" || action == "totp_unavailable") {
		s.SecondFactor = "totp"
	}
	return s
}

// AuditData is an audit entry in an event's data ("audit").
type AuditData struct {
	ID int64 `json:"id"`
	// Log is "server_events" for an entry of the server's own events
	// (serverevents.go), which has no Seq and no hashes; left out for the
	// audit log's.
	Log            string  `json:"log,omitempty"`
	Seq            int64   `json:"seq,omitempty"`
	Hash           string  `json:"hash,omitempty"`
	PrevHash       string  `json:"prev_hash"`
	Action         string  `json:"action"`
	Details        *string `json:"details"`
	IP             *string `json:"ip_address"`
	CreatedAt      string  `json:"created_at"`
	UserID         *int64  `json:"user_id"`
	Username       string  `json:"username,omitempty"`
	TargetUserID   *int64  `json:"target_user_id"`
	TargetUsername string  `json:"target_username,omitempty"`
	// DeviceID and OrgID are the device and organization the entry is
	// about (auditlog.Refs), "" when it names none; the event's device
	// and organization are the same.
	DeviceID string `json:"device_id"`
	OrgID    string `json:"org_id"`
}

// AuditEvent is the event of a sealed audit entry.
func (s *Service) AuditEvent(ctx context.Context, e auditlog.Stored) Event {
	ty := AuditType(e.Action)
	data := AuditData{ID: e.ID, Seq: e.Seq, Hash: e.Hash, PrevHash: e.PrevHash, Action: e.Action, Details: e.Details,
		IP: e.IP, CreatedAt: e.CreatedAt, UserID: e.UserID, TargetUserID: e.TargetUserID}
	provider := ""
	if e.UserID != nil {
		data.Username, provider = s.account(ctx, *e.UserID)
	}
	if e.TargetUserID != nil {
		data.TargetUsername, _ = s.account(ctx, *e.TargetUserID)
	}
	source := ""
	if refs, err := auditlog.RefsOf(ctx, s.o.DB, e.Seq); err == nil {
		data.DeviceID, data.OrgID, source = refs.DeviceID, refs.OrgID, refs.Source
	}
	ev := Event{Type: ty, Subject: auditSubject(ty, e.Action), Link: AuditLink(),
		Data: map[string]any{"audit": data}, Key: "audit:" + chainKey(e), OrganizationID: data.OrgID, Source: source}
	if data.DeviceID != "" {
		ev.Device = &Device{ID: data.DeviceID}
	}
	if at, err := time.Parse("2006-01-02T15:04:05.000000Z", e.CreatedAt); err == nil {
		ev.OccurredAt = httpx.TimeOf(at)
		ev.ID = "evt_" + auditEventID(at, e.Seq)
	}
	if ty != AuditEntry {
		details := ""
		if e.Details != nil {
			details = *e.Details
		}
		ev.Data["signin"] = signInOf(e.Action, details, provider)
	}
	return ev
}

// auditEventID is the id of the event of the audit entry at seq written
// at at: a UUIDv7 with the entry's time and, where the random bits go,
// its place in the chain. Every instance that forwards the entry makes
// the same id, and the ordered sinks, which deliver by id, send the
// entries in the chain's order. With ids of their own clocks, two
// instances forwarding at once could each win some entries of a batch and
// a syslog server got entry 58 before 57.
func auditEventID(at time.Time, seq int64) string {
	var u uuid.UUID
	ms := at.UnixMilli()
	if ms < 0 {
		ms = 0
	}
	for i := 0; i < 6; i++ {
		u[i] = byte(uint64(ms) >> (40 - 8*i))
	}
	u[6] = 0x70 // version 7, rand_a 0
	binary.BigEndian.PutUint64(u[8:], uint64(seq)&(1<<62-1))
	u[8] |= 0x80 // RFC 4122 variant
	return u.String()
}

func chainKey(e auditlog.Stored) string {
	h := e.Hash
	if len(h) > 16 {
		h = h[:16]
	}
	return strconv.FormatInt(e.Seq, 10) + ":" + h
}

func auditSubject(t Type, action string) string {
	switch t {
	case SignInSucceeded:
		return "Signed in"
	case SignInFailed:
		return "Sign-in failed"
	case SignInBlocked:
		return "Sign-in refused: locked out"
	case SignInLockedOut:
		return "Locked out after failed sign-ins"
	case SignInSecondFactorRequired:
		return "Second factor required"
	case SignInSecondFactorFailed:
		return "Second factor failed"
	}
	return action
}

// account is the name and provider of an account, "" for one that is gone.
func (s *Service) account(ctx context.Context, id int64) (name, provider string) {
	var n, p sql.NullString
	if err := s.o.DB.QueryRow(ctx, `SELECT username, auth_provider FROM users WHERE id = ?`, id).Scan(&n, &p); err != nil {
		// a users table without auth_provider
		_ = s.o.DB.QueryRow(ctx, `SELECT username FROM users WHERE id = ?`, id).Scan(&n)
	}
	return n.String, strings.ToLower(strings.TrimSpace(p.String))
}

// AuditSubscriber is a sink with audit subscriptions outside the
// integration_targets table.
type AuditSubscriber interface {
	AuditTypes(ctx context.Context) ([]Type, error)
}

// wantedAuditTypes are the audit and sign-in types some switched-on
// target subscribed to.
func (s *Service) wantedAuditTypes(ctx context.Context) (map[Type]bool, error) {
	rows, err := s.o.DB.Query(ctx, `SELECT `+targetColumns+` FROM integration_targets WHERE enabled = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[Type]bool{}
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, err
		}
		if t.ScopeType != ScopeAll {
			continue // audit entries belong to no organization or group
		}
		for _, e := range t.Events {
			if IsAuditType(e) {
				out[e] = true
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, sink := range s.allSinks() {
		sub, ok := sink.(AuditSubscriber)
		if !ok {
			continue
		}
		types, err := sub.AuditTypes(ctx)
		if err != nil {
			return nil, err
		}
		for _, t := range types {
			if IsAuditType(t) {
				out[t] = true
			}
		}
	}
	return out, nil
}

// ForwardAudit hands out the audit entries sealed since the last pass, up
// to auditBatch, and returns how many it went through. The first pass on
// a database starts at the end of the chain: entries from before are not
// sent.
func (s *Service) ForwardAudit(ctx context.Context) (int, error) {
	db := s.o.DB
	if _, err := auditlog.Seal(ctx, db); err != nil {
		return 0, err
	}
	var pos int64
	err := db.QueryRow(ctx, `SELECT position FROM integration_cursors WHERE name = ?`, auditCursor).Scan(&pos)
	if errors.Is(err, sql.ErrNoRows) {
		h, err := auditlog.Head(ctx, db)
		if errors.Is(err, auditlog.ErrNotChained) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		_, err = db.Exec(ctx, `INSERT INTO integration_cursors (name, position, updated_ms) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
			auditCursor, h.Seq, ms(s.o.Now()))
		return 0, err
	}
	if err != nil {
		return 0, err
	}
	entries, err := auditlog.Entries(ctx, db, pos, auditBatch)
	if err != nil || len(entries) == 0 {
		return 0, err
	}
	wanted, err := s.wantedAuditTypes(ctx)
	if err != nil {
		return 0, err
	}
	if len(wanted) == 0 {
		// nobody wants them: move the cursor on now and then only, so the
		// feed doesn't take SQLite's write lock after every entry; a new
		// target gets at most idleAdvance of entries from before it
		if !s.idleDue(&s.idleAdvanced) {
			return 0, nil
		}
	}
	last := pos
	var stuck error
	for _, e := range entries {
		if wanted[AuditType(e.Action)] {
			if _, err := s.emit(ctx, s.AuditEvent(ctx, e)); err != nil {
				stuck = fmt.Errorf("entry %d: %w", e.Seq, err)
				break
			}
		}
		last = e.Seq
	}
	if last == pos {
		return 0, stuck
	}
	// another instance that moved the cursor meanwhile wins; the events'
	// keys drop what both queued
	if _, err := db.Exec(ctx, `UPDATE integration_cursors SET position = ?, updated_ms = ? WHERE name = ? AND position = ?`,
		last, ms(s.o.Now()), auditCursor, pos); err != nil {
		return 0, err
	}
	return int(last - pos), stuck
}

// idleDue reports whether a feed nobody wants moves its cursor now: at
// most every idleAdvance, counted in last.
func (s *Service) idleDue(last *time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.o.Now().Sub(*last) < idleAdvance {
		return false
	}
	*last = s.o.Now()
	return true
}

// PokeAudit says a new audit entry was written, so the feed looks at once.
func (s *Service) PokeAudit() {
	if s == nil {
		return
	}
	select {
	case s.auditNudge <- struct{}{}:
	default:
	}
}

// RunAuditFeed runs ForwardAudit and ForwardServerEvents while held reports
// true (nil: always), after every new entry of the audit log and every few
// seconds, until ctx ends. An error that stays is logged once an hour
// (failures.Log).
func (s *Service) RunAuditFeed(ctx context.Context, held func() bool) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	feeds := []*struct {
		what   string
		pass   func(context.Context) (int, error)
		failed failures.Log
	}{{what: "the audit log", pass: s.ForwardAudit}, {what: "the server events", pass: s.ForwardServerEvents}}
	for {
		if held == nil || held() {
			for _, feed := range feeds {
				n, err := feed.pass(ctx)
				for err == nil && n >= auditBatch {
					n, err = feed.pass(ctx)
				}
				line := feed.failed.Note(err, s.o.Now())
				switch {
				case line == "":
				case err != nil:
					s.logError("Forwarding " + feed.what + ": " + line)
				default:
					s.logInfo("Forwarding " + feed.what + ": " + line)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.auditNudge:
		}
	}
}
