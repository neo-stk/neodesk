package db

import (
	"fmt"

	"github.com/neo-stk/neodesk/neodesk-server/storedjson"
)

// storedUnits are stored JSON values whose members the formats standard
// renamed: the rows that hold them (a row's id and its text) and the new
// names. The JSON is parsed, so a member is found however the caller
// spaced the text; running it again changes nothing.
var storedUnits = []struct {
	what    string
	rows    string
	changes map[string]storedjson.Change
	// table says which setter writes a row back
	table string
}{
	{
		// an organization's connection policy: the session length and the
		// idle lock are minutes
		what:  "the connection policies",
		rows:  `SELECT org_id, COALESCE(value, '') FROM org_settings WHERE key = 'policy_connection'`,
		table: "org_settings",
		changes: map[string]storedjson.Change{
			"max_session_duration": {Name: "max_session_duration_minutes"},
			"idle_lock_timeout":    {Name: "idle_lock_timeout_minutes"},
		},
	},
	{
		// the manifest a CDAP agent registered with, which the API answers
		// for a device that is offline
		what:  "the stored CDAP manifests",
		rows:  `SELECT key, COALESCE(value, '') FROM server_config WHERE key LIKE 'cdap_manifest_%'`,
		table: "server_config",
		changes: map[string]storedjson.Change{
			"heartbeat_interval": {Name: "heartbeat_interval_seconds"},
		},
	},
}

// nameStoredUnits renames the members of storedUnits in every row: list
// reads the rows of a query, write stores a row's new text.
func nameStoredUnits(list func(query string) ([][2]string, error), write func(table, id, value string) error) error {
	for _, stored := range storedUnits {
		rows, err := list(stored.rows)
		if err != nil {
			return fmt.Errorf("db: list %s: %w", stored.what, err)
		}
		for _, row := range rows {
			renamed, changed, err := storedjson.Rename(row[1], stored.changes)
			if err != nil || !changed {
				// text that is no JSON stays; nothing reads a member of it
				continue
			}
			if err := write(stored.table, row[0], renamed); err != nil {
				return fmt.Errorf("db: write %s (%s): %w", stored.what, row[0], err)
			}
		}
	}
	return nil
}

// nameStoredUnits runs the stored JSON renames on SQLite.
func (s *SQLiteDB) nameStoredUnits() error {
	list := func(query string) ([][2]string, error) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		rows, err := s.db.Query(query)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out [][2]string
		for rows.Next() {
			var r [2]string
			if err := rows.Scan(&r[0], &r[1]); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	return nameStoredUnits(list, func(table, id, value string) error {
		if table == "org_settings" {
			return s.SetOrgSetting(id, "policy_connection", value)
		}
		return s.SetConfig(id, value)
	})
}

// nameStoredUnits runs the stored JSON renames on PostgreSQL.
func (pg *PostgresDB) nameStoredUnits() error {
	list := func(query string) ([][2]string, error) {
		rows, err := pg.pool.Query(pg.ctx, query)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out [][2]string
		for rows.Next() {
			var r [2]string
			if err := rows.Scan(&r[0], &r[1]); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	return nameStoredUnits(list, func(table, id, value string) error {
		if table == "org_settings" {
			return pg.SetOrgSetting(id, "policy_connection", value)
		}
		return pg.SetConfig(id, value)
	})
}
