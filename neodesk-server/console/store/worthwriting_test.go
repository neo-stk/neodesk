package store_test

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// A periodic clean-up reads first only on SQLite, where it spares the
// file's one writer. On PostgreSQL the read isn't run at all, and the
// write goes ahead as before (#1123).
func TestWorthWritingReadsOnlyOnSQLite(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if _, err := db.Exec(ctx, `CREATE TABLE ww (n INTEGER)`); err != nil {
			t.Fatal(err)
		}
		// A query that can't run tells whether it was asked
		yes, err := db.WorthWriting(ctx, `SELECT 1 FROM no_such_table LIMIT 1`)
		if db.IsPostgres() {
			if err != nil || !yes {
				t.Fatalf("PostgreSQL: %v %v; want yes without the read", yes, err)
			}
			return
		}
		if err == nil {
			t.Fatal("SQLite: the read wasn't run")
		}
		if yes, err := db.WorthWriting(ctx, `SELECT 1 FROM ww LIMIT 1`); err != nil || yes {
			t.Fatalf("SQLite, empty table: %v %v; want no", yes, err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO ww (n) VALUES (1)`); err != nil {
			t.Fatal(err)
		}
		if yes, err := db.WorthWriting(ctx, `SELECT 1 FROM ww LIMIT 1`); err != nil || !yes {
			t.Fatalf("SQLite, a row: %v %v; want yes", yes, err)
		}
	})
}
