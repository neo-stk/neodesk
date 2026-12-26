// Package formatscan holds the scan test that keeps the server's text for
// people on the formats standard: values people read go through package
// humanize, never through hand-made format strings (STANDARD.md in the
// formats notes, section 9), and nothing reads the zone of the process
// (time.Local, .Local()): days and schedules are in the server's time
// zone, package serverzone (section 3). The package has no code; its test
// walks the server's non-test Go source.
//
// A line that formats a machine value on purpose (an HH:MM stored as text,
// an ID in a header) carries the comment "formatscan:ok" with the reason.
package formatscan
