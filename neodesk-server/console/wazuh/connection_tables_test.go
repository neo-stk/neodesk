package wazuh

import (
	"slices"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Deleting a connection (or an organization with its connections)
// deletes every row a connection owns by statement: every table of the
// schema with a connection_id column is on ConnectionTables or kept for a
// reason given here, so a table added later without either fails here.
func TestDeletingAConnectionDeletesEveryRowItOwns(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		testService(t, db)
		ctx := t.Context()
		query := db.Pick(
			`SELECT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type = 'table' AND c.name = 'connection_id'`,
			`SELECT table_name FROM information_schema.columns WHERE table_schema = current_schema() AND column_name = 'connection_id'`)
		rows, err := db.Query(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			found = append(found, name)
		}
		rows.Close()
		kept := map[string]bool{
			// The installer's lease names the connection it serves; it is
			// the installation's, and ends by itself
			"wazuh_pack_lease": true,
			// The steps of alerts already in the history (their events,
			// tickets and audit entries) don't use the connection: they
			// finish, or fail and are counted, with the connection gone
			"alert_work": true,
			// A "Wazuh alert" rule is its author's: once its connection is
			// gone it matches nothing until they change or delete it
			"alert_rule_wazuh": true,
		}
		var missing []string
		for _, name := range found {
			if !kept[name] && !slices.Contains(ConnectionTables, name) {
				missing = append(missing, name)
			}
		}
		if len(found) < 10 {
			t.Fatalf("the schema shows %d tables with a connection: %v", len(found), found)
		}
		if len(missing) > 0 {
			t.Errorf("tables of a connection that deleting it leaves: %v", missing)
		}
		for _, name := range ConnectionTables {
			if !slices.Contains(found, name) {
				t.Errorf("%s is on ConnectionTables but has no connection_id column", name)
			}
		}
	})
}

// A connection and its rows go in one transaction: when one table's
// statement fails, the connection's delete and the organization's prune
// keep the connection and every row of it, and the next try deletes
// them all.
func TestAFailedDeleteKeepsTheConnectionWithItsRows(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		s := testService(t, db)
		clk := &clock{t: time.Unix(1_800_000_000, 0)}
		s.o.Now = clk.now
		ctx := t.Context()
		if _, err := db.Exec(ctx, `INSERT INTO organizations (id, name, slug) VALUES ('org1', 'org1', 'org1')`); err != nil {
			t.Fatal(err)
		}
		server, err := s.Create(ctx, Input{Name: new("Server"), APIURL: new("https://10.0.0.6:55000")}, "x")
		if err != nil {
			t.Fatal(err)
		}
		org, err := s.Create(ctx, Input{Name: new("Org"), Scope: new(ScopeOrganization), OrgID: new("org1"), APIURL: new("https://10.0.0.5:55000")}, "x")
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{server.ID, org.ID} {
			if _, err := db.Exec(ctx, `INSERT INTO wazuh_alert_keys (connection_id, manager, alert_id, row_id, time_ms) VALUES (?, 'm', 'a1', 1, 1)`, id); err != nil {
				t.Fatal(err)
			}
		}
		kept := func(id string) bool {
			t.Helper()
			var n int
			if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_alert_keys WHERE connection_id = ?`, id).Scan(&n); err != nil {
				t.Fatal(err)
			}
			_, err := s.Connection(ctx, id)
			if (err == nil) != (n == 1) {
				t.Errorf("connection %s and its rows part: found %v, %d rows", id, err == nil, n)
			}
			return err == nil
		}
		// the last table on the list fails, after the others were deleted
		rename := func(from, to string) {
			if _, err := db.Exec(ctx, `ALTER TABLE `+from+` RENAME TO `+to); err != nil {
				t.Fatal(err)
			}
		}
		last := ConnectionTables[len(ConnectionTables)-1]
		rename(last, last+"_away")
		if _, _, err := s.Delete(ctx, server.ID, AdminLogin{}); err == nil {
			t.Error("the delete answered no error")
		}
		if _, err := db.Exec(ctx, `DELETE FROM organizations WHERE id = 'org1'`); err != nil {
			t.Fatal(err)
		}
		s.PruneOrganizations(ctx)
		clk.add(25 * time.Hour)
		s.PruneOrganizations(ctx)
		if !kept(server.ID) || !kept(org.ID) {
			t.Fatal("a failed delete took the connection")
		}
		rename(last+"_away", last)
		if _, _, err := s.Delete(ctx, server.ID, AdminLogin{}); err != nil {
			t.Fatal(err)
		}
		s.PruneOrganizations(ctx)
		if kept(server.ID) || kept(org.ID) {
			t.Error("the next try kept the connection")
		}
	})
}
