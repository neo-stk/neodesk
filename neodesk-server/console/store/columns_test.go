package store_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// late answers the first look for a column with no, as if another instance
// added the column right after it.
type late struct {
	store.Querier
	asked bool
}

func (l *late) QueryRow(ctx context.Context, query string, args ...any) *sql.Row {
	if !l.asked {
		l.asked = true
		return l.Querier.QueryRow(ctx, `SELECT 0`)
	}
	return l.Querier.QueryRow(ctx, query, args...)
}

func TestAddColumn(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if _, err := db.Exec(ctx, `CREATE TABLE boxes (id INTEGER)`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO boxes (id) VALUES (1)`); err != nil {
			t.Fatal(err)
		}
		has := func(table, column string, want bool) {
			t.Helper()
			if got, err := store.HasColumn(ctx, db, table, column); err != nil || got != want {
				t.Errorf("%s.%s: %v %v, want %v", table, column, got, err, want)
			}
		}
		has("boxes", "colour", false)
		has("missing", "colour", false)
		for range 2 {
			if err := store.AddColumn(ctx, db, "boxes", "colour", "TEXT NOT NULL DEFAULT 'red'"); err != nil {
				t.Fatal(err)
			}
		}
		has("boxes", "colour", true)
		var colour string
		if err := db.QueryRow(ctx, `SELECT colour FROM boxes`).Scan(&colour); err != nil || colour != "red" {
			t.Errorf("the old row has %q %v", colour, err)
		}
		if err := store.AddColumn(ctx, &late{Querier: db}, "boxes", "colour", "TEXT"); err != nil {
			t.Errorf("another instance was first: %v", err)
		}
		if err := store.AddColumn(ctx, db, "missing", "colour", "TEXT"); err == nil || !strings.HasPrefix(err.Error(), "add the column missing.colour: ") {
			t.Errorf("no such table: %v", err)
		}
	})
}
