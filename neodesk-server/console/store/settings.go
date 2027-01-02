package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Setting reads a row of the settings table. ok is false when the key has no
// row, or a row without a value.
func Setting(ctx context.Context, q Querier, key string) (value string, ok bool, err error) {
	var stored sql.NullString
	err = q.QueryRow(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read setting %s: %w", key, err)
	}
	return stored.String, stored.Valid, nil
}

// SetSetting writes a row of the settings table, in place of the one the key
// has, and stamps it with the database's clock.
func SetSetting(ctx context.Context, q Querier, key, value string) error {
	now := NowSQL(q.Dialect())
	_, err := q.Exec(ctx, "INSERT INTO settings (key, value, updated_at) VALUES (?, ?, "+now+") "+
		"ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = "+now, key, value)
	if err != nil {
		return fmt.Errorf("write setting %s: %w", key, err)
	}
	return nil
}
