package auditlog

import (
	"context"
	"database/sql"
	"fmt"
)

// A repair of the database empties an audit log that can't be read. The
// numbers of the lost entries are never given again: audit_refs still names
// them, and a restore can bring entries back (package backup). The repair
// notes the last number that can have been used in audit_chain, in a row
// after the one of the retention, and the entries go on after it. Verify
// takes such a gap for what it is and names it (Report.Gaps).

// Gap is a place where a repair emptied the log: the entry after it follows
// Link instead of the entry before it.
type Gap struct {
	Link
	// At is when the database was repaired, in Unix milliseconds.
	At int64 `json:"repaired_ms"`
}

// firstGap is the id of the first row of audit_chain that is a gap; 1 is the
// retention's anchor.
const firstGap = 2

// lastUsed are the places that know a chain number. The log's own counter
// does too: every entry has an id of its own, so no more were sealed.
var lastUsed = []string{
	`SELECT seq FROM sqlite_sequence WHERE name = 'audit_log'`,
	`SELECT MAX(seq) FROM audit_refs`,
	`SELECT MAX(anchor_seq) FROM audit_chain`,
}

// NoteGap writes down that the audit log of a SQLite database was emptied by
// a repair. It fails when a place that knows the last number can't be read.
func NoteGap(ctx context.Context, db *sql.DB, atMS int64) error {
	var last int64
	for _, query := range lastUsed {
		var seq sql.NullInt64
		if err := db.QueryRowContext(ctx, query).Scan(&seq); err != nil && err != sql.ErrNoRows {
			return fmt.Errorf("the last number of the audit log: %w", err)
		}
		last = max(last, seq.Int64)
	}
	var id int64
	if err := db.QueryRowContext(ctx, `SELECT MAX(COALESCE(MAX(id), 0) + 1, ?) FROM audit_chain`, firstGap).Scan(&id); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `INSERT INTO audit_chain (id, anchor_seq, anchor_hash, updated_ms) VALUES (?, ?, ?, ?)`,
		id, last, hashOf("neodesk-audit-repair", last, atMS), atMS)
	return err
}

// gaps are the gaps repairs left, by the number before the first entry
// after them.
func gaps(ctx context.Context, q interface {
	Query(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}) (map[int64]Gap, error) {
	rows, err := q.Query(ctx, `SELECT anchor_seq, anchor_hash, updated_ms FROM audit_chain WHERE id >= ? ORDER BY id`, firstGap)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]Gap{}
	for rows.Next() {
		var g Gap
		if err := rows.Scan(&g.Seq, &g.Hash, &g.At); err != nil {
			return nil, err
		}
		out[g.Seq] = g
	}
	return out, rows.Err()
}
