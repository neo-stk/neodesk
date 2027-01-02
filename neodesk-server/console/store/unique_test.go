package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func TestIsUniqueViolation(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		for _, q := range []string{
			`CREATE TABLE boxes (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, place TEXT, used INTEGER DEFAULT 0 CHECK (used < 2))`,
			`CREATE UNIQUE INDEX boxes_used ON boxes(place) WHERE used = 1`,
			`INSERT INTO boxes (id, name, place, used) VALUES (1, 'a', 'here', 1)`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range []struct {
			what, query string
			want        bool
		}{
			{"the primary key", `INSERT INTO boxes (id, name) VALUES (1, 'b')`, true},
			{"a unique column", `INSERT INTO boxes (id, name) VALUES (2, 'a')`, true},
			{"a unique index on some rows", `INSERT INTO boxes (id, name, place, used) VALUES (2, 'b', 'here', 1)`, true},
			{"a missing value", `INSERT INTO boxes (id, name) VALUES (2, NULL)`, false},
			{"a check", `INSERT INTO boxes (id, name, used) VALUES (2, 'b', 2)`, false},
			{"a column named unique", `SELECT "unique" FROM no_such_table`, false},
		} {
			_, err := db.Exec(ctx, c.query)
			if err == nil {
				t.Fatalf("%s: no error", c.what)
			}
			if got := store.IsUniqueViolation(fmt.Errorf("write the box: %w", err)); got != c.want {
				t.Errorf("%s: %v, want %v (%v)", c.what, got, c.want, err)
			}
		}
		if store.IsUniqueViolation(nil) || store.IsUniqueViolation(errors.New("UNIQUE constraint failed")) {
			t.Error("no database error")
		}
	})
}
