package db

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// A device's ID can change: an admin gives it another one, or its app does.
// ChangePeerID takes everything along that belongs to the device, in one
// transaction. Every column of the database that holds IDs of devices is
// named in this file, with what happens to it then; the console's test
// TestEveryColumnWithADeviceID fails for a column that isn't.

// movedColumn is a column whose rows follow the device to its new ID.
type movedColumn struct {
	table, column string
	// key: the ID is part of a unique key. A row that a device of before left
	// under the new ID goes first.
	key bool
	// where limits it to the rows whose kind column says that they name a
	// device. Without such a column all do.
	kind, where string
}

// movedColumns are the ones deviceIDStatements makes the statements of. The
// console makes some of the tables.
var movedColumns = []movedColumn{
	{table: "peer", column: "id", key: true},
	{table: "peer_sysinfo", column: "peer_id", key: true},
	{table: "peer_metrics", column: "peer_id"},
	{table: "peer_availability_events", column: "peer_id"},
	{table: "peer_connection_sessions", column: "host_id"},
	{table: "peer_connection_sessions", column: "peer_id"},
	{table: "device_inventory", column: "device_id", key: true},
	{table: "device_telemetry", column: "device_id", key: true},
	{table: "device_field_values", column: "device_id", key: true},
	{table: "device_field_alerts", column: "device_id", key: true},
	{table: "device_response_addresses", column: "device_id", key: true},
	{table: "activity_sessions", column: "device_id"},
	{table: "activity_summaries", column: "device_id", key: true},
	{table: "access_tokens", column: "client_id"},
	{table: "client_sessions", column: "client_id"},
	{table: "pending_registrations", column: "device_id", key: true},
	{table: "agent_templates", column: "enrolled_device_id"},
	{table: "device_tokens", column: "peer_id"},
	{table: "headless_devices", column: "device_id", key: true},
	{table: "device_sealed_signin", column: "device_id", key: true},
	{table: "peers", column: "linked_peer_id"},
	{table: "org_devices", column: "device_id", key: true},
	{table: "device_group_members", column: "peer_id", key: true},
	{table: "device_folder_assignments", column: "device_id", key: true},
	{table: "user_peer_grants", column: "peer_id", key: true},
	{table: "access_policies", column: "peer_id", key: true},
	{table: "device_connection_policies", column: "device_id", key: true},
	{table: "device_connection_mode_commands", column: "device_id"},
	{table: "device_password_policies", column: "target_id", key: true, kind: "target_type", where: `= 'device'`},
	// Its resource rules, and what it last reported about them and the Data
	// protection rules
	{table: "resource_policies", column: "scope_id", key: true, kind: "scope", where: `IN ('device', 'report', 'dlp_report')`},
	{table: "device_response_actions", column: "device_id"},
	{table: "device_response_auto", column: "device_id"},
	{table: "device_response_state", column: "device_id", key: true},
	{table: "device_telemetry_snapshots", column: "device_id", key: true},
	{table: "device_telemetry_commands", column: "device_id"},
	{table: "fleet_task_runs", column: "device_id"},
	{table: "fleet_device_resources", column: "device_id", key: true},
	{table: "fleet_compliance", column: "device_id", key: true},
	{table: "companion_seen", column: "device_id", key: true},
	{table: "companion_update_devices", column: "device_id", key: true},
	{table: "tenant_devices", column: "device_id", key: true},
	{table: "tenant_device_owners", column: "device_id", key: true},
	{table: "billing_contracts", column: "target_key", kind: "target_type", where: `= 'device'`},
	{table: "remote_commands", column: "device_id"},
	{table: "fleet_workflow_runs", column: "device_id"},
	{table: "alert_rules", column: "scope_device_id"},
	{table: "alert_over", column: "device_id", key: true},
	{table: "alert_history", column: "device_id"},
	{table: "maintenance_alert_marks", column: "device_id"},
	{table: "maintenance_snoozes", column: "device_id", key: true},
	{table: "dlp_events", column: "device_id"},
	{table: "tickets", column: "device_id"},
	{table: "help_requests", column: "device_id"},
	{table: "chat_conversations", column: "id"},
	{table: "chat_messages", column: "conversation_id"},
	{table: "chat_messages", column: "from_id", kind: "from_kind", where: `IN ('', 'device')`},
	{table: "chat_messages", column: "to_id"},
	{table: "chat_reads", column: "conversation_id"},
	{table: "recording_recordings", column: "device_id"},
	{table: "recording_rules", column: "scope_id", key: true, kind: "scope", where: `= 'device'`},
	{table: "wazuh_rollout_devices", column: "device_id", key: true},
	{table: "wazuh_upgrades", column: "device_id"},
	// The console side of a session. Whose session it was stays in host_id,
	// which an audit entry keeps
	{table: "audit_connections", column: "peer_id"},
	{table: "audit_files", column: "peer_id"},
	{table: "audit_alarms", column: "peer_id"},
}

// What DeviceIDColumns says of a column.
const (
	DeviceIDMoves = "moves"
	DeviceIDEnds  = "ends"
)

// otherDeviceIDColumns are the columns that have statements of their own
// (cascadePeerIDInTx, scopeEdits, wazuhDeviceRenamed) and the ones whose
// rows keep the ID they were written with, with the reason.
var otherDeviceIDColumns = map[string]string{
	"alert_rule_wazuh.devices":          DeviceIDMoves,
	"chat_reads.reader":                 DeviceIDMoves,
	"fleet_resources.scope_value":       DeviceIDMoves,
	"fleet_tasks.targets":               DeviceIDMoves,
	"maintenance_windows.scope":         DeviceIDMoves,
	"wazuh_adoptions.device_id":         DeviceIDMoves,
	"wazuh_agent_jobs.device_id":        DeviceIDMoves,
	"wazuh_agents.device_id":            DeviceIDMoves,
	"wazuh_agents.label_device_id":      DeviceIDMoves,
	"wazuh_agents.registered_device_id": DeviceIDMoves,
	"wazuh_agents.reported_device_id":   DeviceIDMoves,
	"wazuh_alerts.device_id":            DeviceIDMoves,
	"wazuh_device_state.device_id":      DeviceIDMoves,
	"wazuh_link_suggestions.device_id":  DeviceIDMoves,
	"wazuh_registrations.device_id":     DeviceIDMoves,

	"device_passwords.device_id":   DeviceIDEnds,
	"device_signin.device_id":      DeviceIDEnds,
	"org_peer_credentials.peer_id": DeviceIDEnds,
	"wazuh_enrolments.device_id":   DeviceIDEnds,

	"audit_alarms.host_id":         "an audit entry keeps the ID of its time; the audit log finds it by the device's former IDs",
	"audit_connections.host_id":    "an audit entry keeps the ID of its time; the audit log finds it by the device's former IDs",
	"audit_files.host_id":          "an audit entry keeps the ID of its time; the audit log finds it by the device's former IDs",
	"audit_log.chain_device":       "part of the audit log's chain of hashes",
	"audit_refs.device_id":         "part of the audit log's chain of hashes",
	"server_events.device":         "part of the audit log's chain of hashes",
	"server_events.target":         "part of the audit log's chain of hashes",
	"billing_sessions.device_id":   "a record of what was billed",
	"integration_events.device_id": "an event on its way out, with the ID in its text too",
	"relay_sessions.initiator_id":  "nothing writes the table",
	"relay_sessions.target_id":     "nothing writes the table",
	"wazuh_removals.device_id":     "says which registration Wazuh still has to lose",
}

// DeviceIDColumns are the columns with IDs of devices, as table.column, and
// what an ID change does to each: DeviceIDMoves, DeviceIDEnds, or the reason
// why the ID stays.
func DeviceIDColumns() map[string]string {
	all := make(map[string]string, len(movedColumns)+len(otherDeviceIDColumns))
	for _, c := range movedColumns {
		all[c.table+"."+c.column] = DeviceIDMoves
	}
	for name, what := range otherDeviceIDColumns {
		all[name] = what
	}
	return all
}

// deviceIDStatements are the statements that take movedColumns from oldID to
// newID. there are the columns the database has (sqliteColumns, pgColumns):
// the console makes some tables only once it ran.
func deviceIDStatements(there map[string]bool, oldID, newID string) []peerIDStatement {
	var stmts []peerIDStatement
	add := func(column, query string, args ...any) {
		if there[column] {
			stmts = append(stmts, peerIDStatement{query, args})
		}
	}
	// The chat with a device that had the new ID before is put away as an old
	// conversation, which admins read, and its billing contract aside
	old := "old:" + newID + ":" + strconv.FormatInt(time.Now().UnixMilli(), 10)
	add("chat_conversations.id", `UPDATE chat_conversations SET id = ?, title = ?, kind = 'old', state = 'closed' WHERE id = ?`, old, newID, newID)
	add("chat_messages.conversation_id", `UPDATE chat_messages SET conversation_id = ? WHERE conversation_id = ?`, old, newID)
	add("chat_reads.conversation_id", `UPDATE chat_reads SET conversation_id = ? WHERE conversation_id = ?`, old, newID)
	add("billing_contracts.target_key", `UPDATE billing_contracts SET target_key = ? WHERE target_type = 'device' AND target_key = ?`, old, newID)
	add("chat_reads.reader", `DELETE FROM chat_reads WHERE reader = ?`, "d:"+newID)
	add("chat_reads.reader", `UPDATE chat_reads SET reader = ? WHERE reader = ?`, "d:"+newID, "d:"+oldID)
	for _, c := range movedColumns {
		and := ""
		if c.kind != "" && there[c.table+"."+c.kind] {
			and = " AND " + c.kind + " " + c.where
		}
		if c.key {
			add(c.table+"."+c.column, `DELETE FROM `+c.table+` WHERE `+c.column+` = ?`+and, newID)
		}
		add(c.table+"."+c.column, `UPDATE `+c.table+` SET `+c.column+` = ? WHERE `+c.column+` = ?`+and, newID, oldID)
	}
	return stmts
}

// scopeColumns are the columns with a list of devices, groups and sites as
// text (SplitFleetTargets). The first two are the server's own, the others
// are there once the console ran.
var scopeColumns = []struct{ table, id, column, where string }{
	{"fleet_tasks", "id", "targets", ""},
	{"fleet_resources", "id", "scope_value", "scope = 'device'"},
	{"maintenance_windows", "id", "scope", ""},
	{"alert_rule_wazuh", "rule_id", "devices", ""},
}

// scopeQuery reads the scopes that may name id, in the columns that are
// there, and the names of the device groups.
func scopeQuery(id string, there map[string]bool) (query string, args []any) {
	for _, c := range scopeColumns {
		if !there[c.table+"."+c.column] {
			continue
		}
		query += `SELECT '` + c.table + `', CAST(` + c.id + ` AS TEXT), ` + c.column + ` FROM ` + c.table + ` WHERE ` + c.column + ` LIKE ?`
		if c.where != "" {
			query += ` AND ` + c.where
		}
		query += ` UNION ALL `
		args = append(args, "%"+id+"%")
	}
	return query + `SELECT 'group', CAST(id AS TEXT), name FROM device_groups`, args
}

// scopeEdits are the statements that write newID for oldID into the scopes
// rows of scopeQuery holds. Device groups may have spaces: a whole group
// name takes precedence over the space-separated list, as in
// resolveFleetTargets.
func scopeEdits(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}, oldID, newID string) ([]peerIDStatement, error) {
	type scope struct{ table, id, text string }
	var scopes []scope
	var groups []string
	for rows.Next() {
		var s scope
		if err := rows.Scan(&s.table, &s.id, &s.text); err != nil {
			return nil, err
		}
		if s.table == "group" {
			groups = append(groups, s.text)
		} else {
			scopes = append(scopes, s)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var edits []peerIDStatement
	for _, s := range scopes {
		parts := SplitFleetTargets(s.text)
		if s.table != "fleet_resources" && len(parts) > 1 && !strings.ContainsAny(s.text, ",;\r\n") {
			name := strings.TrimSpace(s.text)
			if k, v, ok := strings.Cut(name, ":"); ok && strings.EqualFold(k, "group") {
				name = strings.TrimSpace(v)
			}
			if slices.ContainsFunc(groups, func(g string) bool { return strings.EqualFold(name, g) }) {
				continue
			}
		}
		if !slices.Contains(parts, oldID) {
			continue
		}
		for i, part := range parts {
			if part == oldID {
				parts[i] = newID
			}
		}
		sep := ", "
		if strings.Contains(s.text, "\n") {
			sep = "\n"
		}
		for _, c := range scopeColumns {
			if c.table == s.table {
				edits = append(edits, peerIDStatement{
					`UPDATE ` + c.table + ` SET ` + c.column + ` = ? WHERE CAST(` + c.id + ` AS TEXT) = ? AND ` + c.column + ` = ?`,
					[]any{strings.Join(parts, sep), s.id, s.text}})
			}
		}
	}
	return edits, nil
}

// sqliteColumns are the columns of the database, as table.column.
func sqliteColumns(tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.Query(`SELECT m.name || '.' || c.name FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type = 'table'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return names(rows)
}

// pgColumns is sqliteColumns for the current schema of PostgreSQL.
func pgColumns(ctx context.Context, tx pgx.Tx) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `SELECT table_name || '.' || column_name FROM information_schema.columns WHERE table_schema = current_schema()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return names(rows)
}

func names(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) (map[string]bool, error) {
	all := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		all[name] = true
	}
	return all, rows.Err()
}
