// Package auditlog writes the console's audit trail, the audit_log table,
// and holds the helpers that keep names and secrets out of it and out of
// log lines.
//
// # Writing an entry
//
// Write is for the common call, a user id from the session with a text and
// an address; WriteEntry is for the rest. A nil UserID, Details or IP
// stores NULL, and PostgreSQL refuses a user id that has no account.
// testdata/rows.json has the rows the Node console left on SQLite and on
// PostgreSQL.
//
// The database sets id and created_at: the text "YYYY-MM-DD HH:MM:SS" in
// UTC on SQLite, a timestamptz on PostgreSQL.
//
// PostgreSQL refuses a text with a NUL character in it; SQLite stores it.
// Bytes that are not UTF-8 are stored as U+FFFD on both, which is what a
// JavaScript string holds in their place.
//
// A failed write is an error for the caller. Whether it fails the request
// is the route's choice: most Node routes ignore it, some answer 500.
//
// # The hash chain
//
// Every entry is sealed into a hash chain (chain.go): it gets the next
// chain number, the hash of the entry before it and its own SHA-256 over
// its content and that hash, in one transaction with its insert, under a
// lock all instances share. Rows written another way are sealed in the
// order of their id the next time anything is sealed. Verify walks the
// chain and names the first entry that doesn't fit; Prune deletes the
// oldest entries only and keeps the last deleted entry's number and hash
// as the anchor, so retention doesn't break the check. RetentionDays is
// the setting both the audit log and the server events are kept by.
//
// # Redaction
//
// RedactDetails, RedactUsername, SanitizeLogValue and SensitiveDetailKey
// clean a text for the audit trail and the log lines. testdata/vectors.json
// holds the recorded answers for a few thousand inputs.
package auditlog
