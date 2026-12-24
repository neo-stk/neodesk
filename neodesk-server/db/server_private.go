package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/sqliteuri"
)

// PrivateTable holds what the server makes itself and can make again: the
// keys of sealed heartbeats (package telemetrykeys). The console's backup, the
// off-site one, the one of neodesk-server migrate and the installers' for Linux
// and Windows leave its rows out,
// so a key that was replaced and dropped is not kept for years in an archive,
// and a restored server starts with new keys. The Docker installer's backup
// has them on SQLite: it copies the data volume as it is, with the key file
// that opens them. Its PostgreSQL dump leaves them out.
const PrivateTable = "server_private"

const serverPrivate = `CREATE TABLE IF NOT EXISTS server_private (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
)`

// EmptyPrivateTable takes the rows of PrivateTable out of the SQLite file at
// path, a copy that becomes a backup, and leaves none of their bytes in a free
// part of the file. A file without the table stays as it is.
func EmptyPrivateTable(ctx context.Context, path string) error {
	handle, err := sql.Open("sqlite", sqliteuri.File(path, "_pragma=journal_mode(DELETE)&_pragma=secure_delete(1)"))
	if err != nil {
		return err
	}
	defer handle.Close()
	var exists bool
	if err := handle.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = ?)`, PrivateTable).Scan(&exists); err != nil {
		return fmt.Errorf("look for %s: %w", PrivateTable, err)
	}
	if !exists {
		return nil
	}
	if _, err := handle.ExecContext(ctx, `DELETE FROM `+PrivateTable); err != nil {
		return fmt.Errorf("leave out %s: %w", PrivateTable, err)
	}
	return handle.Close()
}

func (s *SQLiteDB) GetPrivate(key string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var value string
	err := s.db.QueryRow(`SELECT value FROM server_private WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (s *SQLiteDB) InsertPrivate(key, value string) (bool, error) {
	return s.changedPrivate(`INSERT INTO server_private (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`, key, value)
}

func (s *SQLiteDB) CompareAndSwapPrivate(key, expected, replacement string) (bool, error) {
	return s.changedPrivate(`UPDATE server_private SET value = ? WHERE key = ? AND value = ?`, replacement, key, expected)
}

func (s *SQLiteDB) changedPrivate(query string, args ...any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result, err := s.db.Exec(query, args...)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (pg *PostgresDB) GetPrivate(key string) (string, error) {
	var value string
	err := pg.pool.QueryRow(pg.ctx, `SELECT value FROM server_private WHERE key = $1`, key).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (pg *PostgresDB) InsertPrivate(key, value string) (bool, error) {
	result, err := pg.pool.Exec(pg.ctx, `INSERT INTO server_private (key, value) VALUES ($1, $2) ON CONFLICT (key) DO NOTHING`, key, value)
	return result.RowsAffected() == 1, err
}

func (pg *PostgresDB) CompareAndSwapPrivate(key, expected, replacement string) (bool, error) {
	result, err := pg.pool.Exec(pg.ctx, `UPDATE server_private SET value = $1 WHERE key = $2 AND value = $3`, replacement, key, expected)
	return result.RowsAffected() == 1, err
}
