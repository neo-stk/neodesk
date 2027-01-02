package store

import (
	"context"
	"fmt"
)

// HasColumn reports whether a table has a column. A table that isn't there
// has none.
func HasColumn(ctx context.Context, q Querier, table, column string) (bool, error) {
	var n int
	err := q.QueryRow(ctx, q.Pick(
		`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`,
		`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?`),
		table, column).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("look for the column %s.%s: %w", table, column, err)
	}
	return n > 0, nil
}

// AddColumn adds a column to a table that an older version made without it.
// It looks first: on PostgreSQL the statement alone waits for everybody who
// uses the table, also when the column is there. Another instance may add the
// column between the two.
func AddColumn(ctx context.Context, q Querier, table, column, definition string) error {
	if has, err := HasColumn(ctx, q, table, column); err != nil || has {
		return err
	}
	_, err := q.Exec(ctx, "ALTER TABLE "+table+q.Pick(" ADD COLUMN ", " ADD COLUMN IF NOT EXISTS ")+column+" "+definition)
	if err == nil {
		return nil
	}
	if has, again := HasColumn(ctx, q, table, column); again == nil && has {
		return nil
	}
	return fmt.Errorf("add the column %s.%s: %w", table, column, err)
}
