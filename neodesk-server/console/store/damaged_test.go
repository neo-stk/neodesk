package store_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// Only damage is skipped, and a request that names the table knows it,
// inside a transaction too.
func TestSkipDamaged(t *testing.T) {
	db, damage := storetest.Damaged(t)
	if !store.IsDamaged(damage) {
		t.Fatalf("%v doesn't count as damage", damage)
	}
	other := errors.New("no such column")
	if err := db.SkipDamaged("broken", other); !errors.Is(err, other) || db.Damaged() {
		t.Errorf("another error: %v, damaged %v; want it back and nothing noted", err, db.Damaged())
	}
	if err := db.SkipDamaged("broken", nil); err != nil || db.Damaged() {
		t.Errorf("no error: %v, damaged %v", err, db.Damaged())
	}
	if err := db.SkipDamaged("broken", damage); err != nil || !db.Damaged() {
		t.Errorf("damage: %v, damaged %v; want it skipped and noted", err, db.Damaged())
	}

	for query, want := range map[string]string{
		`SELECT a FROM broken WHERE a = 1`: "broken",
		`SELECT 1 FROM broken_parts`:       "",
		`SELECT 1 FROM unbroken`:           "",
	} {
		ctx, used := store.WatchDamaged(t.Context())
		_, _ = db.Query(ctx, query)
		if used() != want {
			t.Errorf("%s: used %q, want %q", query, used(), want)
		}
	}
	ctx, used := store.WatchDamaged(t.Context())
	_ = db.InTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(context.WithoutCancel(ctx), `DELETE FROM broken`)
		return err
	})
	if used() != "broken" {
		t.Errorf("a transaction: used %q, want broken", used())
	}
}

// A statement that fails on a damaged table gets it noted, and the request
// says so at once. When the statement names several, only the damaged one is.
func TestAFailedStatementNotesTheDamagedTable(t *testing.T) {
	statements := map[string]func(ctx context.Context, db *store.DB) error{
		"exec": func(ctx context.Context, db *store.DB) error {
			_, err := db.Exec(ctx, `INSERT INTO broken (a) VALUES ('x')`)
			return err
		},
		"query": func(ctx context.Context, db *store.DB) error {
			_, err := db.Query(ctx, `SELECT a FROM broken`)
			return err
		},
		"row": func(ctx context.Context, db *store.DB) error { return db.QueryRow(ctx, `SELECT a FROM broken`).Err() },
		"transaction": func(ctx context.Context, db *store.DB) error {
			return db.InTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Insert(ctx, `INSERT INTO broken (a) VALUES ('x')`)
				return err
			})
		},
	}
	for name, run := range statements {
		t.Run(name, func(t *testing.T) {
			db, _ := storetest.Damaged(t)
			ctx, used := store.WatchDamaged(t.Context())
			if err := run(ctx, db); !store.IsDamaged(err) {
				t.Fatal(err)
			}
			if got := db.DamagedTables(); !slices.Equal(got, []string{"broken"}) || used() != "broken" {
				t.Errorf("noted %q, the request used %q", got, used())
			}
		})
	}
	db, _ := storetest.Damaged(t)
	if _, err := db.Exec(t.Context(), `CREATE TABLE whole (a TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(t.Context(), `SELECT a FROM whole UNION SELECT a FROM broken`).Err(); !store.IsDamaged(err) {
		t.Fatal(err)
	}
	for range 200 {
		if db.Damaged() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := db.DamagedTables(); !slices.Equal(got, []string{"broken"}) {
		t.Errorf("noted %q of a statement with two tables", got)
	}
}
