package auditlog

import (
	"context"
	"encoding/json"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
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
	// Devices are the devices a limited account sees.
	Devices []string
}

// Limited reports whether the view hides entries.
func (v View) Limited() bool { return !v.All }

// Where is the condition on audit_log under the name table that keeps the
// view's entries, with its arguments; "" for a view of everything.
func (v View) Where(ctx context.Context, db *store.DB, table string) (string, []any) {
	if v.All {
		return "", nil
	}
	own := "(" + table + ".user_id = ? OR " + table + ".target_user_id = ?"
	args := []any{v.UserID, v.UserID}
	if v.UserID == 0 {
		own, args = "(1 = 0", nil
	}
	// A log without the chain's columns has no entry with a device
	if len(v.Devices) > 0 && isChained(ctx, db) {
		ids, _ := json.Marshal(v.Devices)
		own += " OR " + table + ".chain_device IN (SELECT " + db.Pick("value FROM json_each(?)", "jsonb_array_elements_text(?::jsonb)") + ")"
		args = append(args, string(ids))
	}
	return own + ")", args
}

// And is Where to add to a statement that has a WHERE clause.
func (v View) And(ctx context.Context, db *store.DB, table string) (string, []any) {
	where, args := v.Where(ctx, db, table)
	if where == "" {
		return "", nil
	}
	return " AND " + where, args
}
