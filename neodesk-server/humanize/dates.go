package humanize

import (
	"strconv"
	"strings"
	"time"
)

// Date is the day of t in the reader's zone, Intl dateStyle medium:
// "2 Dec 2026" (en-GB), "Dec 2, 2026" (en-US), "02.12.2026" (de-DE).
func (r Reader) Date(t time.Time) string {
	return r.format(r.loc.Patterns.Date, t)
}

// LongDate is the day of t, Intl dateStyle long, for mails and PDF heads:
// "2 December 2026", "2. Dezember 2026".
func (r Reader) LongDate(t time.Time) string {
	return r.format(r.loc.Patterns.LongDate, t)
}

// DateTime is Date and Time together, Intl dateStyle medium with
// timeStyle short: "2 Dec 2026, 14:03".
func (r Reader) DateTime(t time.Time) string {
	return r.format(r.loc.Patterns.DateTime[r.cycle], t)
}

// DateTimeZone is DateTime with the short name of the zone (ZoneLabel),
// for a time in a sentence: "2 Dec 2026, 14:03 CET",
// "02.12.2026, 14:03 CET". The name is the same in every language.
func (r Reader) DateTimeZone(t time.Time) string {
	return r.DateTime(t) + " " + r.ZoneLabel(t)
}

func (r Reader) format(pattern string, t time.Time) string {
	return r.formatIn(pattern, t.In(r.zone))
}

// formatIn fills a CLDR date pattern with t as it is (no zone change).
func (r Reader) formatIn(pattern string, t time.Time) string {
	d := r.loc
	var b strings.Builder
	hasMinute := strings.ContainsRune(pattern, 'm')
	hasSecond := strings.ContainsRune(pattern, 's')
	for i := 0; i < len(pattern); {
		c := pattern[i]
		if !isLetter(c) {
			j := i
			for j < len(pattern) && !isLetter(pattern[j]) {
				if pattern[j] == '\'' {
					j++
					for j < len(pattern) && pattern[j] != '\'' {
						j++
					}
				}
				j++
			}
			if j > len(pattern) {
				j = len(pattern)
			}
			b.WriteString(unquote(pattern[i:j]))
			i = j
			continue
		}
		j := i
		for j < len(pattern) && pattern[j] == c {
			j++
		}
		n := j - i
		i = j
		hour := t.Hour()
		switch c {
		case 'G':
			if d.Calendar == "buddhist" {
				b.WriteString(d.Eras[0])
			} else {
				b.WriteString(d.Eras[1])
			}
		case 'y':
			y := t.Year()
			if d.Calendar == "buddhist" {
				y += 543
			}
			if n == 2 {
				b.WriteString(r.pad(y%100, 2))
			} else {
				b.WriteString(r.pad(y, n))
			}
		case 'M', 'L':
			if n <= 2 {
				b.WriteString(r.pad(int(t.Month()), n))
			} else {
				b.WriteString(d.Months[string(c)+strconv.Itoa(n)][t.Month()-1])
			}
		case 'd':
			b.WriteString(r.pad(t.Day(), n))
		case 'h':
			h := hour % 12
			if h == 0 {
				h = 12
			}
			b.WriteString(r.pad(h, n))
		case 'H':
			b.WriteString(r.pad(hour, n))
		case 'K':
			b.WriteString(r.pad(hour%12, n))
		case 'k':
			h := hour
			if h == 0 {
				h = 24
			}
			b.WriteString(r.pad(h, n))
		case 'm':
			b.WriteString(r.pad(t.Minute(), n))
		case 's':
			b.WriteString(r.pad(t.Second(), n))
		case 'a':
			b.WriteString(d.dayPeriod(hour))
		case 'B':
			b.WriteString(d.flexibleDayPeriod(hour, hasMinute && t.Minute() != 0 || hasSecond && t.Second() != 0))
		default:
			// gen.ts refuses patterns with other fields.
			panic("humanize: pattern field " + string(c) + " in " + pattern)
		}
	}
	return b.String()
}

func (d *localeData) dayPeriod(hour int) string {
	if hour < 12 {
		return d.AM
	}
	return d.PM
}

// flexibleDayPeriod is ICU's "B": noon at exactly 12:00 where the
// language has a name for it, else the period the hour falls in ("in
// the morning"), else AM or PM.
func (d *localeData) flexibleDayPeriod(hour int, pastTheHour bool) string {
	f := d.Flexible
	if f == nil {
		return d.dayPeriod(hour)
	}
	if hour == 12 && !pastTheHour && f.Noon != "" {
		return f.Noon
	}
	if name := f.Hours[hour]; name != "" {
		return name
	}
	return d.dayPeriod(hour)
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// unquote is a pattern's literal text: 'at' is at, ” is '.
func unquote(s string) string {
	if !strings.ContainsRune(s, '\'') {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\'' {
			b.WriteByte(s[i])
			continue
		}
		if i+1 < len(s) && s[i+1] == '\'' {
			b.WriteByte('\'')
			i++
			continue
		}
		for i++; i < len(s) && s[i] != '\''; i++ {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// pad is n with at least width digits, in the locale's digits.
func (r Reader) pad(n, width int) string {
	s := strconv.Itoa(n)
	for len(s) < width {
		s = "0" + s
	}
	return r.loc.localDigits(s)
}

// localDigits swaps ASCII digits for the locale's.
func (d *localeData) localDigits(s string) string {
	if d.digits[0] == "0" {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= '0' && c <= '9' {
			b.WriteString(d.digits[c-'0'])
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}
