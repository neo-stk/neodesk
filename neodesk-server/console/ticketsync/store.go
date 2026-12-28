package ticketsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Tables for ticket sync. All timestamps are milliseconds since 1970 UTC.
var tables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS ticketsync_connections (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			name TEXT NOT NULL,
			url TEXT NOT NULL,
			scope_type TEXT NOT NULL DEFAULT '',
			scope_id TEXT NOT NULL DEFAULT '',
			settings TEXT NOT NULL DEFAULT '{}',
			mapping TEXT NOT NULL DEFAULT '{}',
			secrets_sealed TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			disabled_reason TEXT NOT NULL DEFAULT '',
			failures INTEGER NOT NULL DEFAULT 0,
			failing_since_ms INTEGER NOT NULL DEFAULT 0,
			last_sync_ms INTEGER NOT NULL DEFAULT 0,
			last_ok_ms INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			last_poll_ms INTEGER NOT NULL DEFAULT 0,
			created_by TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS ticketsync_connections (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			name TEXT NOT NULL,
			url TEXT NOT NULL,
			scope_type TEXT NOT NULL DEFAULT '',
			scope_id TEXT NOT NULL DEFAULT '',
			settings TEXT NOT NULL DEFAULT '{}',
			mapping TEXT NOT NULL DEFAULT '{}',
			secrets_sealed TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			disabled_reason TEXT NOT NULL DEFAULT '',
			failures INTEGER NOT NULL DEFAULT 0,
			failing_since_ms BIGINT NOT NULL DEFAULT 0,
			last_sync_ms BIGINT NOT NULL DEFAULT 0,
			last_ok_ms BIGINT NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			last_poll_ms BIGINT NOT NULL DEFAULT 0,
			created_by TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL
		)`},
	{`CREATE TABLE IF NOT EXISTS ticketsync_links (
			id TEXT PRIMARY KEY,
			connection_id TEXT NOT NULL,
			ticket_id INTEGER NOT NULL,
			remote_id TEXT NOT NULL,
			remote_number TEXT NOT NULL DEFAULT '',
			remote_url TEXT NOT NULL DEFAULT '',
			last_remote_state TEXT NOT NULL DEFAULT '',
			last_remote_priority TEXT NOT NULL DEFAULT '',
			last_remote_owner TEXT NOT NULL DEFAULT '',
			last_remote_title TEXT NOT NULL DEFAULT '',
			remote_updated_at TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS ticketsync_links (
			id TEXT PRIMARY KEY,
			connection_id TEXT NOT NULL,
			ticket_id BIGINT NOT NULL,
			remote_id TEXT NOT NULL,
			remote_number TEXT NOT NULL DEFAULT '',
			remote_url TEXT NOT NULL DEFAULT '',
			last_remote_state TEXT NOT NULL DEFAULT '',
			last_remote_priority TEXT NOT NULL DEFAULT '',
			last_remote_owner TEXT NOT NULL DEFAULT '',
			last_remote_title TEXT NOT NULL DEFAULT '',
			remote_updated_at TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL
		)`},
	{`CREATE UNIQUE INDEX IF NOT EXISTS idx_ticketsync_links_ticket ON ticketsync_links(connection_id, ticket_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_ticketsync_links_ticket ON ticketsync_links(connection_id, ticket_id)`},
	{`CREATE UNIQUE INDEX IF NOT EXISTS idx_ticketsync_links_remote ON ticketsync_links(connection_id, remote_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_ticketsync_links_remote ON ticketsync_links(connection_id, remote_id)`},
	{`CREATE INDEX IF NOT EXISTS idx_ticketsync_links_local ON ticketsync_links(ticket_id)`,
		`CREATE INDEX IF NOT EXISTS idx_ticketsync_links_local ON ticketsync_links(ticket_id)`},
	{`CREATE TABLE IF NOT EXISTS ticketsync_comments (
			connection_id TEXT NOT NULL,
			ticket_id INTEGER NOT NULL,
			comment_id INTEGER NOT NULL,
			remote_comment_id TEXT NOT NULL,
			direction TEXT NOT NULL,
			created_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS ticketsync_comments (
			connection_id TEXT NOT NULL,
			ticket_id BIGINT NOT NULL,
			comment_id BIGINT NOT NULL,
			remote_comment_id TEXT NOT NULL,
			direction TEXT NOT NULL,
			created_ms BIGINT NOT NULL
		)`},
	{`CREATE UNIQUE INDEX IF NOT EXISTS idx_ticketsync_comments_remote ON ticketsync_comments(connection_id, remote_comment_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_ticketsync_comments_remote ON ticketsync_comments(connection_id, remote_comment_id)`},
	{`CREATE INDEX IF NOT EXISTS idx_ticketsync_comments_local ON ticketsync_comments(connection_id, ticket_id, comment_id)`,
		`CREATE INDEX IF NOT EXISTS idx_ticketsync_comments_local ON ticketsync_comments(connection_id, ticket_id, comment_id)`},
	{`CREATE TABLE IF NOT EXISTS ticketsync_attachments (
			connection_id TEXT NOT NULL,
			ticket_id INTEGER NOT NULL,
			attachment_id INTEGER NOT NULL,
			remote_attachment_id TEXT NOT NULL,
			direction TEXT NOT NULL,
			created_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS ticketsync_attachments (
			connection_id TEXT NOT NULL,
			ticket_id BIGINT NOT NULL,
			attachment_id BIGINT NOT NULL,
			remote_attachment_id TEXT NOT NULL,
			direction TEXT NOT NULL,
			created_ms BIGINT NOT NULL
		)`},
	{`CREATE UNIQUE INDEX IF NOT EXISTS idx_ticketsync_attachments_remote ON ticketsync_attachments(connection_id, remote_attachment_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_ticketsync_attachments_remote ON ticketsync_attachments(connection_id, remote_attachment_id)`},
	{`CREATE UNIQUE INDEX IF NOT EXISTS idx_ticketsync_attachments_local ON ticketsync_attachments(connection_id, attachment_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_ticketsync_attachments_local ON ticketsync_attachments(connection_id, attachment_id)`},
	{`CREATE TABLE IF NOT EXISTS ticketsync_log (
			id TEXT PRIMARY KEY,
			connection_id TEXT NOT NULL,
			direction TEXT NOT NULL,
			source TEXT NOT NULL,
			action TEXT NOT NULL,
			ticket_id INTEGER NOT NULL DEFAULT 0,
			remote_id TEXT NOT NULL DEFAULT '',
			outcome TEXT NOT NULL,
			detail TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS ticketsync_log (
			id TEXT PRIMARY KEY,
			connection_id TEXT NOT NULL,
			direction TEXT NOT NULL,
			source TEXT NOT NULL,
			action TEXT NOT NULL,
			ticket_id BIGINT NOT NULL DEFAULT 0,
			remote_id TEXT NOT NULL DEFAULT '',
			outcome TEXT NOT NULL,
			detail TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL
		)`},
	// What is under way or has to be done again (pending.go)
	{`CREATE TABLE IF NOT EXISTS ticketsync_pending (
			connection_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			ref TEXT NOT NULL,
			ticket_id INTEGER NOT NULL DEFAULT 0,
			hash TEXT NOT NULL DEFAULT '',
			tries INTEGER NOT NULL DEFAULT 0,
			created_ms INTEGER NOT NULL,
			PRIMARY KEY (connection_id, kind, ref)
		)`,
		`CREATE TABLE IF NOT EXISTS ticketsync_pending (
			connection_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			ref TEXT NOT NULL,
			ticket_id BIGINT NOT NULL DEFAULT 0,
			hash TEXT NOT NULL DEFAULT '',
			tries INTEGER NOT NULL DEFAULT 0,
			created_ms BIGINT NOT NULL,
			PRIMARY KEY (connection_id, kind, ref)
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_ticketsync_log_conn ON ticketsync_log(connection_id, created_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_ticketsync_log_conn ON ticketsync_log(connection_id, created_ms)`},
}

// Ensure creates the ticket sync tables when missing. Safe to call repeatedly.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, t := range tables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("ticket sync: %w", err)
		}
	}
	for _, c := range [][3]string{
		{"ticketsync_connections", "poll_cursor", "TEXT NOT NULL DEFAULT ''"},
		{"ticketsync_links", "remote_gone", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumn(ctx, db, c[0], c[1], c[2]); err != nil {
			return fmt.Errorf("ticket sync: %w", err)
		}
	}
	return nil
}

// addColumn adds a column to a table that a development version made.
func addColumn(ctx context.Context, db *store.DB, table, column, def string) error {
	if db.IsPostgres() {
		_, err := db.Exec(ctx, `ALTER TABLE `+table+` ADD COLUMN IF NOT EXISTS `+column+` `+def)
		return err
	}
	var n int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM pragma_table_info('`+table+`') WHERE name = ?`, column).Scan(&n); err != nil || n > 0 {
		return err
	}
	_, err := db.Exec(ctx, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+def)
	return err
}

// ErrNotFound reports a connection or link that does not exist.
var ErrNotFound = errors.New("ticketsync: not found")

// Connection is a row of ticketsync_connections.
type Connection struct {
	ID             string
	Kind           string
	Name           string
	URL            string
	ScopeType      string
	ScopeID        string
	Settings       map[string]any
	Mapping        Mapping
	SecretsSealed  string
	Enabled        bool
	DisabledReason string
	Failures       int
	FailingSinceMS int64
	LastSyncMS     int64
	LastOKMS       int64
	LastError      string
	LastPollMS     int64
	// PollCursor is how far the polls have come (PollPage.Cursor)
	PollCursor string
	CreatedBy  string
	CreatedMS  int64
	UpdatedMS  int64
}

// Link is a row of ticketsync_links. A ticket deleted in NeoDesk leaves its
// link behind with the negative of its ID, so that its external ticket isn't
// imported as a new one.
type Link struct {
	ID                 string
	ConnectionID       string
	TicketID           int64
	RemoteID           string
	RemoteNumber       string
	RemoteURL          string
	LastRemoteState    string
	LastRemotePriority string
	LastRemoteOwner    string
	LastRemoteTitle    string
	// RemoteUpdatedAt is the external ticket's time of change the stored
	// state is of. With unread in front, a poll reads the ticket again at
	// that time too, because not all of its comments were read.
	RemoteUpdatedAt string
	CreatedMS       int64
	UpdatedMS       int64
	// RemoteGone is a ticket deleted in the external system
	RemoteGone bool
}

// unread marks a RemoteUpdatedAt whose comments weren't all read.
const unread = "~"

// newerThan reports whether the stored state is newer than one of the
// time at. A time that can't be read is taken for new, and a stored one
// that lies ahead of now says nothing.
func (l *Link) newerThan(at string, now time.Time) bool {
	known, err := time.Parse(time.RFC3339Nano, strings.TrimPrefix(l.RemoteUpdatedAt, unread))
	if err != nil || known.After(now.Add(10*time.Minute)) {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	return err == nil && known.After(t)
}

// Deleted reports whether the link's ticket was deleted in NeoDesk.
func (l *Link) Deleted() bool { return l.TicketID < 0 }

// LogEntry is a row of ticketsync_log.
type LogEntry struct {
	ID           string `json:"id"`
	ConnectionID string `json:"connection_id"`
	Direction    string `json:"direction"`
	Source       string `json:"source"`
	Action       string `json:"action"`
	TicketID     int64  `json:"ticket_id"`
	RemoteID     string `json:"remote_id"`
	Outcome      string `json:"outcome"`
	Detail       string `json:"detail"`
	At           string `json:"at"`
	ms           int64
}

// Directions, sources and outcomes in ticketsync_log.
const (
	DirIn  = "in"
	DirOut = "out"
	// dirLeft is an article the ledger knows and NeoDesk didn't take
	dirLeft = "left"

	SourceEvent   = "event"
	SourceWebhook = "webhook"
	SourcePoll    = "poll"
	SourceManual  = "manual"

	OutcomeOK      = "ok"
	OutcomeSkipped = "skipped"
	OutcomeFailed  = "failed"
)

const connectionColumns = `id, kind, name, url, scope_type, scope_id, settings, mapping, secrets_sealed,
	enabled, disabled_reason, failures, failing_since_ms, last_sync_ms, last_ok_ms, last_error,
	last_poll_ms, created_by, created_ms, updated_ms, poll_cursor`

type scanner interface{ Scan(dest ...any) error }

func scanConnection(row scanner) (*Connection, error) {
	var c Connection
	var settings, mapping string
	var enabled int64
	err := row.Scan(&c.ID, &c.Kind, &c.Name, &c.URL, &c.ScopeType, &c.ScopeID, &settings, &mapping, &c.SecretsSealed,
		&enabled, &c.DisabledReason, &c.Failures, &c.FailingSinceMS, &c.LastSyncMS, &c.LastOKMS, &c.LastError,
		&c.LastPollMS, &c.CreatedBy, &c.CreatedMS, &c.UpdatedMS, &c.PollCursor)
	if err != nil {
		return nil, err
	}
	c.Enabled = enabled != 0
	if err := json.Unmarshal([]byte(settings), &c.Settings); err != nil || c.Settings == nil {
		c.Settings = map[string]any{}
	}
	if err := json.Unmarshal([]byte(mapping), &c.Mapping); err != nil {
		c.Mapping = Mapping{}
	}
	normalizeMappingMaps(&c.Mapping)
	if !containsString(InternalModes, c.Mapping.InternalNotes) {
		c.Mapping.InternalNotes = InternalKeep
	}
	return &c, nil
}

func normalizeMappingMaps(m *Mapping) {
	if m.StatusToRemote == nil {
		m.StatusToRemote = map[string]string{}
	}
	if m.StatusFromRemote == nil {
		m.StatusFromRemote = map[string]string{}
	}
	if m.PriorityToRemote == nil {
		m.PriorityToRemote = map[string]string{}
	}
	if m.PriorityFromRemote == nil {
		m.PriorityFromRemote = map[string]string{}
	}
	if m.AssigneeMap == nil {
		m.AssigneeMap = map[string]string{}
	}
	if m.InternalNotes == "" {
		m.InternalNotes = InternalKeep
	}
}

func loadConnection(ctx context.Context, q store.Querier, id string) (*Connection, error) {
	c, err := scanConnection(q.QueryRow(ctx, `SELECT `+connectionColumns+` FROM ticketsync_connections WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

func listConnections(ctx context.Context, q store.Querier) ([]*Connection, error) {
	rows, err := q.Query(ctx, `SELECT `+connectionColumns+` FROM ticketsync_connections ORDER BY created_ms, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Connection{}
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func insertConnection(ctx context.Context, q store.Querier, c *Connection) error {
	settings, _ := json.Marshal(c.Settings)
	mapping, _ := json.Marshal(c.Mapping)
	_, err := q.Exec(ctx, `INSERT INTO ticketsync_connections (`+connectionColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Kind, c.Name, c.URL, c.ScopeType, c.ScopeID, string(settings), string(mapping), c.SecretsSealed,
		boolInt(c.Enabled), c.DisabledReason, c.Failures, c.FailingSinceMS, c.LastSyncMS, c.LastOKMS, c.LastError,
		c.LastPollMS, c.CreatedBy, c.CreatedMS, c.UpdatedMS, c.PollCursor)
	return err
}

func updateConnection(ctx context.Context, q store.Querier, c *Connection) error {
	settings, _ := json.Marshal(c.Settings)
	mapping, _ := json.Marshal(c.Mapping)
	res, err := q.Exec(ctx, `UPDATE ticketsync_connections SET name = ?, url = ?, scope_type = ?, scope_id = ?,
		settings = ?, mapping = ?, secrets_sealed = ?, enabled = ?, disabled_reason = ?, failures = ?,
		failing_since_ms = ?, updated_ms = ? WHERE id = ?`,
		c.Name, c.URL, c.ScopeType, c.ScopeID, string(settings), string(mapping), c.SecretsSealed,
		boolInt(c.Enabled), c.DisabledReason, c.Failures, c.FailingSinceMS, c.UpdatedMS, c.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

const linkColumns = `id, connection_id, ticket_id, remote_id, remote_number, remote_url,
	last_remote_state, last_remote_priority, last_remote_owner, last_remote_title,
	remote_updated_at, created_ms, updated_ms, remote_gone`

func scanLink(row scanner) (*Link, error) {
	var l Link
	var gone int64
	err := row.Scan(&l.ID, &l.ConnectionID, &l.TicketID, &l.RemoteID, &l.RemoteNumber, &l.RemoteURL,
		&l.LastRemoteState, &l.LastRemotePriority, &l.LastRemoteOwner, &l.LastRemoteTitle,
		&l.RemoteUpdatedAt, &l.CreatedMS, &l.UpdatedMS, &gone)
	l.RemoteGone = gone != 0
	return &l, err
}

func linkByTicket(ctx context.Context, q store.Querier, connID string, ticketID int64) (*Link, error) {
	l, err := scanLink(q.QueryRow(ctx, `SELECT `+linkColumns+` FROM ticketsync_links WHERE connection_id = ? AND ticket_id = ?`, connID, ticketID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return l, err
}

func linkByRemote(ctx context.Context, q store.Querier, connID, remoteID string) (*Link, error) {
	l, err := scanLink(q.QueryRow(ctx, `SELECT `+linkColumns+` FROM ticketsync_links WHERE connection_id = ? AND remote_id = ?`, connID, remoteID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return l, err
}

func linksOfConnection(ctx context.Context, q store.Querier, connID string) ([]Link, error) {
	rows, err := q.Query(ctx, `SELECT `+linkColumns+` FROM ticketsync_links WHERE connection_id = ? ORDER BY updated_ms DESC, id DESC`, connID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Link{}
	for rows.Next() {
		l, err := scanLink(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}

func insertLink(ctx context.Context, q store.Querier, l *Link) error {
	res, err := q.Exec(ctx, `INSERT INTO ticketsync_links (`+linkColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		l.ID, l.ConnectionID, l.TicketID, l.RemoteID, l.RemoteNumber, l.RemoteURL,
		l.LastRemoteState, l.LastRemotePriority, l.LastRemoteOwner, l.LastRemoteTitle,
		l.RemoteUpdatedAt, l.CreatedMS, l.UpdatedMS, boolInt(l.RemoteGone))
	return written(res, err)
}

// errKnown is a link or an article another instance, or another call, noted
// first: what was just made for it has to go again.
var errKnown = errors.New("ticketsync: already known")

func written(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return errKnown
	}
	return nil
}

func updateLinkState(ctx context.Context, q store.Querier, l *Link) error {
	_, err := q.Exec(ctx, `UPDATE ticketsync_links SET remote_number = ?, remote_url = ?, last_remote_state = ?,
		last_remote_priority = ?, last_remote_owner = ?, last_remote_title = ?, remote_updated_at = ?, updated_ms = ?
		WHERE id = ?`,
		l.RemoteNumber, l.RemoteURL, l.LastRemoteState, l.LastRemotePriority, l.LastRemoteOwner,
		l.LastRemoteTitle, l.RemoteUpdatedAt, l.UpdatedMS, l.ID)
	return err
}

// forgetTicket keeps the links of a deleted NeoDesk ticket as markers
// (Link.Deleted) and drops what else is known of it.
func forgetTicket(ctx context.Context, q store.Querier, ticketID int64) error {
	for _, x := range []struct {
		query string
		id    int64
	}{
		{`DELETE FROM ticketsync_attachments WHERE ticket_id = ?`, ticketID},
		{`DELETE FROM ticketsync_comments WHERE ticket_id = ?`, ticketID},
		{`DELETE FROM ticketsync_pending WHERE ticket_id = ?`, ticketID},
		// The ID of a deleted ticket can come again on SQLite
		{`DELETE FROM ticketsync_links WHERE ticket_id = ?`, -ticketID},
		{`UPDATE ticketsync_links SET ticket_id = -ticket_id, last_remote_title = '', last_remote_owner = '' WHERE ticket_id = ?`, ticketID},
	} {
		if _, err := q.Exec(ctx, x.query, x.id); err != nil {
			return err
		}
	}
	return nil
}

func deleteLink(ctx context.Context, q store.Querier, l *Link) error {
	for _, table := range []string{"ticketsync_comments", "ticketsync_attachments", "ticketsync_links"} {
		if _, err := q.Exec(ctx, `DELETE FROM `+table+` WHERE connection_id = ? AND ticket_id = ?`, l.ConnectionID, l.TicketID); err != nil {
			return err
		}
	}
	return nil
}

// remoteComment looks an article up in the ledger: the comment it is here (0
// for a ticket's description) and the direction it went.
func remoteComment(ctx context.Context, q store.Querier, connID, remoteCommentID string) (commentID int64, direction string, seen bool, err error) {
	err = q.QueryRow(ctx, `SELECT comment_id, direction FROM ticketsync_comments WHERE connection_id = ? AND remote_comment_id = ?`, connID, remoteCommentID).Scan(&commentID, &direction)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	return commentID, direction, err == nil, err
}

// hasDescription reports whether the ledger knows the article that is a
// ticket's description.
func hasDescription(ctx context.Context, q store.Querier, connID string, ticketID int64) (bool, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT COUNT(*) FROM ticketsync_comments WHERE connection_id = ? AND ticket_id = ? AND comment_id = 0 AND direction <> ?`, connID, ticketID, dirLeft).Scan(&n)
	return n > 0, err
}

// markRead notes that everything of a ticket of the time at was taken over,
// unless a later change of it came meanwhile.
func markRead(ctx context.Context, q store.Querier, l *Link, at string) error {
	_, err := q.Exec(ctx, `UPDATE ticketsync_links SET remote_updated_at = ?, remote_gone = 0 WHERE id = ? AND remote_updated_at = ?`, at, l.ID, l.RemoteUpdatedAt)
	return err
}

// importedSince counts the tickets a connection imported since t.
func importedSince(ctx context.Context, q store.Querier, connID string, t time.Time) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT COUNT(*) FROM ticketsync_log WHERE connection_id = ? AND created_ms >= ? AND action = 'import' AND outcome = ?`,
		connID, t.UnixMilli(), OutcomeOK).Scan(&n)
	return n, err
}

func hasLocalComment(ctx context.Context, q store.Querier, connID string, ticketID, commentID int64) (bool, error) {
	if commentID == 0 {
		return false, nil
	}
	var one int
	err := q.QueryRow(ctx, `SELECT 1 FROM ticketsync_comments WHERE connection_id = ? AND ticket_id = ? AND comment_id = ?`, connID, ticketID, commentID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func recordCommentLink(ctx context.Context, q store.Querier, connID string, ticketID, commentID int64, remoteCommentID, direction string, nowMS int64) error {
	if remoteCommentID == "" {
		return nil
	}
	res, err := q.Exec(ctx, `INSERT INTO ticketsync_comments (connection_id, ticket_id, comment_id, remote_comment_id, direction, created_ms)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		connID, ticketID, commentID, remoteCommentID, direction, nowMS)
	return written(res, err)
}

func hasRemoteAttachment(ctx context.Context, q store.Querier, connID, remoteAttachmentID string) (bool, error) {
	if remoteAttachmentID == "" {
		return false, nil
	}
	var one int
	err := q.QueryRow(ctx, `SELECT 1 FROM ticketsync_attachments WHERE connection_id = ? AND remote_attachment_id = ?`, connID, remoteAttachmentID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func hasLocalAttachment(ctx context.Context, q store.Querier, connID string, attachmentID int64) (bool, error) {
	if attachmentID == 0 {
		return false, nil
	}
	var one int
	err := q.QueryRow(ctx, `SELECT 1 FROM ticketsync_attachments WHERE connection_id = ? AND attachment_id = ?`, connID, attachmentID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// linkFile notes a file that came in; errKnown when another instance was faster.
func linkFile(ctx context.Context, q store.Querier, connID string, ticketID, attachmentID int64, remoteAttachmentID string, nowMS int64) error {
	return written(q.Exec(ctx, `INSERT INTO ticketsync_attachments (connection_id, ticket_id, attachment_id, remote_attachment_id, direction, created_ms)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, connID, ticketID, attachmentID, remoteAttachmentID, DirIn, nowMS))
}

func recordAttachmentLink(ctx context.Context, q store.Querier, connID string, ticketID, attachmentID int64, remoteAttachmentID, direction string, nowMS int64) error {
	if remoteAttachmentID == "" || attachmentID == 0 {
		return nil
	}
	_, err := q.Exec(ctx, `INSERT INTO ticketsync_attachments (connection_id, ticket_id, attachment_id, remote_attachment_id, direction, created_ms)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		connID, ticketID, attachmentID, remoteAttachmentID, direction, nowMS)
	return err
}

func insertLog(ctx context.Context, q store.Querier, e *LogEntry) error {
	_, err := q.Exec(ctx, `INSERT INTO ticketsync_log (id, connection_id, direction, source, action, ticket_id, remote_id, outcome, detail, created_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.ConnectionID, e.Direction, e.Source, e.Action, e.TicketID, e.RemoteID, e.Outcome, clip(e.Detail, 500), e.ms)
	return err
}

func listLog(ctx context.Context, q store.Querier, connID string, limit int) ([]LogEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := q.Query(ctx, `SELECT id, connection_id, direction, source, action, ticket_id, remote_id, outcome, detail, created_ms
		FROM ticketsync_log WHERE connection_id = ? ORDER BY created_ms DESC, id DESC LIMIT ?`, connID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LogEntry{}
	for rows.Next() {
		var e LogEntry
		if err := rows.Scan(&e.ID, &e.ConnectionID, &e.Direction, &e.Source, &e.Action, &e.TicketID, &e.RemoteID, &e.Outcome, &e.Detail, &e.ms); err != nil {
			return nil, err
		}
		e.At = httpx.ISOTime(time.UnixMilli(e.ms))
		out = append(out, e)
	}
	return out, rows.Err()
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
