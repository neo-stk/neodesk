package wazuh

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// wazuh5Agents is a fleet's fake whose manager answers 5.0.0 and whose
// Supported is NeoDesk's own: a manager that moved to Wazuh 5 while the
// connection still has 4.x stored.
type wazuh5Agents struct{ *fakeAgents }

func (w wazuh5Agents) Info(context.Context) (Info, error) {
	return Info{Hostname: "wazuh.manager", Version: V(5, 0, 0), Cluster: Cluster{Known: true}}, nil
}

func (w wazuh5Agents) Supported(v Version) string { return clientForVersion(v).Supported(v) }

// A stored 4.x version and a manager that answers 5.0.0: one agent sync
// stores 5.0.0 and sends nothing but the sign-in and the API's root.
func TestAgentSyncNoticesAMoveToWazuh5(t *testing.T) {
	s := testService(t, nil)
	f := newFake(t)
	answerWazuh5(t, f)
	c := connect(t, s, f)
	if _, _, err := s.Update(t.Context(), c.ID, Input{Sync: syncAgents(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.o.DB.Exec(t.Context(), `UPDATE wazuh_connections SET version = '4.14.11' WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	from := f.callCount()
	res, err := s.SyncAgentsNow(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	onlyWazuh5Reads(t, f, from, "the agent sync")
	if !strings.Contains(res.Error, "NeoDesk doesn't work with Wazuh 5 yet") {
		t.Errorf("sync error %q", res.Error)
	}
	if after := connOf(t, s, c.ID); after.Version != "5.0.0" {
		t.Errorf("stored version %q, want 5.0.0", after.Version)
	}
}

// The review's case: after a 4.x sync the connection's manager answers
// as Wazuh 5. The sync stops at the agent list, so a device that matches
// an agent by name now gets no suggestion, and the 4.x manager's agent
// 000 can't be linked.
func TestManagerAgentStaysUnlinkedOnWazuh5(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "wazuh-server", "", "")
		c, f := fl.connection(ScopeServer, "", active("000", "wazuh-server", ""), active("001", "laptop-7", ""))
		fl.sync(c)
		// A device that would match agent 001 arrives after the 4.x sync
		fl.device("100000002", "laptop-7", "", "")
		fl.s.clientFor = func(*Connection) (Client, error) { return &v5{}, nil }
		fl.next()
		res := fl.sync(c)
		if !strings.Contains(res.Error, "NeoDesk doesn't work with Wazuh 5 yet") {
			t.Errorf("sync error %q", res.Error)
		}
		if got := fl.suggestions(c); len(got) != 0 {
			t.Errorf("suggestions on Wazuh 5: %v", got)
		}
		if _, err := fl.s.Link(t.Context(), c.ID, "000", "100000001", "admin"); !errors.Is(err, ErrManagerAgent) {
			t.Errorf("linking agent 000 on Wazuh 5: %v", err)
		}
		if a := fl.agent(c, "000"); a.DeviceID != "" {
			t.Errorf("agent 000 is linked to %s", a.DeviceID)
		}
		_ = f
	})
}

// An upgrade by hand and the removal of an agent from Wazuh wait while
// the manager answers 5.0.0, though the connection still has 4.x stored.
func TestAgentWritesWaitOnWazuh5(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		ctx := t.Context()
		b.on(RolloutInput{})
		b.installAll("4.14.10")
		agent := b.job(dev(2)).AgentID
		b.s.clientFor = func(*Connection) (Client, error) { return wazuh5Agents{b.f}, nil }

		_, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"})
		var refused *UnsupportedVersionError
		if !errors.As(err, &refused) || refused.Version.String() != "5.0.0" || refused.TooOld || !strings.Contains(err.Error(), "Wazuh 5.0.0 is not supported yet") {
			t.Errorf("upgrade on Wazuh 5: %v", err)
		}
		b.f.mu.Lock()
		batches := len(b.f.up.batches)
		b.f.mu.Unlock()
		if batches != 0 {
			t.Errorf("Wazuh was asked to upgrade %d batches", batches)
		}

		if _, err := b.s.RemoveAgent(ctx, ActionRequest{ConnectionID: b.c.ID, DeviceID: dev(2), Account: "admin"}); err != nil {
			t.Fatal(err)
		}
		answerAction(b, dev(2), "success", `{"changes":["removed"],"wazuh_agent":{"installed":false}}`)
		b.s.processRemovals(ctx, b.c.ID)
		if got := b.f.removed(); len(got) != 0 {
			t.Errorf("removed from Wazuh 5: %v", got)
		}
		var waiting int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_removals WHERE connection_id = ? AND agent_id = ? AND manual = 0`, b.c.ID, agent).Scan(&waiting); err != nil || waiting != 1 {
			t.Errorf("the removal note: %d %v", waiting, err)
		}
	})
}
