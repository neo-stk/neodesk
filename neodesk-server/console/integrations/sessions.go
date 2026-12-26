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
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The session feed turns the remote sessions the signal server records
// (peer_connection_sessions) into session.started and session.ended. The
// table says which of a session's events are queued (reported, see
// db.SessionReported*), so every way a session ends gives its event:
// the relay closed, the device reported the connection closed, the
// device went offline, or the next attempt of the same device and
// controller replaced one the device never confirmed. Direct sessions
// end the same way as relayed ones.
//
// A session is one connection (db.SameAttempt): the retries and the
// relay fall-back of one attempt are one session, a second connection of
// the same controller to the same device is a session of its own. Its
// start goes out once, about SessionSettle after the signal server saw
// the attempt (a few seconds more when the feed is busy: it looks every
// two seconds and goes through 200 sessions a pass), with what is known
// then; a session that ends sooner sends
// its start and its end together. When the transport or the relay change
// after the start (a late fall-back to the relay), no second start goes
// out: the end carries the final transport and relay and is the one to
// believe. A session from before this feed (db.SessionReportedBefore) sends
// nothing, unless it was open then and this server ends it: then it sends
// its end without a start.
//
// Each event goes into the queue in one transaction with the change of
// its row, which only one writer can make (it is conditional on the row's
// state): a pass that overlaps with another instance's, or a crash between
// the two, can't send an event twice or lose one. The events' ids are
// made of the session's id and times (sessionEventID), so a session's end
// sorts after its start whichever instance queued which.

// A session starts when the device lets the caller in, not when the
// caller asks: the device reports it (db.ConnectionReport), or the server
// vouched for the caller itself. An attempt that ends before that, such as
// a viewer closed at the device's password prompt, sends nothing. A device
// that reports nothing at all about an attempt (it knows no API address)
// can't say either way: its attempts count as sessions once they settled,
// so none goes missing.

// SessionLate is how long after its end an attempt still waits for the
// report that it was let in: a device repeats a report it couldn't deliver
// for two minutes. The device's own report of the end comes after that
// report, so nothing is waited for then.
const SessionLate = 2 * time.Minute

// SessionSettle is how long after its first report a session's start
// waits for the relay.
const SessionSettle = 10 * time.Second

// A tunnel's end also waits that long for the device's own report of it,
// which says how many connections the tunnel carried and often comes just
// after its relay closed.

// sessionBatch is how many sessions one pass looks at.
const sessionBatch = 200

// The kinds of session (data "kind"): what the controller asked for, or
// the shell kind a session to a device without a desktop was vouched for.
const (
	SessionKindRemote      = "remote"
	SessionKindFile        = "file"
	SessionKindTerminal    = "terminal"
	SessionKindPortForward = "port_forward"
	SessionKindCamera      = "camera"
)

// SessionUnknown is the value of "unattended" when nothing says: neither
// did the server vouch for the caller nor does the device's report say how
// it let the session in.
const SessionUnknown = "unknown"

// webRemotePeer and webRemoteUser are the signal server's names for the
// console's web client: as the controller's ID, and as the account of rows
// from before the console account was recorded. Neither leaves the server:
// from_id is empty for the web client and username the console account
// that opened it, also as the operator's name (from_name).
const (
	webRemotePeer = "panel-web-remote"
	webRemoteUser = "web_remote"
)

// sessionRow is a row of peer_connection_sessions as the feed reads it.
type sessionRow struct {
	id                                 int64
	host, peer, peerName, peerIP, user string
	transport, relayUUID, relayVia     string
	kind, connKind, endReason          string
	unattended, deviceConn             string
	reported                           int64
	counts                             int64  // 1: a session, 0: an attempt nobody let in
	tunnelTarget                       string // where a tunnel leads, "" when not known
	tunnelConns                        sql.NullInt64
	started                            time.Time
	ended                              *time.Time
}

// sessionKind is the kind of a session: the shell kind a session to a
// device without a desktop was vouched for ("terminal", "files"), else
// what the controller asked for.
func sessionKind(r sessionRow) string {
	switch r.kind {
	case "terminal":
		return SessionKindTerminal
	case "files":
		return SessionKindFile
	}
	return r.connKind
}

// sessionRelay is how a session was relayed: the route signal recorded for
// the relay it admitted, "" when it admitted none or recorded no route.
// That a session went direct is no value: the server sees no direct
// connection, and the device's report alone doesn't prove one.
func sessionRelay(r sessionRow) string {
	return r.relayVia
}

// sessionData is the data of a session's events.
func (s *Service) sessionData(ctx context.Context, r sessionRow) map[string]any {
	unattended := r.unattended
	if unattended != db.UnattendedYes && unattended != db.UnattendedNo {
		unattended = SessionUnknown
	}
	from, name, user := r.peer, r.peerName, r.user
	if strings.EqualFold(from, webRemotePeer) {
		from = ""
		if user == webRemoteUser {
			user = ""
		}
		name = user
	}
	return map[string]any{
		"session_id":   strconv.FormatInt(r.id, 10),
		"from_id":      from,
		"from_name":    name,
		"from_ip":      r.peerIP,
		"username":     user,
		"transport":    r.transport,
		"kind":         sessionKind(r),
		"relay":        sessionRelay(r),
		"unattended":   unattended,
		"target":       r.tunnelTarget,
		"recording_id": s.sessionRecording(ctx, r.id),
	}
}

// sessionRecording is the id of the recording of a session, "" for none.
func (s *Service) sessionRecording(ctx context.Context, session int64) string {
	var id sql.NullString
	if err := s.o.DB.QueryRow(ctx, `SELECT id FROM recording_recordings WHERE session_id = ? AND state <> 'deleting' ORDER BY started_ms, id LIMIT 1`, session).Scan(&id); err != nil {
		return "" // none, or a console without recordings
	}
	return id.String
}

// sessionEventID is the id of a session's start (end false) or end: a
// UUIDv7 with the time at and, where the random bits go, the session's id
// and which event it is. Every instance makes the same id, and an end,
// whose time is never before its start's, sorts after the start.
func sessionEventID(at time.Time, session int64, end bool) string {
	var u uuid.UUID
	ms := at.UnixMilli()
	if ms < 0 {
		ms = 0
	}
	for i := 0; i < 6; i++ {
		u[i] = byte(uint64(ms) >> (40 - 8*i))
	}
	u[6] = 0x70 // version 7, rand_a 0
	low := uint64(session) << 1
	if end {
		low |= 1
	}
	binary.BigEndian.PutUint64(u[8:], low&(1<<62-1))
	u[8] |= 0x80 // RFC 4122 variant
	return "evt_" + u.String()
}

// sessionStartEvent is the session.started event of a session row.
func (s *Service) sessionStartEvent(ctx context.Context, r sessionRow) Event {
	sid := strconv.FormatInt(r.id, 10)
	return Event{ID: sessionEventID(r.started, r.id, false), Type: SessionStarted, OccurredAt: httpx.TimeOf(r.started),
		Device: &Device{ID: r.host}, Link: DeviceLink(r.host), Data: s.sessionData(ctx, r), Key: "session.started:" + sid}
}

// sessionEndEvent is the session.ended event of a session row that ended.
func (s *Service) sessionEndEvent(ctx context.Context, r sessionRow) Event {
	sid := strconv.FormatInt(r.id, 10)
	data := s.sessionData(ctx, r)
	ended := *r.ended
	if ended.Before(r.started) {
		ended = r.started
	}
	data["duration_seconds"] = int64(ended.Sub(r.started) / time.Second)
	data["reason"] = r.endReason
	if r.tunnelConns.Valid {
		data["connections"] = r.tunnelConns.Int64
	}
	return Event{ID: sessionEventID(ended, r.id, true), Type: SessionEnded, OccurredAt: httpx.TimeOf(ended),
		Device: &Device{ID: r.host}, Link: DeviceLink(r.host), Data: data, Key: "session.ended:" + sid}
}

const sessionColumns = `id, host_id, peer_id, peer_name, peer_ip, username, transport, relay_uuid, relay_via,
	kind, conn_kind, end_reason, unattended, device_conn_id, tunnel_target, tunnel_connections, reported, started_at, ended_at`

// sessionCounts is 1 for a session the device let in, or one it says
// nothing about (see above).
const sessionCounts = `(unattended <> '' OR (device_conn_id = '' AND NOT EXISTS (
	SELECT 1 FROM audit_connections a WHERE a.host_id = peer_connection_sessions.host_id AND a.created_at >= peer_connection_sessions.started_at)))`

// sessionDueSQL finds the sessions with an event to send: a start whose
// session settled or ended, an end; and the attempts that ended without
// being let in, which leave the feed. An attempt that ended without a word
// from the device waits SessionSettle for its report: a short connection is
// over sooner, and one that a later attempt seems to replace can be a
// connection of its own (db.ApplyConnectionReport). Its arguments are the
// times of SessionSettle twice, SessionLate and SessionSettle again, and the
// limit. Its first condition is the one of the
// partial index idx_peer_conn_sess_due and its order the index's, so it
// only reads what waits, oldest first.
const sessionDueSQL = `SELECT ` + sessionColumns + `, CASE WHEN ` + sessionCounts + ` THEN 1 ELSE 0 END FROM peer_connection_sessions
	WHERE reported < 2 AND ((reported = 0 AND (ended_at IS NULL OR device_conn_id <> '' OR unattended <> '' OR ended_at <= ?) AND (ended_at IS NOT NULL OR started_at <= ?)
			AND (` + sessionCounts + ` OR (ended_at IS NOT NULL AND (end_reason = '` + db.SessionEndClosed + `' OR ended_at <= ?))))
		OR (reported = 1 AND ended_at IS NOT NULL AND (tunnel_target = '' OR tunnel_connections IS NOT NULL OR ended_at <= ?)))
	ORDER BY reported, started_at LIMIT ?`

// ForwardSessions queues the starts and ends of the sessions that are due
// and returns how many sessions it went through.
func (s *Service) ForwardSessions(ctx context.Context) (int, error) {
	ago := func(d time.Duration) any { return db.SessionStamp(s.o.DB.IsPostgres(), s.o.Now().Add(-d)) }
	rows, err := s.o.DB.Query(ctx, sessionDueSQL, ago(SessionSettle), ago(SessionSettle), ago(SessionLate), ago(SessionSettle), sessionBatch)
	if err != nil {
		if missingTable(err) {
			return 0, nil // the signal server hasn't run on this database
		}
		return 0, err
	}
	var due []sessionRow
	for rows.Next() {
		var r sessionRow
		var started, ended any
		if err := rows.Scan(&r.id, &r.host, &r.peer, &r.peerName, &r.peerIP, &r.user, &r.transport, &r.relayUUID, &r.relayVia,
			&r.kind, &r.connKind, &r.endReason, &r.unattended, &r.deviceConn, &r.tunnelTarget, &r.tunnelConns, &r.reported, &started, &ended, &r.counts); err != nil {
			rows.Close()
			return 0, err
		}
		t, ok := sessionTime(started)
		if !ok {
			continue
		}
		r.started = t
		if t, ok := sessionTime(ended); ok {
			r.ended = &t
		}
		due = append(due, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range due {
		var evs []Event
		to := r.reported
		if r.reported == db.SessionReportedNone && r.counts == 0 {
			if _, err := s.queueSession(ctx, r, db.SessionReportedAll, nil); err != nil {
				return n, err
			}
			continue
		}
		if r.reported == db.SessionReportedNone {
			evs, to = append(evs, s.prepare(ctx, s.o.DB, s.sessionStartEvent(ctx, r))), db.SessionReportedStart
		}
		if r.ended != nil && (r.tunnelTarget == "" || r.tunnelConns.Valid || !r.ended.After(s.o.Now().Add(-SessionSettle))) {
			evs, to = append(evs, s.prepare(ctx, s.o.DB, s.sessionEndEvent(ctx, r))), db.SessionReportedAll
		}
		if len(evs) == 0 {
			continue
		}
		queued, err := s.queueSession(ctx, r, to, evs)
		if err != nil {
			return n, err
		}
		if queued {
			n++
			if r.reported == db.SessionReportedNone && s.o.OnSession != nil {
				user, _ := s.sessionData(ctx, r)["username"].(string)
				s.o.OnSession(ctx, user, r.host, r.started)
			}
		}
	}
	if n > 0 {
		s.poke()
	}
	return n, nil
}

// errSessionTaken ends a transaction whose row another pass changed.
var errSessionTaken = errors.New("the session was handed out already")

// queueSession puts a session's events into the queue and moves its row
// from its state to to, in one transaction; false when another pass moved
// the row first, and nothing is queued then.
func (s *Service) queueSession(ctx context.Context, r sessionRow, to int64, evs []Event) (bool, error) {
	err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		res, err := tx.Exec(ctx, `UPDATE peer_connection_sessions SET reported = ? WHERE id = ? AND reported = ?`, to, r.id, r.reported)
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed == 0 {
			return errSessionTaken
		}
		for _, ev := range evs {
			if _, err := s.insertEvent(ctx, tx, ev); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, errSessionTaken) {
		return false, nil
	}
	return err == nil, err
}

// PokeSessions says a session or a fleet task's run started or ended, so
// the feeds look soon.
func (s *Service) PokeSessions() {
	if s == nil {
		return
	}
	select {
	case s.sessionNudge <- struct{}{}:
	default:
	}
}

// RunSessionFeed runs ForwardSessions and ForwardFleetEvents while held
// reports true (nil: always), every two seconds and when poked, until ctx
// ends.
func (s *Service) RunSessionFeed(ctx context.Context, held func() bool) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		if held == nil || held() {
			for _, feed := range []struct {
				what string
				pass func(context.Context) (int, error)
			}{{"the remote sessions", s.ForwardSessions}, {"the fleet tasks' runs", s.ForwardFleetEvents}} {
				for {
					n, err := feed.pass(ctx)
					if err != nil {
						s.logError("Forwarding "+feed.what+":", err)
						break
					}
					if n < sessionBatch {
						break
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.sessionNudge:
		}
	}
}

// sessionTime reads a time column of the signal server's table: a time
// from PostgreSQL, the text SQLite stored (UTC without a zone).
func sessionTime(v any) (time.Time, bool) {
	var text string
	switch t := v.(type) {
	case time.Time:
		return t.UTC(), true
	case []byte:
		text = string(t)
	case string:
		text = t
	default:
		return time.Time{}, false
	}
	text = strings.TrimSpace(text)
	for _, layout := range []string{time.DateTime, time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00"} {
		if t, err := time.ParseInLocation(layout, text, time.UTC); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// missingTable reports whether err says a table isn't there.
func missingTable(err error) bool {
	m := fmt.Sprint(err)
	return strings.Contains(m, "no such table") || strings.Contains(m, "does not exist")
}
