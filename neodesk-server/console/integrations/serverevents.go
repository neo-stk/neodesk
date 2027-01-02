package integrations

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	serveraudit "github.com/neo-stk/neodesk/neodesk-server/audit"
	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// The server events feed is the audit feed's second half: the ID, relay
// and API server log what they do and refuse to server_events, not to the
// console's sealed audit log (package audit), and each of those rows goes
// out as an audit.entry too, a failed sign-in at the API server as the
// signin.* event of its reason (serverSignIn). Such an entry has no place
// in the hash chain: it carries neither seq nor hash, and "log" says
// server_events.
//
// A cursor of its own says how far the feed got, by the row's id: the
// writers commit in the order of the ids (db.AddServerEvents). A feed on a
// database without a cursor starts at the end. Like the audit feed it runs
// on one instance, and each event's key keeps a row from being queued
// twice.

const serverEventsCursor = "server_events"

// ServerEventsLog is AuditData.Log of an entry of the server events.
const ServerEventsLog = "server_events"

// CarriedServerEvents are the actions that an event type of their own
// sends already, with more than the row holds; the feed leaves them out.
// The Wazuh catalogue names the same (Row.CarriedBy).
var CarriedServerEvents = map[string]Type{
	"connection_denied":  SessionRefused,
	"enrollment_pending": SecurityJoinRequestWaiting,
	"fleet_task_started": FleetTaskStarted,
}

// serverEventTypes are the types ServerEventEntry gives.
var serverEventTypes = []Type{AuditEntry, SignInFailed, SignInSecondFactorRequired, SignInSecondFactorFailed}

// serverSignIn is the type of a server event and, for a failed sign-in at
// the API server, how it happened. A failure the console has in its own
// audit log stays an audit.entry: the audit feed sends its signin.failed.
func serverSignIn(e ServerEvent) (Type, SignIn) {
	if e.Action != "auth_login_failed" || e.Details["via"] == serveraudit.ViaConsole {
		return AuditEntry, SignIn{}
	}
	in := SignIn{Method: "password", Channel: "client"}
	switch e.Details["method"] {
	case "ldap":
		in.Method = "ldap"
	case "oidc":
		in.Method, in.Channel = "oidc", "console"
	case "oidc_client":
		in.Method = "oidc"
	}
	switch e.Details["reason"] {
	case "2fa_required":
		return SignInSecondFactorRequired, in
	case "invalid_totp":
		in.SecondFactor = "totp"
		return SignInSecondFactorFailed, in
	}
	return SignInFailed, in
}

// ServerEvent is a row of server_events.
type ServerEvent struct {
	ID      int64
	At      time.Time
	Action  string
	Actor   string
	Target  string
	Details map[string]string
}

// ForwardServerEvents hands out the server events recorded since the last
// pass, up to auditBatch, and returns how many it went through.
func (s *Service) ForwardServerEvents(ctx context.Context) (int, error) {
	db := s.o.DB
	var newest sql.NullInt64
	if err := db.QueryRow(ctx, `SELECT MAX(id) FROM server_events`).Scan(&newest); err != nil {
		if missingTable(err) {
			return 0, nil // no server has run on this database
		}
		return 0, err
	}
	var pos int64
	err := db.QueryRow(ctx, `SELECT position FROM integration_cursors WHERE name = ?`, serverEventsCursor).Scan(&pos)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = db.Exec(ctx, `INSERT INTO integration_cursors (name, position, updated_ms) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
			serverEventsCursor, newest.Int64, ms(s.o.Now()))
		return 0, err
	}
	if err != nil {
		return 0, err
	}
	move := func(to int64) error {
		_, err := db.Exec(ctx, `UPDATE integration_cursors SET position = ?, updated_ms = ? WHERE name = ? AND position = ?`,
			to, ms(s.o.Now()), serverEventsCursor, pos)
		return err
	}
	switch {
	case newest.Valid && newest.Int64 < pos:
		// a restored database counts from an earlier id again
		return 0, move(newest.Int64)
	case newest.Int64 <= pos:
		return 0, nil
	}
	wanted, err := s.wantedAuditTypes(ctx)
	if err != nil {
		return 0, err
	}
	if !slices.ContainsFunc(serverEventTypes, func(t Type) bool { return wanted[t] }) {
		// as in ForwardAudit: only now and then, so the feed doesn't take
		// SQLite's write lock after every event
		if s.idleDue(&s.idleServerEvents) {
			return 0, move(newest.Int64)
		}
		return 0, nil
	}
	rows, err := db.Query(ctx, `SELECT id, created_at, action, actor, target, details FROM server_events WHERE id > ? ORDER BY id LIMIT ?`, pos, auditBatch)
	if err != nil {
		return 0, err
	}
	var list []ServerEvent
	for rows.Next() {
		var e ServerEvent
		var at any
		var details string
		if err := rows.Scan(&e.ID, &at, &e.Action, &e.Actor, &e.Target, &details); err != nil {
			rows.Close()
			return 0, err
		}
		e.At, _ = sessionTime(at)
		_ = json.Unmarshal([]byte(details), &e.Details)
		list = append(list, e)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	last := pos
	var stuck error
	for _, e := range list {
		ty, _ := serverSignIn(e)
		if _, carried := CarriedServerEvents[e.Action]; !carried && wanted[ty] {
			if _, err := s.emit(ctx, s.ServerEventEntry(ctx, e)); err != nil {
				stuck = fmt.Errorf("event %d: %w", e.ID, err)
				break
			}
		}
		last = e.ID
	}
	if last == pos {
		return 0, stuck
	}
	if err := move(last); err != nil {
		return 0, err
	}
	return len(list), stuck
}

// ServerEventEntry is the event of a server event. The row names who
// acted and what it is about as plain texts; an account, a device and an
// organization the database has are named as the audit feed names them.
// The target is in the details too, so nothing is lost where it is none.
func (s *Service) ServerEventEntry(ctx context.Context, e ServerEvent) Event {
	at := e.At.UTC()
	ty, signInAs := serverSignIn(e)
	details := serverEventDetails(e, ty)
	data := AuditData{ID: e.ID, Log: ServerEventsLog, Action: e.Action, Details: &details, CreatedAt: at.Format("2006-01-02T15:04:05.000000Z")}
	actor := strings.TrimSpace(e.Actor)
	// a sign-in's row has the address as the actor and the account as the
	// target
	signIn := strings.HasPrefix(e.Action, "auth_login")
	if ip := net.ParseIP(actor); ip != nil {
		text := ip.String()
		data.IP = &text
		if signIn {
			actor = e.Target
		} else {
			actor = ""
		}
	}
	if id, ok := AccountNamed(ctx, s.o.DB, actor); ok {
		if e.Action == "auth_login_failed" {
			data.TargetUserID, data.TargetUsername = &id, actor
		} else {
			data.UserID, data.Username = &id, actor
		}
	}
	data.DeviceID = s.serverEventDevice(ctx, e, signIn)
	if data.OrgID = e.Details["org_id"]; data.OrgID == "" {
		if strings.HasPrefix(e.Action, "org_") || strings.HasPrefix(e.Action, "user_org_") {
			data.OrgID = s.known(ctx, `SELECT id FROM organizations WHERE id = ?`, e.Target)
		}
		if data.OrgID == "" && data.DeviceID != "" {
			data.OrgID = s.deviceOrg(ctx, data.DeviceID)
		}
	}
	ev := Event{ID: "evt_" + serverEventID(at, e.ID), Type: ty, OccurredAt: httpx.TimeOf(at), Subject: auditSubject(ty, e.Action), Link: ServerEventsLink(),
		Data: map[string]any{"audit": data}, Key: "server_event:" + strconv.FormatInt(e.ID, 10), OrganizationID: data.OrgID}
	if ty != AuditEntry {
		ev.Data["signin"] = signInAs
	}
	if data.DeviceID != "" {
		ev.Device = &Device{ID: data.DeviceID}
	}
	return ev
}

// serverEventDevice is the device a server event is about, "" for none:
// the one its details name, else its target, else the device that
// reported it.
func (s *Service) serverEventDevice(ctx context.Context, e ServerEvent, signIn bool) string {
	if id := e.Details["device_id"]; id != "" {
		return id
	}
	if signIn {
		return "" // an account can be named like a device
	}
	if strings.HasPrefix(e.Action, "peer_") {
		return e.Target // also one that is deleted
	}
	for _, id := range []string{e.Target, e.Actor} {
		if id := s.known(ctx, `SELECT id FROM peers WHERE id = ?`, id); id != "" {
			return id
		}
	}
	return ""
}

// known is the id query finds, "" for none.
func (s *Service) known(ctx context.Context, query, id string) string {
	if id == "" {
		return ""
	}
	var found string
	if err := s.o.DB.QueryRow(ctx, query, id).Scan(&found); err != nil {
		return ""
	}
	return found
}

// AccountNamed is the account of a user name; false for none (a schedule,
// a name of the server's own, an account that is gone).
func AccountNamed(ctx context.Context, db *store.DB, name string) (int64, bool) {
	if name == "" {
		return 0, false
	}
	var id int64
	err := db.QueryRow(ctx, `SELECT id FROM users WHERE username = ?`, name).Scan(&id)
	return id, err == nil
}

// serverEventDetails is the row as the text of an entry's details: the
// actor where it is no address, the target, then the details by name.
// Values of secrets are masked, by their name and as in the audit log, and
// so is the name typed at a sign-in that goes out as a signin.* event.
func serverEventDetails(e ServerEvent, ty Type) string {
	var parts []string
	add := func(k, v string) {
		if v == "" {
			return
		}
		if auditlog.SensitiveDetailKey(k) {
			v = "***"
		}
		parts = append(parts, auditlog.RedactDetails(k+"="+v))
	}
	if net.ParseIP(strings.TrimSpace(e.Actor)) == nil {
		add("actor", e.Actor)
	}
	if ty == AuditEntry {
		add("target", e.Target)
	} else {
		add("target", auditlog.RedactUsername(e.Target))
	}
	names := make([]string, 0, len(e.Details))
	for k := range e.Details {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		add(k, e.Details[k])
	}
	return strings.Join(parts, "; ")
}

// serverEventID is auditEventID for a server event: a bit above the row's
// id keeps the two feeds' ids apart.
func serverEventID(at time.Time, id int64) string {
	u := uuid.MustParse(auditEventID(at, 0))
	binary.BigEndian.PutUint64(u[8:], uint64(id)&(1<<61-1)|1<<61)
	u[8] |= 0x80
	return u.String()
}
