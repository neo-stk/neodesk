package wazuh

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// groupWorld is an install through Acme's one-group connection on a
// manager that refuses the group before the agent's first connection, as
// Wazuh does for the narrowed role.
func groupWorld(t *testing.T, db *store.DB) (*fleet, *Connection, *fakeAgents, *fakeRollout) {
	t.Helper()
	fl, _, _, ro := rolloutFleet(t, db)
	c, f := fl.connection(ScopeOrganization, "acme")
	c, _, err := fl.s.Update(t.Context(), c.ID, Input{AgentGroup: ptr("neodesk-acme")})
	if err != nil {
		t.Fatal(err)
	}
	if RoleGroup(c) != "neodesk-acme" {
		t.Fatalf("the connection's role is narrowed to %q", RoleGroup(c))
	}
	f.reg.beforeConnect = true
	fl.sync(c)
	return fl, c, f, ro
}

// waiting is whether the device's registration on the connection still
// waits for its group, and Wazuh's registration time it holds.
func (fl *fleet) waiting(c *Connection, agentID string) (bool, int64) {
	var pending int
	var at int64
	if err := fl.db.QueryRow(context.Background(), `SELECT group_pending, registered_ms FROM wazuh_registrations WHERE connection_id = ? AND agent_id = ?`,
		c.ID, agentID).Scan(&pending, &at); err != nil {
		return false, -1
	}
	return pending == 1, at
}

// An agent registered through a one-group connection is in no group
// until its first connection, and the narrowed role can't move it before
// (W100): the install registers without the group step, the device shows
// "installing" with its own code, the syncs before the agent's first
// connection try the move and hear "not yet", the first sync after it
// moves the agent and reads it back as the registration NeoDesk noted,
// and the next sync lists it.
func TestAnOrganizationsAgentJoinsItsGroupAfterItsFirstConnection(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, ro := groupWorld(t, db)
		ctx := t.Context()
		view, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Account: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		agent := view.AgentID
		if len(f.reg.groups) != 0 {
			t.Errorf("the install put the agent into a group: %v", f.reg.groups)
		}
		if w, _ := fl.waiting(c, agent); !w {
			t.Fatal("the registration isn't noted as waiting for its group")
		}
		fl.s.RunAnswered(ctx, "100000001", view.RunID, "success", success(agent, f.reg.keys[agent]))
		states, _ := fl.s.DeviceAgentStates(ctx, "100000001")
		var st AgentJobView
		for _, s := range states {
			if s.ConnectionID == c.ID {
				st = s
			}
		}
		if st.State != AgentInstalling || st.Code != CodeGroupPending {
			t.Errorf("the device before the agent's first connection: %+v", st)
		}
		// Not connected yet: Wazuh refuses, which is no failure
		fl.next()
		res := fl.sync(c)
		if res.Error != "" || len(f.reg.groups) != 0 {
			t.Errorf("a sync before the first connection: %q, moved %v", res.Error, f.reg.groups)
		}
		if w, _ := fl.waiting(c, agent); !w {
			t.Fatal("a refusal before the first connection dropped the registration")
		}
		// Connected (now in default): moved, read back, kept
		f.set(Agent{ID: agent, Name: "PC-01-100000001", Status: "active", Version: "Wazuh v4.14.11", Groups: []string{"default"},
			DateAdd: fl.now.Add(-AgentSyncEvery).UTC().Format(time.RFC3339)})
		fl.next()
		fl.sync(c)
		if len(f.reg.groups) != 1 || f.reg.groups[0] != agent+":neodesk-acme" || !slices.Equal(f.reg.ungrouped, []string{agent + ":default"}) {
			t.Fatalf("moved %v, taken out %v", f.reg.groups, f.reg.ungrouped)
		}
		// In its group only: out of default, where another one-group login
		// could take it (W102, W104)
		if got := f.groupsOf(agent); len(got) != 1 || got[0] != "neodesk-acme" {
			t.Errorf("the agent's groups after the move: %v", got)
		}
		if w, at := fl.waiting(c, agent); w || at == 0 {
			t.Errorf("after the move the registration waits %v with time %d", w, at)
		}
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, agent); a.AgentID != agent || a.DeviceID != "100000001" {
			t.Errorf("Acme's connection doesn't list its agent after the move: %+v", a)
		}
		states, _ = fl.s.DeviceAgentStates(ctx, "100000001")
		for _, s := range states {
			if s.ConnectionID == c.ID && s.Code == CodeGroupPending {
				t.Errorf("still waiting after the move: %+v", s)
			}
		}
		_ = ro
	})
}

// After a move that worked NeoDesk reads the agent: when its name or
// registration time aren't the registration's (Wazuh gave the id to
// another agent meanwhile), it is taken out of the group again at once,
// the note goes, an audit entry and a sync note say so, and the agent is
// never listed (W100).
func TestAnotherAgentUnderTheIDIsTakenOutOfTheGroupAgain(t *testing.T) {
	for name, other := range map[string]func(fl *fleet, id string) Agent{
		"another name": func(fl *fleet, id string) Agent {
			return Agent{ID: id, Name: "someone-else", Status: "active", Groups: []string{"default"}, DateAdd: fl.now.UTC().Format(time.RFC3339)}
		},
		"registered later": func(fl *fleet, id string) Agent {
			return Agent{ID: id, Name: "PC-01-100000001", Status: "active", Groups: []string{"default"},
				DateAdd: fl.now.Add(time.Hour).UTC().Format(time.RFC3339)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
				fl, c, f, _ := groupWorld(t, db)
				ctx := t.Context()
				audits := []string{}
				fl.s.o.Audit = func(_ context.Context, action, details string) { audits = append(audits, action+" "+details) }
				view, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Account: "admin"})
				if err != nil {
					t.Fatal(err)
				}
				agent := view.AgentID
				f.set(other(fl, agent))
				fl.next()
				res := fl.sync(c)
				if len(f.reg.ungrouped) != 1 || f.reg.ungrouped[0] != agent+":neodesk-acme" {
					t.Fatalf("moved %v, taken out %v", f.reg.groups, f.reg.ungrouped)
				}
				if w, at := fl.waiting(c, agent); w || at != -1 {
					t.Errorf("the note stayed: waiting %v, time %d", w, at)
				}
				if !strings.Contains(strings.Join(res.Notes, " "), "wasn't the agent NeoDesk registered") {
					t.Errorf("the sync notes %q", res.Notes)
				}
				found := false
				for _, a := range audits {
					found = found || strings.HasPrefix(a, "wazuh_agent_install_finished") && strings.HasSuffix(a, "group_undone")
				}
				if !found {
					t.Errorf("audit %q", audits)
				}
				fl.next()
				fl.sync(c)
				var listed int
				_ = fl.db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_agents WHERE connection_id = ? AND agent_id = ? AND gone_ms = 0`, c.ID, agent).Scan(&listed)
				if listed != 0 {
					t.Error("the other agent is listed")
				}
			})
		})
	}
}

// A registration whose install ended without the device taking it isn't
// waited for any more: the note goes and the registration is listed for
// removal; the bound is a week after the registration.
func TestAWaitingRegistrationIsGivenUp(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := groupWorld(t, db)
		ctx := t.Context()
		view, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Account: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		fl.next()
		fl.sync(c)
		if w, _ := fl.waiting(c, view.AgentID); !w {
			t.Fatal("given up while the install still runs")
		}
		fl.now = fl.now.Add(groupWaitBound + time.Hour)
		fl.sync(c)
		if w, at := fl.waiting(c, view.AgentID); w || at != -1 {
			t.Errorf("still waited for after a week: %v", w)
		}
		var listed int
		_ = fl.db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_removals WHERE connection_id = ? AND agent_id = ?`, c.ID, view.AgentID).Scan(&listed)
		if listed != 1 {
			t.Errorf("the registration given up is listed for removal %d times", listed)
		}
		if len(f.reg.groups) != 0 {
			t.Errorf("moved %v", f.reg.groups)
		}
	})
}

// An agent that passed its check but couldn't be taken out of default
// stays waiting: it is not stored or listed as the organization's agent,
// the device still waits, and the next sync does both steps again and
// ends with the agent in its group only (W104).
func TestAnAgentWaitsUntilItLeavesTheDefaultGroup(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := groupWorld(t, db)
		ctx := t.Context()
		view, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Account: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		agent := view.AgentID
		fl.s.RunAnswered(ctx, "100000001", view.RunID, "success", success(agent, f.reg.keys[agent]))
		f.set(Agent{ID: agent, Name: "PC-01-100000001", Status: "active", Version: "Wazuh v4.14.11", Groups: []string{"default"},
			DateAdd: fl.now.UTC().Format(time.RFC3339)})
		stored := func() int {
			var n int
			_ = fl.db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_agents WHERE connection_id = ? AND agent_id = ? AND gone_ms = 0`, c.ID, agent).Scan(&n)
			return n
		}
		pending := func() bool {
			states, _ := fl.s.DeviceAgentStates(ctx, "100000001")
			for _, s := range states {
				if s.ConnectionID == c.ID && s.Code == CodeGroupPending {
					return true
				}
			}
			return false
		}
		f.reg.failUngroup = 1
		fl.next()
		res := fl.sync(c)
		if w, _ := fl.waiting(c, agent); !w || stored() != 0 || !pending() {
			t.Errorf("a refused removal from default: waiting %v, stored %d, device waits %v; notes %q", w, stored(), pending(), res.Notes)
		}
		if got := f.groupsOf(agent); !slices.Equal(got, []string{"default", "neodesk-acme"}) {
			t.Errorf("the agent's groups after the refusal: %v", got)
		}
		fl.next()
		fl.sync(c)
		if got := f.groupsOf(agent); !slices.Equal(got, []string{"neodesk-acme"}) {
			t.Errorf("the agent's groups after the next sync: %v", got)
		}
		if w, _ := fl.waiting(c, agent); w || pending() {
			t.Errorf("still waiting after the agent left default: %v", w)
		}
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, agent); a.AgentID != agent || a.DeviceID != "100000001" {
			t.Errorf("Acme's connection doesn't list its agent: %+v", a)
		}
	})
}

// groupsOf is the fake agent's groups.
func (f *fakeAgents) groupsOf(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.agents {
		if a.ID == id {
			return slices.Clone(a.Groups)
		}
	}
	return nil
}

// Another agent sits under the noted id, the move works and its read-back
// fails once: the agent is not stored while its check isn't done, and not
// after the check took it out again (the review's probe).
func TestAnUncheckedAgentIsNotStored(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := groupWorld(t, db)
		ctx := t.Context()
		view, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Account: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		agent := view.AgentID
		f.set(Agent{ID: agent, Name: "globex-pc-200000001", Status: "active", Groups: []string{"default"}, DateAdd: fl.now.UTC().Format(time.RFC3339)})
		f.reg.failIDReads = 1
		stored := func() int {
			var n int
			_ = fl.db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_agents WHERE connection_id = ? AND agent_id = ? AND gone_ms = 0`, c.ID, agent).Scan(&n)
			return n
		}
		for i := 1; i <= 3; i++ {
			fl.next()
			fl.sync(c)
			if n := stored(); n != 0 {
				t.Errorf("sync %d stored the unchecked agent", i)
			}
		}
		if len(f.reg.ungrouped) != 1 {
			t.Errorf("taken out %v", f.reg.ungrouped)
		}
	})
}

// A waiting registration of a device that left the organization is given
// up at the next sync: its agent never joins the old organization's group.
func TestAWaitingRegistrationEndsWhenItsDeviceLeaves(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := groupWorld(t, db)
		ctx := t.Context()
		view, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Account: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		fl.exec(`DELETE FROM org_devices WHERE device_id = '100000001' AND org_id = 'acme'`)
		f.set(Agent{ID: view.AgentID, Name: "PC-01-100000001", Status: "active", Groups: []string{"default"}, DateAdd: fl.now.UTC().Format(time.RFC3339)})
		fl.next()
		fl.sync(c)
		if w, _ := fl.waiting(c, view.AgentID); w || len(f.reg.groups) != 0 {
			t.Errorf("still waiting %v, moved %v", w, f.reg.groups)
		}
	})
}

// An agent that an earlier sync put into the group before its device left is
// taken out of it again and not stored, also when Wazuh refuses that once.
func TestAGivenUpAgentLeavesTheGroupUnlisted(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := groupWorld(t, db)
		ctx := t.Context()
		view, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Account: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		agent := view.AgentID
		f.set(Agent{ID: agent, Name: "globex-pc-200000001", Status: "active", Groups: []string{"default"}, DateAdd: fl.now.UTC().Format(time.RFC3339)})
		f.reg.failIDReads = 1
		fl.next()
		fl.sync(c)
		if got := f.groupsOf(agent); !slices.Contains(got, "neodesk-acme") {
			t.Fatalf("the agent isn't in the group, so this proves nothing: %v", got)
		}
		fl.exec(`DELETE FROM org_devices WHERE device_id = '100000001' AND org_id = 'acme'`)
		f.reg.failUngroup = 1
		for i, waits := range []bool{true, false, false} {
			fl.next()
			fl.sync(c)
			var stored int
			if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_agents WHERE connection_id = ? AND agent_id = ?`, c.ID, agent).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if w, _ := fl.waiting(c, agent); w != waits || stored != 0 || slices.Contains(f.groupsOf(agent), "neodesk-acme") != waits {
				t.Errorf("sync %d: waiting %v, stored %d, groups %v", i+1, w, stored, f.groupsOf(agent))
			}
		}
	})
}

// Another agent under the noted id that can't be taken out of the group at
// once is not stored by any sync until it is out.
func TestAnotherAgentStaysUnlistedUntilItLeftTheGroup(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := groupWorld(t, db)
		ctx := t.Context()
		view, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Account: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		f.set(Agent{ID: view.AgentID, Name: "globex-pc-200000001", Status: "active", Groups: []string{"default"}, DateAdd: fl.now.UTC().Format(time.RFC3339)})
		f.reg.failUngroup = 2
		for i := range 4 {
			fl.next()
			fl.sync(c)
			var stored int
			if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_agents WHERE connection_id = ? AND agent_id = ?`, c.ID, view.AgentID).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != 0 {
				t.Errorf("sync %d stored the other agent", i+1)
			}
		}
		if got := f.groupsOf(view.AgentID); slices.Contains(got, "neodesk-acme") {
			t.Errorf("still in the group: %v", got)
		}
	})
}

// A sync that can't read which registrations still wait for their group
// stores no agent at all and says why: one of them may be another
// organization's.
func TestTheSyncStoresNothingWithoutTheWaitingRegistrations(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := groupWorld(t, db)
		view, err := fl.s.InstallAgent(t.Context(), InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Account: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		f.set(Agent{ID: view.AgentID, Name: "globex-pc-200000001", Status: "active", Groups: []string{"default", "neodesk-acme"}, DateAdd: fl.now.UTC().Format(time.RFC3339)})
		// Only the read of the waiting registrations names this column
		fl.exec(`ALTER TABLE wazuh_registrations RENAME COLUMN device_key TO device_key_away`)
		fl.next()
		res := fl.sync(c)
		var n int
		if err := db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wazuh_agents WHERE connection_id = ?`, c.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 || res.Complete || !strings.Contains(res.Error, "waiting for the group") {
			t.Errorf("%d agents stored, %+v", n, res)
		}
	})
}
