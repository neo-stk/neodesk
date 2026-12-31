package recordings

import (
	"context"
	"fmt"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// tables are the recordings' own tables, for each database. Times are
// milliseconds since 1970 (UTC) in BIGINT columns.
//
//   - recording_recordings: one row per recording, what it records and
//     where its pieces are, and its legal hold (hold_ms: when the hold was
//     set, NULL or 0 for none; hold_reason, hold_by and hold_by_id: why
//     and by which account). A held recording is never deleted.
//   - recording_pieces: the pieces in order, by their place (pos) in the
//     recording's bytes.
//   - recording_rules: off, on request or always, and the watermark (on,
//     off or the wider rule's), for the server, an organization, a device
//     group or a device, and the retention of the server and of an
//     organization.
var tables = []struct{ name, sqlite, postgres string }{
	{"recording_recordings",
		`CREATE TABLE IF NOT EXISTS recording_recordings (
			id TEXT PRIMARY KEY,
			org_id TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL,
			device_name TEXT NOT NULL DEFAULT '',
			session_id INTEGER,
			kind TEXT NOT NULL,
			source TEXT NOT NULL,
			format TEXT NOT NULL,
			mime TEXT NOT NULL DEFAULT '',
			user_id INTEGER,
			username TEXT NOT NULL DEFAULT '',
			mode TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			started_ms INTEGER NOT NULL,
			ended_ms INTEGER,
			last_ms INTEGER NOT NULL,
			duration_ms INTEGER NOT NULL DEFAULT 0,
			size INTEGER NOT NULL DEFAULT 0,
			stored INTEGER NOT NULL DEFAULT 0,
			head_len INTEGER NOT NULL DEFAULT 0,
			head_replaces INTEGER NOT NULL DEFAULT 0,
			storage TEXT NOT NULL,
			location TEXT NOT NULL DEFAULT '',
			key_id TEXT NOT NULL DEFAULT '',
			client_file TEXT NOT NULL DEFAULT '',
			end_reason TEXT NOT NULL DEFAULT '',
			guest_link TEXT NOT NULL DEFAULT '',
			upload_token_hash TEXT NOT NULL DEFAULT '',
			hold_ms INTEGER,
			hold_reason TEXT NOT NULL DEFAULT '',
			hold_by TEXT NOT NULL DEFAULT '',
			hold_by_id INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS recording_recordings (
			id TEXT PRIMARY KEY,
			org_id TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL,
			device_name TEXT NOT NULL DEFAULT '',
			session_id BIGINT,
			kind TEXT NOT NULL,
			source TEXT NOT NULL,
			format TEXT NOT NULL,
			mime TEXT NOT NULL DEFAULT '',
			user_id BIGINT,
			username TEXT NOT NULL DEFAULT '',
			mode TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			started_ms BIGINT NOT NULL,
			ended_ms BIGINT,
			last_ms BIGINT NOT NULL,
			duration_ms BIGINT NOT NULL DEFAULT 0,
			size BIGINT NOT NULL DEFAULT 0,
			stored BIGINT NOT NULL DEFAULT 0,
			head_len BIGINT NOT NULL DEFAULT 0,
			head_replaces BIGINT NOT NULL DEFAULT 0,
			storage TEXT NOT NULL,
			location TEXT NOT NULL DEFAULT '',
			key_id TEXT NOT NULL DEFAULT '',
			client_file TEXT NOT NULL DEFAULT '',
			end_reason TEXT NOT NULL DEFAULT '',
			guest_link TEXT NOT NULL DEFAULT '',
			upload_token_hash TEXT NOT NULL DEFAULT '',
			hold_ms BIGINT,
			hold_reason TEXT NOT NULL DEFAULT '',
			hold_by TEXT NOT NULL DEFAULT '',
			hold_by_id BIGINT
		)`},
	{"recording_pieces",
		`CREATE TABLE IF NOT EXISTS recording_pieces (
			recording_id TEXT NOT NULL,
			pos INTEGER NOT NULL,
			length INTEGER NOT NULL,
			stored INTEGER NOT NULL,
			media_ms INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (recording_id, pos)
		)`,
		`CREATE TABLE IF NOT EXISTS recording_pieces (
			recording_id TEXT NOT NULL,
			pos BIGINT NOT NULL,
			length BIGINT NOT NULL,
			stored BIGINT NOT NULL,
			media_ms BIGINT NOT NULL DEFAULT 0,
			PRIMARY KEY (recording_id, pos)
		)`},
	{"recording_rules",
		`CREATE TABLE IF NOT EXISTS recording_rules (
			scope TEXT NOT NULL,
			scope_id TEXT NOT NULL,
			mode TEXT NOT NULL DEFAULT '',
			watermark TEXT NOT NULL DEFAULT '',
			retention_days INTEGER,
			updated_ms INTEGER NOT NULL,
			updated_by TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (scope, scope_id)
		)`,
		`CREATE TABLE IF NOT EXISTS recording_rules (
			scope TEXT NOT NULL,
			scope_id TEXT NOT NULL,
			mode TEXT NOT NULL DEFAULT '',
			watermark TEXT NOT NULL DEFAULT '',
			retention_days BIGINT,
			updated_ms BIGINT NOT NULL,
			updated_by TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (scope, scope_id)
		)`},
}

var indexes = []string{
	`CREATE INDEX IF NOT EXISTS idx_recording_recordings_started ON recording_recordings(started_ms)`,
	`CREATE INDEX IF NOT EXISTS idx_recording_recordings_device ON recording_recordings(device_id, started_ms)`,
	`CREATE INDEX IF NOT EXISTS idx_recording_recordings_session ON recording_recordings(session_id)`,
	`CREATE INDEX IF NOT EXISTS idx_recording_recordings_state ON recording_recordings(state, last_ms)`,
}

// Ensure creates the recordings' tables and indexes that are missing.
// Running it again changes nothing.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, t := range tables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("recordings: create %s: %w", t.name, err)
		}
	}
	for _, c := range []string{"guest_link", "upload_token_hash"} {
		if err := addColumn(ctx, db, "recording_recordings", c, "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if err := addColumn(ctx, db, "recording_rules", "watermark", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	for _, c := range []struct{ name, sqlite, postgres string }{
		{"hold_ms", "INTEGER", "BIGINT"},
		{"hold_reason", "TEXT NOT NULL DEFAULT ''", "TEXT NOT NULL DEFAULT ''"},
		{"hold_by", "TEXT NOT NULL DEFAULT ''", "TEXT NOT NULL DEFAULT ''"},
		{"hold_by_id", "INTEGER", "BIGINT"},
	} {
		if err := addColumn(ctx, db, "recording_recordings", c.name, db.Pick(c.sqlite, c.postgres)); err != nil {
			return err
		}
	}
	for _, q := range indexes {
		if _, err := db.Exec(ctx, q); err != nil {
			return fmt.Errorf("recordings: index: %w", err)
		}
	}
	return nil
}

// addColumn adds a column a table made by an earlier build lacks.
func addColumn(ctx context.Context, db *store.DB, table, column, def string) error {
	if db.IsPostgres() {
		if _, err := db.Exec(ctx, `ALTER TABLE `+table+` ADD COLUMN IF NOT EXISTS `+column+` `+def); err != nil {
			return fmt.Errorf("recordings: add %s.%s: %w", table, column, err)
		}
		return nil
	}
	var n int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM pragma_table_info('`+table+`') WHERE name = ?`, column).Scan(&n); err != nil {
		return fmt.Errorf("recordings: look for %s.%s: %w", table, column, err)
	}
	if n > 0 {
		return nil
	}
	if _, err := db.Exec(ctx, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+def); err != nil {
		return fmt.Errorf("recordings: add %s.%s: %w", table, column, err)
	}
	return nil
}
