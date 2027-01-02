package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func TestSetting(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if _, _, err := store.Setting(ctx, db, "colour"); err == nil || !strings.HasPrefix(err.Error(), "read setting colour: ") {
			t.Errorf("without the table: %v", err)
		}
		if err := store.SetSetting(ctx, db, "colour", "red"); err == nil || !strings.HasPrefix(err.Error(), "write setting colour: ") {
			t.Errorf("write without the table: %v", err)
		}
		if _, err := db.Exec(ctx, db.Pick(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`,
			`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TIMESTAMPTZ)`)); err != nil {
			t.Fatal(err)
		}
		read := func(q store.Querier, want string, wantOK bool) {
			t.Helper()
			if value, ok, err := store.Setting(ctx, q, "colour"); err != nil || value != want || ok != wantOK {
				t.Errorf("read %q %v %v, want %q %v", value, ok, err, want, wantOK)
			}
		}
		read(db, "", false)
		if _, err := db.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('colour', NULL), ('size', 'big')`); err != nil {
			t.Fatal(err)
		}
		read(db, "", false)
		err := db.InTx(ctx, func(tx *store.Tx) error {
			err := store.SetSetting(ctx, tx, "colour", "")
			read(tx, "", true)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetSetting(ctx, db, "colour", "blue"); err != nil {
			t.Fatal(err)
		}
		read(db, "blue", true)
		var others, stamped int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM settings WHERE key = 'size' AND value = 'big' AND updated_at IS NULL`).Scan(&others); err != nil || others != 1 {
			t.Errorf("the other row: %d %v", others, err)
		}
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM settings WHERE key = 'colour' AND updated_at >= `+
			db.Pick(`datetime('now', '-1 minutes')`, `NOW() - INTERVAL '1 minute'`)).Scan(&stamped); err != nil || stamped != 1 {
			t.Errorf("the time of the write: %d %v", stamped, err)
		}
	})
}
