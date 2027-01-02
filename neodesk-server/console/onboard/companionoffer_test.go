package onboard_test

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/onboard"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// Saving the offer is one change: when dropping the old row fails, the new
// value isn't left in effect either, so an answer that says to try again
// is true (#1123).
func TestSavingTheCompanionOfferIsOneChange(t *testing.T) {
	ctx := context.Background()
	db := storetest.Migrated(t)
	for _, q := range []string{
		`INSERT INTO settings (key, value) VALUES ('` + onboard.OldCompanionOfferKey + `', '1')`,
		`CREATE TRIGGER keep_old_offer BEFORE DELETE ON settings WHEN old.key = '` + onboard.OldCompanionOfferKey + `' BEGIN SELECT RAISE(ABORT, 'the delete fails'); END`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := onboard.SaveCompanionOffer(ctx, db, false); err == nil {
		t.Fatal("the save went through although dropping the old row failed")
	}
	on, err := onboard.LoadCompanionOffer(ctx, db)
	if err != nil || !on {
		t.Fatalf("offer after a failed save: %v %v; want the old value, on", on, err)
	}
}
