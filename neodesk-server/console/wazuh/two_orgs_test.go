package wazuh

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// A device in two organizations is served by both organizations'
// connections (W98): after Globex's device also joins Acme, Globex's
// imported alert still fits (it raises and opens its ticket), Globex's
// rollout by organization still selects the device, its state sync still
// reads the agent and its coverage still counts the link, and so do the
// server connection's for its own agent on the device, whose open
// suggestion stays; Acme's
// connection counts none of Globex's agent.
func TestADeviceOfTwoOrganizationsIsServedByBoth(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.s.SetAgentFleet(&fakeRollout{capable: true, keys: map[string][]byte{}, incapable: map[string]bool{}, restricted: map[string]string{}})
		ctx := context.Background()
		fl.device("222222222", "pc-globex", "", "globex")
		globex, _ := fl.connection(ScopeOrganization, "globex", active("001", "pc-globex", ""))
		fl.sync(globex)
		if _, err := fl.s.Link(ctx, globex.ID, "001", "222222222", "test"); err != nil {
			t.Fatal(err)
		}
		a := fl.agent(globex, "001")
		row := &AlertRow{AgentID: "001", DeviceID: "222222222", AgentRow: a.RowKey}
		fits := func() bool {
			t.Helper()
			_, ok, err := fl.s.fitsNow(ctx, globex, row, true)
			if err != nil {
				t.Fatal(err)
			}
			return ok
		}
		selected := func(c *Connection, org string) bool {
			t.Helper()
			facts, err := fl.s.rolloutFacts(ctx, c, &Rollout{Scope: RolloutScopeOrganization, ScopeOrgID: org}, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range facts {
				if f.ID == "222222222" {
					return true
				}
			}
			return false
		}
		// The server's connection has its own agent on the device, linked
		// while the device was Globex's only
		server, _ := fl.connection(ScopeServer, "", active("005", "pc-globex", ""), active("006", "pc-globex", ""))
		fl.sync(server)
		if _, err := fl.s.Link(ctx, server.ID, "005", "222222222", "test"); err != nil {
			t.Fatal(err)
		}
		stateRead := func(conn *Connection, agentID string) bool {
			t.Helper()
			c, err := loadConnection(ctx, db, conn.ID)
			if err != nil {
				t.Fatal(err)
			}
			targets, err := fl.s.stateTargets(ctx, c, SyncVulnerabilities, "", 1<<62, 10)
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range targets {
				if x.agentID == agentID && x.device.ID == "222222222" {
					return true
				}
			}
			return false
		}
		covered := func(c *Connection) CoverageNumbers {
			t.Helper()
			cov, err := fl.s.Coverage(ctx, c.ID)
			if err != nil {
				t.Fatal(err)
			}
			return cov.CoverageNumbers
		}
		// and a second agent of the same name stays a suggestion
		suggested := func() bool {
			t.Helper()
			l, err := fl.s.Suggestions(ctx, server.ID, "open", 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range l.Suggestions {
				if x.AgentID == "006" && x.DeviceID == "222222222" {
					return true
				}
			}
			return false
		}
		ready := func() bool {
			return fits() && selected(globex, "globex") && stateRead(globex, "001") && stateRead(server, "005") &&
				covered(globex).DevicesWithoutAgent == 0 && covered(server).DevicesWithoutAgent == 0 && suggested()
		}
		if !ready() {
			t.Fatalf("Globex's device before it joined Acme: fits %v, selected %v, state %v %v, coverage %+v %+v, suggested %v", fits(), selected(globex, "globex"),
				stateRead(globex, "001"), stateRead(server, "005"), covered(globex), covered(server), suggested())
		}
		acme, _ := fl.connection(ScopeOrganization, "acme")
		// Acme comes first by name: "the first organization" would be Acme's
		fl.exec(`INSERT INTO org_devices (org_id, device_id) VALUES ('acme', '222222222')`)
		if !fits() {
			t.Error("Globex's alert of its device no longer fits once the device is Acme's too")
		}
		if !selected(globex, "globex") {
			t.Error("Globex's rollout skips its device once the device is Acme's too")
		}
		if !stateRead(globex, "001") {
			t.Error("Globex's state sync skips its agent once the device is Acme's too")
		}
		if !stateRead(server, "005") {
			t.Error("the server connection's state sync skips its agent once the device is Acme's too")
		}
		if !suggested() {
			t.Error("the server connection's suggestion for the device is gone once the device is Acme's too")
		}
		if got := covered(server); got.DevicesWithoutAgent != 0 {
			t.Errorf("the server connection's coverage loses the link once the device is Acme's too: %+v", got)
		}
		if got := covered(globex); got.Devices != 1 || got.DevicesWithoutAgent != 0 {
			t.Errorf("Globex's coverage once the device is Acme's too: %+v", got)
		}
		// Acme's connection sees the device as Acme's, without an agent of
		// its own: Globex's agent is none of its
		if got := covered(acme); got.Devices != 1 || got.DevicesWithoutAgent != 1 || got.Agents != 0 {
			t.Errorf("Acme's coverage counts Globex's agent: %+v", got)
		}
	})
}
