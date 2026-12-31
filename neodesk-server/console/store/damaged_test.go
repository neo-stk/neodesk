package store_test

import (
	"context"
	"errors"
	"testing"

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
