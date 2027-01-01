package httpx

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// TimeFormatHint names the form the API takes and gives for an instant. A
// request with a time in another form is refused with it.
const TimeFormatHint = "RFC 3339 with a time zone, like 2026-12-02T14:03:05.123Z"

// TimeExample is an instant in the form the API takes and gives, for
// messages that name the form.
const TimeExample = "2026-12-02T14:03:05.123Z"

// ErrTimeFormat is the error for a time in a request that is not RFC 3339
// with a time zone.
var ErrTimeFormat = errors.New("time must be " + TimeFormatHint)

// ISOTime formats t the way the API writes every instant: RFC 3339 in UTC
// with milliseconds and Z, "2026-12-02T14:03:05.123Z", as JavaScript's
// Date.toISOString does. What is left after the last full millisecond is
// dropped, never rounded up. A year outside 0 to 9999 is written with a
// sign and six digits, as toISOString does.
func ISOTime(t time.Time) string {
	t = t.UTC()
	if y := t.Year(); y < 0 || y > 9999 {
		sign := '+'
		if y < 0 {
			sign, y = '-', -y
		}
		return fmt.Sprintf("%c%06d%s", sign, y, t.Format("-01-02T15:04:05.000Z"))
	}
	return t.Format("2006-01-02T15:04:05.000Z")
}

// Time is an instant in the API: JSON as ISOTime writes it, null when the
// Time is zero. It reads RFC 3339 with any offset from JSON and keeps the
// instant in UTC; text without a zone is refused (ErrTimeFormat).
//
// As a column it reads what the databases hold (a driver time, SQLite text
// with or without a zone), so a row reads the same on SQLite and
// PostgreSQL, and it writes the time.Time.
type Time struct {
	time.Time
}

// TimeOf is t as an API time. The zero time stays zero and is null.
func TimeOf(t time.Time) Time {
	if t.IsZero() {
		return Time{}
	}
	return Time{t.UTC()}
}

// TimePtr is the API time of *t, nil for nil.
func TimePtr(t *time.Time) *Time {
	if t == nil {
		return nil
	}
	v := TimeOf(*t)
	return &v
}

// UnixTime is the API time of Unix seconds; 0 and less is zero (null).
func UnixTime(sec int64) Time {
	if sec <= 0 {
		return Time{}
	}
	return Time{time.Unix(sec, 0).UTC()}
}

// UnixMilliTime is the API time of Unix milliseconds; 0 and less is zero
// (null).
func UnixMilliTime(ms int64) Time {
	if ms <= 0 {
		return Time{}
	}
	return Time{time.UnixMilli(ms).UTC()}
}

// StoredTime reads time text from a database column (see ParseStoredTime)
// as an API time; text that is no time is zero (null).
func StoredTime(text string) Time {
	t, ok := ParseStoredTime(text)
	if !ok {
		return Time{}
	}
	return Time{t}
}

// MarshalJSON implements json.Marshaler.
func (t Time) MarshalJSON() ([]byte, error) {
	if t.IsZero() {
		return []byte("null"), nil
	}
	b := make([]byte, 0, 26)
	b = append(b, '"')
	b = append(b, ISOTime(t.Time)...)
	return append(b, '"'), nil
}

// UnmarshalJSON implements json.Unmarshaler.
func (t *Time) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*t = Time{}
		return nil
	}
	s, err := strconv.Unquote(string(b))
	if err != nil {
		return ErrTimeFormat
	}
	v, err := ParseTime(s)
	if err != nil {
		return err
	}
	*t = Time{v}
	return nil
}

// String is the JSON text without quotes, "" for zero.
func (t Time) String() string {
	if t.IsZero() {
		return ""
	}
	return ISOTime(t.Time)
}

// Std is the time.Time behind t, nil for nil.
func (t *Time) Std() *time.Time {
	if t == nil {
		return nil
	}
	v := t.Time
	return &v
}

// Scan implements sql.Scanner.
func (t *Time) Scan(src any) error {
	*t = Time{}
	switch v := src.(type) {
	case nil:
		return nil
	case time.Time:
		*t = TimeOf(v)
		return nil
	case string:
		return t.scanText(v)
	case []byte:
		return t.scanText(string(v))
	}
	return fmt.Errorf("httpx: cannot scan %T into httpx.Time", src)
}

// scanText reads stored time text. Text that is no time, which older
// releases stored as a client sent it, reads as unset, as store.Time and
// StoredTime read it: one such row must not fail a whole read.
func (t *Time) scanText(s string) error {
	if v, ok := ParseStoredTime(s); ok {
		*t = Time{v}
	}
	return nil
}

// Value implements driver.Valuer: the time.Time, as a time.Time field
// wrote it.
func (t Time) Value() (driver.Value, error) {
	return t.Time, nil
}

// ParseTime reads an instant from a request: RFC 3339 with a zone ("Z" or
// an offset), with or without a fraction of a second. The instant comes
// back in UTC. Text without a zone, a date alone and anything else is
// refused with ErrTimeFormat.
func ParseTime(s string) (time.Time, error) {
	// RFC 3339 allows a lower-case t and z; Go reads the upper-case ones.
	s = strings.ToUpper(strings.TrimSpace(s))
	if len(s) < len("2006-01-02T15:04:05Z") || s[10] != 'T' {
		return time.Time{}, ErrTimeFormat
	}
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, ErrTimeFormat
	}
	return v.UTC(), nil
}

// storedTimeFormats are the forms of time text in the databases: SQLite's
// datetime('now') with and without a fraction, RFC 3339, and PostgreSQL's
// text form of a timestamp.
var storedTimeFormats = []string{
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999Z07",
	"2006-01-02T15:04:05.999999999Z07",
}

// ParseStoredTime reads time text as a database column holds it. Text
// without a zone is UTC, which is what SQLite's datetime('now') writes.
func ParseStoredTime(text string) (time.Time, bool) {
	for _, layout := range storedTimeFormats {
		if t, err := time.Parse(layout, text); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// MilliTime is an instant kept as Unix milliseconds, as many tables hold
// it, that is an API time in JSON: ISOTime, null for 0. It reads RFC 3339
// with any offset from JSON, like Time.
type MilliTime int64

// MilliTimeOf is t in Unix milliseconds, 0 for the zero time.
func MilliTimeOf(t time.Time) MilliTime {
	if t.IsZero() {
		return 0
	}
	return MilliTime(t.UnixMilli())
}

// Time is the instant, the zero time for 0.
func (m MilliTime) Time() time.Time {
	if m == 0 {
		return time.Time{}
	}
	return time.UnixMilli(int64(m)).UTC()
}

// MarshalJSON implements json.Marshaler.
func (m MilliTime) MarshalJSON() ([]byte, error) {
	return UnixMilliTime(int64(m)).MarshalJSON()
}

// UnmarshalJSON implements json.Unmarshaler.
func (m *MilliTime) UnmarshalJSON(b []byte) error {
	var t Time
	if err := t.UnmarshalJSON(b); err != nil {
		return err
	}
	*m = MilliTimeOf(t.Time)
	return nil
}

// TextPtr is a text as a JSON member that is null when it is empty.
func TextPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ParseTimeOrDay reads an RFC 3339 time or a date; a date is the start of
// that UTC day, or with end its last millisecond.
func ParseTimeOrDay(v string, end bool) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		if end {
			t = t.Add(24*time.Hour - time.Millisecond)
		}
		return t, true
	}
	return time.Time{}, false
}
