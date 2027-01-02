package db

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// A device's ID can change: an admin gives it another one, or its app does.
// ChangePeerID takes everything along that belongs to the device, in one
// transaction. And an ID can get free, when a device is deleted for good:
// the next device with it starts anew (leftoverStatements). Every column of
// the database that holds IDs of devices is named in this file, with what
// happens to it then; the console's test TestEveryColumnWithADeviceID fails
// for a column that isn't.

// movedColumn is a column whose rows follow the device to its new ID.
type movedColumn struct {
	table, column string
	// left is what happens to the rows of a device that is gone.
	left leftover
	// made is the column with the time a row was made, for the rows that
	// clearFormerIDs looks at.
	made string
	// where limits it to the rows whose kind column says that they name a
	// device. Without such a column all do.
	kind, where string
}

// The moments at which the rows of a device that is gone are looked at.
type moment int

const (
	// idFreed: the device is deleted for good.
	idFreed moment = iota
	// idLeft: an earlier version left them (clearFormerIDs).
	idLeft
	// idTaken: another device's ID changes to this one.
	idTaken
	// idJoined: a device registers under it that neither the server nor the
	// console knows. What its enrollment wrote before, such as its folder, is
	// its own.
	idJoined
)

// leftover is what happens to those rows.
type leftover int

const (
	// goes: what the device had goes with it.
	goes leftover = iota
	// reads: people read it, and it keeps the ID until another device has it.
	reads
	// entry: the same, but it goes with a device that is deleted for good.
	entry
	// field: the same as entry, but an enrollment writes it too.
	field
	// spent: it was for this device and is for no other.
	spent
	// ended: it ends, and stays in its list.
	ended
	// link: the row is another device's.
	link
	// logged: an entry of a log keeps the ID of its time.
	logged
)

// What is done to the rows: nothing, or they are deleted, put aside under
// formerID, revoked, or lose the ID.
type action int

const (
	nothing action = iota
	remove
	putAside
	revoke
	empty
)

// leftoverActions is what is done to which rows at which moment: idFreed,
// idLeft, idTaken, idJoined.
var leftoverActions = map[leftover][4]action{
	goes:   {remove, remove, remove, nothing},
	reads:  {nothing, nothing, putAside, putAside},
	entry:  {remove, nothing, putAside, putAside},
	field:  {remove, nothing, putAside, nothing},
	spent:  {putAside, putAside, putAside, nothing},
	ended:  {revoke, revoke, revoke, nothing},
	link:   {empty, nothing, empty, nothing},
	logged: {nothing, nothing, nothing, nothing},
}

// movedColumns are the ones deviceIDStatements makes the statements of. The
// console makes some of the tables.
var movedColumns = []movedColumn{
	{table: "peer", column: "id"},
	{table: "peer_sysinfo", column: "peer_id"},
	{table: "peer_metrics", column: "peer_id"},
	{table: "peer_availability_events", column: "peer_id", left: reads},
	{table: "peer_connection_sessions", column: "host_id", left: reads},
	{table: "peer_connection_sessions", column: "peer_id", left: logged},
	{table: "device_inventory", column: "device_id"},
	{table: "device_telemetry", column: "device_id"},
	{table: "device_field_values", column: "device_id", left: field},
	{table: "device_field_alerts", column: "device_id"},
	{table: "device_response_addresses", column: "device_id"},
	{table: "activity_sessions", column: "device_id", left: entry},
	{table: "activity_summaries", column: "device_id", left: entry},
	{table: "access_tokens", column: "client_id", left: spent, made: "created_at"},
	{table: "client_sessions", column: "client_id", left: spent, made: "created_at"},
	{table: "pending_registrations", column: "device_id"},
	{table: "agent_templates", column: "enrolled_device_id", left: spent, made: "enrolled_at"},
	{table: "device_tokens", column: "peer_id", left: ended, made: "created_at"},
	{table: "headless_devices", column: "device_id"},
	{table: "device_sealed_signin", column: "device_id"},
	{table: "peers", column: "linked_peer_id", left: link},
	{table: "org_devices", column: "device_id"},
	{table: "device_group_members", column: "peer_id", made: "created_at"},
	{table: "device_folder_assignments", column: "device_id", made: "assigned_at"},
	{table: "user_peer_grants", column: "peer_id", made: "granted_at"},
	{table: "access_policies", column: "peer_id", made: "updated_at"},
	{table: "device_connection_policies", column: "device_id"},
	{table: "device_connection_mode_commands", column: "device_id"},
	{table: "device_password_policies", column: "target_id", kind: "target_type", where: `= 'device'`},
	// Its resource rules, and what it last reported about them and the Data
	// protection rules
	{table: "resource_policies", column: "scope_id", kind: "scope", where: `IN ('device', 'report', 'dlp_report')`},
	{table: "device_response_actions", column: "device_id"},
	{table: "device_response_auto", column: "device_id"},
	{table: "device_response_state", column: "device_id"},
	{table: "device_telemetry_snapshots", column: "device_id"},
	{table: "device_telemetry_commands", column: "device_id"},
	{table: "fleet_task_runs", column: "device_id", left: reads},
	{table: "fleet_device_resources", column: "device_id"},
	{table: "fleet_compliance", column: "device_id"},
	{table: "companion_seen", column: "device_id"},
	{table: "companion_update_devices", column: "device_id"},
	{table: "tenant_devices", column: "device_id"},
	{table: "tenant_device_owners", column: "device_id"},
	{table: "billing_contracts", column: "target_key", left: reads, kind: "target_type", where: `= 'device'`},
	{table: "remote_commands", column: "device_id", left: reads},
	{table: "fleet_workflow_runs", column: "device_id", left: reads},
	{table: "alert_rules", column: "scope_device_id", left: reads},
	{table: "alert_over", column: "device_id"},
	{table: "alert_history", column: "device_id", left: reads},
	{table: "maintenance_alert_marks", column: "device_id", left: reads},
	{table: "maintenance_snoozes", column: "device_id"},
	{table: "dlp_events", column: "device_id", left: entry},
	{table: "tickets", column: "device_id", left: reads},
	{table: "help_requests", column: "device_id", left: reads},
	{table: "chat_conversations", column: "id", left: reads},
	{table: "chat_messages", column: "conversation_id", left: reads},
	{table: "chat_messages", column: "from_id", left: logged, kind: "from_kind", where: `IN ('', 'device')`},
	{table: "chat_messages", column: "to_id", left: logged},
	{table: "chat_reads", column: "conversation_id", left: reads},
	{table: "recording_recordings", column: "device_id", left: reads},
	{table: "recording_rules", column: "scope_id", kind: "scope", where: `= 'device'`},
	{table: "wazuh_rollout_devices", column: "device_id"},
	{table: "wazuh_upgrades", column: "device_id", left: reads},
	// The console side of a session. Whose session it was stays in host_id,
	// which an audit entry keeps
	{table: "audit_connections", column: "peer_id", left: logged},
	{table: "audit_files", column: "peer_id", left: logged},
	{table: "audit_alarms", column: "peer_id", left: logged},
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

// statements collects statements for the columns that are there
// (sqliteColumns, pgColumns): the console makes some tables only once it ran.
type statements struct {
	there columns
	all   []peerIDStatement
}

func (s *statements) add(column, query string, args ...any) {
	if s.there(column) {
		s.all = append(s.all, peerIDStatement{query, args})
	}
}

// rows is the condition for the rows of the device whose ID is the next
// parameter.
func (s *statements) rows(c movedColumn) string {
	if c.kind != "" && s.there(c.table+"."+c.kind) {
		return ` WHERE ` + c.kind + ` ` + c.where + ` AND ` + c.column + ` = ?`
	}
	return ` WHERE ` + c.column + ` = ?`
}

// deviceIDStatements are the statements that take movedColumns from oldID to
// newID.
func deviceIDStatements(there columns, oldID, newID string) []peerIDStatement {
	s := &statements{there: there}
	s.add("chat_reads.reader", `UPDATE chat_reads SET reader = ? WHERE reader = ?`, "d:"+newID, "d:"+oldID)
	for _, c := range movedColumns {
		s.add(c.table+"."+c.column, `UPDATE `+c.table+` SET `+c.column+` = ?`+s.rows(c), newID, oldID)
	}
	return s.all
}

// leftoverStatements are the statements for what a device that is gone left
// under id, so that the next one starts anew. former is the formerID.
func leftoverStatements(there columns, id, former string, at moment) []peerIDStatement {
	s := &statements{there: there}
	// Nothing waits for the device any more
	s.add("device_telemetry_commands.device_id", `UPDATE device_telemetry_commands SET status = 'cancelled', completed_at = CURRENT_TIMESTAMP
		WHERE device_id = ? AND status IN ('pending', 'running')`, id)
	s.add("fleet_task_runs.device_id", `UPDATE fleet_task_runs SET status = 'cancelled' WHERE device_id = ? AND status IN ('pending', 'running')`, id)
	s.add("remote_commands.device_id", `UPDATE remote_commands SET status = 'not_delivered' WHERE device_id = ? AND status IN ('pending', 'running')`, id)
	if at == idFreed {
		s.add("device_tokens.peer_id", `UPDATE device_tokens SET status = 'revoked', revoked_at = CURRENT_TIMESTAMP
			WHERE peer_id = ? AND status NOT IN ('revoked', 'expired')`, "deploy:"+id)
	}
	if at == idJoined {
		// An ID change does it too (wazuhDeviceRenamed)
		s.add("wazuh_agent_jobs.device_id", `DELETE FROM wazuh_agent_jobs WHERE device_id = ?`, id)
	}
	if at == idTaken || at == idJoined {
		s.add("chat_conversations.id", `UPDATE chat_conversations SET title = ?, kind = 'old', state = 'closed' WHERE id = ?`, id, id)
	}
	if at != idJoined {
		s.add("chat_reads.reader", `DELETE FROM chat_reads WHERE reader = ?`, "d:"+id)
	}
	for _, c := range movedColumns {
		name, rows := c.table+"."+c.column, s.rows(c)
		switch leftoverActions[c.left][at] {
		case remove:
			if c.table == "pending_registrations" && at == idFreed {
				// A refusal is for the ID, and holds
				rows += ` AND status <> 'rejected'`
			}
			s.add(name, `DELETE FROM `+c.table+rows, id)
		case putAside:
			s.add(name, `UPDATE `+c.table+` SET `+c.column+` = ?`+rows, former, id)
		case revoke:
			s.add(name, `UPDATE `+c.table+` SET status = 'revoked', revoked_at = CURRENT_TIMESTAMP`+rows+` AND status NOT IN ('revoked', 'expired')`, id)
		case empty:
			s.add(name, `UPDATE `+c.table+` SET `+c.column+` = ''`+rows, id)
		}
	}
	return s.all
}

// formerID is what stands for id once another device has it: the chat knows
// such a conversation as an old one (chatstore.ConvOld).
func formerID(id string) string {
	return "old:" + id + ":" + strconv.FormatInt(time.Now().UnixMilli(), 10)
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
func scopeQuery(id string, there columns) (query string, args []any) {
	for _, c := range scopeColumns {
		if !there(c.table + "." + c.column) {
			continue
		}
		query += `SELECT '` + c.table + `', CAST(` + c.id + ` AS TEXT), ` + c.column + ` FROM ` + c.table + ` WHERE ` + c.column + ` LIKE ?`
		if c.where != "" {
			query += ` AND ` + c.where
		}
		query += ` UNION ALL `
		args = append(args, "%"+id+"%")
	}
	if !there("device_groups.name") {
		return query + `SELECT 'group', '', '' WHERE 1 = 0`, args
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

// sqliteLeftovers clears what a device that is gone left under id.
func sqliteLeftovers(tx *sql.Tx, there columns, id string, at moment) error {
	former := formerID(id)
	stmts := leftoverStatements(there, id, former, at)
	if at == idTaken || at == idJoined {
		edits, err := sqliteScopeEdits(tx, there, id, former)
		if err != nil {
			return err
		}
		stmts = append(stmts, edits...)
	}
	for _, st := range stmts {
		if _, err := tx.Exec(st.query, st.args...); err != nil {
			return err
		}
	}
	return nil
}

// clearForNewDevice clears what a device of before left under id for one
// that registers under it (idJoined). When it is the same computer, the
// sign-in on it has the ID again.
func (s *SQLiteDB) clearForNewDevice(id, uuid string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	there, err := s.columns(tx)
	if err != nil {
		return err
	}
	if there(clientSessionUUID) {
		rows, err := tx.Query(formerSessions, formerPattern(id))
		if err != nil {
			return err
		}
		same, err := sessionsOf(rows, id, uuid)
		rows.Close()
		if err != nil {
			return err
		}
		for _, session := range same {
			if _, err := tx.Exec(sessionAgain, id, session); err != nil {
				return err
			}
		}
	}
	if there(consoleDeviceID) {
		var n int
		if err := tx.QueryRow(consoleKnows, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return tx.Commit()
		}
	}
	if err := sqliteLeftovers(tx, there, id, idJoined); err != nil {
		return err
	}
	return tx.Commit()
}

// clearForNewDevice is the same on PostgreSQL.
func (pg *PostgresDB) clearForNewDevice(id, uuid string) error {
	tx, err := pg.pool.Begin(pg.ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(pg.ctx)
	there, err := pgColumns(pg.ctx, tx)
	if err != nil {
		return err
	}
	if there(clientSessionUUID) {
		rows, err := tx.Query(pg.ctx, rebind(formerSessions), formerPattern(id))
		if err != nil {
			return err
		}
		same, err := sessionsOf(rows, id, uuid)
		rows.Close()
		if err != nil {
			return err
		}
		for _, session := range same {
			if _, err := tx.Exec(pg.ctx, rebind(sessionAgain), id, session); err != nil {
				return err
			}
		}
	}
	if there(consoleDeviceID) {
		var n int
		if err := tx.QueryRow(pg.ctx, rebind(consoleKnows), id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return tx.Commit(pg.ctx)
		}
	}
	if err := pgLeftovers(pg.ctx, tx, there, id, idJoined); err != nil {
		return err
	}
	return tx.Commit(pg.ctx)
}

// The columns clearForNewDevice itself needs.
const (
	clientSessionUUID = "client_sessions.client_uuid"
	consoleDeviceID   = "peer.id"
)

// consoleKnows counts the console's rows of a device: one can register there
// first.
const consoleKnows = `SELECT COUNT(*) FROM peer WHERE id = ?`

// formerSessions asks for the sign-ins of apps whose device had an ID that
// fits the formerPattern, sessionAgain gives one its ID back.
const (
	formerSessions = `SELECT id, client_id, client_uuid FROM client_sessions WHERE client_id LIKE ?`
	sessionAgain   = `UPDATE client_sessions SET client_id = ? WHERE id = ?`
)

// formerPattern fits what formerID and clearFormerIDs write for id, and a
// little more: an ID can hold a "_", which fits any letter.
func formerPattern(id string) string { return "old:" + id + "%" }

// isFormerID reports whether former stands for exactly id.
func isFormerID(former, id string) bool {
	rest, ok := strings.CutPrefix(former, "old:"+id)
	return ok && (rest == "" || strings.HasPrefix(rest, ":"))
}

// sessionsOf are the rows of formerSessions made on the computer uuid under
// id.
func sessionsOf(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}, id, uuid string) ([]int64, error) {
	var same []int64
	for rows.Next() {
		var session int64
		var client, machine string
		if err := rows.Scan(&session, &client, &machine); err != nil {
			return nil, err
		}
		if isFormerID(client, id) && SameUUID(uuid, machine) {
			same = append(same, session)
		}
	}
	return same, rows.Err()
}

// pgLeftovers is sqliteLeftovers for PostgreSQL.
func pgLeftovers(ctx context.Context, tx pgx.Tx, there columns, id string, at moment) error {
	former := formerID(id)
	stmts := leftoverStatements(there, id, former, at)
	if at == idTaken || at == idJoined {
		edits, err := pgScopeEdits(ctx, tx, there, id, former)
		if err != nil {
			return err
		}
		stmts = append(stmts, edits...)
	}
	batch := &pgx.Batch{}
	for _, st := range stmts {
		batch.Queue(rebind(st.query), st.args...)
	}
	results := tx.SendBatch(ctx, batch)
	for range stmts {
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return err
		}
	}
	return results.Close()
}

func sqliteScopeEdits(tx *sql.Tx, there columns, oldID, newID string) ([]peerIDStatement, error) {
	query, args := scopeQuery(oldID, there)
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scopeEdits(rows, oldID, newID)
}

func pgScopeEdits(ctx context.Context, tx pgx.Tx, there columns, oldID, newID string) ([]peerIDStatement, error) {
	query, args := scopeQuery(oldID, there)
	rows, err := tx.Query(ctx, rebind(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scopeEdits(rows, oldID, newID)
}

// columns says whether the database has a column, named table.column. The
// console's tables aren't in every database, and a newer version can add one
// while this server runs.
type columns func(name string) bool

// sqliteSchema is what the SQLite file held when it was last looked at.
// Reading it takes most of the time a new device needs, so it is read again
// only when SQLite's own count of changes moved on, whoever made them.
type sqliteSchema struct {
	mu      sync.Mutex
	version int64
	found   map[string]bool
}

func (s *SQLiteDB) columns(tx *sql.Tx) (columns, error) {
	var version int64
	if err := tx.QueryRow(`PRAGMA schema_version`).Scan(&version); err != nil {
		return nil, err
	}
	s.schema.mu.Lock()
	defer s.schema.mu.Unlock()
	if s.schema.found == nil || s.schema.version != version {
		rows, err := tx.Query(`SELECT m.name || '.' || c.name FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type = 'table'`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		found, err := names(rows)
		if err != nil {
			return nil, err
		}
		s.schema.version, s.schema.found = version, found
	}
	found := s.schema.found
	return func(name string) bool { return found[name] }, nil
}

// askedColumns are the tables and the columns the statements above and
// clearFormerIDs ask for: each is asked once whether it is there.
var askedColumns = sync.OnceValues(func() (tables, named []string) {
	ask := func(name string) bool {
		table, column, _ := strings.Cut(name, ".")
		tables, named = append(tables, table), append(named, column)
		return true
	}
	deviceIDStatements(ask, "", "")
	for _, at := range []moment{idFreed, idLeft, idTaken, idJoined} {
		leftoverStatements(ask, "", "", at)
	}
	scopeQuery("", ask)
	for _, c := range movedColumns {
		if c.made != "" {
			ask(c.table + "." + c.made)
		}
	}
	ask(clientSessionUUID)
	ask(consoleDeviceID)
	slices.Sort(tables)
	slices.Sort(named)
	return slices.Compact(tables), slices.Compact(named)
})

// pgColumns reads which of the askedColumns are there. PostgreSQL has no count
// of changes to ask for, and another server can change its tables at any time,
// so nothing is remembered.
func pgColumns(ctx context.Context, tx pgx.Tx) (columns, error) {
	tables, named := askedColumns()
	rows, err := tx.Query(ctx, `SELECT c.relname || '.' || a.attname FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
		WHERE c.relnamespace = current_schema()::regnamespace AND c.relkind IN ('r', 'p') AND a.attnum > 0 AND NOT a.attisdropped
		AND c.relname = ANY($1) AND a.attname = ANY($2)`, tables, named)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found, err := names(rows)
	if err != nil {
		return nil, err
	}
	return func(name string) bool { return found[name] }, nil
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
