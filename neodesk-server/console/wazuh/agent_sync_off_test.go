package wazuh

import (
	"errors"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// An install, a manage and an upgrade through a connection whose agents
// sync is off are refused before anything is registered in Wazuh, as
// the rollout is: agents_sync_off (#1010). A removal still runs.
func TestAgentJobsNeedTheAgentsSync(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		b.exec(`UPDATE wazuh_connections SET sync_agents = 0 WHERE id = ?`, b.c.ID)
		ctx := t.Context()
		_, err := b.s.InstallAgent(ctx, InstallRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"})
		if !errors.Is(err, ErrAgentsSyncOff) {
			t.Fatalf("install: %v", err)
		}
		b.f.mu.Lock()
		registered := len(b.f.reg.keys)
		b.f.mu.Unlock()
		if registered != 0 || len(b.ro.jobs) != 0 || b.job(dev(1)) != nil {
			t.Errorf("something was registered or queued: %d keys, %d jobs", registered, len(b.ro.jobs))
		}
		if _, err := b.s.ManageAgent(ctx, ActionRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"}); !errors.Is(err, ErrAgentsSyncOff) {
			t.Errorf("manage: %v", err)
		}
		if _, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"}); !errors.Is(err, ErrAgentsSyncOff) {
			t.Errorf("upgrade: %v", err)
		}
		if _, err := b.s.RemoveAgent(ctx, ActionRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"}); errors.Is(err, ErrAgentsSyncOff) {
			t.Errorf("remove was refused for the sync: %v", err)
		}
		if _, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{Enabled: new(true)}, "admin"); !errors.Is(err, ErrAgentsSyncOff) {
			t.Errorf("rollout: %v", err)
		}
		states, err := b.s.DeviceAgentStates(ctx, dev(1))
		if err != nil || len(states) != 1 || states[0].AgentsSync {
			t.Errorf("states %+v %v", states, err)
		}
	})
}
