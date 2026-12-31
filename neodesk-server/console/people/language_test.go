package people

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The language a browser asked for at sign-in is kept per account and is
// the mail language until the person picks one (#389). A table from
// before it gets the column, and its time zones stay.
func TestBrowserLanguageIsTheMailLanguageUntilOneIsPicked(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		old := db.Pick(`CREATE TABLE account_profile (user_id INTEGER PRIMARY KEY, time_zone TEXT NOT NULL DEFAULT '')`,
			`CREATE TABLE account_profile (user_id BIGINT PRIMARY KEY, time_zone TEXT NOT NULL DEFAULT '')`)
		if _, err := db.Exec(ctx, old); err != nil {
			t.Fatal(err)
		}
		if err := SetTimeZone(ctx, db, 7, "Europe/Berlin"); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := Ensure(ctx, db); err != nil {
				t.Fatal(err)
			}
		}
		if got := MailLanguage(ctx, db, 7, ""); got != "" {
			t.Errorf("before any sign-in: %q", got)
		}
		if err := SetBrowserLanguage(ctx, db, 7, "de"); err != nil {
			t.Fatal(err)
		}
		if err := SetBrowserLanguage(ctx, db, 8, "fr"); err != nil {
			t.Fatal(err)
		}
		// A sign-in from a browser that asks for no language we have keeps
		// the last one
		if err := SetBrowserLanguage(ctx, db, 8, ""); err != nil {
			t.Fatal(err)
		}
		if got := MailLanguage(ctx, db, 7, ""); got != "de" {
			t.Errorf("account 7: %q", got)
		}
		if got := MailLanguage(ctx, db, 8, "  "); got != "fr" {
			t.Errorf("account 8: %q", got)
		}
		if got := MailLanguage(ctx, db, 7, " it "); got != "it" {
			t.Errorf("a picked language: %q", got)
		}
		if got := PrefsOf(ctx, db, 7).TimeZone; got != "Europe/Berlin" {
			t.Errorf("time zone after the browser language: %q", got)
		}
		if got := MailLanguage(ctx, db, 9, ""); got != "" {
			t.Errorf("an account without a row: %q", got)
		}
	})
}
