package people

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// How an account's person reads dates, times and numbers, kept in the
// console's own table account_profile (the signal server never reads it):
//   - time_zone, an IANA name such as Europe/Berlin. An account without a
//     row, or with an empty name, has none: the console shows times in the
//     browser's zone then, and mails give them in the server's time zone
//     (brandmail.Zone).
//   - formats, "auto" or a Formats locale of humanize/locales.json
//     ("en-GB", "de-CH"): date order, month names, digits and separators.
//   - clock, "auto", "12h" or "24h".
// The person sets them on Your account; an admin who may change the
// account sets them on the user's page.

var profileTable = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS account_profile (
			user_id INTEGER PRIMARY KEY,
			time_zone TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS account_profile (
			user_id BIGINT PRIMARY KEY,
			time_zone TEXT NOT NULL DEFAULT ''
		)`},
}

// profileColumns are the columns added after the table was first made,
// with their definition: an older table gets them with ALTER TABLE, and
// its rows get the default.
var profileColumns = []struct{ name, def string }{
	{"browser_language", `TEXT NOT NULL DEFAULT ''`},
	{"formats", `TEXT NOT NULL DEFAULT 'auto'`},
	{"clock", `TEXT NOT NULL DEFAULT 'auto'`},
}

// Ensure creates the table when it is missing and adds the columns an
// older table lacks. Running it again changes nothing.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, t := range profileTable {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("account profile: %w", err)
		}
	}
	for _, c := range profileColumns {
		if db.IsPostgres() {
			if _, err := db.Exec(ctx, `ALTER TABLE account_profile ADD COLUMN IF NOT EXISTS `+c.name+` `+c.def); err != nil {
				return fmt.Errorf("account profile: add %s: %w", c.name, err)
			}
			continue
		}
		var n int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM pragma_table_info('account_profile') WHERE name = ?`, c.name).Scan(&n); err != nil {
			return fmt.Errorf("account profile: read columns: %w", err)
		}
		if n == 0 {
			if _, err := db.Exec(ctx, `ALTER TABLE account_profile ADD COLUMN `+c.name+` `+c.def); err != nil {
				return fmt.Errorf("account profile: add %s: %w", c.name, err)
			}
		}
	}
	return nil
}

// ErrTimeZone is the refusal of a name that is no time zone.
var ErrTimeZone = errors.New("unknown time zone")

// CheckTimeZone returns the name trimmed when it names a time zone the
// server knows (an IANA name with a slash, such as Europe/Berlin, or UTC),
// "" for "" (none), and ErrTimeZone for anything else. "Local" and names
// with spaces or .. are refused.
func CheckTimeZone(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	if len(name) > 64 || name == "Local" || strings.Contains(name, "..") || strings.ContainsAny(name, " \\") {
		return "", ErrTimeZone
	}
	if _, err := time.LoadLocation(name); err != nil {
		return "", ErrTimeZone
	}
	return name, nil
}

// SetTimeZone gives the account the time zone, "" for none. The name must
// have passed CheckTimeZone.
func SetTimeZone(ctx context.Context, q store.Querier, userID int64, zone string) error {
	return setProfile(ctx, q, userID, "time_zone", zone)
}

// Forget deletes the row of an account that is deleted.
func Forget(ctx context.Context, q store.Querier, userID int64) error {
	if _, err := q.Exec(ctx, `DELETE FROM account_profile WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("account profile: forget %d: %w", userID, err)
	}
	return nil
}
