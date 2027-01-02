package storetest

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// The formats standard changed every time the API answers to RFC 3339 UTC
// with milliseconds. The tests that compare the console with what the
// Node console answered turn Node's times into that form with APITimes.

// sqliteTimeValue is a JSON string that holds a time as SQLite writes it,
// without a zone: "2026-12-02 14:03:05".
// It may stand in JSON inside a JSON string, its quotes escaped.
var sqliteTimeValue = regexp.MustCompile(`(\\?")([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?)(\\?")`)

// timeMember is a member of a JSON object with a text value.
var timeMember = regexp.MustCompile(`"([A-Za-z_]+)":"((?:[^"\\]|\\.)*)"`)

// APITimes is a JSON text of Node with its times as the API writes them
// now: a string that held SQLite's text, which is UTC, holds RFC 3339 UTC
// with milliseconds, and a time column (store.IsTimeColumn) whose text is
// no time and no date is null.
func APITimes(body string) string {
	return timeMember.ReplaceAllStringFunc(SQLiteTimes(body), func(m string) string {
		parts := timeMember.FindStringSubmatch(m)
		if !store.IsTimeColumn(parts[1]) || strings.HasPrefix(parts[2], "<") {
			// a mark a test puts for a time of the run stays
			return m
		}
		if _, ok := store.ParseTime(parts[2]); ok {
			return m
		}
		if _, err := time.Parse(time.DateOnly, parts[2]); err == nil {
			return m
		}
		return `"` + parts[1] + `":null`
	})
}

// SQLiteTimes is APITimes for an answer that passes on what another
// server sent: only SQLite's time text becomes RFC 3339 UTC with
// milliseconds.
func SQLiteTimes(body string) string {
	// replay.Normalize's mark for a time of the run in SQLite's form
	body = strings.ReplaceAll(body, "<now, SQLite form>", "<now, ISO form>")
	return sqliteTimeValue.ReplaceAllStringFunc(body, func(m string) string {
		parts := sqliteTimeValue.FindStringSubmatch(m)
		at, ok := store.ParseTime(parts[2])
		if !ok || parts[1] != parts[3] {
			return m
		}
		return parts[1] + httpx.ISOTime(at) + parts[3]
	})
}

// MillisTimes turns the members of the names whose values are Unix
// milliseconds into API times, in a JSON text of Node: "createdAt":
// 1767225600300 is "createdAt":"2026-01-01T00:00:00.300Z", and 0 and less is null.
func MillisTimes(body string, names ...string) string {
	for _, name := range names {
		member := regexp.MustCompile(`"` + regexp.QuoteMeta(name) + `":\s*(-?[0-9]+)`)
		body = member.ReplaceAllStringFunc(body, func(m string) string {
			ms, _ := strconv.ParseInt(member.FindStringSubmatch(m)[1], 10, 64)
			if ms <= 0 {
				return `"` + name + `":null`
			}
			return `"` + name + `":"` + httpx.ISOTime(time.UnixMilli(ms)) + `"`
		})
	}
	return body
}
