package humanize

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// scaled is one step of a decimal unit ladder.
type scaled struct {
	unit     string // CLDR unit name, or a fixed label
	size     float64
	fraction int  // fraction digits at most
	fixed    bool // unit is a label written after the number, not a CLDR unit
}

// Sizes are decimal (1 kB = 1000 B): no decimals for B and kB, at most
// one from MB up (STANDARD.md section 5).
var sizeUnits = []scaled{
	{"B", 1, 0, true},
	{"kilobyte", 1e3, 0, false},
	{"megabyte", 1e6, 1, false},
	{"gigabyte", 1e9, 1, false},
	{"terabyte", 1e12, 1, false},
}

// Network rates are bits per second, labels fixed text (decision 5 of
// the standard: Intl's names are uneven).
var bitRateUnits = []scaled{
	{"bit/s", 1, 0, true},
	{"kbit/s", 1e3, 0, true},
	{"Mbit/s", 1e6, 1, true},
	{"Gbit/s", 1e9, 1, true},
}

// Bytes is a size in bytes with decimal units: "512 B", "742 kB",
// "1.5 GB" (en), "1,5 Go" (fr). Negative sizes give "".
func (r Reader) Bytes(n int64) string {
	return r.scale(float64(n), sizeUnits)
}

// BitRate is a network rate in bits per second: "850 kbit/s",
// "12.5 Mbit/s".
func (r Reader) BitRate(bitsPerSecond float64) string {
	return r.scale(bitsPerSecond, bitRateUnits)
}

func (r Reader) scale(v float64, ladder []scaled) string {
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return ""
	}
	i := 0
	for i+1 < len(ladder) && v >= ladder[i+1].size {
		i++
	}
	for {
		u := ladder[i]
		dec, _, _ := floatDecimal(v / u.size)
		intPart, _ := roundDecimal(dec, 0, u.fraction)
		// 999,999 bytes round to "1,000 kB": write "1 MB" instead.
		if len(intPart) > 3 && i+1 < len(ladder) {
			i++
			continue
		}
		if u.fixed {
			return r.Number(v/u.size, u.fraction) + " " + u.unit
		}
		return r.unit(u.unit, v/u.size, u.fraction)
	}
}

// unit is v in a CLDR unit's short form, Intl style unit with
// unitDisplay short: "1.5 GB", "2 hr", "3 days".
func (r Reader) unit(name string, v float64, maxFraction int) string {
	d := r.loc
	dec, neg, ok := floatDecimal(v)
	if !ok {
		return ""
	}
	intPart, frac := roundDecimal(dec, 0, maxFraction)
	patterns := d.Units[name]
	pattern, ok := patterns[d.plurals.category(intPart, frac)]
	if !ok {
		pattern = patterns["other"]
	}
	return strings.Replace(pattern, "{0}", d.formatDecimal(&d.decimal, dec, neg, 0, maxFraction, numberSymbols{}), 1)
}

// Duration is elapsed or remaining time as its largest unit and the next
// one when that isn't zero, in short unit names joined by a space:
// "2 hr 5 min", "3 days 4 hr" (en), "2 Std. 5 Min." (de). It counts whole
// seconds; under a second is "0 sec". The words are in the console
// language, whatever the Formats locale. Negative durations give "".
func (r Reader) Duration(d time.Duration) string {
	if d < 0 {
		return ""
	}
	words := Reader{loc: r.words}
	s := int64(d.Round(time.Second) / time.Second)
	parts := []struct {
		unit string
		n    int64
	}{
		{"day", s / 86400},
		{"hour", s % 86400 / 3600},
		{"minute", s % 3600 / 60},
		{"second", s % 60},
	}
	for i, p := range parts {
		if p.n == 0 {
			continue
		}
		text := words.unit(p.unit, float64(p.n), 0)
		if i+1 < len(parts) && parts[i+1].n != 0 {
			text += " " + words.unit(parts[i+1].unit, float64(parts[i+1].n), 0)
		}
		return text
	}
	return words.unit("second", 0, 0)
}

// Millis is a duration that is often under a second, such as how long a
// receiver took to answer: under a second in whole milliseconds ("8 ms"),
// from a second up as Duration. Negative durations give "".
func (r Reader) Millis(d time.Duration) string {
	if d < 0 {
		return ""
	}
	if ms := d.Round(time.Millisecond) / time.Millisecond; ms < 1000 {
		return r.unit("millisecond", float64(ms), 0)
	}
	return r.Duration(d)
}

// ZoneLabel is the name of t's zone, for a time shown in a zone the
// reader may not assume: its abbreviation ("CET", "UTC") or, where the
// zone has none, the offset from UTC ("UTC+3", "UTC-3:30").
func ZoneLabel(t time.Time) string {
	name, offset := t.Zone()
	if name != "" && name[0] != '+' && name[0] != '-' && name != "Local" {
		return name
	}
	if offset == 0 {
		return "UTC"
	}
	sign := "+"
	if offset < 0 {
		sign, offset = "-", -offset
	}
	label := "UTC" + sign + strconv.Itoa(offset/3600)
	if m := offset % 3600 / 60; m != 0 {
		label += ":" + strconv.Itoa(m/10) + strconv.Itoa(m%10)
	}
	return label
}

// ZoneLabel is ZoneLabel of t in the reader's zone.
func (r Reader) ZoneLabel(t time.Time) string {
	return ZoneLabel(t.In(r.zone))
}
