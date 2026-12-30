package automation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicenames"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The queries take request values as they came (jsbind.Value) and bind
// them as the old console's driver for the database did. So a number for
// a text column is stored as "5.0" on SQLite and as "5" on PostgreSQL, a
// list gives SQLite one value per element, and text PostgreSQL cannot read
// as a number fails there and is stored as text on SQLite.

// record is a row as the old console's driver returned it: the columns
// in the order of the table, each with the value that goes into JSON.
//
// On SQLite a column goes out with whatever it holds: a column declared
// INTEGER or REAL can hold fractions and text. On PostgreSQL a time is an
// ISO text with milliseconds, a flag true or false, and condition_value
// the number its column holds: eight bytes since store.Migrate widened
// the Node console's four-byte real (BUGS AE4).
// apiNames are the API names of columns named without the unit of the
// formats standard: a rule's cooldown is cooldown_seconds.
var apiNames = map[string]string{"cooldown_secs": "cooldown_seconds"}

// apiNameOf is the API name of a column.
func apiNameOf(column string) string {
	if name, ok := apiNames[column]; ok {
		return name
	}
	return column
}

// columnOf is the column of a field of a rule's body.
func columnOf(field string) string {
	for column, name := range apiNames {
		if name == field {
			return column
		}
	}
	return field
}

type record struct {
	columns []string
	values  []any // each a json.Marshaler and an sql.Scanner
}

// MarshalJSON writes the row as an object.
func (r record) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, column := range r.columns {
		if i > 0 {
			b.WriteByte(',')
		}
		if name, ok := apiNames[column]; ok {
			column = name
		}
		b.Write(jsjson.AppendQuoted(nil, column))
		b.WriteByte(':')
		value, err := r.values[i].(json.Marshaler).MarshalJSON()
		if err != nil {
			return nil, err
		}
		b.Write(value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// number returns a column as the JavaScript value the old console had for
// it: an id is a number.
func (r record) number(column string) jsbind.Value {
	for i, name := range r.columns {
		if name == column {
			if cell, ok := r.values[i].(*jsbind.Cell); ok {
				return cell.Value()
			}
		}
	}
	return jsbind.Undefined
}

// limit returns the threshold of a rule, which PostgreSQL has as a decimal
// number (row reads that one in its own type).
func (r record) limit() jsbind.Value {
	for i, name := range r.columns {
		if name != "condition_value" {
			continue
		}
		var n float64
		if text, err := r.values[i].(json.Marshaler).MarshalJSON(); err == nil && json.Unmarshal(text, &n) == nil {
			return jsbind.Number(n)
		}
	}
	return jsbind.Undefined
}

// text returns a column as JavaScript prints it inside a text.
func (r record) text(column string) string { return r.number(column).ToString() }

// instant returns a time column's instant; ok is false for NULL, a text
// that is no time, or a column that is no time.
func (r record) instant(column string) (at time.Time, ok bool) {
	for i, name := range r.columns {
		if name != column {
			continue
		}
		switch v := r.values[i].(type) {
		case *store.Time:
			return v.Instant()
		case *jsbind.Cell:
			return store.ParseTime(v.Value().ToString())
		}
	}
	return time.Time{}, false
}

// query is a statement that is put together from parts, with the values
// for its placeholders.
type query struct {
	text   strings.Builder
	values []jsbind.Value
}

// add appends a part and the values of its placeholders.
func (q *query) add(part string, values ...jsbind.Value) {
	q.text.WriteString(part)
	q.values = append(q.values, values...)
}

// args returns the statement and its parameters as the driver bound them.
func (q *query) args(db *store.DB) (string, []any, error) {
	text := q.text.String()
	args, err := jsbind.Args(db.Dialect(), strings.Count(text, "?"), q.values...)
	return text, args, err
}

// exec runs the statement.
func (q *query) exec(ctx context.Context, db *store.DB, doing string) error {
	_, err := q.changed(ctx, db, doing)
	return err
}

// changed runs the statement and returns the number of rows it changed.
func (q *query) changed(ctx context.Context, db *store.DB, doing string) (int64, error) {
	text, args, err := q.args(db)
	var n int64
	if err == nil {
		var result sql.Result
		if result, err = db.Exec(ctx, text, args...); err == nil {
			n, err = result.RowsAffected()
		}
	}
	if err != nil {
		return 0, fmt.Errorf("%s: %w", doing, err)
	}
	return n, nil
}

// rows reads the rows of the statement.
func (q *query) rows(ctx context.Context, db *store.DB, doing string) ([]record, error) {
	text, args, err := q.args(db)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	rows, err := store.Select(ctx, db, text, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	out := []record{}
	for rows.Next() {
		values := make([]any, len(columns))
		for i := range values {
			values[i] = new(jsbind.Cell)
			if store.IsTimeColumnOf(columns[i], types[i].DatabaseTypeName()) {
				values[i] = new(store.Time)
			}
			if !db.IsPostgres() {
				continue
			}
			switch strings.ToUpper(types[i].DatabaseTypeName()) {
			case "TIMESTAMPTZ", "TIMESTAMP", "DATE":
				values[i] = new(store.Time)
			case "INT8", "NUMERIC":
				values[i] = new(store.Int64String)
			case "FLOAT4", "FLOAT8":
				values[i] = new(store.Float)
			}
		}
		if err := rows.Scan(values...); err != nil {
			return nil, fmt.Errorf("%s: %w", doing, err)
		}
		out = append(out, record{columns: columns, values: values})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	return out, nil
}

// row reads the first row of the statement, nil when it has none.
func (q *query) row(ctx context.Context, db *store.DB, doing string) (*record, error) {
	rows, err := q.rows(ctx, db, doing)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// listRules returns every alert rule, the one created last first, and of
// rules created in the same second the one with the higher id. The rows
// the security alerts are written under are no rules and stay out.
func listRules(ctx context.Context, db *store.DB) ([]record, error) {
	var q query
	q.add("SELECT * FROM alert_rules WHERE " + alerts.NotSecurityRule + " ORDER BY created_at DESC, id DESC")
	return q.rows(ctx, db, "list alert rules")
}

// ruleByID returns the rule with the id, nil when there is none.
func ruleByID(ctx context.Context, db *store.DB, id jsbind.Value) (*record, error) {
	var q query
	q.add("SELECT * FROM alert_rules WHERE id = ?", id)
	return q.row(ctx, db, "load alert rule "+id.ToString())
}

// newRule is what a new rule is made from, with the defaults of the route
// filled in already.
type newRule struct {
	Name, Description, ConditionType, ConditionOp, ConditionValue jsbind.Value
	Severity, ScopeDeviceID, CooldownSecs, NotifyEmails           jsbind.Value
	Enabled                                                       bool
	CreatedBy                                                     string
}

// createRule inserts a rule and returns it as it is stored. A condition
// value that is empty text is stored as 0.
func createRule(ctx context.Context, db *store.DB, rule newRule) (*record, error) {
	var q query
	q.add(`INSERT INTO alert_rules (name, description, enabled, condition_type, condition_op, condition_value,
                    severity, scope_device_id, cooldown_secs, notify_emails, created_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rule.Name, rule.Description, flag(db, rule.Enabled),
		rule.ConditionType, rule.ConditionOp, rule.ConditionValue.Or(jsbind.Number(0)),
		rule.Severity, rule.ScopeDeviceID,
		rule.CooldownSecs, rule.NotifyEmails, jsbind.String(rule.CreatedBy))
	return insertRow(ctx, db, &q, "alert_rules", "create alert rule")
}

// insertRow runs the INSERT of q and returns the new row of the table: on
// PostgreSQL through RETURNING, on SQLite read back by its id, so both
// answer with what is stored.
func insertRow(ctx context.Context, db *store.DB, q *query, table, doing string) (*record, error) {
	if db.IsPostgres() {
		q.add(" RETURNING *")
		return q.row(ctx, db, doing)
	}
	text, args, err := q.args(db)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	id, err := db.Insert(ctx, text, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	var read query
	read.add("SELECT * FROM "+table+" WHERE id = ?", jsbind.Number(float64(id)))
	return read.row(ctx, db, doing)
}

// change is one column an update sets.
type change struct {
	column string
	value  jsbind.Value
}

// updateRule sets the given columns of a rule and the time of the change.
// Without changes it does nothing.
func updateRule(ctx context.Context, db *store.DB, id jsbind.Value, changes []change) error {
	if len(changes) == 0 {
		return nil
	}
	var q query
	q.add("UPDATE alert_rules SET ")
	for _, c := range changes {
		q.add(c.column+" = ?, ", c.value)
	}
	q.add("updated_at = "+store.NowSQL(db.Dialect())+" WHERE id = ?", id)
	return q.exec(ctx, db, "update alert rule "+id.ToString())
}

// deleteRule removes a rule; the database removes its alerts with it, and
// its pauses, mutes, quiet hours and the marks of its alerts go too.
func deleteRule(ctx context.Context, db *store.DB, id jsbind.Value) error {
	var q query
	q.add("DELETE FROM alert_rules WHERE id = ?", id)
	if err := q.exec(ctx, db, "delete alert rule "+id.ToString()); err != nil {
		return err
	}
	for _, table := range []string{"maintenance_snoozes", "maintenance_quiet_hours", "maintenance_alert_marks", "maintenance_summary_queue"} {
		var del query
		del.add("DELETE FROM "+table+" WHERE rule_id = ?", jsbind.Number(id.ToNumber()))
		if err := del.exec(ctx, db, "delete the maintenance rows of alert rule "+id.ToString()); err != nil {
			return err
		}
	}
	if err := alerts.ForgetStretches(ctx, db, int64(id.ToNumber())); err != nil {
		return err
	}
	return alerts.ForgetWazuhRule(ctx, db, int64(id.ToNumber()))
}

// alertFilter narrows the alert history. A text that is
// "" does not filter.
type alertFilter struct {
	DeviceID, Severity string
	// Acknowledged is the flag to look for, undefined for both
	Acknowledged jsbind.Value
	// Limit is the number of rows, from 1 to maxRows
	Limit int
	// Held is "" to leave out the alerts a maintenance window held,
	// "include" to list them with the others and "only" for them alone.
	Held string
	// Scope keeps the alerts about its devices, and those about none
	Scope *access.DeviceScope
}

// listAlerts returns the alert history with the name of each alert's
// rule and its type (rule_type, the condition type) and the name of its
// device, the alert triggered last first. An alert that was not sent gets
// held_by and held_window_id (the maintenance window that held it) or
// quiet: true (recorded in its rule's quiet hours).
func listAlerts(ctx context.Context, db *store.DB, filter alertFilter) ([]record, error) {
	alerts, err := listAlertRows(ctx, db, filter)
	if err != nil || len(alerts) == 0 {
		return alerts, err
	}
	for i := range alerts {
		alerts[i] = withoutNullSource(withReading(alerts[i]))
	}
	return withMarks(ctx, db, withDeviceNames(ctx, db, alerts))
}

// withDeviceNames gives an alert about a device the server has a name for
// device_name.
func withDeviceNames(ctx context.Context, db *store.DB, alerts []record) []record {
	ids := make([]string, len(alerts))
	for i, a := range alerts {
		ids[i] = a.text("device_id")
	}
	names := devicenames.Of(ctx, db, ids)
	for i, a := range alerts {
		if name := names[ids[i]]; name != "" {
			alerts[i] = record{columns: append(append([]string(nil), a.columns...), "device_name"),
				values: append(append([]any(nil), a.values...), jsonText(name))}
		}
	}
	return alerts
}

// withReading gives the column reading (alertreading.Stored, JSON text)
// as an object, so the Alerts tab writes what the rule saw in the
// reader's language (#583). An alert without one (from before the
// column, or from a Node console) has no reading member, as before.
func withReading(a record) record {
	for i, column := range a.columns {
		if column != "reading" {
			continue
		}
		text := ""
		if cell, ok := a.values[i].(*jsbind.Cell); ok {
			if v := cell.Value(); v.IsString() {
				text = v.Str()
			}
		}
		columns := append(append([]string(nil), a.columns[:i]...), a.columns[i+1:]...)
		values := append(append([]any(nil), a.values[:i]...), a.values[i+1:]...)
		if text != "" && json.Valid([]byte(text)) {
			columns = append(columns, "reading")
			values = append(values, json.RawMessage(text))
		}
		return record{columns: columns, values: values}
	}
	return a
}

// withoutNullSource leaves out source, external_id, org_id, ticket_id and
// occurred_at of an alert that has none (an alert of NeoDesk's own rules),
// so its answer is what it was before the columns came. An alert raised from
// Wazuh carries them: source "wazuh", the Wazuh alert's id, the
// organization, the ticket its rule opened and, for one that reached
// NeoDesk late, when it happened.
func withoutNullSource(a record) record {
	out := record{}
	for i, column := range a.columns {
		switch column {
		case "source", "external_id", "org_id", "ticket_id", "occurred_at":
			if value, ok := a.values[i].(json.Marshaler); ok {
				if text, err := value.MarshalJSON(); err == nil && string(text) == "null" {
					continue
				}
			}
		}
		out.columns = append(out.columns, column)
		out.values = append(out.values, a.values[i])
	}
	return out
}

const heldAlerts = "SELECT alert_id FROM maintenance_alert_marks WHERE kind = 'window'"

func listAlertRows(ctx context.Context, db *store.DB, filter alertFilter) ([]record, error) {
	var q query
	q.add("SELECT h.*, r.name as rule_name, r.condition_type as rule_type FROM alert_history h LEFT JOIN alert_rules r ON h.rule_id = r.id WHERE 1=1")
	if filter.DeviceID != "" {
		q.add(" AND h.device_id = ?", jsbind.String(filter.DeviceID))
	}
	if filter.Severity != "" {
		q.add(" AND h.severity = ?", jsbind.String(filter.Severity))
	}
	if !filter.Acknowledged.IsUndefined() {
		q.add(" AND h.acknowledged = ?", filter.Acknowledged)
	}
	switch filter.Held {
	case "":
		q.add(" AND h.id NOT IN (" + heldAlerts + ")")
	case "only":
		q.add(" AND h.id IN (" + heldAlerts + ")")
	}
	if !filter.Scope.Unlimited() {
		ids, err := json.Marshal(append([]string{""}, filter.Scope.IDs()...))
		if err != nil {
			return nil, err
		}
		q.add(" AND COALESCE(h.device_id, '') "+db.Pick("IN (SELECT value FROM json_each(?))", "= ANY(ARRAY(SELECT jsonb_array_elements_text(?::jsonb)))"), jsbind.String(string(ids)))
	}
	q.add(" ORDER BY h.triggered_at DESC LIMIT ?", jsbind.Number(float64(filter.Limit)))
	return q.rows(ctx, db, "list the alert history")
}

// withMarks adds what maintenance_alert_marks says about the alerts.
func withMarks(ctx context.Context, db *store.DB, alerts []record) ([]record, error) {
	var q query
	q.add("SELECT alert_id, kind, window_id, window_name FROM maintenance_alert_marks WHERE kind <> 'mail' AND alert_id IN (0")
	for _, a := range alerts {
		q.add(", ?", a.number("id"))
	}
	q.add(")")
	text, args, err := q.args(db)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, text, args...)
	if err != nil {
		return nil, fmt.Errorf("read the marks of the alerts: %w", err)
	}
	defer rows.Close()
	type mark struct{ kind, windowID, windowName string }
	marks := map[string]mark{}
	for rows.Next() {
		var id int64
		var m mark
		if err := rows.Scan(&id, &m.kind, &m.windowID, &m.windowName); err != nil {
			return nil, err
		}
		marks[strconv.FormatInt(id, 10)] = m
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, a := range alerts {
		m, ok := marks[a.text("id")]
		if !ok {
			continue
		}
		columns := append([]string(nil), a.columns...)
		values := append([]any(nil), a.values...)
		if m.kind == "window" {
			columns = append(columns, "held_by", "held_window_id")
			values = append(values, jsonText(m.windowName), jsonText(m.windowID))
		} else {
			columns = append(columns, "quiet")
			values = append(values, jsonFlag(true))
		}
		alerts[i] = record{columns: columns, values: values}
	}
	return alerts, nil
}

// jsonText is a column that goes out as a text.
type jsonText string

// MarshalJSON implements json.Marshaler.
func (t jsonText) MarshalJSON() ([]byte, error) { return json.Marshal(string(t)) }

// acknowledgeAlert marks the alert as acknowledged by username, now,
// unless it is acknowledged already: the first acknowledgement stays.
// found is false when no alert has the id, changed when this call
// acknowledged it.
func acknowledgeAlert(ctx context.Context, db *store.DB, id jsbind.Value, username string) (found, changed bool, err error) {
	var q query
	q.add("UPDATE alert_history SET acknowledged = "+db.Pick("1", "TRUE")+", acknowledged_by = ?, acknowledged_at = "+store.NowSQL(db.Dialect())+
		" WHERE id = ? AND "+db.Pick("COALESCE(acknowledged, 0) = 0", "NOT COALESCE(acknowledged, FALSE)"),
		jsbind.String(username), id)
	n, err := q.changed(ctx, db, "acknowledge alert "+id.ToString())
	if err != nil || n > 0 {
		return n > 0, n > 0, err
	}
	var exists query
	exists.add("SELECT id FROM alert_history WHERE id = ?", id)
	row, err := exists.row(ctx, db, "load alert "+id.ToString())
	return row != nil, false, err
}

// newCommand is what a command for a device is made from.
type newCommand struct {
	DeviceID    jsbind.Value
	CommandType string
	Payload     string
	CreatedBy   string
}

// createCommand inserts a command that has no fleet task yet, as
// not_delivered, and returns it as it is stored.
func createCommand(ctx context.Context, db *store.DB, command newCommand) (*record, error) {
	var q query
	q.add(`INSERT INTO remote_commands (device_id, command_type, payload, status, created_by)
                VALUES (?, ?, ?, 'not_delivered', ?)`,
		command.DeviceID, jsbind.String(command.CommandType), jsbind.String(command.Payload), jsbind.String(command.CreatedBy))
	return insertRow(ctx, db, &q, "remote_commands", "create remote command")
}

// sendWithTask makes a new command pending as the fleet task it goes to
// its device as, and returns it as it is stored.
func sendWithTask(ctx context.Context, db *store.DB, id jsbind.Value, task int64) (*record, error) {
	var q query
	q.add("UPDATE remote_commands SET status = 'pending', fleet_task_id = ? WHERE id = ?", jsbind.Number(float64(task)), id)
	if err := q.exec(ctx, db, "send remote command "+id.ToString()); err != nil {
		return nil, err
	}
	command, err := commandByID(ctx, db, id)
	if err == nil && command == nil {
		err = sql.ErrNoRows
	}
	return command, err
}

func deleteCommand(ctx context.Context, db *store.DB, id jsbind.Value) error {
	var q query
	q.add("DELETE FROM remote_commands WHERE id = ?", id)
	return q.exec(ctx, db, "delete remote command "+id.ToString())
}

// commandFilter narrows the command list. A text that is
// "" does not filter.
type commandFilter struct {
	DeviceID, Status string
	// Open keeps the list to the commands that have not ended
	Open bool
	// Limited keeps the list to the commands of Devices, the device scope
	// of an account that has a limit
	Limited bool
	Devices []string
	// Limit is the number of rows, from 1 to maxRows
	Limit int
}

// listCommands returns the commands, the one created last first, and of
// commands created in the same second the one with the higher id. A
// command's result is left out, which a device can make as large as the
// fleet keeps a run's output: has_result says whether it has one that is
// not empty.
func listCommands(ctx context.Context, db *store.DB, filter commandFilter) ([]record, error) {
	var q query
	q.add(`SELECT id, device_id, command_type, payload, status, created_by, created_at, executed_at, completed_at, fleet_task_id,
		CASE WHEN result IS NULL OR result = '' THEN 0 ELSE 1 END AS has_result FROM remote_commands WHERE 1=1`)
	if filter.DeviceID != "" {
		q.add(" AND device_id = ?", jsbind.String(filter.DeviceID))
	}
	if filter.Status != "" {
		q.add(" AND status = ?", jsbind.String(filter.Status))
	}
	if filter.Open {
		q.add(" AND status IN ('pending', 'running')")
	}
	if filter.Limited {
		q.add(" AND device_id IN (''")
		for _, id := range filter.Devices {
			q.add(", ?", jsbind.String(id))
		}
		q.add(")")
	}
	q.add(" ORDER BY created_at DESC, id DESC LIMIT ?", jsbind.Number(float64(filter.Limit)))
	commands, err := q.rows(ctx, db, "list remote commands")
	for _, command := range commands {
		last := len(command.values) - 1
		command.values[last] = jsonFlag(command.number("has_result").ToNumber() == 1)
	}
	return commands, err
}

// jsonFlag is a column that goes out as true or false.
type jsonFlag bool

// MarshalJSON implements json.Marshaler.
func (f jsonFlag) MarshalJSON() ([]byte, error) { return json.Marshal(bool(f)) }

// commandByID returns the command with the id, nil when there is none.
func commandByID(ctx context.Context, db *store.DB, id jsbind.Value) (*record, error) {
	var q query
	q.add("SELECT * FROM remote_commands WHERE id = ?", id)
	return q.row(ctx, db, "load remote command "+id.ToString())
}

// withoutColumn leaves one column out of a row.
func withoutColumn(a record, name string) record {
	out := record{}
	for i, column := range a.columns {
		if column != name {
			out.columns = append(out.columns, column)
			out.values = append(out.values, a.values[i])
		}
	}
	return out
}
