package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

const (
	// ConnectionSessionDebounce is how long a repeated PunchHole/RequestRelay
	// for the same host+peer reuses an open session instead of inserting another.
	ConnectionSessionDebounce = 2 * time.Minute

	// DefaultConnectionSessionRetentionDays keeps session rows for Metrics history.
	DefaultConnectionSessionRetentionDays = 90

	// TelemetryCommandRetentionDays keeps the commands of devices and their
	// results.
	TelemetryCommandRetentionDays = 90
)

// A connection session is one connection attempt of a controller to a
// device. Each attempt gets a reference of its own (conn_ref, NewConnRef):
// random, so nobody can guess another attempt's, made when the row is
// added and kept by the retries of the same attempt. Signal hands it to
// the device in the ControlledContext of that attempt's PunchHole,
// RequestRelay or FetchLocalAddr as conn_audit_ref, and the device sends
// it back in its first report of the connection (POST /api/audit/conn,
// action "new") with its own connection id (conn_id). The report binds
// that one open, unbound attempt of the reporting device to the
// connection (device_conn_id), once; the device's later reports of the
// connection (how it was let in, its close) find the row by the binding.
// A reference of an attempt that ended or of another device binds nothing,
// except when the relay ended it: a short connection is over before the
// device's first report of it arrives.
//
// Connections of the same two computers that start at the same moment look
// like retries of one attempt to signal, which hands out one reference for
// two of them or ends the attempt before as superseded. The device's first
// report of a connection tells them apart: it opens a superseded attempt
// again (reopenSession), and for a reference another connection took it adds
// a session of its own (addSession).
//
// A device without the field (an older client) is matched by the
// controller, the controller's session id and the time, and only when
// exactly one open row fits; otherwise nothing changes, and the metrics
// count the report (SetUnmatchedCloseCounter).

// connRefPrefix starts every reference.
const connRefPrefix = "nds:"

// NewConnRef is a new attempt's reference: "nds:" and 32 random hex
// digits.
func NewConnRef() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("db: no randomness for a connection reference: " + err.Error())
	}
	return connRefPrefix + hex.EncodeToString(b[:])
}

// validConnRef is ref when it has the form NewConnRef makes, "" otherwise.
func validConnRef(ref string) string {
	ref = strings.TrimSpace(ref)
	digits, ok := strings.CutPrefix(ref, connRefPrefix)
	if !ok || len(digits) != 32 {
		return ""
	}
	if _, err := hex.DecodeString(digits); err != nil {
		return ""
	}
	return ref
}

// unmatchedCloses counts the close reports that fell back to the old
// match and found no row or several (nil: nobody counts).
var unmatchedCloses atomic.Pointer[func(reason string)]

// SetUnmatchedCloseCounter names who counts the close reports of older
// clients that matched no open session ("none") or several ("several").
func SetUnmatchedCloseCounter(count func(reason string)) {
	if count == nil {
		unmatchedCloses.Store(nil)
		return
	}
	unmatchedCloses.Store(&count)
}

func countUnmatchedClose(reason string) {
	if fn := unmatchedCloses.Load(); fn != nil {
		(*fn)(reason)
	}
}

// SameAttempt reports whether a PunchHole or RequestRelay (with relay
// uuid relay, "" for a PunchHole) at now belongs to the open session of
// the same controller and device that started at started: a retry or the
// fall-back to the relay of an attempt the device hasn't confirmed yet
// (connected is the row's device_conn_id) and that has no relay of its own,
// within ConnectionSessionDebounce. A second connection of the pair is a
// session of its own.
func SameAttempt(started time.Time, rowRelay, connected, relay string, now time.Time) bool {
	if connected != "" || started.IsZero() || !started.After(now.Add(-ConnectionSessionDebounce)) {
		return false
	}
	return relay == "" || rowRelay == ""
}

// ConnectionReport is what a device's report of a connection (POST
// /api/audit/conn) says about its session, as both listeners read it.
type ConnectionReport struct {
	HostID string
	// PeerID is the controller as it named itself to the device.
	PeerID    string
	Action    string
	SessionID string
	// ConnID is the device's own id of the connection; AuditRef the
	// conn_audit_ref signal gave it.
	ConnID   string
	AuditRef string
	// PrimaryAuth is how the device let the connection in (the client's
	// ConnAuditPrimaryAuth): 1 a click, 2 the temporary password, 3 the
	// permanent password, 4 a switch of sides; 0 when the report says
	// nothing.
	PrimaryAuth int
	// Late says that the app held the report back (AuditRecord.At). Its
	// session can have ended meanwhile, by a relay or by the next session of
	// the same two, which the server took for the end of one it heard nothing
	// about.
	Late bool
	// Kind is what the caller was let in for (ReportedKindOf), in the report
	// that the device let it in. A relay request doesn't name it.
	Kind string
	// TunnelTarget is where a tunnel leads (host:port), in the report that
	// the device let the caller in; TunnelConnections how many connections it
	// carried, in the close. Only a report the device sealed has them.
	TunnelTarget      string
	TunnelConnections *int64
}

// Unattended values of a connection session (unattended): yes when the
// server vouched for the caller or the device's report says nobody had to
// let it in (the permanent password), no when the report says a person
// did (a click, a switch of sides), unknown when the device let it in and
// nothing says how, "" while nothing says that the device let it in: a
// session that stops at the device's password prompt keeps "".
const (
	UnattendedYes     = "yes"
	UnattendedNo      = "no"
	UnattendedUnknown = "unknown"
)

// unattendedOf is what PrimaryAuth says, "" for nothing.
func unattendedOf(primaryAuth int) string {
	switch primaryAuth {
	case 1, 4:
		return UnattendedNo
	case 3:
		return UnattendedYes
	}
	return ""
}

// letsIn reports whether a report says that the device let the caller in.
// A device reports a connection three times: "new" when it is made, one
// without an action (stored as "connect") once the caller is let in, and
// "close".
func (r ConnectionReport) letsIn() bool { return r.Action != "new" && r.Action != "close" }

// webViewerPeer is the controller of the browser viewer's sessions as
// signal records it; webViewerLogin starts the ID the viewer gives the
// device.
const (
	webViewerPeer  = "panel-web-remote"
	webViewerLogin = "neodesk-web-"
)

// SessionExec runs a statement with "?" placeholders and returns how many
// rows it changed.
type SessionExec func(query string, args ...any) (int64, error)

// SessionStamp is a time as the session table takes it: the text SQLite
// stores, a time for PostgreSQL. Every write of a session's times takes
// the server's clock, so a duration is the difference of one clock.
func SessionStamp(postgres bool, t time.Time) any {
	if postgres {
		return t.UTC()
	}
	return t.UTC().Format("2006-01-02 15:04:05")
}

// ApplyConnectionReport changes the connection session a device's report
// belongs to, after the report was stored in audit_connections:
//
//   - the first report of a connection binds the open, unbound attempt
//     its reference names to the device's connection id, once; another
//     open row of the device bound to the same connection id is from
//     before the device restarted (it counts its connections from one
//     again) and ends as host_offline;
//   - the report that the device let it in sets unattended (how, or
//     unknown) on the bound row unless something said so before, also
//     when its relay closed first and nothing was sent about it yet. A
//     device that binds nothing (an older client) marks the newest open
//     attempt of the controller as let in;
//   - a close ends the row its reference names, or else the open row
//     bound to its connection id. When the report has a reference, or a
//     row was ever bound to its connection id, nothing else is looked at:
//     a repeated close changes nothing. Only a close without either (an
//     older client) falls back to the controller's session, and only when
//     exactly one open row fits.
//
// now is when what the report says happened. A late report does the same to a
// row that ended meanwhile, except that an end the relay or the device's
// absence showed stays.
func ApplyConnectionReport(exec SessionExec, query SessionQuery, postgres bool, r ConnectionReport, now time.Time) error {
	conn := strings.TrimSpace(r.ConnID)
	if conn == "0" {
		conn = ""
	}
	ref := validConnRef(r.AuditRef)
	stamp := SessionStamp(postgres, now)
	// open is a row the report may bind, endable one it may end
	open, endable, endableArgs := `(ended_at IS NULL OR end_reason = '`+SessionEndRelayClosed+`')`, `ended_at IS NULL`, []any(nil)
	if r.Late {
		open = `1 = 1`
		endable = `(ended_at IS NULL OR (end_reason = ? AND ended_at > ?))`
		endableArgs = []any{SessionEndSuperseded, stamp}
	}
	if ref != "" && conn != "" && r.Action != "close" {
		n, err := exec(`UPDATE peer_connection_sessions SET device_conn_id = ?
			WHERE conn_ref = ? AND host_id = ? AND device_conn_id = '' AND `+open, conn, ref, r.HostID)
		if err != nil {
			return err
		}
		if n == 0 && !r.Late {
			if n, err = reopenSession(exec, r, ref, conn); err != nil {
				return err
			}
		}
		if n == 0 && !r.Late && r.Action == "new" {
			own := NewConnRef()
			if n, err = addSession(exec, postgres, r, ref, own, conn, now); err != nil {
				return err
			}
			ref = own
		}
		if n > 0 {
			if _, err := exec(`UPDATE peer_connection_sessions SET `+endedAt+`, end_reason = ?, `+endReported+`
				WHERE host_id = ? AND device_conn_id = ? AND conn_ref <> ? AND ended_at IS NULL`,
				stamp, stamp, SessionEndHostOffline, r.HostID, conn, ref); err != nil {
				return err
			}
		}
	}
	if r.letsIn() {
		if err := markLetIn(exec, query, r, conn); err != nil {
			return err
		}
	}
	if err := noteTunnel(exec, r, ref, conn); err != nil {
		return err
	}
	if !EndsSession(r.Action, r.SessionID) {
		return nil
	}
	if ref != "" {
		_, err := exec(`UPDATE peer_connection_sessions SET `+endedAt+`, end_reason = ?, `+endReported+`
			WHERE conn_ref = ? AND host_id = ? AND `+endable, append([]any{stamp, stamp, SessionEndClosed, ref, r.HostID}, endableArgs...)...)
		return err
	}
	if conn != "" {
		bound, err := query(`SELECT COUNT(*) FROM peer_connection_sessions WHERE host_id = ? AND device_conn_id = ?`, r.HostID, conn)
		if err != nil {
			return err
		}
		if bound > 0 {
			_, err := exec(`UPDATE peer_connection_sessions SET `+endedAt+`, end_reason = ?, `+endReported+`
				WHERE host_id = ? AND device_conn_id = ? AND `+endable, append([]any{stamp, stamp, SessionEndClosed, r.HostID, conn}, endableArgs...)...)
			return err
		}
	}
	fits, err := query(closeCandidatesSQL, r.HostID, r.SessionID, r.HostID)
	if err != nil {
		return err
	}
	switch {
	case fits == 0:
		countUnmatchedClose("none")
		return nil
	case fits > 1:
		countUnmatchedClose("several")
		return nil
	}
	_, err = exec(`UPDATE peer_connection_sessions SET `+endedAt+`, end_reason = ?, `+endReported+`
		WHERE ended_at IS NULL AND id = (SELECT s.id `+closeCandidatesFrom+`)`,
		stamp, stamp, SessionEndClosed, r.HostID, r.SessionID, r.HostID)
	return err
}

// reopenSession binds an attempt that ended as superseded to the connection
// the device reports for it: it was no failed attempt but a connection next
// to the one that seemed to replace it. Not once its events went out.
func reopenSession(exec SessionExec, r ConnectionReport, ref, conn string) (int64, error) {
	return exec(`UPDATE peer_connection_sessions SET device_conn_id = ?, ended_at = NULL, end_reason = ''
		WHERE conn_ref = ? AND host_id = ? AND device_conn_id = '' AND end_reason = ? AND reported < ?`,
		conn, ref, r.HostID, SessionEndSuperseded, SessionReportedAll)
}

// addSession adds the session of a connection whose reference another
// connection of the device took: signal gave both the same one. The row is
// a copy of the other's with a reference of its own, without its relay.
// Only for an attempt of just now.
func addSession(exec SessionExec, postgres bool, r ConnectionReport, ref, own, conn string, now time.Time) (int64, error) {
	return exec(`INSERT INTO peer_connection_sessions
			(host_id, peer_id, peer_name, peer_ip, username, transport, relay_uuid, started_at, source, conn_kind, reported, conn_ref, device_conn_id)
		SELECT host_id, peer_id, peer_name, peer_ip, username, transport, '', started_at, source, conn_kind, 0, ?, ?
		FROM peer_connection_sessions
		WHERE conn_ref = ? AND host_id = ? AND device_conn_id <> '' AND device_conn_id <> ? AND started_at > ?`,
		own, conn, ref, r.HostID, conn, SessionStamp(postgres, now.Add(-2*ConnectionSessionDebounce)))
}

// noteTunnel keeps what a tunnel's report says in the session the report
// names, by its reference or the device's connection id. An app that seals
// its reports sends both, so nothing is guessed for others.
func noteTunnel(exec SessionExec, r ConnectionReport, ref, conn string) error {
	row, args := `conn_ref = ? AND host_id = ?`, []any{ref, r.HostID}
	if ref == "" {
		if conn == "" {
			return nil
		}
		row = `id = (SELECT MAX(id) FROM peer_connection_sessions WHERE host_id = ? AND device_conn_id = ?)`
		args = []any{r.HostID, conn}
	}
	if r.TunnelTarget != "" && r.letsIn() {
		if _, err := exec(`UPDATE peer_connection_sessions SET tunnel_target = ? WHERE tunnel_target = '' AND `+row,
			append([]any{r.TunnelTarget}, args...)...); err != nil {
			return err
		}
	}
	if r.TunnelConnections != nil && r.Action == "close" {
		if _, err := exec(`UPDATE peer_connection_sessions SET tunnel_connections = ? WHERE tunnel_connections IS NULL AND `+row,
			append([]any{*r.TunnelConnections}, args...)...); err != nil {
			return err
		}
	}
	return nil
}

func markLetIn(exec SessionExec, query SessionQuery, r ConnectionReport, conn string) error {
	if conn != "" {
		bound, err := query(`SELECT COUNT(*) FROM peer_connection_sessions WHERE host_id = ? AND device_conn_id = ?`, r.HostID, conn)
		if err != nil {
			return err
		}
		if bound > 0 {
			how := unattendedOf(r.PrimaryAuth)
			if how == "" {
				how = UnattendedUnknown
			}
			if r.Kind != "" {
				if _, err := exec(`UPDATE peer_connection_sessions SET conn_kind = ?
					WHERE id = (SELECT MAX(id) FROM peer_connection_sessions WHERE host_id = ? AND device_conn_id = ?)`,
					r.Kind, r.HostID, conn); err != nil {
					return err
				}
			}
			when := ` AND (ended_at IS NULL OR reported = 0)`
			if r.Late {
				// what was sent about the session said nothing of this
				when = ""
			}
			_, err := exec(`UPDATE peer_connection_sessions SET unattended = ?
				WHERE id = (SELECT MAX(id) FROM peer_connection_sessions WHERE host_id = ? AND device_conn_id = ?)
				AND unattended = ''`+when, how, r.HostID, conn)
			return err
		}
	}
	peer := r.PeerID
	if strings.HasPrefix(peer, webViewerLogin) {
		peer = webViewerPeer
	}
	if peer == "" {
		return nil
	}
	_, err := exec(`UPDATE peer_connection_sessions SET unattended = ?
		WHERE id = (SELECT MAX(id) FROM peer_connection_sessions
			WHERE host_id = ? AND peer_id = ? AND device_conn_id = '' AND unattended = '' AND ended_at IS NULL)`,
		UnattendedUnknown, r.HostID, peer)
	return err
}

// SessionQuery runs a query with "?" placeholders that returns one number.
type SessionQuery func(query string, args ...any) (int64, error)

// closeCandidatesFrom is where a close without a reference or a binding
// looks: the open, never bound sessions of the controller the device's
// earlier report of the same controller session names, that started
// before that report. Arguments: the device ID, the session id, the
// device ID.
const closeCandidatesFrom = `FROM peer_connection_sessions s
	JOIN (SELECT peer_id, created_at FROM audit_connections
	      WHERE host_id = ? AND session_id = ? AND peer_id <> '' AND action <> 'close'
	      ORDER BY id DESC LIMIT 1) a
	  ON s.peer_id = a.peer_id AND s.started_at <= a.created_at
	WHERE s.host_id = ? AND s.ended_at IS NULL AND s.device_conn_id = ''`

// closeCandidatesSQL counts them.
const closeCandidatesSQL = `SELECT COUNT(*) ` + closeCandidatesFrom

// endReported is the change of reported that every end of a session makes:
// a row from before the session events (SessionReportedBefore) that ends
// now sends its end.
const endReported = `reported = CASE WHEN reported = 3 THEN 1 ELSE reported END`

// endedAt sets the end a report gives, never before the start: how long ago it
// was is the device's word. It takes the time twice.
const endedAt = `ended_at = CASE WHEN started_at > ? THEN started_at ELSE ? END`

// Why a connection session ended (end_reason): the device reported it
// closed, its relay closed, the device went offline, or the next session
// of the same device and controller replaced it. Rows ended before the
// column existed have "".
const (
	SessionEndClosed      = "closed"
	SessionEndRelayClosed = "relay_closed"
	SessionEndHostOffline = "host_offline"
	SessionEndSuperseded  = "superseded"
)

// Which events of a connection session the integrations queued
// (reported): none yet, the start, or the start and the end; or a row
// from before the session events, which sends nothing. The column's
// default is SessionReportedBefore, a constant, so adding it rewrites no
// row and no row needs marking: the rows that had ended stay out of the
// feed (and out of its partial index, which holds reported < 2), and a
// row that was open, or that an older server adds during a rolling
// upgrade, sends its end when this server ends it (endReported) and
// nothing when an older server does. A row this server adds starts at
// SessionReportedNone. History pruning keeps every row that is open or
// has an event to send.
const (
	SessionReportedNone   = 0
	SessionReportedStart  = 1
	SessionReportedAll    = 2
	SessionReportedBefore = 3
)

// ConnKindOf names the ConnType a controller sends with PunchHole and
// RequestRelay: remote, file, port_forward (RDP is a port forward to
// 3389), camera or terminal; "" for a value it doesn't know.
func ConnKindOf(connType int32) string {
	switch connType {
	case 0:
		return "remote"
	case 1:
		return "file"
	case 2, 3:
		return "port_forward"
	case 4:
		return "camera"
	case 5:
		return "terminal"
	}
	return ""
}

// ReportedKindOf is the kind for the conn_type of a device's report, which
// numbers them its own way; "" for a value it doesn't know.
func ReportedKindOf(connType int) string {
	switch connType {
	case 0:
		return "remote"
	case 1:
		return "file"
	case 2:
		return "port_forward"
	case 3:
		return "camera"
	case 4:
		return "terminal"
	}
	return ""
}

// EndsSession reports whether an audit report of a connection closes a
// session: action "close" with a session id.
func EndsSession(action, sessionID string) bool {
	return action == "close" && sessionID != "" && sessionID != "0"
}

// PeerConnectionSession is a server-observed remote-control attempt.
// Started from signal (PunchHole / RequestRelay). It ends when its relay
// closes, when the device reports the connection closed (POST
// /api/audit/conn with action "close"), when the device goes offline, or
// when the next session of the same device and controller starts.
type PeerConnectionSession struct {
	ID              int64       `json:"id"`
	HostID          string      `json:"host_id"`
	PeerID          string      `json:"peer_id"`
	PeerName        string      `json:"peer_name,omitempty"`
	PeerIP          string      `json:"peer_ip,omitempty"`
	Username        string      `json:"username,omitempty"`
	Transport       string      `json:"transport"`
	RelayUUID       string      `json:"relay_uuid,omitempty"`
	StartedAt       httpx.Time  `json:"started_at"`
	EndedAt         *httpx.Time `json:"ended_at,omitempty"`
	DurationSeconds *int64      `json:"duration_seconds,omitempty"`
	Source          string      `json:"source"`
	// RelayVia is how the session was relayed: "direct", "central", "lan",
	// "node:<node id>" or "nodes:<a>,<b>"; "" when not recorded.
	RelayVia string `json:"relay_via,omitempty"`
	// Kind is "terminal" or "files" for a session a device without a
	// desktop let in after the server vouched for it (A284), "" otherwise.
	Kind   string `json:"kind,omitempty"`
	Active bool   `json:"active"`
	// ConnKind is what the controller asked for (ConnKindOf), stored
	// with a new row; it is not in the answers of the sessions list.
	ConnKind string `json:"-"`
	// ConnRef is the attempt's reference (NewConnRef), set by
	// StartPeerConnectionSession; it is not in any answer.
	ConnRef string `json:"-"`
}

// FillDerived sets Active and DurationSeconds from StartedAt/EndedAt.
func (s *PeerConnectionSession) FillDerived() {
	if s == nil {
		return
	}
	s.Active = s.EndedAt == nil
	if s.EndedAt != nil && !s.StartedAt.IsZero() {
		sec := int64(s.EndedAt.Sub(s.StartedAt.Time).Seconds())
		if sec < 0 {
			sec = 0
		}
		s.DurationSeconds = &sec
	} else if s.Active && !s.StartedAt.IsZero() {
		sec := int64(time.Since(s.StartedAt.Time).Seconds())
		if sec < 0 {
			sec = 0
		}
		s.DurationSeconds = &sec
	}
}

// ConnectionAccountSQL is the account of the connection a report is about,
// for audit_connections.account: the one its session names, found by the
// reference signal gave the attempt; "" without one. Its arguments are the
// device and the reference (ConnectionReport.Ref). A device's number of a
// connection doesn't do: it counts anew after each start.
const ConnectionAccountSQL = `COALESCE((SELECT username FROM peer_connection_sessions
	WHERE host_id = ? AND conn_ref = ? AND conn_ref <> '' ORDER BY id DESC LIMIT 1), '')`

// Ref is the reference signal gave the attempt, "" when the report names
// none or no valid one.
func (r ConnectionReport) Ref() string { return validConnRef(r.AuditRef) }

// connWhoSlack is how much later than it happened a report can seem to be:
// an app sends the age of a record only once it held it back.
const connWhoSlack = time.Minute

// connectionWhoSQL is the query of ConnectionSessionWho; "" when the report
// names no session. A device counts its connections anew after each start, so
// its number only finds one that was open at the time.
func connectionWhoSQL(postgres bool, hostID, auditRef, connID string, at time.Time) (string, []any) {
	const from = `SELECT username, peer_id FROM peer_connection_sessions WHERE host_id = ? AND `
	if ref := validConnRef(auditRef); ref != "" {
		return from + `conn_ref = ? ORDER BY id DESC LIMIT 1`, []any{hostID, ref}
	}
	if connID = strings.TrimSpace(connID); connID == "" || connID == "0" {
		return "", nil
	}
	return from + `device_conn_id = ? AND started_at <= ? AND (ended_at IS NULL OR ended_at >= ?) ORDER BY id DESC LIMIT 1`,
		[]any{hostID, connID, SessionStamp(postgres, at), SessionStamp(postgres, at.Add(-connWhoSlack))}
}

// ConnectionSessionWho implements Database.
func (s *SQLiteDB) ConnectionSessionWho(hostID, auditRef, connID string, at time.Time) (account, peerID string, err error) {
	query, args := connectionWhoSQL(false, hostID, auditRef, connID, at)
	if query == "" {
		return "", "", nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err = s.db.QueryRow(query, args...).Scan(&account, &peerID); errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return account, peerID, err
}

// ConnectionSessionWho implements Database.
func (pg *PostgresDB) ConnectionSessionWho(hostID, auditRef, connID string, at time.Time) (account, peerID string, err error) {
	query, args := connectionWhoSQL(true, hostID, auditRef, connID, at)
	if query == "" {
		return "", "", nil
	}
	ctx, cancel := pg.opCtx()
	defer cancel()
	if err = pg.pool.QueryRow(ctx, postgresPlaceholders(query), args...).Scan(&account, &peerID); errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return account, peerID, err
}
