package auditlog

import (
	"context"
	"errors"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// RetentionDays is the saved retention: audit.RetentionDays when none is
// saved, the table is missing or the value is no whole number from 0 to
// MaxRetentionDays.
func RetentionDays(ctx context.Context, q store.Querier) int {
	var value string
	err := q.QueryRow(ctx, `SELECT value FROM server_config WHERE key = ?`, audit.RetentionKey).Scan(&value)
	if err != nil {
		return audit.RetentionDays
	}
	if days, ok := audit.ParseRetention(value); ok {
		return days
	}
	return audit.RetentionDays
}

// ErrRetentionRange refuses a retention outside 0 to MaxRetentionDays.
var ErrRetentionRange = errors.New("the retention is a whole number of days from 0 to 3650")

// SetRetentionDays saves the retention.
func SetRetentionDays(ctx context.Context, db *store.DB, days int) error {
	if days < 0 || days > audit.MaxRetentionDays {
		return ErrRetentionRange
	}
	_, err := db.Exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
		audit.RetentionKey, strconv.Itoa(days))
	return err
}
