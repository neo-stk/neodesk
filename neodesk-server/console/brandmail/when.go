package brandmail

import (
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/humanize"
)

// Reader is who reads the times of a mail: the zone they are said in and,
// for a person with an account, its Formats and Clock ("auto" or empty
// for none). The text language comes with each call, so one Reader serves
// a mail in any language.
type Reader struct {
	Zone           *time.Location
	Formats, Clock string
}

// In is the reader of a mail to someone without an account (an invite,
// a preview): times in loc (the server's zone when nil), in the Formats
// of the mail language's default region on its own clock.
func In(loc *time.Location) Reader {
	return Reader{Zone: loc}
}

// Account is the reader of a mail to an account: its time zone
// (humanize.AccountZone: the server's zone when it has none), Formats and
// Clock.
func Account(timeZone, formats, clock string) Reader {
	return Reader{Zone: humanize.AccountZone(timeZone), Formats: formats, Clock: clock}
}

// For is how the mail in lang writes times for the reader
// (humanize.ForAccount; mails have no browser to ask, so Automatic is the
// language's default region).
func (r Reader) For(lang string) humanize.Reader {
	return humanize.ForAccount(humanize.Account{Language: lang, Zone: r.Zone, Formats: r.Formats, Clock: r.Clock})
}

// Date is the day of t as a long date for the reader of a mail in lang:
// "3 December 2026", "3. Dezember 2026".
func Date(t time.Time, lang string, r Reader) string {
	return r.For(lang).LongDate(t)
}

// DateTime is t as a date and time for the reader of a mail in lang, with
// the zone's name: "3 Dec 2026, 01:12 CET", "03.12.2026, 01:12 CET". A
// mail never shows a bare UTC timestamp; the zone is the reader's.
func DateTime(t time.Time, lang string, r Reader) string {
	return r.For(lang).DateTimeZone(t)
}
