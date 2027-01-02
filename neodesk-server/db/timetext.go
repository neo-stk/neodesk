package db

import (
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

// The text a time is written as into a TEXT column, so the rows a statement
// compares (with datetime('now') or with each other) keep one form. They
// are read back through httpx.Time, which takes either form.

// sqliteText is t as SQLite's datetime('now') writes it, "2026-12-02
// 14:03:05" in UTC; "" when t is unset.
func sqliteText(t httpx.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04:05")
}

// rfc3339Text is t as RFC 3339 in UTC with whole seconds, as the fleet
// tables hold times; "" when t is unset.
func rfc3339Text(t httpx.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// rfc3339NanoText is t as RFC 3339 in UTC with the fraction it has, as a
// device sends a sample's time; "" when t is unset.
func rfc3339NanoText(t httpx.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}
