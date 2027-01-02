package wazuh

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// agentsNamed are the fake Wazuh's agents of a name.
func agentsNamed(f *fakeAgents, name string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for _, a := range f.agents {
		if a.Name == name {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

func (fl *fleet) removals(connID string) int {
	var n int
	_ = fl.db.QueryRow(fl.t.Context(), `SELECT COUNT(*) FROM wazuh_removals WHERE connection_id = ?`, connID).Scan(&n)
	return n
}

// An install whose registration NeoDesk made but couldn't finish (the
// group assignment failed, as right after the setup) leaves a removal
// with the registration's time: the next install removes it at once,
// after reading it back as NeoDesk's, and registers again. One agent of
// the device's name is left in Wazuh and no removal waits.
func TestAnInstallRemovesItsOwnUnfinishedRegistration(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := rolloutFleet(t, db)
		ctx := t.Context()
		name := AgentNameFor("PC 01", "100000001")
		req := InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Groups: []string{"office"}}
		// Right after the setup: the group assignment fails, and so does
		// the removal worker's delete that follows at once
		f.mu.Lock()
		f.reg.failGroups, f.reg.failRemove = 1, true
		f.mu.Unlock()
		if _, err := fl.s.InstallAgent(ctx, req); err == nil {
			t.Fatal("the install went through with its group failing")
		}
		f.mu.Lock()
		f.reg.failRemove = false
		f.mu.Unlock()
		first := agentsNamed(f, name)
		if len(first) != 1 || fl.removals(c.ID) != 1 {
			t.Fatalf("after the failed install: agents %v, %d removals", first, fl.removals(c.ID))
		}
		fl.next()
		view, err := fl.s.InstallAgent(ctx, req)
		if err != nil {
			t.Fatalf("the second install: %v", err)
		}
		if got := agentsNamed(f, name); len(got) != 1 || got[0] == first[0] || got[0] != view.AgentID {
			t.Errorf("agents of the name %v, the install's %s", got, view.AgentID)
		}
		if fl.removals(c.ID) != 0 {
			t.Errorf("%d removals wait", fl.removals(c.ID))
		}
		if removed := f.removed(); len(removed) != 1 || removed[0] != first[0] {
			t.Errorf("removed %v", removed)
		}
	})
}

// When NeoDesk's own earlier registration can't be removed yet (the
// delete fails, or no registration time was read), the install says so
// with its own code, never that NeoDesk didn't register the agent. An
// agent of that name NeoDesk never registered still is agent_name_taken.
func TestAnInstallWaitsForItsOwnEarlierRegistration(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := rolloutFleet(t, db)
		ctx := t.Context()
		req := InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Groups: []string{"office"}}
		f.mu.Lock()
		f.reg.failGroups, f.reg.failRemove = 1, true
		f.mu.Unlock()
		if _, err := fl.s.InstallAgent(ctx, req); err == nil {
			t.Fatal("the install went through with its group failing")
		}
		fl.next()
		_, err := fl.s.InstallAgent(ctx, req)
		if !errors.Is(err, ErrRegistrationPending) {
			t.Fatalf("delete failing: %v", err)
		}
		if j, _ := loadJob(ctx, db, c.ID, "100000001"); j == nil || j.Code != CodeRegistrationPending {
			t.Errorf("job %+v", j)
		}
		// The delete works again: the next install goes through
		f.mu.Lock()
		f.reg.failRemove = false
		f.mu.Unlock()
		fl.next()
		if _, err := fl.s.InstallAgent(ctx, req); err != nil {
			t.Errorf("after the delete works again: %v", err)
		}

		// The read-back failed too: no time, so nothing is deleted, and
		// the device's next install still names it NeoDesk's own
		name := AgentNameFor("srv", "100000002")
		req2 := InstallRequest{ConnectionID: c.ID, DeviceID: "100000002"}
		f.mu.Lock()
		f.reg.failIDs = true
		f.mu.Unlock()
		if _, err := fl.s.InstallAgent(ctx, req2); err == nil {
			t.Fatal("the install went through without its read-back")
		}
		f.mu.Lock()
		f.reg.failIDs = false
		f.mu.Unlock()
		fl.next()
		if _, err := fl.s.InstallAgent(ctx, req2); !errors.Is(err, ErrRegistrationPending) {
			t.Errorf("without a registration time: %v", err)
		}
		if got := agentsNamed(f, name); len(got) != 1 {
			t.Errorf("agents of the name %v", got)
		}
	})
}

// In the rollout, a device whose own earlier registration still waits
// for its removal is no failure: it doesn't back off, doesn't count for
// the stop, and the next run tries again (W93).
func TestTheRolloutRetriesAPendingRegistrationAtTheNextRun(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		// Eleven devices: the first one's failure stays below the stop
		b := newRolloutBench(t, db, 11)
		b.f.mu.Lock()
		b.f.reg.failRemove = true
		b.f.mu.Unlock()
		b.f.mu.Lock()
		b.f.reg.known = []string{"office"}
		b.f.mu.Unlock()
		b.on(RolloutInput{Groups: &[]string{"office"}})
		b.f.mu.Lock()
		b.f.reg.failGroups = 1
		b.f.mu.Unlock()
		b.run()
		saved, err := b.s.savedDevices(t.Context(), b.c.ID)
		if err != nil {
			t.Fatal(err)
		}
		before := saved[dev(1)].Track
		b.now = b.now.Add(25 * time.Hour)
		plan := b.run()
		if len(plan.Queue) != 1 || plan.Queue[0].DeviceID != dev(1) || plan.Queue[0].Code != CodeRegistrationPending {
			t.Fatalf("queue %+v", plan.Queue)
		}
		saved, _ = b.s.savedDevices(t.Context(), b.c.ID)
		if tr := saved[dev(1)].Track; tr.Attempts != before.Attempts || tr.NextTryMS != before.NextTryMS {
			t.Errorf("the pending registration counted: %+v, before %+v", tr, before)
		}
		// The delete works again: the next run installs
		b.f.mu.Lock()
		b.f.reg.failRemove = false
		b.f.mu.Unlock()
		plan = b.run()
		if len(plan.Queue) != 1 || plan.Queue[0].DeviceID != dev(1) || plan.Queue[0].Code != "" {
			t.Errorf("the next run: %+v", plan.Queue)
		}
	})
}

// A removal NeoDesk noted for a registration Wazuh no longer has proves
// nothing about an agent of the same name that is there now: that one is
// someone else's, agent_name_taken as before, and the stale note goes.
func TestAForeignAgentOfTheNameStaysTaken(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := rolloutFleet(t, db)
		ctx := t.Context()
		name := AgentNameFor("PC 01", "100000001")
		cur, err := loadConnection(ctx, db, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		fl.exec(`INSERT INTO wazuh_removals (connection_id, agent_id, registered_ms, agent_name, conn_gen, manager, device_id, reason, manual, created_ms)
			VALUES (?, '999', 1798761600000, ?, ?, ?, '100000001', 'registration_unreadable', 0, 1)`, c.ID, name, cur.InventoryGen, cur.ClusterName)
		f.mu.Lock()
		f.agents = append(f.agents, active("055", name, ""))
		f.mu.Unlock()
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); !errors.Is(err, ErrAgentNameTaken) {
			t.Errorf("someone else's agent: %v", err)
		}
		if fl.removals(c.ID) != 0 || len(f.removed()) != 0 {
			t.Errorf("%d removals left, removed %v", fl.removals(c.ID), f.removed())
		}
	})
}

// A sync that stores the agent an install just registered, between the
// install's look and its insert, makes the insert meet its row. The
// install looks again and goes on: it doesn't fail after Wazuh
// registered the name (which made the next try meet that name).
func TestAnInstallTakesTheRowASyncStoredMeanwhile(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := rolloutFleet(t, db)
		ctx := t.Context()
		raced := false
		fl.s.beforeAgentInsert = func(ctx context.Context, q store.Querier, a *AgentRow) {
			if raced {
				return
			}
			raced = true
			row := *a
			if err := insertAgent(ctx, q, &row); err != nil {
				t.Fatal(err)
			}
		}
		view, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"})
		if err != nil {
			t.Fatalf("the install failed on the row a sync stored: %v", err)
		}
		if !raced || view.AgentID == "" || len(agentsNamed(f, AgentNameFor("PC 01", "100000001"))) != 1 || fl.removals(c.ID) != 0 {
			t.Errorf("raced %v, view %+v, %d removals", raced, view, fl.removals(c.ID))
		}
	})
}

// A read-back of the new registration that fails for a moment is tried
// again within seconds: the install goes through and leaves no removal.
func TestAnInstallReadsItsRegistrationAgain(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := rolloutFleet(t, db)
		f.mu.Lock()
		f.reg.failIDReads = 2
		f.mu.Unlock()
		if _, err := fl.s.InstallAgent(t.Context(), InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); err != nil {
			t.Fatalf("install: %v", err)
		}
		if fl.removals(c.ID) != 0 || len(agentsNamed(f, AgentNameFor("PC 01", "100000001"))) != 1 {
			t.Errorf("%d removals", fl.removals(c.ID))
		}
	})
}
