package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// eachWithOrganizations runs fn on both databases with the signal
// server's tables, which hold the organizations.
func eachWithOrganizations(t *testing.T, fn func(t *testing.T, db *store.DB)) {
	storetest.Each(t, func(t *testing.T, db *store.DB) { fn(t, storetest.Prepare(t, db, storetest.GoServerFirst)) })
}

// A connection is stored with its defaults and its passwords sealed for
// it; the view masks them, the mask sent back keeps them, an empty one
// removes them. Every column comes back as it was written, on both
// databases.
func TestConnectionsAreStoredWithSealedPasswords(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		s := testService(t, db)
		ctx := t.Context()
		c, err := s.Create(ctx, Input{Name: ptr("Wazuh"), APIURL: ptr("https://wazuh.example.org:55000/"),
			IndexerURL: ptr("https://wazuh.example.org:9200"), APIUser: ptr("ops"), APIPassword: ptr("Api-Secr3t."),
			IndexerPassword: ptr("Idx-Secr3t.")}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(c.ID, "wzc_") || c.Scope != ScopeServer || c.OrgID != "" || !c.Enabled || c.MinLevel != 7 || c.Budget != 30 ||
			c.APIUser != "ops" || c.IndexerUser != "" || c.APIURL != "https://wazuh.example.org:55000" || c.Revision != 1 ||
			c.Sync != (SyncSwitches{false, false, true, true, true}) || c.CreatedBy != "admin" {
			t.Errorf("created: %+v", c)
		}
		for _, sealed := range []string{c.APIPasswordSealed, c.IndexerPasswordSealed} {
			if sealed == "" || strings.Contains(sealed, "Secr3t") {
				t.Errorf("stored as %q", sealed)
			}
		}
		// Sealed for its field: the indexer's sealed value does not open as the API's
		if _, err := s.o.Box.Open(sealKind, c.ID, "api_password", c.IndexerPasswordSealed); err == nil {
			t.Error("a sealed password opens for another field")
		}
		v := s.ViewOf(ctx, c)
		raw, _ := json.Marshal(v)
		if v.APIPassword != integrations.Mask || v.IndexerPassword != integrations.Mask || strings.Contains(string(raw), "Secr3t") {
			t.Errorf("view: %s", raw)
		}

		after, changed, err := s.Update(ctx, c.ID, Input{APIPassword: ptr(integrations.Mask), IndexerPassword: ptr(""), MinLevel: ptr(10),
			Budget: ptr(60), DashboardURL: ptr("https://dash.example.org"), Sync: &struct {
				Agents          *bool `json:"agents"`
				Alerts          *bool `json:"alerts"`
				Vulnerabilities *bool `json:"vulnerabilities"`
				SCA             *bool `json:"sca"`
				Inventory       *bool `json:"inventory"`
			}{Agents: ptr(true)}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(changed, ",") != "dashboard_url,indexer_password,min_level,request_budget_count,sync.agents" || after.Revision != 2 {
			t.Errorf("changed: %v, revision %d", changed, after.Revision)
		}
		loaded, err := s.Connection(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.APIPasswordSealed != c.APIPasswordSealed || loaded.IndexerPasswordSealed != "" || loaded.MinLevel != 10 ||
			loaded.Budget != 60 || !loaded.Sync.Inventory || !loaded.Sync.Agents || loaded.DashboardURL != "https://dash.example.org" ||
			loaded.Revision != after.Revision || loaded.UpdatedMS != after.UpdatedMS {
			t.Errorf("loaded: %+v", loaded)
		}
		if cl := clientOf(t, s, loaded); cl.creds.apiPassword != "Api-Secr3t." || cl.creds.indexerPassword != "" {
			t.Errorf("client credentials: %+v", cl.creds)
		}
		// A write from an older read changes nothing
		stale := *c
		stale.Name = "stale"
		if err := updateSettings(ctx, db, &stale); !errors.Is(err, ErrChanged) {
			t.Errorf("a write of revision 1 over 2: %v", err)
		}

		list, err := s.Connections(ctx)
		if err != nil || len(list) != 1 {
			t.Fatalf("list: %v %v", list, err)
		}
		_, res, err := s.Delete(ctx, c.ID, AdminLogin{})
		if err != nil || res.Deleted != c.ID || len(res.LeftInWazuh) != 0 {
			t.Fatalf("delete: %+v %v", res, err)
		}
		if _, err := s.Connection(ctx, c.ID); err != ErrNotFound {
			t.Errorf("deleted: %v", err)
		}
	})
}

// An organization's connection belongs to that organization for good:
// scope and organization can't change, the database refuses a row
// where they don't fit, and when the organization is deleted its
// connections go with an audit entry each that names what stays in
// Wazuh.
func TestAConnectionBelongsToItsOrganization(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		s := testService(t, db)
		var entries []string
		s.o.Audit = func(_ context.Context, action, details string) { entries = append(entries, action+"|"+details) }
		ctx := t.Context()
		for _, id := range []string{"org1", "org2"} {
			if _, err := db.Exec(ctx, `INSERT INTO organizations (id, name, slug) VALUES (?, ?, ?)`, id, id, id); err != nil {
				t.Fatal(err)
			}
		}
		org, err := s.Create(ctx, Input{Name: ptr("Fernhill"), Scope: ptr(ScopeOrganization), OrgID: ptr("org1"), APIURL: ptr("https://10.0.0.5:55000")}, "x")
		if err != nil || org.OrgID != "org1" {
			t.Fatalf("an organization's connection: %+v %v", org, err)
		}
		server, err := s.Create(ctx, Input{Name: ptr("Server"), APIURL: ptr("https://10.0.0.6:55000")}, "x")
		if err != nil {
			t.Fatal(err)
		}
		for _, in := range []Input{{Scope: ptr(ScopeServer)}, {OrgID: ptr("org2")}, {Scope: ptr(ScopeOrganization), OrgID: ptr("org2")}} {
			if _, _, err := s.Update(ctx, org.ID, in); err == nil {
				t.Errorf("moved %+v", in)
			} else if bad, ok := IsInvalid(err); !ok || bad.Field != "scope" || !strings.Contains(bad.Message, "make a new connection") {
				t.Errorf("moving %+v: %v", in, err)
			}
		}
		if _, _, err := s.Update(ctx, server.ID, Input{Scope: ptr(ScopeOrganization), OrgID: ptr("org1")}); err == nil {
			t.Error("a server connection moved into an organization")
		}
		// The database holds the pair, whatever the code does
		for _, bad := range [][2]any{{ScopeServer, "org1"}, {ScopeOrganization, nil}, {ScopeOrganization, ""}} {
			_, err := db.Exec(ctx, `INSERT INTO wazuh_connections (id, scope, org_id, name, api_url, created_ms, updated_ms) VALUES (?, ?, ?, 'x', 'https://x', 1, 1)`,
				"wzc_bad", bad[0], bad[1])
			if err == nil {
				t.Errorf("the database took scope %v with organization %v", bad[0], bad[1])
				_, _ = db.Exec(ctx, `DELETE FROM wazuh_connections WHERE id = 'wzc_bad'`)
			}
		}
		// A restore that left the organizations table empty for a while:
		// the connection stops at once and is shown as orphaned, nothing is
		// deleted, and it works again when the organization is back
		clk := &clock{t: time.Unix(1_800_000_000, 0)}
		s.o.Now = clk.now
		if err := claimSetup(ctx, db, org.ID, "t1", time.Minute); err != nil {
			t.Fatal(err)
		}
		org.Owned = Owned{API: &OwnedAPI{User: &OwnedObject{Name: "neodesk-1a2b3c4d5e6f7a8b", ID: 9}}}
		if err := saveSetup(ctx, db, org, "t1", 1); err != nil {
			t.Fatal(err)
		}
		releaseSetup(ctx, db, org.ID, "t1")
		if _, err := db.Exec(ctx, `DELETE FROM organizations`); err != nil {
			t.Fatal(err)
		}
		s.PruneOrganizations(ctx)
		after, err := s.Connection(ctx, org.ID)
		if err != nil || after.OrgMissingSinceMS == 0 {
			t.Fatalf("an empty table for one run: %+v %v", after, err)
		}
		if _, err := s.Client(after); err == nil || !strings.Contains(err.Error(), "organization of this connection no longer exists") {
			t.Errorf("a connection without its organization works: %v", err)
		}
		if !s.ViewOf(ctx, after).Orphaned || s.ViewOf(ctx, server).Orphaned {
			t.Error("orphaned is not shown")
		}
		if _, err := db.Exec(ctx, `INSERT INTO organizations (id, name, slug) VALUES ('org1', 'org1', 'org1'), ('org2', 'org2', 'org2')`); err != nil {
			t.Fatal(err)
		}
		clk.add(23 * time.Hour)
		s.PruneOrganizations(ctx)
		after, _ = s.Connection(ctx, org.ID)
		if after == nil || after.OrgMissingSinceMS != 0 {
			t.Fatalf("the organization is back: %+v", after)
		}
		if _, err := s.Client(after); err != nil {
			t.Errorf("the connection doesn't work again: %v", err)
		}
		// Gone for good: marked, kept for 23 hours, kept while a setup
		// holds it, deleted after a day
		if _, err := db.Exec(ctx, `DELETE FROM organizations WHERE id = 'org1'`); err != nil {
			t.Fatal(err)
		}
		s.PruneOrganizations(ctx)
		clk.add(23 * time.Hour)
		s.PruneOrganizations(ctx)
		if _, err := s.Connection(ctx, org.ID); err != nil {
			t.Errorf("deleted before a day: %v", err)
		}
		clk.add(2 * time.Hour)
		if err := claimSetup(ctx, db, org.ID, "t2", time.Minute); err != nil {
			t.Fatal(err)
		}
		s.PruneOrganizations(ctx)
		if _, err := s.Connection(ctx, org.ID); err != nil {
			t.Errorf("deleted while a setup holds it: %v", err)
		}
		releaseSetup(ctx, db, org.ID, "t2")
		s.PruneOrganizations(ctx)
		if _, err := s.Connection(ctx, org.ID); err != ErrNotFound {
			t.Errorf("the organization's connection is still there after a day: %v", err)
		}
		if _, err := s.Connection(ctx, server.ID); err != nil {
			t.Errorf("the server's connection went too: %v", err)
		}
		if len(entries) != 1 || !strings.HasPrefix(entries[0], "wazuh_connection_deleted|"+org.ID) ||
			!strings.Contains(entries[0], "deleted with its organization org1, missing for a day") ||
			!strings.Contains(entries[0], "left in Wazuh: api user neodesk-1a2b3c4d5e6f7a8b") {
			t.Errorf("audit: %v", entries)
		}
	})
}

// A new address is a new server: its user and password come in the same
// change, and a side whose setup made objects in Wazuh keeps its address
// until they are removed.
func TestANewAddressNeedsItsOwnLogin(t *testing.T) {
	s := testService(t, nil)
	s.o.Guard = func() *integrations.Guard { return integrations.DefaultGuard }
	ctx := t.Context()
	c, err := s.Create(ctx, Input{Name: ptr("W"), APIURL: ptr("https://10.0.0.5:55000"), IndexerURL: ptr("https://10.0.0.5:9200"),
		APIUser: ptr("ops"), APIPassword: ptr("Old-Passw0rd."), IndexerUser: ptr("ops"), IndexerPassword: ptr("Old-Passw0rd.")}, "x")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		in    Input
		field string
	}{
		{Input{APIURL: ptr("https://10.0.0.6:55000")}, "api_password"},
		{Input{APIURL: ptr("https://10.0.0.6:55000"), APIUser: ptr("ops"), APIPassword: ptr(integrations.Mask)}, "api_password"},
		{Input{APIURL: ptr("https://10.0.0.6:55000"), APIPassword: ptr("New-Passw0rd.")}, "api_password"},
		{Input{IndexerURL: ptr("https://10.0.0.6:9200"), IndexerUser: ptr("ops")}, "indexer_password"},
	} {
		if _, _, err := s.Update(ctx, c.ID, tc.in); err == nil {
			t.Errorf("%+v went through", tc.in)
		} else if bad, ok := IsInvalid(err); !ok || bad.Field != tc.field {
			t.Errorf("%+v: %v", tc.in, err)
		}
	}
	moved, _, err := s.Update(ctx, c.ID, Input{APIURL: ptr("https://10.0.0.6:55000"), APIUser: ptr("ops2"), APIPassword: ptr("New-Passw0rd.")})
	if err != nil || moved.APIURL != "https://10.0.0.6:55000" || moved.APIUser != "ops2" {
		t.Fatalf("a move with its login: %+v %v", moved, err)
	}
	if cl := clientOf(t, s, moved); cl.creds.apiPassword != "New-Passw0rd." {
		t.Error("the new address got the old password")
	}
	// With objects of the setup on the indexer, its address stays
	if err := claimSetup(ctx, s.o.DB, c.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	moved.Owned = Owned{Indexer: &OwnedIndexer{User: &OwnedObject{Name: "neodesk-0123456789abcdef"}}}
	if err := saveSetup(ctx, s.o.DB, moved, "t", 1); err != nil {
		t.Fatal(err)
	}
	releaseSetup(ctx, s.o.DB, c.ID, "t")
	_, _, err = s.Update(ctx, c.ID, Input{IndexerURL: ptr("https://10.0.0.6:9200"), IndexerUser: ptr("x"), IndexerPassword: ptr("New-Passw0rd.")})
	if bad, ok := IsInvalid(err); !ok || bad.Field != "indexer_url" || !strings.Contains(bad.Message, "remove them first") {
		t.Errorf("moving an indexer with objects: %v", err)
	}
}

// What a connection takes: https addresses the guard allows, CA
// certificates that are only certificates, user names Wazuh takes, levels
// and budgets in range.
func TestConnectionSettingsAreChecked(t *testing.T) {
	s := testService(t, nil)
	s.o.Guard = func() *integrations.Guard { return integrations.DefaultGuard }
	good := func() Input {
		return Input{Name: ptr("Wazuh"), APIURL: ptr("https://10.0.0.5:55000"), IndexerURL: ptr("https://10.0.0.5:9200")}
	}
	if _, err := s.Create(t.Context(), good(), "x"); err != nil {
		t.Fatalf("a Wazuh on the LAN: %v", err)
	}
	ca := otherCA(t)
	for _, tc := range []struct {
		field string
		edit  func(*Input)
	}{
		{"name", func(in *Input) { in.Name = ptr("") }},
		{"api_url", func(in *Input) { in.APIURL = nil }},
		{"api_url", func(in *Input) { in.APIURL = ptr("http://10.0.0.5:55000") }},
		{"api_url", func(in *Input) { in.APIURL = ptr("https://127.0.0.1:55000") }},
		{"api_url", func(in *Input) { in.APIURL = ptr("https://169.254.169.254") }},
		{"api_url", func(in *Input) { in.APIURL = ptr("https://user:pw@10.0.0.5:55000") }},
		{"api_url", func(in *Input) { in.APIURL = ptr("https://10.0.0.5:55000/?x=1") }},
		{"indexer_url", func(in *Input) { in.IndexerURL = ptr("https://localhost:9200") }},
		{"dashboard_url", func(in *Input) { in.DashboardURL = ptr("ftp://dash") }},
		{"api_user", func(in *Input) { in.APIUser = ptr("neo desk") }},
		{"indexer_user", func(in *Input) { in.IndexerUser = ptr(strings.Repeat("a", 65)) }},
		{"ca_certs", func(in *Input) { in.CACerts = ptr("not a certificate") }},
		{"ca_certs", func(in *Input) { in.CACerts = ptr("Wazuh root CA\n" + ca) }},
		{"ca_certs", func(in *Input) { in.CACerts = ptr(ca + "\nsee the wiki\n" + ca) }},
		{"ca_certs", func(in *Input) { in.CACerts = ptr(ca + "trailing words") }},
		{"ca_certs", func(in *Input) {
			in.CACerts = ptr("-----BEGIN CERTIFICATE-----\nbroken\n-----END CERTIFICATE-----\n" + ca)
		}},
		{"min_level", func(in *Input) { in.MinLevel = ptr(17) }},
		{"request_budget_count", func(in *Input) { in.Budget = ptr(0) }},
		{"request_budget_count", func(in *Input) { in.Budget = ptr(301) }},
		{"scope", func(in *Input) { in.Scope = ptr("device_group") }},
		{"org_id", func(in *Input) { in.Scope = ptr(ScopeOrganization) }},
		{"org_id", func(in *Input) { in.OrgID = ptr("org1") }},
	} {
		in := good()
		tc.edit(&in)
		_, err := s.Create(t.Context(), in, "x")
		if bad, ok := IsInvalid(err); !ok || bad.Field != tc.field {
			t.Errorf("%s: %v", tc.field, err)
		}
	}
	// Two certificates with blank lines around them are fine
	in := good()
	in.CACerts = ptr("\n" + ca + "\n\n" + ca + "\n")
	if _, err := s.Create(t.Context(), in, "x"); err != nil {
		t.Errorf("two certificates: %v", err)
	}
	// Without the key file nothing secret can be stored
	s.o.Box = nil
	in = good()
	in.APIPassword = ptr("pw")
	if _, err := s.Create(t.Context(), in, "x"); err != integrations.ErrNoKey {
		t.Errorf("without a key: %v", err)
	}
}

func TestAgentSyncIsOffForNewConnectionsAndKeptOnUpgrade(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		s := testService(t, db)
		ctx := t.Context()
		if _, err := db.Exec(ctx, `INSERT INTO wazuh_connections (id, name, api_url, created_ms, updated_ms)
			VALUES ('store-default', 'Wazuh', 'https://wazuh.example.org', 0, 0)`); err != nil {
			t.Fatal(err)
		}
		c, err := s.Connection(ctx, "store-default")
		if err != nil || c.Sync.Agents || c.Sync.Alerts {
			t.Fatalf("store defaults: %+v, %v", c, err)
		}
		// An install from before this version: the table made with the old
		// defaults (sync_agents and sync_alerts 1) and a connection in it
		old := tables[0]
		oldDDL := strings.NewReplacer("sync_agents INTEGER NOT NULL DEFAULT 0", "sync_agents INTEGER NOT NULL DEFAULT 1",
			"sync_alerts INTEGER NOT NULL DEFAULT 0", "sync_alerts INTEGER NOT NULL DEFAULT 1").Replace(db.Pick(old.sqlite, old.postgres))
		if oldDDL == db.Pick(old.sqlite, old.postgres) {
			t.Fatal("the old defaults are no longer in the table's DDL")
		}
		for _, q := range []string{db.Pick(`DROP TABLE wazuh_connections`, `DROP TABLE wazuh_connections CASCADE`), oldDDL,
			`INSERT INTO wazuh_connections (id, name, api_url, created_ms, updated_ms) VALUES ('before-upgrade', 'Wazuh', 'https://wazuh.example.org', 0, 0)`} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if err := Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		// The existing connection keeps its switch; a new one starts off
		// although the old table's default is still 1
		made, err := s.Create(ctx, Input{Name: ptr("After"), APIURL: ptr("https://wazuh.example.org:55000")}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		for id, on := range map[string]bool{"before-upgrade": true, made.ID: false} {
			c, err := s.Connection(ctx, id)
			if err != nil || c.Sync.Agents != on {
				t.Errorf("after the upgrade, %s: %+v, %v", id, c, err)
			}
		}
	})
}

// The switch for the device audit file is off on a new connection, is
// stored on both databases when switched on and off again, and shows in
// the view; a connection made with it on keeps it.
func TestTheAuditFileSwitchIsStored(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		s := testService(t, db)
		ctx := t.Context()
		c, err := s.Create(ctx, Input{Name: ptr("Wazuh"), APIURL: ptr("https://wazuh.example.org:55000")}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Connection(ctx, c.ID); got.AuditFile || s.ViewOf(ctx, got).AuditFile {
			t.Fatal("a new connection has the audit file switch on")
		}
		for _, on := range []bool{true, false} {
			_, changed, err := s.Update(ctx, c.ID, Input{AuditFile: ptr(on)})
			if err != nil || !contains(changed, "audit_file") {
				t.Fatalf("switch to %v: %v %v", on, changed, err)
			}
			if got, _ := s.Connection(ctx, c.ID); got.AuditFile != on || s.ViewOf(ctx, got).AuditFile != on {
				t.Errorf("stored %v, want %v", got.AuditFile, on)
			}
		}
		made, err := s.Create(ctx, Input{Name: ptr("Other"), APIURL: ptr("https://wazuh2.example.org:55000"), AuditFile: ptr(true)}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Connection(ctx, made.ID); !got.AuditFile {
			t.Error("a connection made with the switch on lost it")
		}
	})
}

// A connection is stored with its group or not at all, and an
// organization's connection without a group, from before groups were
// required, reads no agents and is not set up.
func TestAnOrganizationsConnectionNeedsItsGroup(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		ctx := t.Context()
		c, _ := fl.connection(ScopeOrganization, "acme", active("001", "pc-01", ""))
		count := func(table string) (n int) {
			t.Helper()
			if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}

		fl.exec(`UPDATE wazuh_connections SET agent_group = '' WHERE id = ?`, c.ID)
		res := fl.sync(c)
		if key, group, ok := SharedRefusalKey(res.Error); !ok || key != "wazuh_agent_group_required" || group != OrgGroupName("acme") || count("wazuh_agents") != 0 {
			t.Errorf("a sync without the group: %+v, %d agents", res, count("wazuh_agents"))
		}
		_, err := fl.s.SetUp(ctx, c.ID, AdminLogin{APIUser: "wazuh", APIPassword: "Adm1n-Secr3t."})
		if bad, ok := IsInvalid(err); !ok || bad.Field != "agent_group" {
			t.Errorf("a setup without the group: %v", err)
		}
		fl.exec(`UPDATE wazuh_connections SET agent_group = 'default' WHERE id = ?`, c.ID)
		if res := fl.sync(c); res.Error != "" || count("wazuh_agents") != 1 {
			t.Errorf("a sync with the group: %+v", res)
		}

		// What was stored before is shown to nobody while the group is missing
		fl.device("100000001", "pc-01", "", "acme")
		fl.exec(`UPDATE wazuh_agents SET device_id = '100000001', link_kind = 'manual'`)
		shown := func() (agents, onDevice, counted int, readable bool) {
			t.Helper()
			list, err := fl.s.Agents(ctx, c.ID, AgentFilter{Gone: "all"})
			if err != nil {
				t.Fatal(err)
			}
			_, one := fl.s.Agent(ctx, c.ID, "001")
			dev, err := fl.s.DeviceAgents(ctx, "100000001")
			if err != nil {
				t.Fatal(err)
			}
			cov, err := fl.s.Coverage(ctx, c.ID)
			if err != nil {
				t.Fatal(err)
			}
			return list.Total + len(list.Agents), len(dev), cov.Agents, one == nil
		}
		if agents, onDevice, counted, readable := shown(); agents != 2 || onDevice != 1 || counted != 1 || !readable {
			t.Fatalf("with the group: %d agents, %d on the device, %d counted, readable %v", agents, onDevice, counted, readable)
		}
		fl.exec(`UPDATE wazuh_connections SET agent_group = '', sync_vulnerabilities = 1 WHERE id = ?`, c.ID)
		if agents, onDevice, counted, readable := shown(); agents+onDevice+counted != 0 || readable {
			t.Errorf("without the group: %d agents, %d on the device, %d counted, readable %v", agents, onDevice, counted, readable)
		}
		stateless, err := loadConnection(ctx, db, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fl.s.runDeviceState(ctx, stateless, SyncVulnerabilities, nil); !errors.Is(err, ErrSyncOff) {
			t.Errorf("the state read without the group: %v", err)
		}

		// The second of the two writes fails
		fl.exec(`ALTER TABLE wazuh_connections RENAME COLUMN sca_policy TO sca_policy_away`)
		if _, err := fl.s.Create(ctx, Input{Name: ptr("Acme 2"), Scope: ptr(ScopeOrganization), OrgID: ptr("acme"), APIURL: ptr("https://10.0.0.7:55000"), Sync: syncAgents(true)}, "x"); err == nil {
			t.Fatal("the connection was made without its second write")
		}
		if n := count("wazuh_connections"); n != 1 {
			t.Errorf("%d connections after the failed create, want 1", n)
		}
	})
}

// Whether the account of a rollout still belongs to the organization is
// asked by the account, never by a row that only has its name because the
// first read failed.
func TestAFailedMembershipReadReachesNothing(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		c, _ := fl.connection(ScopeOrganization, "acme")
		fl.exec(`INSERT INTO users (username, password_hash, role) VALUES ('olga', 'x', 'operator')`)
		fl.exec(`ALTER TABLE org_users RENAME TO org_users_away`)
		// A row with the name of the account; reading whose it is fails
		fl.exec(`CREATE VIEW org_users AS SELECT id AS org_id, CAST('olga' AS TEXT) AS username, ` +
			db.Pick(`json('{' || id)`, `1 / (length(id) - length(id))`) + ` AS server_user_id FROM organizations WHERE id = 'acme'`)
		if ok, err := fl.s.accountReaches(t.Context(), "olga", c); ok || err == nil {
			t.Errorf("reaches %v, %v; want the error", ok, err)
		}
	})
}

// TestTheManagersOwnAgentIsKnownInATransaction: a link of an
// organization's connection asks for the manager's own agent within its
// transaction, which needs no second connection for it.
func TestTheManagersOwnAgentIsKnownInATransaction(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		storetest.OneConnection(t, db)
		s := testService(t, db)
		if err := db.InTx(t.Context(), func(*store.Tx) error {
			if id := s.managerAgentOf(&Connection{Scope: ScopeOrganization, OrgID: "acme", Version: "4.14.11"}); id != "000" {
				t.Errorf("the manager's own agent is %q", id)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
