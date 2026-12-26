package users

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The rows of one account in the tables that hold it, for the export and
// the erasure of its personal data (personaldata.go). The tables come in
// variants (the console's and the signal server's) and some only exist
// once a feature ran, so every statement asks first whether its table and
// columns are there: on PostgreSQL a failed statement would end the
// transaction the erasure runs in.

// columns knows which tables and columns the database has.
type columns struct {
	q     store.Querier
	known map[string]bool
	// err is why a look failed. From then on nothing is there and every
	// read and write through columns returns it: a table that could not be
	// looked at must not pass for one that is missing.
	err error
}

func newColumns(q store.Querier) *columns {
	return &columns{q: q, known: map[string]bool{}}
}

// has reports whether the table has all the columns; with none, whether
// the table exists. After a look that failed it is false (columns.err).
func (c *columns) has(ctx context.Context, table string, cols ...string) bool {
	if len(cols) == 0 {
		cols = []string{""}
	}
	for _, col := range cols {
		if c.err != nil {
			return false
		}
		key := table + "." + col
		ok, seen := c.known[key]
		if !seen {
			ok = c.look(ctx, table, col)
			c.known[key] = ok
		}
		if !ok {
			return false
		}
	}
	return true
}

func (c *columns) look(ctx context.Context, table, column string) bool {
	var n int64
	var err error
	if c.q.Dialect() == store.Postgres {
		query := `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = ?`
		args := []any{table}
		if column != "" {
			query += ` AND column_name = ?`
			args = append(args, column)
		}
		err = c.q.QueryRow(ctx, query, args...).Scan(&n)
	} else {
		query := `SELECT COUNT(*) FROM pragma_table_info(?)`
		args := []any{table}
		if column != "" {
			query += ` WHERE name = ?`
			args = append(args, column)
		}
		err = c.q.QueryRow(ctx, query, args...).Scan(&n)
	}
	if err != nil {
		c.err = fmt.Errorf("look for %s: %w", table, err)
	}
	return err == nil && n > 0
}

// secretColumn names the columns an export never holds: password and
// token hashes, the authenticator app's secret, recovery codes, passkey
// credentials and handles, session ids and their data, sealed secrets and
// binary data.
var secretColumn = regexp.MustCompile(`(?i)(_hash$|^hash$|secret|recovery|^token$|credential|^record$|^handle$|^sid$|session_json|^data$|sealed|^password$)`)

// row is one row of a table as the export writes it: column to value.
type row = map[string]any

// readRows reads the rows of a query without the secret columns. Text the
// driver hands over as bytes becomes text; bytes that are no text are
// left out, like the secrets.
func readRows(ctx context.Context, q store.Querier, query string, args ...any) ([]row, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []row{}
	for rows.Next() {
		values := make([]any, len(names))
		ptrs := make([]any, len(names))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		r := row{}
		for i, name := range names {
			if secretColumn.MatchString(name) {
				continue
			}
			v, ok := exportValue(values[i])
			if ok {
				r[name] = v
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// exportValue is a value of a row as JSON takes it.
func exportValue(v any) (any, bool) {
	switch x := v.(type) {
	case []byte:
		if !utf8.Valid(x) {
			return nil, false
		}
		return string(x), true
	case time.Time:
		return x.UTC().Format(time.RFC3339), true
	case sql.RawBytes:
		return string(x), true
	}
	return v, true
}

// tableRows reads the rows of table where the condition holds, when the
// table has the columns the condition names; none when it hasn't.
func tableRows(ctx context.Context, c *columns, table, where string, need []string, args ...any) ([]row, error) {
	if !c.has(ctx, table, need...) {
		return []row{}, c.err
	}
	out, err := readRows(ctx, c.q, `SELECT * FROM `+table+` WHERE `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	return out, nil
}

// count counts the rows of table where the condition holds; 0 when the
// table lacks the columns.
func (c *columns) count(ctx context.Context, table, where string, need []string, args ...any) (int64, error) {
	if !c.has(ctx, table, need...) {
		return 0, c.err
	}
	var n int64
	if err := c.q.QueryRow(ctx, `SELECT COUNT(*) FROM `+table+` WHERE `+where, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count %s: %w", table, err)
	}
	return n, nil
}

// exec runs a statement on table when it has the columns; it answers the
// rows it changed.
func (c *columns) exec(ctx context.Context, table string, need []string, query string, args ...any) (int64, error) {
	if !c.has(ctx, table, need...) {
		return 0, c.err
	}
	res, err := c.q.Exec(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", table, err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// nameRef is a column that names an account by its username, in a row
// the account made, changed or handled: a saved report, an alert rule, a
// device's owner. The export counts them, and the erasure puts
// erasedName in their place.
type nameRef struct{ table, column string }

// prefixedRef is a nameRef whose column holds the name after a prefix
// ("schedule:<name>" for what a fleet schedule did for the account); the
// erasure keeps the prefix.
type prefixedRef struct {
	nameRef
	prefix string
}

// value is what the column holds for the name.
func (r prefixedRef) value(name string) string { return r.prefix + name }

// scheduleRefs are the columns that name the account a fleet workflow's
// schedule ran for (#502).
var scheduleRefs = []prefixedRef{
	{nameRef{"fleet_tasks", "created_by"}, fleetSchedulePrefix},
	{nameRef{"fleet_workflow_runs", "started_by"}, fleetSchedulePrefix},
}

// allNameRefs are nameRefs without a prefix, then scheduleRefs.
func allNameRefs() []prefixedRef {
	out := make([]prefixedRef, 0, len(nameRefs)+len(scheduleRefs))
	for _, ref := range nameRefs {
		out = append(out, prefixedRef{nameRef: ref})
	}
	return append(out, scheduleRefs...)
}

// nameRefs are the columns besides tickets, chat, sessions and the audit
// log that name an account by its username. Tables and columns a
// database lacks are passed over.
var nameRefs = []nameRef{
	{"saved_reports", "created_by"},
	{"studio_flows", "created_by"},
	{"alert_rules", "created_by"},
	{"alert_history", "acknowledged_by"},
	{"remote_commands", "created_by"},
	{"pending_registrations", "approved_by"},
	{"help_requests", "handled_by"},
	{"recording_rules", "updated_by"},
	{"recording_recordings", "hold_by"},
	{"device_tokens", "created_by"},
	{"org_address_books", "updated_by"},
	{"org_peer_credentials", "updated_by"},
	{"device_signin", "updated_by"},
	{"headless_devices", "updated_by"},
	{"resource_policies", "updated_by"},
	{"remote_targets", "created_by"},
	{"device_passwords", "set_by"},
	{"device_password_policies", "updated_by"},
	{"fleet_tasks", "created_by"},
	{"fleet_tasks", "updated_by"},
	{"fleet_workflows", "created_by"},
	{"fleet_workflows", "updated_by"},
	{"fleet_workflow_runs", "started_by"},
	{"site_enrollment_tokens", "created_by"},
	{"integration_targets", "created_by"},
	{"password_links", "created_by"},
	{"email_changes", "created_by"},
	{"admin_tokens", "revoked_by"},
	{"chat_groups", "created_by"},
	{"device_connection_mode_commands", "operator_name"},
	{"server_events", "actor"},
	{"server_events", "target"},
}

// fleetSchedulePrefix starts the name of the account a fleet schedule
// ran for (api.fleetSchedulePrefix).
const fleetSchedulePrefix = "schedule:"

// erasedName stands in the records that stay for an erased account's
// name. The console shows it in the viewer's language
// (users.erased_account); it is no name an account can have.
const erasedName = "Erased account"
