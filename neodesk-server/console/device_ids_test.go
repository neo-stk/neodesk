package console

import (
	"context"
	"regexp"
	"slices"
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

// TestAnIDChangeReachesEveryTable puts a row of a device into every table
// with its ID, and one that a device of before left under the new ID. After
// the change the rows are where db.DeviceIDColumns says.
func TestAnIDChangeReachesEveryTable(t *testing.T) {
	const from, to = "DEVICEA", "DEVICEB"
	// The columns that say what a row's ID is of, with what they say for
	// something else: an account or a group can be named like a device's ID
	kinds := map[string]struct{ column, other string }{
		"billing_contracts.target_key": {"target_type", "org"}, "chat_messages.from_id": {"from_kind", "user"},
		"device_password_policies.target_id": {"target_type", "org"}, "fleet_resources.scope_value": {"scope", "group"},
		"recording_rules.scope_id": {"scope", "org"}, "resource_policies.scope_id": {"scope", "org"},
	}
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		_, gdb, _ := apiWorld(t, sdb, true)
		if err := gdb.UpsertPeer(&db.Peer{ID: from, UUID: "u", Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		tables := map[string][]column{}
		for _, c := range columnsOf(t, sdb) {
			tables[c.table] = append(tables[c.table], c)
		}
		number := 1000
		// What the rows refer to isn't there
		loose := func(fn func(q store.Querier) error) {
			t.Helper()
			var err error
			if sdb.IsPostgres() {
				err = sdb.InTx(ctx, func(tx *store.Tx) error {
					if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
						return err
					}
					return fn(tx)
				})
			} else {
				if _, err := sdb.Exec(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
					t.Fatal(err)
				}
				err = fn(sdb)
				if _, err := sdb.Exec(ctx, `PRAGMA foreign_keys = ON`); err != nil {
					t.Fatal(err)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		insert := func(table, name, value, kind string) {
			t.Helper()
			names, args := []string{}, []any{}
			for _, c := range tables[table] {
				number++
				var v any
				switch of := strings.ToLower(c.kind); {
				case c.name == name:
					v = value
				case c.name == kinds[table+"."+name].column:
					v = kind
				case !c.must:
					continue
				case strings.Contains(of, "int") || strings.Contains(of, "real") || strings.Contains(of, "numeric") || strings.Contains(of, "double"):
					v = number
				case strings.Contains(of, "time") || strings.Contains(of, "date"):
					v = "2026-12-01T00:00:00Z"
				case strings.Contains(of, "bool"):
					v = false
				case strings.Contains(of, "json"):
					v = "{}"
				default:
					v = "x" + strings.Repeat("y", number%7) + c.name + string(rune('a'+number%26)) + value
				}
				names, args = append(names, `"`+c.name+`"`), append(args, v)
			}
			loose(func(q store.Querier) error {
				_, err := q.Exec(ctx, `INSERT INTO `+table+` (`+strings.Join(names, ", ")+`) VALUES (?`+strings.Repeat(", ?", len(names)-1)+`)`, args...)
				if err != nil {
					t.Errorf("a row of %s: %v", table, err)
				}
				return err
			})
		}
		count := func(table, name, value string) (n int) {
			t.Helper()
			if err := sdb.QueryRow(ctx, `SELECT COUNT(*) FROM `+table+` WHERE "`+name+`" = ?`, value).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		idIn := func(column, id string) string {
			if column == "chat_reads.reader" {
				return "d:" + id
			}
			return id
		}
		known := db.DeviceIDColumns()
		for column, what := range known {
			table, name, _ := strings.Cut(column, ".")
			insert(table, name, idIn(column, from), "device")
			if what == db.DeviceIDMoves {
				insert(table, name, idIn(column, to), "device")
			}
			if k, ok := kinds[column]; ok {
				insert(table, name, from, k.other)
			}
		}
		if t.Failed() {
			return
		}
		if err := gdb.ChangePeerID(from, to, "panel"); err != nil {
			t.Fatal(err)
		}
		for column, what := range known {
			table, name, _ := strings.Cut(column, ".")
			old, moved := count(table, name, idIn(column, from)), count(table, name, idIn(column, to))
			switch what {
			case db.DeviceIDMoves:
				stays := 0
				if _, ok := kinds[column]; ok {
					stays = 1
				}
				if old != stays || moved == 0 {
					t.Errorf("%s moves: %d rows under the old ID, want %d; %d under the new one", column, old, stays, moved)
				}
			case db.DeviceIDEnds:
				if old != 0 || moved != 0 {
					t.Errorf("%s ends: %d rows under the old ID, %d under the new one", column, old, moved)
				}
			default:
				if old == 0 || moved != 0 {
					t.Errorf("%s stays: %d rows under the old ID, %d under the new one", column, old, moved)
				}
			}
		}
	})
}
