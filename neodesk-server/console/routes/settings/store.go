package settings

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/console/reports"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/anylist"
)

// auditLogs is getAuditLogs(limit, offset): the newest entries of the
// audit log after the offset newest, with the name of the account and its
// display name (first and last name, "" for none), as the JSON of the
// rows the drivers returned. limit is bound as the driver bound the
// JavaScript number, so a negative limit lists everything on SQLite and
// fails on PostgreSQL, and a limit beyond 64 bits fails on both.
func auditLogs(ctx context.Context, db *store.DB, view auditlog.View, limit, offset float64) (json.RawMessage, error) {
	where, seen := auditFilter{}.where(ctx, db, view)
	args, err := jsbind.Args(db.Dialect(), 2, jsbind.Number(limit), jsbind.Number(offset))
	if err != nil {
		return nil, fmt.Errorf("bind the audit log limit: %w", err)
	}
	rows, err := reports.SelectRows(ctx, db, nil, `
                SELECT a.id, a.user_id, a.action, a.details, a.ip_address, a.created_at, u.username,
                       `+people.FullNameSQL("u")+` AS display_name FROM audit_log a
                LEFT JOIN users u ON a.user_id = u.id`+where+`
                ORDER BY a.created_at DESC LIMIT ? OFFSET ?
            `, append(seen, args...)...)
	if err != nil {
		return nil, fmt.Errorf("read the audit log: %w", err)
	}
	if view.Limited() {
		var total int64
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM audit_log a`+where, seen...).Scan(&total); err != nil {
			return nil, fmt.Errorf("count the audit log: %w", err)
		}
		kit.NumberEntries(view, rows, float64(total-int64(offset)))
	}
	return reports.Stringify(anylist.Of(rows)), nil
}
