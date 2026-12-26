package wazuh

import (
	"errors"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A sync whose connection changes after it read the list (another group)
// stores nothing of the old list: no agent, no suggestion, no record.
// A sync that lost its claim writes nothing more either: no link, no
// suggestion, no record.
func TestSupersededSyncStoresNothing(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		ctx := t.Context()
		fl.device("100000001", "pc-01", "", "")
		fl.device("100000003", "pc-03", "", "")
		c, f := fl.connection(ScopeServer, "", active("001", "x1", ""), active("002", "x2", ""))
		f.labels["001"] = map[string]string{LabelDeviceID: "100000001"}
		fl.s.afterAgentList = func() {
			if _, _, err := fl.s.Update(ctx, c.ID, Input{AgentGroup: ptr("acme")}); err != nil {
				t.Errorf("update during the sync: %v", err)
			}
		}
		res := fl.sync(c)
		fl.s.afterAgentList = nil
		if !strings.HasPrefix(res.Error, "superseded") || res.Complete {
			t.Errorf("the sync of the old group: %+v", res)
		}
		for _, table := range []string{"wazuh_agents", "wazuh_link_suggestions", "wazuh_syncs"} {
			if n, _ := countRows(t, db, `SELECT COUNT(*) FROM `+table+` WHERE connection_id = ?`, c.ID); n != 0 {
				t.Errorf("%s: %d rows of the old group", table, n)
			}
		}

		// The generation alone: a sync that read before it moved on stores
		// nothing, though it holds its claim
		fl.s.afterAgentList = func() {
			fl.exec(`UPDATE wazuh_connections SET inventory_gen = inventory_gen + 1 WHERE id = ?`, c.ID)
		}
		fl.next()
		res = fl.sync(c)
		fl.s.afterAgentList = nil
		if !strings.HasPrefix(res.Error, "superseded") {
			t.Errorf("the sync under the old generation: %+v", res)
		}
		if n, _ := countRows(t, db, `SELECT COUNT(*) FROM wazuh_agents WHERE connection_id = ?`, c.ID); n != 0 {
			t.Errorf("%d agents stored under the old generation", n)
		}

		// Under the new group: a first sync, then one that loses its claim
		// after it stored the list and read the labels
		in := active("001", "x1", "")
		in.Groups = []string{"default", "acme"}
		f.set(in)
		fl.next()
		if res := fl.sync(c); res.Error != "" {
			t.Fatalf("first sync of the group: %+v", res)
		}
		before, _ := fl.s.SyncStateOf(ctx, c.ID, SyncAgents)
		fl.register(c, "001", "100000001")
		in3 := active("003", "x3", "")
		in3.Groups = in.Groups
		f.set(in, in3)
		f.labels["003"] = map[string]string{LabelDeviceID: "100000003"}
		fl.s.beforeRelinkWrite = func() {
			fl.exec(`UPDATE wazuh_syncs SET claim_token = 'another-run' WHERE connection_id = ?`, c.ID)
		}
		fl.next()
		res = fl.sync(c)
		fl.s.beforeRelinkWrite = nil
		if !strings.HasPrefix(res.Error, "superseded") || res.Linked != 0 {
			t.Errorf("the sync that lost its claim: %+v", res)
		}
		if a := fl.agent(c, "001"); a.DeviceID != "" {
			t.Errorf("linked without the claim: %+v", a)
		}
		if got := fl.suggestions(c); got["003>100000003"] != "" {
			t.Errorf("suggested without the claim: %v", got)
		}
		if st, _ := fl.s.SyncStateOf(ctx, c.ID, SyncAgents); st.LastRunMS != before.LastRunMS || st.Error != "" {
			t.Errorf("recorded without the claim: %+v", st)
		}
	})
}

// A relink that read the agents before a device got a new id links
// nothing to the old id: the new id moved the row's revision.
func TestRelinkThatReadBeforeARenameLinksNothing(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "pc-01", "", "")
		c, _ := fl.connection(ScopeServer, "", active("001", "x1", ""))
		fl.sync(c)
		fl.register(c, "001", "100000001")
		// What the device's new id does in its transaction (db package)
		fl.s.beforeRelinkWrite = func() {
			fl.exec(`UPDATE peers SET id = '100000009' WHERE id = '100000001'`)
			fl.exec(`UPDATE wazuh_agents SET registered_device_id = '100000009', rev = rev + 1 WHERE registered_device_id = '100000001'`)
			fl.exec(`UPDATE wazuh_registrations SET device_id = '100000009' WHERE device_id = '100000001'`)
		}
		fl.next()
		res := fl.sync(c)
		fl.s.beforeRelinkWrite = nil
		if a := fl.agent(c, "001"); a.DeviceID != "" {
			t.Errorf("linked to the old id: %+v", a)
		}
		if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "changed meanwhile") {
			t.Errorf("notes: %q", res.Notes)
		}
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, "001"); a.DeviceID != "100000009" {
			t.Errorf("the next sync: %+v", a)
		}
	})
}

// A link checks the device by its row, not its id: a device read before
// another row took its id is not linked.
func TestLinkChecksTheDeviceRow(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		ctx := t.Context()
		fl.device("100000001", "pc-01", "", "")
		c, _ := fl.connection(ScopeServer, "", active("001", "x1", ""))
		fl.sync(c)
		d, err := fl.s.visibleDevice(ctx, c, "100000001")
		if err != nil {
			t.Fatal(err)
		}
		fl.exec(`UPDATE peers SET uuid = 'another-device' WHERE id = '100000001'`)
		err = db.InTx(ctx, func(tx *store.Tx) error {
			_, err := fl.s.linkTx(ctx, tx, c, "001", d, "admin", LinkManual)
			return err
		})
		if !errors.Is(err, ErrDeviceNotVisible) {
			t.Errorf("link to a device read as another row: %v", err)
		}
		if a := fl.agent(c, "001"); a.DeviceID != "" {
			t.Errorf("linked: %+v", a)
		}
	})
}

// A write against a registration that Wazuh replaced under the same id
// changes nothing, even at the same revision.
func TestWriteAgainstAReplacedRegistrationChangesNothing(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		ctx := t.Context()
		fl.device("100000001", "pc-01", "", "")
		c, f := fl.connection(ScopeServer, "", active("001", "x1", ""))
		fl.sync(c)
		old := fl.agent(c, "001")
		re := active("001", "x1", "")
		re.DateAdd = "2026-12-20T08:00:00+00:00"
		f.set(re)
		fl.next()
		if res := fl.sync(c); res.Reregistered != 1 {
			t.Fatalf("sync: %+v", res)
		}
		now := fl.agent(c, "001")
		if now.RowKey == old.RowKey {
			t.Fatalf("the new registration kept the row identity %q", now.RowKey)
		}
		old.Rev = now.Rev
		old.DeviceID, old.LinkKind, old.LinkedBy = "100000001", LinkManual, "admin"
		err := db.InTx(ctx, func(tx *store.Tx) error { return writeLink(ctx, tx, old) })
		if !errors.Is(err, errRaced) {
			t.Errorf("write against the old registration: %v", err)
		}
		if a := fl.agent(c, "001"); a.DeviceID != "" {
			t.Errorf("the new registration got the old one's link: %+v", a)
		}
	})
}

// Replacing a person's link by a proof is one transaction: when the
// winning agent changes before it, the person's link stays, and the sync
// says so. A proof of the agent a person linked already says so too.
func TestReplacingALinkIsOneTransaction(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		ctx := t.Context()
		fl.device("100000001", "pc-01", "", "")
		fl.device("100000002", "pc-02", "", "")
		fl.device("100000005", "pc-05", "", "")
		c, _ := fl.connection(ScopeServer, "", active("003", "x3", ""), active("004", "x4", ""), active("005", "x5", ""))
		fl.sync(c)
		if _, err := fl.s.Link(ctx, c.ID, "003", "100000001", "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := fl.s.Link(ctx, c.ID, "005", "100000005", "admin"); err != nil {
			t.Fatal(err)
		}
		fl.register(c, "004", "100000001")
		fl.register(c, "005", "100000005")
		fl.s.beforeRelinkWrite = func() {
			if _, err := fl.s.Link(ctx, c.ID, "004", "100000002", "admin"); err != nil {
				t.Errorf("link during the sync: %v", err)
			}
		}
		fl.audit = nil
		fl.next()
		res := fl.sync(c)
		fl.s.beforeRelinkWrite = nil
		if a := fl.agent(c, "003"); a.DeviceID != "100000001" || a.LinkKind != LinkManual {
			t.Errorf("the person's link ended without its replacement: %+v", a)
		}
		if a := fl.agent(c, "004"); a.DeviceID != "100000002" || a.LinkKind != LinkManual {
			t.Errorf("the person's change to the winner: %+v", a)
		}
		raced := "agent 004 was not linked to device 100000001 by NeoDesk's registration: the agent, the device or its link changed meanwhile, and stay as they are"
		upgraded := "agent 005 linked to device 100000005 by NeoDesk's registration; its own manual link to the device, made by a person, is proven now"
		if strings.Join(res.Notes, "\n") != raced+"\n"+upgraded {
			t.Errorf("notes: %q", res.Notes)
		}
		if len(fl.audit) != 1 || !strings.HasSuffix(fl.audit[0], upgraded) {
			t.Errorf("audit: %q", fl.audit)
		}
		if a := fl.agent(c, "005"); a.DeviceID != "100000005" || a.LinkKind != LinkRegistered {
			t.Errorf("the proven link: %+v", a)
		}
	})
}

// The rows a connection keeps are capped, not only one listing: agents
// still kept from earlier syncs count.
func TestStoredAgentsAreCappedPerConnection(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		maxAgentsPerConnection = 4
		t.Cleanup(func() { maxAgentsPerConnection = MaxAgentsPerConnection })
		c, f := fl.connection(ScopeServer, "", active("001", "a1", ""), active("002", "a2", ""))
		if res := fl.sync(c); !res.Complete || res.Capped {
			t.Fatalf("first: %+v", res)
		}
		f.set(active("003", "a3", ""), active("004", "a4", ""))
		fl.next()
		res := fl.sync(c)
		if !res.Capped || res.Complete {
			t.Errorf("second: %+v", res)
		}
		if n, _ := countRows(t, db, `SELECT COUNT(*) FROM wazuh_agents WHERE connection_id = ?`, c.ID); n != 4 {
			t.Errorf("stored rows: %d, want 4", n)
		}
	})
}

// The relink reports a database error in either phase as the sync's
// error; only a row that changed meanwhile is skipped with a note.
func TestRelinkReportsDatabaseErrors(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		if db.Pick("sqlite", "postgres") == "postgres" {
			t.Skip("the failing write is a SQLite trigger")
		}
		fl := newFleet(t, db)
		ctx := t.Context()
		fl.device("100000001", "pc-01", "", "")
		fl.device("100000002", "pc-02", "", "")
		c, _ := fl.connection(ScopeServer, "", active("001", "x1", ""), active("002", "x2", ""))
		fl.sync(c)
		if _, err := fl.s.Link(ctx, c.ID, "002", "100000002", "admin"); err != nil {
			t.Fatal(err)
		}
		fail := func(agent string) {
			fl.exec(`DROP TRIGGER IF EXISTS wz_fail`)
			fl.exec(`CREATE TRIGGER wz_fail BEFORE UPDATE OF device_id ON wazuh_agents WHEN NEW.agent_id = '` + agent + `'
				BEGIN SELECT RAISE(ABORT, 'wz-test-failure'); END`)
		}
		// An end: device 2 goes
		fail("002")
		fl.exec(`DELETE FROM peers WHERE id = '100000002'`)
		fl.next()
		if res := fl.sync(c); !strings.Contains(res.Error, "wz-test-failure") {
			t.Errorf("end phase: %+v", res)
		}
		// A start: NeoDesk registered 001 for device 1
		fail("001")
		fl.register(c, "001", "100000001")
		fl.next()
		if res := fl.sync(c); !strings.Contains(res.Error, "wz-test-failure") {
			t.Errorf("start phase: %+v", res)
		}
	})
}
