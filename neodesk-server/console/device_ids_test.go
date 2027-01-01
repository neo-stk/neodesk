package console

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// mayHoldADeviceID matches the columns that hold the ID of a device by their
// name.
var mayHoldADeviceID = regexp.MustCompile(`\.((.*_)?(device|peer|host|client|target|scope|subject|machine|initiator)_id|(.*_)?devices?|targets?|scope|scope_value|target_key|conversation_id|from_id|to_id|reader)$`)

// noDeviceIDs are the columns of such a name that hold something else.
var noDeviceIDs = []string{
	"admin_tokens.scope", "dlp_policies.scope", "fleet_resources.scope", "recording_rules.scope", "resource_policies.scope",
	"wazuh_connections.scope", "wazuh_rollouts.scope",
	// Accounts, groups and organizations
	"client_feature_policies.subject_id", "panel_access_policies.subject_id", "integration_targets.scope_id", "ticketsync_connections.scope_id",
	// Conversations of accounts, and the number an app gave its message
	"chat_members.conversation_id", "chat_team_groups.conversation_id", "chat_messages.client_id",
	// Monitored addresses, and where messages are sent
	"network_checks.target_id", "channel_rule_targets.target_id", "integration_collected.target_id", "integration_deliveries.target_id",
	// The device's guid, which it keeps
	"strategy_assignments.target_key",
	"tenants.max_devices",
}

// column is a column of the database.
type column struct {
	table, name, kind string
	// must: an insert has to give it a value
	must bool
}

func columnsOf(t *testing.T, sdb *store.DB) []column {
	t.Helper()
	rows, err := sdb.Query(context.Background(), sdb.Pick(`SELECT m.name, c.name, c.type, c.dflt_value IS NULL AND (c."notnull" = 1 OR c.pk > 0 AND c.type <> 'INTEGER')
			FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type = 'table' ORDER BY m.name, c.cid`,
		`SELECT table_name, column_name, data_type, column_default IS NULL AND is_nullable = 'NO' AND is_identity = 'NO'
			FROM information_schema.columns WHERE table_schema = current_schema() ORDER BY table_name, ordinal_position`))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.table, &c.name, &c.kind, &c.must); err != nil {
			t.Fatal(err)
		}
		all = append(all, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return all
}

// TestEveryColumnWithADeviceID: db.DeviceIDColumns says of every column that
// holds IDs of devices what an ID change does to it, and names none that
// isn't there. A new column of such a name goes into its list, or into
// noDeviceIDs here.
func TestEveryColumnWithADeviceID(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		apiWorld(t, sdb, true)
		known, there := db.DeviceIDColumns(), map[string]bool{}
		for _, c := range columnsOf(t, sdb) {
			name := c.table + "." + c.name
			there[name] = true
			if mayHoldADeviceID.MatchString(name) && known[name] == "" && !slices.Contains(noDeviceIDs, name) {
				t.Errorf("%s: say in db/device_id_columns.go what happens to it when a device's ID changes", name)
			}
		}
		for name := range known {
			if !there[name] {
				t.Errorf("there is no column %s", name)
			}
		}
		for _, name := range noDeviceIDs {
			if !there[name] || known[name] != "" {
				t.Errorf("%s: there %v, and known as %q", name, there[name], known[name])
			}
		}
	})
}

// idKinds are the columns that say what a row's ID is of, with what they say
// for something else: an account or a group can be named like a device's ID.
var idKinds = map[string]struct{ column, other string }{
	"billing_contracts.target_key": {"target_type", "org"}, "chat_messages.from_id": {"from_kind", "user"},
	"device_password_policies.target_id": {"target_type", "org"}, "fleet_resources.scope_value": {"scope", "group"},
	"recording_rules.scope_id": {"scope", "org"}, "resource_policies.scope_id": {"scope", "org"},
}

// keepTheirID are the columns whose rows keep the ID of a device that is
// gone also when another one has it: entries of a log, what has ended, and
// what Wazuh says of its agents.
var keepTheirID = []string{
	"audit_connections.peer_id", "audit_files.peer_id", "audit_alarms.peer_id", "peer_connection_sessions.peer_id",
	"chat_messages.from_id", "chat_messages.to_id", "device_tokens.peer_id", "wazuh_agents.label_device_id",
}

// idRows writes and counts rows with the ID of a device, in any table.
type idRows struct {
	t      *testing.T
	db     *store.DB
	tables map[string][]column
	number int
}

func newIDRows(t *testing.T, sdb *store.DB) *idRows {
	t.Helper()
	r := &idRows{t: t, db: sdb, tables: map[string][]column{}, number: 1000}
	for _, c := range columnsOf(t, sdb) {
		r.tables[c.table] = append(r.tables[c.table], c)
	}
	return r
}

// in is id as column holds it.
func (r *idRows) in(column, id string) string {
	if column == "chat_reads.reader" {
		return "d:" + id
	}
	return id
}

// insert writes a row with id in column, and something in the other columns
// that need it. What the row refers to isn't there.
func (r *idRows) insert(column, id, kind string) {
	r.t.Helper()
	ctx := context.Background()
	table, name, _ := strings.Cut(column, ".")
	names, args := []string{}, []any{}
	for _, c := range r.tables[table] {
		r.number++
		var v any
		switch of := strings.ToLower(c.kind); {
		case c.name == name:
			v = id
		case c.name == idKinds[column].column:
			v = kind
		case !c.must:
			continue
		case strings.Contains(of, "int") || strings.Contains(of, "real") || strings.Contains(of, "numeric") || strings.Contains(of, "double"):
			v = r.number
		case strings.Contains(of, "time") || strings.Contains(of, "date"):
			v = "2026-12-01T00:00:00Z"
		case strings.Contains(of, "bool"):
			v = false
		case strings.Contains(of, "json"):
			v = "{}"
		default:
			v = c.name + strconv.Itoa(r.number)
		}
		names, args = append(names, `"`+c.name+`"`), append(args, v)
	}
	query := `INSERT INTO ` + table + ` (` + strings.Join(names, ", ") + `) VALUES (?` + strings.Repeat(", ?", len(names)-1) + `)`
	var err error
	if r.db.IsPostgres() {
		err = r.db.InTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, query, args...)
			return err
		})
	} else {
		if _, err := r.db.Exec(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
			r.t.Fatal(err)
		}
		_, err = r.db.Exec(ctx, query, args...)
		if _, err := r.db.Exec(ctx, `PRAGMA foreign_keys = ON`); err != nil {
			r.t.Fatal(err)
		}
	}
	if err != nil {
		r.t.Fatalf("a row of %s: %v", table, err)
	}
}

// count is the number of rows with id in column, "" for all of the table.
func (r *idRows) count(column, id string) (n int) {
	r.t.Helper()
	table, name, _ := strings.Cut(column, ".")
	query, args := `SELECT COUNT(*) FROM `+table, []any{}
	if id != "" {
		query, args = query+` WHERE "`+name+`" = ?`, []any{r.in(column, id)}
	}
	if err := r.db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// TestAnIDChangeReachesEveryTable puts a row of a device into every table
// with its ID, and one that a device of before left under the new ID. After
// the change the rows are where db.DeviceIDColumns says, and what was left
// isn't under the ID any more.
func TestAnIDChangeReachesEveryTable(t *testing.T) {
	const from, to = "DEVICEA", "DEVICEB"
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		_, gdb, _ := apiWorld(t, sdb, true)
		if err := gdb.UpsertPeer(&db.Peer{ID: from, UUID: "u", Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		r, known := newIDRows(t, sdb), db.DeviceIDColumns()
		for column, what := range known {
			r.insert(column, r.in(column, from), "device")
			if what == db.DeviceIDMoves {
				r.insert(column, r.in(column, to), "device")
			}
			if k, ok := idKinds[column]; ok {
				r.insert(column, from, k.other)
			}
		}
		if err := gdb.ChangePeerID(from, to, "panel"); err != nil {
			t.Fatal(err)
		}
		for column, what := range known {
			old, moved, want := r.count(column, from), r.count(column, to), [2]int{0, 1}
			switch what {
			case db.DeviceIDMoves:
				if _, ok := idKinds[column]; ok {
					want[0] = 1
				}
				if slices.Contains(keepTheirID, column) || strings.HasPrefix(column, "wazuh_") && moved == 2 {
					want[1] = 2
				}
			case db.DeviceIDEnds:
				want[1] = 0
			default:
				want = [2]int{1, 0}
			}
			if old != want[0] || moved != want[1] {
				t.Errorf("%s (%s): %d rows under the old ID and %d under the new one, want %d and %d", column, what, old, moved, want[0], want[1])
			}
		}
	})
}

// TestTheNextDeviceWithAnIDStartsAnew: nothing of a device that was deleted
// for good is the next one's that registers under its ID. What people read
// is still there, a device in the bin keeps everything, and so do the others.
func TestTheNextDeviceWithAnIDStartsAnew(t *testing.T) {
	const id, other = "DEVICEA", "DEVICEC"
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		_, gdb, _ := apiWorld(t, sdb, true)
		join := func(uuid string) {
			t.Helper()
			if err := gdb.UpsertPeer(&db.Peer{ID: id, UUID: uuid, Status: "ONLINE"}); err != nil {
				t.Fatal(err)
			}
		}
		join("first")
		r, known := newIDRows(t, sdb), db.DeviceIDColumns()
		for column, what := range known {
			if what == db.DeviceIDMoves || what == db.DeviceIDEnds {
				r.insert(column, r.in(column, id), "device")
				r.insert(column, r.in(column, other), "device")
			}
		}
		if err := gdb.DeletePeer(id); err != nil {
			t.Fatal(err)
		}
		for column, what := range known {
			// The links to Wazuh end with the move to the bin
			if n := r.count(column, id); (what == db.DeviceIDMoves || what == db.DeviceIDEnds) && n != 1 && !strings.HasPrefix(column, "wazuh_") {
				t.Errorf("%s: %d rows of the device in the bin, want 1", column, n)
			}
		}
		// It comes back with its own key, and goes to the bin again
		join("first")
		if err := gdb.RestorePeer(id); err != nil {
			t.Fatal(err)
		}
		join("first")
		for column, what := range known {
			if n := r.count(column, id); (what == db.DeviceIDMoves || what == db.DeviceIDEnds) && n != 1 && !strings.HasPrefix(column, "wazuh_") {
				t.Errorf("%s: %d rows of the device that came back, want 1", column, n)
			}
		}
		// What waits for the device
		for _, table := range []string{"device_telemetry_commands", "fleet_task_runs", "remote_commands"} {
			if _, err := sdb.Exec(context.Background(), `UPDATE `+table+` SET status = 'pending'`); err != nil {
				t.Fatal(err)
			}
		}
		read := map[string]int{}
		for _, column := range []string{
			"tickets.device_id", "help_requests.device_id", "chat_conversations.id", "chat_messages.conversation_id", "recording_recordings.device_id",
			"alert_history.device_id", "alert_rules.scope_device_id", "peer_connection_sessions.host_id", "peer_availability_events.peer_id",
			"billing_contracts.target_key", "fleet_task_runs.device_id", "fleet_workflow_runs.device_id", "remote_commands.device_id",
			"agent_templates.enrolled_device_id", "audit_connections.peer_id", "fleet_tasks.targets", "maintenance_windows.scope",
			"peers.linked_peer_id",
		} {
			read[column] = r.count(column, "")
		}
		if err := gdb.HardDeletePeer(id); err != nil {
			t.Fatal(err)
		}
		if n := r.count("tickets.device_id", id); n != 1 {
			t.Errorf("%d tickets of the deleted device under its ID, want 1", n)
		}
		join("second")
		for column, what := range known {
			if n := r.count(column, id); (what == db.DeviceIDMoves || what == db.DeviceIDEnds) && n != 0 && !slices.Contains(keepTheirID, column) {
				t.Errorf("%s: the next device finds %d rows", column, n)
			}
			if n := r.count(column, other); (what == db.DeviceIDMoves || what == db.DeviceIDEnds) && n != 1 {
				t.Errorf("%s: %d rows of another device are left, want 1", column, n)
			}
		}
		for column, want := range read {
			if n := r.count(column, ""); n != want {
				t.Errorf("%s: %d rows are left to read, want %d", column, n, want)
			}
		}
		var open int
		if err := sdb.QueryRow(context.Background(), `SELECT COUNT(*) FROM agent_templates WHERE COALESCE(enrolled_device_id, '') = ''`).Scan(&open); err != nil || open != 0 {
			t.Errorf("%d templates can be used again, %v", open, err)
		}
		for _, table := range []string{"device_telemetry_commands", "fleet_task_runs", "remote_commands"} {
			var n int
			if err := sdb.QueryRow(context.Background(), `SELECT COUNT(*) FROM `+table+` WHERE status = 'pending'`).Scan(&n); err != nil || n != 1 {
				t.Errorf("%s: %d rows wait, %v; want the other device's", table, n, err)
			}
		}
		var n int
		if err := sdb.QueryRow(context.Background(), `SELECT COUNT(*) FROM device_tokens WHERE peer_id = ? AND status <> 'revoked'`, id).Scan(&n); err != nil || n != 0 {
			t.Errorf("%d rows of device_tokens aren't revoked, %v", n, err)
		}
	})
}
