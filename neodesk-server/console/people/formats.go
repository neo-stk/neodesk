package people

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/humanize"
)

// Auto is the Formats and Clock setting of an account that left them to
// the browser (or, for mails, to its language).
const Auto = "auto"

// Prefs are how an account's person reads dates, times and numbers: the
// profile's time zone ("" for none), Formats and Clock.
type Prefs struct {
	TimeZone string `json:"time_zone"`
	Formats  string `json:"formats"`
	Clock    string `json:"clock"`
}

// Clocks are the Clock settings: automatic (the Formats locale's own),
// 12-hour and 24-hour.
var Clocks = []string{Auto, "12h", "24h"}

var (
	// ErrFormats is the refusal of a Formats setting that is neither
	// "auto" nor a locale of humanize/locales.json.
	ErrFormats = errors.New("unknown formats locale")
	// ErrClock is the refusal of a Clock setting other than the three.
	ErrClock = errors.New("unknown clock")
)

// CheckFormats returns the Formats setting as stored: "auto", or the
// offered locale's tag as locales.json writes it ("en-gb" is "en-GB").
// Anything else, the aliases of locales.json included, is ErrFormats.
func CheckFormats(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == Auto {
		return v, nil
	}
	for _, l := range humanize.Locales() {
		if strings.EqualFold(l.Tag, v) {
			return l.Tag, nil
		}
	}
	return "", ErrFormats
}

// CheckClock returns the Clock setting when it is one of Clocks, else
// ErrClock.
func CheckClock(v string) (string, error) {
	for _, c := range Clocks {
		if v == c {
			return v, nil
		}
	}
	return "", ErrClock
}

// PrefsOf returns the account's preferences. An account without a row,
// or a database without the table, has no time zone and "auto" for the
// rest.
func PrefsOf(ctx context.Context, q store.Querier, userID int64) Prefs {
	p := Prefs{Formats: Auto, Clock: Auto}
	if q == nil {
		return p
	}
	var zone, formats, clock string
	if err := q.QueryRow(ctx, `SELECT time_zone, formats, clock FROM account_profile WHERE user_id = ?`, userID).Scan(&zone, &formats, &clock); err != nil {
		return p
	}
	p.TimeZone = zone
	if f, err := CheckFormats(formats); err == nil {
		p.Formats = f
	}
	if c, err := CheckClock(clock); err == nil {
		p.Clock = c
	}
	return p
}

// Reader is how text the server writes for the account's person reads:
// in lang, with the account's Formats, Clock and time zone. acceptLanguage
// is the header of the browser request the text answers, "" for mails.
func (p Prefs) Reader(lang, acceptLanguage string) humanize.Reader {
	return humanize.ForAccount(humanize.Account{
		Language: lang, TimeZone: p.TimeZone, Formats: p.Formats, Clock: p.Clock, AcceptLanguage: acceptLanguage,
	})
}

// SetFormats gives the account the Formats setting, which must have
// passed CheckFormats.
func SetFormats(ctx context.Context, q store.Querier, userID int64, formats string) error {
	return setProfile(ctx, q, userID, "formats", formats)
}

// SetClock gives the account the Clock setting, which must have passed
// CheckClock.
func SetClock(ctx context.Context, q store.Querier, userID int64, clock string) error {
	return setProfile(ctx, q, userID, "clock", clock)
}

// setProfile writes one column of the account's row, making the row when
// it has none. column is one of the profile's own names, never input.
func setProfile(ctx context.Context, q store.Querier, userID int64, column, value string) error {
	_, err := q.Exec(ctx, `INSERT INTO account_profile (user_id, `+column+`) VALUES (?, ?)
		ON CONFLICT (user_id) DO UPDATE SET `+column+` = excluded.`+column, userID, value)
	if err != nil {
		return fmt.Errorf("account profile: write %s of %d: %w", column, userID, err)
	}
	return nil
}
