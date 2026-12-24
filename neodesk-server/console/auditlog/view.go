package auditlog

import (
	"context"
	"encoding/json"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// View is the entries of the audit log an account may read. Every place
// that shows entries to an account reads them through it (Where).
//
// An account that sees every device sees every entry. One that is limited
// to some devices sees the entries it wrote, those about its own account,
// and those about a device it sees now. It goes by the entry's own columns
// and never by its text: an entry about no device, about several, about a
// deleted one or from before entries had a device stays hidden.
//
// The zero View sees nothing.
type View struct {
	// All sees every entry.
	All bool
	// UserID is the account, 0 for none.
	UserID int64
	// Account is the account's name, and Since when it was made: the
	// server's own events know accounts by name (Server).
	Account string
	Since   time.Time
	// Devices are the devices a limited account sees.
	Devices []string
}

// Limited reports whether the view hides entries.
func (v View) Limited() bool { return !v.All }

// Server is the view for the server's own events and the apps' reports; nil
// for a view of everything.
func (v View) Server() *db.AuditView {
	if v.All {
		return nil
	}
	return &db.AuditView{Account: v.Account, Since: v.Since, Devices: v.Devices}
}

// Context is ctx for a call to the API server that reads those two for the
// view.
func (v View) Context(ctx context.Context) context.Context {
	return db.WithAuditView(ctx, v.Server())
}

// Where is the condition on audit_log under the name table that keeps the
// view's entries, with its arguments; "" for a view of everything.
func (v View) Where(ctx context.Context, sdb *store.DB, table string) (string, []any) {
	if v.All {
		return "", nil
	}
	own := "(" + table + ".user_id = ? OR " + table + ".target_user_id = ?"
	args := []any{v.UserID, v.UserID}
	if v.UserID == 0 {
		own, args = "(1 = 0", nil
	}
	// A log without the chain's columns has no entry with a device
	if len(v.Devices) > 0 && isChained(ctx, sdb) {
		ids, _ := json.Marshal(v.Devices)
		own += " OR " + table + ".chain_device " + sdb.Pick("IN (SELECT value FROM json_each(?))", "= ANY(ARRAY(SELECT jsonb_array_elements_text(?::jsonb)))")
		args = append(args, string(ids))
	}
	return own + ")", args
}

// And is Where to add to a statement that has a WHERE clause.
func (v View) And(ctx context.Context, sdb *store.DB, table string) (string, []any) {
	where, args := v.Where(ctx, sdb, table)
	if where == "" {
		return "", nil
	}
	return " AND " + where, args
}
