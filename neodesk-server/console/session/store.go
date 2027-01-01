package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// table is the panel_sessions table: one row per session, kept after the
// session ended so the account's history stays visible.
type table struct {
	db     *store.DB
	policy Policy
	now    func() time.Time
}

// EnsureSchema creates the panel_sessions table and adds the columns and
// indexes an older one lacks, as New does (package console/schema runs it
// for the whole console).
func EnsureSchema(ctx context.Context, db *store.DB) error {
	return (&table{db: db, now: time.Now}).ensureSchema(ctx)
}

// ensureSchema creates the table and adds the columns and indexes an older
// table lacks.
func (t *table) ensureSchema(ctx context.Context) error {
	create := t.db.Pick(
		`CREATE TABLE IF NOT EXISTS panel_sessions (
			sid TEXT PRIMARY KEY,
			session_json TEXT NOT NULL,
			expires_at INTEGER NOT NULL,
			updated_at TEXT NOT NULL DEFAULT (datetime('now'))
		)`,
		`CREATE TABLE IF NOT EXISTS panel_sessions (
			sid TEXT PRIMARY KEY,
			session_json TEXT NOT NULL,
			expires_at TIMESTAMPTZ NOT NULL,
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`)
	if _, err := t.db.Exec(ctx, create); err != nil {
		return fmt.Errorf("create panel_sessions: %w", err)
	}
	if _, err := t.db.Exec(ctx, `CREATE INDEX IF NOT EXISTS idx_panel_sessions_expires ON panel_sessions (expires_at)`); err != nil {
		return fmt.Errorf("index panel_sessions: %w", err)
	}

	columns := []struct{ name, sqlite, postgres string }{
		{"user_id", "INTEGER", "INTEGER"},
		{"username", "TEXT", "TEXT"},
		{"ip_address", "TEXT", "TEXT"},
		{"user_agent", "TEXT", "TEXT"},
		{"client_fingerprint", "TEXT", "TEXT"},
		{"created_at", "INTEGER", "BIGINT"},
		{"last_activity_at", "INTEGER", "BIGINT"},
		{"ended_at", "INTEGER", "BIGINT"},
		{"end_reason", "TEXT", "TEXT"},
		{"is_active", "INTEGER NOT NULL DEFAULT 1", "BOOLEAN NOT NULL DEFAULT TRUE"},
		// The account that opened the session to view the console as its
		// user ("Sign in as"); NULL for the account's own sessions
		{"impersonated_by", "INTEGER", "INTEGER"},
		// Set for a session signed in with "Remember me" (Policy.For)
		{"remembered", "INTEGER NOT NULL DEFAULT 0", "BOOLEAN NOT NULL DEFAULT FALSE"},
	}
	existing := map[string]bool{}
	if !t.db.IsPostgres() {
		names, err := t.sqliteColumns(ctx)
		if err != nil {
			return err
		}
		existing = names
	}
	for _, col := range columns {
		if existing[col.name] {
			continue
		}
		stmt := t.db.Pick(
			"ALTER TABLE panel_sessions ADD COLUMN "+col.name+" "+col.sqlite,
			"ALTER TABLE panel_sessions ADD COLUMN IF NOT EXISTS "+col.name+" "+col.postgres)
		if _, err := t.db.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("add panel_sessions.%s: %w", col.name, err)
		}
	}
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS idx_panel_sessions_user_active ON panel_sessions (user_id, is_active)`,
		`CREATE INDEX IF NOT EXISTS idx_panel_sessions_active ON panel_sessions (is_active, expires_at)`,
	} {
		if _, err := t.db.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("index panel_sessions: %w", err)
		}
	}
	return nil
}

func (t *table) sqliteColumns(ctx context.Context) (map[string]bool, error) {
	rows, err := t.db.Query(ctx, `SELECT name FROM pragma_table_info('panel_sessions')`)
	if err != nil {
		return nil, fmt.Errorf("read panel_sessions columns: %w", err)
	}
	defer rows.Close()
	names := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("read panel_sessions columns: %w", err)
		}
		names[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read panel_sessions columns: %w", err)
	}
	return names, nil
}

// SQL that differs between the two databases.
func (t *table) sqlNow() string   { return t.db.Pick("datetime('now')", "NOW()") }
func (t *table) sqlTrue() string  { return t.db.Pick("1", "TRUE") }
func (t *table) sqlFalse() string { return t.db.Pick("0", "FALSE") }

func (t *table) sqlBool(b bool) string {
	if b {
		return t.sqlTrue()
	}
	return t.sqlFalse()
}

// sqlTime is the placeholder for an expires_at value given in milliseconds.
func (t *table) sqlTime() string { return t.db.Pick("?", "to_timestamp(? / 1000.0)") }

// sqlRemembered selects remembered as 1 or 0.
func (t *table) sqlRemembered() string {
	return t.db.Pick("CASE WHEN remembered = 1 THEN 1 ELSE 0 END", "CASE WHEN remembered THEN 1 ELSE 0 END")
}

// sqlIsRemembered is the condition of a row signed in with "Remember me".
func (t *table) sqlIsRemembered() string {
	return t.db.Pick("remembered = 1", "remembered")
}

// sqlActive selects is_active as 1 or 0.
func (t *table) sqlActive() string {
	return t.db.Pick("CASE WHEN is_active = 1 THEN 1 ELSE 0 END", "CASE WHEN is_active THEN 1 ELSE 0 END")
}

func (t *table) nowMs() int64 { return t.now().UnixMilli() }

// storedRow is what get needs of a row.
type storedRow struct {
	json           string
	expiresAt      int64
	createdAt      int64
	lastActivityAt int64
	endReason      string
	active         bool
	remembered     bool
}

// expired says whether a row no longer carries a session, and why. The
// order matters: an ended row keeps its reason, the absolute lifetime comes
// before the idle time, and the cookie's expiry is asked last.
func (t *table) expired(row storedRow, now int64) (bool, string) {
	if !row.active {
		if row.endReason != "" {
			return true, row.endReason
		}
		return true, ReasonRevoked
	}
	policy := t.policy.For(row.remembered)
	created := row.createdAt
	last := row.lastActivityAt
	if last == 0 {
		last = created
	}
	if last == 0 {
		last = now
	}
	if created != 0 && now-created > policy.MaxAgeMs {
		return true, ReasonMaxAge
	}
	if last != 0 && now-last > policy.IdleTimeoutMs {
		return true, ReasonIdle
	}
	if row.expiresAt <= now {
		return true, ReasonIdle
	}
	return false, ""
}

// get returns the stored JSON of a live session. found is false when there
// is no row, or when the row has ended or is past a limit. A row found past
// a limit is marked as ended on the way: then ended is the reason, and
// text what the row held. gone is the end reason of a row that had ended
// before.
// lastActivity is the row's last_activity_at in milliseconds, 0 when the
// row has none: the time the limits count the session's idle time from.
func (t *table) get(ctx context.Context, sid string) (text string, found bool, ended, gone string, lastActivity int64, err error) {
	var row storedRow
	var expires, created, last any
	var reason sql.NullString
	var active, remembered int64
	err = t.db.QueryRow(ctx,
		`SELECT session_json, expires_at, created_at, last_activity_at, end_reason, `+t.sqlActive()+`, `+t.sqlRemembered()+`
		 FROM panel_sessions WHERE sid = ?`, sid,
	).Scan(&row.json, &expires, &created, &last, &reason, &active, &remembered)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, "", "", 0, nil
	}
	if err != nil {
		return "", false, "", "", 0, fmt.Errorf("load session: %w", err)
	}
	row.expiresAt = columnMillis(expires)
	row.createdAt = columnMillis(created)
	row.lastActivityAt = columnMillis(last)
	row.endReason = reason.String
	row.active = active == 1
	row.remembered = remembered == 1

	if past, why := t.expired(row, t.nowMs()); past {
		if !row.active {
			return "", false, "", why, 0, nil
		}
		if err := t.markEnded(ctx, sid, why); err != nil {
			return "", false, "", "", 0, err
		}
		return row.json, false, why, "", 0, nil
	}
	return row.json, true, "", "", row.lastActivityAt, nil
}

// columnMillis reads a time column: milliseconds as a number, or a
// timestamp.
func columnMillis(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return toInt64(x)
	case time.Time:
		return x.UnixMilli()
	case []byte:
		n, _ := strconv.ParseFloat(strings.TrimSpace(string(x)), 64)
		return toInt64(n)
	case string:
		n, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return toInt64(n)
	}
	return 0
}

// markEnded ends an active row. A reason the row already has stays.
func (t *table) markEnded(ctx context.Context, sid, reason string) error {
	_, err := t.db.Exec(ctx,
		`UPDATE panel_sessions
		 SET is_active = `+t.sqlFalse()+`, ended_at = ?, end_reason = COALESCE(end_reason, ?), updated_at = `+t.sqlNow()+`
		 WHERE sid = ? AND is_active = `+t.sqlTrue(),
		t.nowMs(), reason, sid)
	if err != nil {
		return fmt.Errorf("end session: %w", err)
	}
	return nil
}

// record is a session as the table stores it.
type record struct {
	json           string
	expiresAt      int64
	createdAt      int64
	lastActivityAt int64
	userID         any
	username       string
	ip             string
	userAgent      string
	fingerprint    string
	// impersonatedBy is the admin of an impersonation session, nil for
	// any other session.
	impersonatedBy any
}

// set writes a session: a new row, or new values for an existing one. On
// an existing row the account, the address, the user agent and the
// fingerprint are only replaced by values that are not empty, created_at
// and impersonated_by stay once set, and an ended row stays ended.
func (t *table) set(ctx context.Context, sid string, rec record) error {
	_, err := t.db.Exec(ctx,
		`INSERT INTO panel_sessions (
			sid, session_json, expires_at, updated_at,
			user_id, username, ip_address, user_agent, client_fingerprint,
			created_at, last_activity_at, ended_at, end_reason, is_active, impersonated_by
		) VALUES (?, ?, `+t.sqlTime()+`, `+t.sqlNow()+`, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, `+t.sqlTrue()+`, ?)
		ON CONFLICT(sid) DO UPDATE SET
			session_json = excluded.session_json,
			expires_at = excluded.expires_at,
			updated_at = `+t.sqlNow()+`,
			user_id = COALESCE(excluded.user_id, panel_sessions.user_id),
			username = COALESCE(excluded.username, panel_sessions.username),
			ip_address = COALESCE(NULLIF(excluded.ip_address, ''), panel_sessions.ip_address),
			user_agent = COALESCE(NULLIF(excluded.user_agent, ''), panel_sessions.user_agent),
			client_fingerprint = COALESCE(NULLIF(excluded.client_fingerprint, ''), panel_sessions.client_fingerprint),
			created_at = COALESCE(panel_sessions.created_at, excluded.created_at),
			last_activity_at = excluded.last_activity_at,
			impersonated_by = COALESCE(panel_sessions.impersonated_by, excluded.impersonated_by),
			is_active = CASE
				WHEN panel_sessions.is_active = `+t.sqlFalse()+` THEN `+t.sqlFalse()+`
				ELSE `+t.sqlTrue()+`
			END`,
		sid, rec.json, rec.expiresAt, rec.userID, nullIfEmpty(rec.username),
		nullIfEmpty(rec.ip), nullIfEmpty(rec.userAgent), nullIfEmpty(rec.fingerprint),
		rec.createdAt, rec.lastActivityAt, rec.impersonatedBy)
	if err != nil {
		return fmt.Errorf("save session: %w", err)
	}
	return nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// touch moves the expiry and the last activity of an active row.
func (t *table) touch(ctx context.Context, sid string, expiresAt, lastActivityAt int64) error {
	_, err := t.db.Exec(ctx,
		`UPDATE panel_sessions
		 SET expires_at = `+t.sqlTime()+`, last_activity_at = ?, updated_at = `+t.sqlNow()+`
		 WHERE sid = ? AND is_active = `+t.sqlTrue(),
		expiresAt, lastActivityAt, sid)
	if err != nil {
		return fmt.Errorf("touch session: %w", err)
	}
	return nil
}

// destroy ends a row with the reason "destroyed" unless it has one, and
// empties its stored session. The row stays.
func (t *table) destroy(ctx context.Context, sid string) error {
	if err := t.markEnded(ctx, sid, ReasonDestroyed); err != nil {
		return err
	}
	_, err := t.db.Exec(ctx,
		`UPDATE panel_sessions
		 SET session_json = '{}', end_reason = COALESCE(end_reason, ?), updated_at = `+t.sqlNow()+`
		 WHERE sid = ?`,
		ReasonDestroyed, sid)
	if err != nil {
		return fmt.Errorf("destroy session: %w", err)
	}
	return nil
}

// end ends a row with a reason and empties its stored session.
func (t *table) end(ctx context.Context, sid, reason string) error {
	if err := t.markEnded(ctx, sid, reason); err != nil {
		return err
	}
	_, err := t.db.Exec(ctx,
		`UPDATE panel_sessions SET session_json = '{}', updated_at = `+t.sqlNow()+` WHERE sid = ?`, sid)
	if err != nil {
		return fmt.Errorf("end session: %w", err)
	}
	return nil
}

// endSessions ends live rows of an account with a reason and empties
// their stored sessions, in one statement: the rows sids names, or with
// sids nil every one but keep. It returns the rows it ended.
func (t *table) endSessions(ctx context.Context, userID int64, sids []string, keep, reason string) ([]Device, error) {
	where, args := "", []any{t.nowMs(), reason, userID}
	if sids == nil {
		where, args = " AND sid <> ?", append(args, keep)
	} else {
		if len(sids) == 0 {
			return nil, nil
		}
		where = " AND sid IN (?" + strings.Repeat(", ?", len(sids)-1) + ")"
		for _, sid := range sids {
			args = append(args, sid)
		}
	}
	// On the writer: the readers of SQLite can't run an UPDATE
	ended := []Device{}
	err := t.db.InTx(ctx, func(tx *store.Tx) error {
		ended = ended[:0]
		rows, err := tx.Query(ctx,
			`UPDATE panel_sessions
			 SET is_active = `+t.sqlFalse()+`, ended_at = ?, end_reason = ?, session_json = '{}', updated_at = `+t.sqlNow()+`
			 WHERE user_id = ? AND is_active = `+t.sqlTrue()+where+`
			 RETURNING sid, ip_address, user_agent, created_at, last_activity_at`,
			args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sid string
			var ip, ua sql.NullString
			var created, last any
			if err := rows.Scan(&sid, &ip, &ua, &created, &last); err != nil {
				return err
			}
			ended = append(ended, newDevice(sid, ip.String, ua.String, columnMillis(created), columnMillis(last), 0))
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("end the sessions of account %d: %w", userID, err)
	}
	return ended, nil
}

// activate makes sid the account's session after sign-in and applies the
// per-account limit, in one transaction. With a limit of N, this session
// and the N-1 other sessions of the account that were active most recently
// stay; the rest end with the reason "replaced" for a limit of one and
// "limit" for more. A limit of 0 ends none. Sessions an admin opened to
// view the console as the account (impersonated_by) don't count and stay.
func (t *table) activate(ctx context.Context, sid string, userID int64, username string, meta Meta, at int64, limit int, remembered bool) ([]Device, error) {
	now := t.nowMs()
	policy := t.policy.For(remembered)
	expiresAt := min(at+policy.MaxAgeMs, now+policy.IdleTimeoutMs)
	reason := ReasonLimit
	if limit == 1 {
		reason = ReasonReplaced
	}
	var replaced []Device
	err := t.db.InTx(ctx, func(tx *store.Tx) error {
		replaced = nil
		rows, err := tx.Query(ctx,
			`SELECT sid, ip_address, user_agent, created_at, last_activity_at
			 FROM panel_sessions
			 WHERE user_id = ? AND is_active = `+t.sqlTrue()+` AND sid <> ? AND impersonated_by IS NULL
			 ORDER BY COALESCE(last_activity_at, created_at, 0) DESC, sid`+t.db.Pick("", " FOR UPDATE"),
			userID, sid)
		if err != nil {
			return err
		}
		var others []Device
		for rows.Next() {
			var other string
			var ip, ua sql.NullString
			var created, last any
			if err := rows.Scan(&other, &ip, &ua, &created, &last); err != nil {
				_ = rows.Close()
				return err
			}
			others = append(others, newDevice(other, ip.String, ua.String, columnMillis(created), columnMillis(last), 0))
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if limit > 0 && len(others) > limit-1 {
			replaced = others[limit-1:]
		}
		for _, old := range replaced {
			if _, err := tx.Exec(ctx,
				`UPDATE panel_sessions
				 SET is_active = `+t.sqlFalse()+`, ended_at = ?, end_reason = ?, updated_at = `+t.sqlNow()+`
				 WHERE sid = ?`,
				now, reason, old.sid); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx,
			`UPDATE panel_sessions
			 SET user_id = ?, username = ?, ip_address = ?, user_agent = ?, client_fingerprint = ?,
			     created_at = ?, last_activity_at = ?, expires_at = `+t.sqlTime()+`,
			     ended_at = NULL, end_reason = NULL, is_active = `+t.sqlTrue()+`, remembered = `+t.sqlBool(remembered)+`, updated_at = `+t.sqlNow()+`
			 WHERE sid = ?`,
			userID, nullIfEmpty(username), nullIfEmpty(cleanIP(meta.IP)), nullIfEmpty(cleanUserAgent(meta.UserAgent)),
			nullIfEmpty(cleanFingerprint(meta.Fingerprint)), at, at, expiresAt, sid)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("activate session: %w", err)
	}
	return replaced, nil
}

// endedRowsKeptFor is how long the row of an account's ended session
// stays in the history, the retention of the audit log.
const endedRowsKeptFor = 90 * 24 * time.Hour

// cleanup ends active rows that are past their expiry, the absolute
// lifetime or the idle time, with the reason max_age for a row past the
// absolute lifetime and idle for the others. It deletes rows that never
// belonged to an account one day after they expired, and rows of accounts
// 90 days after they ended.
func (t *table) cleanup(ctx context.Context) error {
	now := t.nowMs()
	expired := t.db.Pick(`expires_at <= ?`, `expires_at <= NOW()`)
	// A session signed in with "Remember me" has the lifetimes of
	// Policy.For
	long := t.policy.For(true)
	maxAge := `(CASE WHEN ` + t.sqlIsRemembered() + ` THEN CAST(? AS BIGINT) ELSE CAST(? AS BIGINT) END)`
	idle := maxAge
	stale := `is_active = ` + t.sqlTrue() + ` AND (
		     ` + expired + `
		     OR (created_at IS NOT NULL AND ? - created_at > ` + maxAge + `)
		     OR (last_activity_at IS NOT NULL AND ? - last_activity_at > ` + idle + `)
		 )`
	var staleArgs []any
	if !t.db.IsPostgres() {
		staleArgs = append(staleArgs, now)
	}
	staleArgs = append(staleArgs, now, long.MaxAgeMs, t.policy.MaxAgeMs, now, long.IdleTimeoutMs, t.policy.IdleTimeoutMs)
	// Each statement looks on a read connection first: most runs find
	// nothing to change, and a write takes the console's one write
	// connection on SQLite while it scans the table.
	if found, err := t.db.WorthWriting(ctx, `SELECT 1 FROM panel_sessions WHERE `+stale+` LIMIT 1`, staleArgs...); err != nil {
		return fmt.Errorf("end stale sessions: %w", err)
	} else if found {
		args := append([]any{now, now, long.MaxAgeMs, t.policy.MaxAgeMs, ReasonMaxAge, ReasonIdle}, staleArgs...)
		if _, err := t.db.Exec(ctx,
			`UPDATE panel_sessions
			 SET is_active = `+t.sqlFalse()+`, ended_at = COALESCE(ended_at, ?),
			     end_reason = COALESCE(end_reason, CASE WHEN created_at IS NOT NULL AND ? - created_at > `+maxAge+` THEN ? ELSE ? END),
			     updated_at = `+t.sqlNow()+`
			 WHERE `+stale, args...); err != nil {
			return fmt.Errorf("end stale sessions: %w", err)
		}
	}
	anonymous, anonymousArgs := `user_id IS NULL AND expires_at <= ?`, []any{now - 24*60*60*1000}
	if t.db.IsPostgres() {
		anonymous, anonymousArgs = `user_id IS NULL AND expires_at <= NOW() - INTERVAL '1 day'`, nil
	}
	if err := t.deleteSome(ctx, anonymous, anonymousArgs...); err != nil {
		return fmt.Errorf("delete old anonymous sessions: %w", err)
	}
	if err := t.deleteSome(ctx, `user_id IS NOT NULL AND is_active = `+t.sqlFalse()+` AND ended_at <= ?`,
		now-endedRowsKeptFor.Milliseconds()); err != nil {
		return fmt.Errorf("delete old ended sessions: %w", err)
	}
	return nil
}

// deleteSome deletes the rows of panel_sessions that match where, when a
// read connection finds one.
func (t *table) deleteSome(ctx context.Context, where string, args ...any) error {
	found, err := t.db.WorthWriting(ctx, `SELECT 1 FROM panel_sessions WHERE `+where+` LIMIT 1`, args...)
	if err != nil || !found {
		return err
	}
	_, err = t.db.Exec(ctx, `DELETE FROM panel_sessions WHERE `+where, args...)
	return err
}

// list returns an account's sessions, the most recently active first.
func (t *table) list(ctx context.Context, userID int64, includeEnded bool, limit int) ([]Info, error) {
	if limit <= 0 {
		limit = 50
	}
	limit = min(200, limit)
	// Sessions an admin opened as the account are not the account's own
	where := "user_id = ? AND impersonated_by IS NULL"
	if !includeEnded {
		where += " AND is_active = " + t.sqlTrue()
	}
	rows, err := t.db.Query(ctx,
		`SELECT sid, username, ip_address, user_agent, client_fingerprint,
		        created_at, last_activity_at, ended_at, end_reason, `+t.sqlActive()+`, expires_at
		 FROM panel_sessions
		 WHERE `+where+`
		 ORDER BY COALESCE(last_activity_at, created_at) DESC`+t.db.Pick("", " NULLS LAST")+`
		 LIMIT ?`,
		userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()
	list := []Info{}
	for rows.Next() {
		var info Info
		var username, ip, ua, fp, reason sql.NullString
		var active int64
		var created, last, ended, expires any
		if err := rows.Scan(&info.ID, &username, &ip, &ua, &fp, &created, &last, &ended, &reason, &active, &expires); err != nil {
			return nil, fmt.Errorf("list sessions: %w", err)
		}
		info.Username, info.IPAddress, info.UserAgent = username.String, ip.String, ua.String
		info.ClientFingerprint, info.EndReason = fp.String, reason.String
		info.CreatedAt, info.LastActivityAt, info.EndedAt = columnMillis(created), columnMillis(last), columnMillis(ended)
		info.Active = active == 1
		info.ExpiresAt = columnMillis(expires)
		list = append(list, info)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	return list, nil
}
