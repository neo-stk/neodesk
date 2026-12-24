package db

import "time"

// AuditRecord is what a device's report says about itself: the id the app gave
// it, and when it happened if the app held it back.
//
// The app repeats a report it got no answer to, and holds reports back while it
// can't seal them. The id is unique per computer and table, so a report is
// stored once however late a repeat comes. Reports without one (stock RustDesk)
// are stored each time.
type AuditRecord struct {
	// ID is "" for a report without one.
	ID string
	// At is when a report the app held back happened, zero for one that came
	// at once. It is then the row's created_at, and received_at says when the
	// report came.
	At time.Time
}

// auditRecordIndexes make the ids unique, on both databases.
var auditRecordIndexes = []string{
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_audit_conn_record ON audit_connections(host_id, record_id) WHERE record_id IS NOT NULL`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_audit_files_record ON audit_files(host_id, record_id) WHERE record_id IS NOT NULL`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_audit_alarms_record ON audit_alarms(host_id, record_id) WHERE record_id IS NOT NULL`,
}

// values are record_id, created_at (NULL for now) and received_at of a report
// that arrives now.
func (r AuditRecord) values(postgres bool, now time.Time) []any {
	id, at, received := any(nil), any(nil), any(nil)
	if r.ID != "" {
		id = r.ID
	}
	if !r.At.IsZero() {
		at, received = SessionStamp(postgres, r.At), SessionStamp(postgres, now)
	}
	return []any{id, at, received}
}

// time is when the report happened.
func (r AuditRecord) time(now time.Time) time.Time {
	if r.At.IsZero() {
		return now
	}
	return r.At
}
