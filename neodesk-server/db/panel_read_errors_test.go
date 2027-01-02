package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// panelReads are the reads of who sees which device.
func panelReads(store PanelSyncStore) map[string]func() error {
	return map[string]func() error{
		"GetUserIDByUsername":          func() error { _, err := store.GetUserIDByUsername("ann"); return err },
		"ListPanelDeviceGroups":        func() error { _, err := store.ListPanelDeviceGroups(); return err },
		"ListDeviceGroupMemberPeerIDs": func() error { _, err := store.ListDeviceGroupMemberPeerIDs(1); return err },
		"ListDeviceGroupGUIDsForPeer":  func() error { _, err := store.ListDeviceGroupGUIDsForPeer("DEV1"); return err },
		"ListUserGroupGUIDsForUser":    func() error { _, err := store.ListUserGroupGUIDsForUser(1); return err },
		"ListUserPeerGrants":           func() error { _, err := store.ListUserPeerGrants(1); return err },
		"ListFolders":                  func() error { _, err := store.ListFolders(); return err },
		"ListFolderAssignments":        func() error { _, err := store.ListFolderAssignments(); return err },
		"ListPeerSysinfo":              func() error { _, err := store.ListPeerSysinfo(); return err },
		"FolderGroupAccess":            func() error { _, _, err := store.FolderGroupAccess(1); return err },
	}
}

// consoleAuthWith opens an auth.db made by the statements.
func consoleAuthWith(t *testing.T, stmts ...string) *ConsoleAuthDB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "auth.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, stmt := range append([]string{`PRAGMA journal_mode = WAL`}, stmts...) {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	store, err := OpenConsoleAuth(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

// TestPanelReadsFailWithoutTheDatabase: a database that doesn't answer is an
// error of every read of the device groups, folders and grants, and the
// default for new accounts counts as restricted. A table that isn't there is
// none (TestPanelReadsWithoutTables).
func TestPanelReadsFailWithoutTheDatabase(t *testing.T) {
	check := func(t *testing.T, store PanelSyncStore) {
		t.Setenv("DEVICE_SCOPE_DEFAULT", "")
		for name, read := range panelReads(store) {
			if err := read(); err == nil || err == sql.ErrNoRows {
				t.Errorf("%s: error %v, want the failed read", name, err)
			}
		}
		if !store.DeviceScopeDefaultRestricted() {
			t.Error("the default counts as unrestricted")
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		store := consoleAuthWith(t)
		store.Close()
		check(t, store)
	})
	t.Run("postgres", func(t *testing.T) {
		store := openTestPostgres(t, pgTestDSN(t, pgFreshDatabase(t), nil))
		store.pool.Close()
		check(t, store)
		for name, read := range map[string]func() error{
			"ListDeviceGroupPeerIDs":           func() error { _, err := store.ListDeviceGroupPeerIDs("g"); return err },
			"GetDeviceGroupACL":                func() error { _, err := store.GetDeviceGroupACL("g"); return err },
			"ListPanelFolders":                 func() error { _, err := store.ListPanelFolders(); return err },
			"ListPanelDeviceFolderAssignments": func() error { _, err := store.ListPanelDeviceFolderAssignments(); return err },
			"ListPanelUserPeerGrants":          func() error { _, err := store.ListPanelUserPeerGrants(1); return err },
		} {
			if err := read(); err == nil {
				t.Errorf("%s: no error", name)
			}
		}
	})
}

// TestPanelReadsWithoutTables: a database the console never set up has no
// groups, folders or grants, and that is no error.
func TestPanelReadsWithoutTables(t *testing.T) {
	store := consoleAuthWith(t, `CREATE TABLE other (id INTEGER)`)
	for name, read := range panelReads(store) {
		if err := read(); err != nil && !(name == "GetUserIDByUsername" && err == sql.ErrNoRows) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestAnAccessListReadHalfwayIsAnError: when the read of a group's access
// list ends before its last row, the list is an error and not a short one.
func TestAnAccessListReadHalfwayIsAnError(t *testing.T) {
	check := func(t *testing.T, store PanelSyncStore) {
		if groups, err := store.ListPanelDeviceGroups(); err == nil {
			t.Errorf("groups %+v without an error", groups)
		}
	}
	// The second row can't be read. SQLite takes the names in order and looks
	// each one up in the list, so the first row is out by then.
	t.Run("sqlite", func(t *testing.T) {
		group := []string{
			`CREATE TABLE device_groups (id INTEGER PRIMARY KEY, guid TEXT, name TEXT, note TEXT, source_type TEXT, tag_filter TEXT)`,
			`INSERT INTO device_groups (id, guid, name) VALUES (1, 'g1', 'One')`,
		}
		for list, stmts := range map[string][]string{
			"accounts": {
				`CREATE TABLE users (id INTEGER, username TEXT PRIMARY KEY)`,
				`INSERT INTO users VALUES (1, 'ann'), (2, 'bob')`,
				`CREATE TABLE device_group_user_access (device_group_id INTEGER, n INTEGER)`,
				`INSERT INTO device_group_user_access VALUES (1, 1), (1, -9223372036854775808)`,
				`ALTER TABLE device_group_user_access ADD COLUMN user_id INTEGER AS (abs(n))`,
				`CREATE INDEX of_group ON device_group_user_access (device_group_id)`,
			},
			"user groups": {
				`CREATE TABLE user_groups (id INTEGER, guid TEXT, name TEXT PRIMARY KEY)`,
				`INSERT INTO user_groups VALUES (1, 'u1', 'a'), (2, 'u2', 'b')`,
				`CREATE TABLE device_group_user_group_access (device_group_id INTEGER, n INTEGER)`,
				`INSERT INTO device_group_user_group_access VALUES (1, 1), (1, -9223372036854775808)`,
				`ALTER TABLE device_group_user_group_access ADD COLUMN user_group_id INTEGER AS (abs(n))`,
				`CREATE INDEX of_group ON device_group_user_group_access (device_group_id)`,
			},
		} {
			t.Run(list, func(t *testing.T) { check(t, consoleAuthWith(t, append(group[:2:2], stmts...)...)) })
		}
	})
	t.Run("postgres", func(t *testing.T) {
		for table, column := range map[string]string{"device_group_user_access": "user_id", "device_group_user_group_access": "user_group_id"} {
			t.Run(table, func(t *testing.T) {
				store := openTestPostgres(t, pgTestDSN(t, pgFreshDatabase(t), nil))
				if err := store.CreateDeviceGroup(&DeviceGroup{Name: "One", SourceType: "manual"}); err != nil {
					t.Fatal(err)
				}
				if err := store.CreateUser(&User{Username: "ann", PasswordHash: "x", Role: "viewer"}); err != nil {
					t.Fatal(err)
				}
				if err := store.CreateUserGroup(&UserGroup{Name: "UG"}); err != nil {
					t.Fatal(err)
				}
				for _, stmt := range []string{
					`DROP TABLE ` + table,
					`CREATE VIEW ` + table + ` AS SELECT g.id::bigint AS device_group_id, (1/(g.id-g.id))::bigint AS ` + column + ` FROM device_groups g`,
				} {
					if _, err := store.pool.Exec(context.Background(), stmt); err != nil {
						t.Fatalf("%s: %v", stmt, err)
					}
				}
				check(t, store)
			})
		}
	})
}

// TestAChatReadHalfwayIsAnError: a chat whose oldest message can't be read
// is an error and not a shorter chat. PostgreSQL answers the query before
// it reads the rows; SQLite fails at the query.
func TestAChatReadHalfwayIsAnError(t *testing.T) {
	store := openTestPostgres(t, pgTestDSN(t, pgFreshDatabase(t), nil))
	for _, text := range []string{"one", "two"} {
		if _, err := store.SaveChatMessage(&ChatMessage{ConversationID: "DEV1", FromID: "DEV1", ToID: "ann", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	for _, stmt := range []string{
		`ALTER TABLE chat_messages RENAME TO kept_messages`,
		`CREATE VIEW chat_messages AS SELECT id, conversation_id, from_id, from_name, to_id, read, created_at,
			CASE WHEN text = 'one' THEN CAST(1/(id-id) AS TEXT) ELSE text END AS text FROM kept_messages`,
	} {
		if _, err := store.pool.Exec(context.Background(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if msgs, err := store.GetChatHistory("DEV1", 10); err == nil {
		t.Errorf("%d messages without an error", len(msgs))
	}
}
