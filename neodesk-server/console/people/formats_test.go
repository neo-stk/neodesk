package people

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// Formats and Clock are "auto" for every account until the person picks
// one: a table from before them gets both columns, its rows read "auto",
// and the time zone stays.
func TestFormatsAndClockStartAutomatic(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		old := db.Pick(`CREATE TABLE account_profile (user_id INTEGER PRIMARY KEY, time_zone TEXT NOT NULL DEFAULT '', browser_language TEXT NOT NULL DEFAULT '')`,
			`CREATE TABLE account_profile (user_id BIGINT PRIMARY KEY, time_zone TEXT NOT NULL DEFAULT '', browser_language TEXT NOT NULL DEFAULT '')`)
		if _, err := db.Exec(ctx, old); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO account_profile (user_id, time_zone) VALUES (7, 'Europe/Berlin')`); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := Ensure(ctx, db); err != nil {
				t.Fatal(err)
			}
		}
		if got := PrefsOf(ctx, db, 7); got != (Prefs{TimeZone: "Europe/Berlin", Formats: "auto", Clock: "auto"}) {
			t.Errorf("existing row: %+v", got)
		}
		if got := PrefsOf(ctx, db, 8); got != (Prefs{Formats: "auto", Clock: "auto"}) {
			t.Errorf("no row: %+v", got)
		}
		if err := SetFormats(ctx, db, 8, "de-CH"); err != nil {
			t.Fatal(err)
		}
		if err := SetClock(ctx, db, 7, "12h"); err != nil {
			t.Fatal(err)
		}
		if got := PrefsOf(ctx, db, 8); got != (Prefs{Formats: "de-CH", Clock: "auto"}) {
			t.Errorf("formats set: %+v", got)
		}
		if got := PrefsOf(ctx, db, 7); got != (Prefs{TimeZone: "Europe/Berlin", Formats: "auto", Clock: "12h"}) {
			t.Errorf("clock set: %+v", got)
		}
		// The reader of the server's text follows them
		if r := PrefsOf(ctx, db, 8).Reader("en", ""); r.Locale() != "de-CH" {
			t.Errorf("reader of de-CH: %s", r.Locale())
		}
	})
}

func TestCheckFormatsTakesOnlyOfferedLocales(t *testing.T) {
	for in, want := range map[string]string{"auto": "auto", "en-GB": "en-GB", "en-gb": "en-GB", " de-CH ": "de-CH", "zh-TW": "zh-TW"} {
		if got, err := CheckFormats(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	// en-IE is an alias Automatic resolves, not a choice; a language
	// without a region is no Formats locale
	for _, bad := range []string{"", "Auto", "en", "en-IE", "xx-YY", "en_GB"} {
		if _, err := CheckFormats(bad); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
	for _, bad := range []string{"", "AUTO", "12", "24H", "h23"} {
		if _, err := CheckClock(bad); err == nil {
			t.Errorf("clock %q taken", bad)
		}
	}
}
