package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// fakeUpgrades is Wazuh's upgrade module: the batches it was asked, the
// version of each, the agents it refuses, and the state each task is in.
type fakeUpgrades struct {
	batches  [][]string
	versions []string
	refuse   map[string]int
	state    map[string]string
	task     int64
	// down is the error Wazuh answers a read of the results with
	down  error
	tasks map[string]int64
}

func (f *fakeAgents) UpgradeAgents(ctx context.Context, ids []string, version Version) ([]UpgradeTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := &f.up
	u.batches = append(u.batches, append([]string(nil), ids...))
	u.versions = append(u.versions, version.String())
	if u.tasks == nil {
		u.tasks, u.state = map[string]int64{}, map[string]string{}
	}
	var out []UpgradeTask
	for _, id := range ids {
		if code := u.refuse[id]; code != 0 {
			out = append(out, UpgradeTask{AgentID: id, Refused: code})
			continue
		}
		u.task++
		u.tasks[id], u.state[id] = u.task, UpgradeRunning
		out = append(out, UpgradeTask{AgentID: id, TaskID: u.task})
	}
	return out, nil
}

func (f *fakeAgents) UpgradeResults(ctx context.Context, ids []string) ([]UpgradeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.up.down != nil {
		return nil, f.up.down
	}
	var out []UpgradeResult
	for _, id := range ids {
		if t, ok := f.up.tasks[id]; ok {
			out = append(out, UpgradeResult{AgentID: id, TaskID: t, State: f.up.state[id]})
		} else {
			out = append(out, UpgradeResult{AgentID: id, State: UpgradeFailed, Missing: 1813})
		}
	}
	return out, nil
}

// finish ends an agent's upgrade task in Wazuh with state.
func (f *fakeAgents) finish(id, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.up.state[id] = state
}

// installAll has the rollout install every device, the devices succeed
// and Wazuh lists their agents active at version.
func (b *rolloutBench) installAll(version string) {
	b.t.Helper()
	b.run()
	rows, err := b.db.Query(b.t.Context(), `SELECT device_id FROM wazuh_agent_jobs WHERE connection_id = ? ORDER BY device_id`, b.c.ID)
	if err != nil {
		b.t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		b.succeed(id)
	}
	b.listAt(version)
}

// listAt has Wazuh list every installed job's agent active at version,
// and syncs.
func (b *rolloutBench) listAt(version string) {
	b.t.Helper()
	b.connectAll()
	b.f.mu.Lock()
	for i := range b.f.agents {
		if b.f.agents[i].ID != "000" {
			b.f.agents[i].Version = "Wazuh v" + version
		}
	}
	b.f.mu.Unlock()
	b.next()
	b.sync(b.c)
}

func (b *rolloutBench) auditOf(action string) []string {
	var out []string
	for _, e := range b.audit {
		if strings.HasPrefix(e, action+"|") {
			out = append(out, e)
		}
	}
	return out
}

// An agent NeoDesk manages that is older than the manager is upgraded
// through Wazuh's upgrade module in one batch, to the manager's version,
// followed until Wazuh says how it ended. One Wazuh couldn't upgrade is
// asked once more, then the ensure job installs the package over it.
// Never a version above the manager's.
func TestRolloutUpgradesThroughWazuhAndFallsBackToTheJob(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 3)
		b.on(RolloutInput{})
		b.installAll("4.14.11")
		if plan := b.run(); len(plan.Queue) != 0 || plan.Counts[AgentConnected] != 3 {
			t.Fatalf("current agents: %+v", plan)
		}
		b.listAt("4.14.10")
		jobs := len(b.ro.jobs)
		plan := b.run()
		if len(b.f.up.batches) != 1 || len(b.f.up.batches[0]) != 3 || b.f.up.versions[0] != "4.14.11" || len(plan.Queue) != 3 ||
			plan.Queue[0].Action != "upgrade" || len(b.ro.jobs) != jobs {
			t.Fatalf("batches %v versions %v plan %+v", b.f.up.batches, b.f.up.versions, plan.Queue)
		}
		if st, reason := b.state(dev(1)); st != AgentInstalling || reason != "upgrade" {
			t.Errorf("upgrading: %s %s", st, reason)
		}
		if got := b.auditOf("wazuh_agent_upgrade_requested"); len(got) != 1 || !strings.Contains(got[0], "3 agents to 4.14.11") {
			t.Errorf("audit %q", got)
		}
		// Running: nothing more is asked
		if plan := b.run(); len(plan.Queue) != 0 || plan.Running != 3 || len(b.f.up.batches) != 1 {
			t.Fatalf("while upgrading: %+v %v", plan, b.f.up.batches)
		}
		a1, a2, a3 := b.job(dev(1)).AgentID, b.job(dev(2)).AgentID, b.job(dev(3)).AgentID
		b.f.finish(a1, UpgradeUpdated)
		b.f.finish(a2, UpgradeFailed)
		b.f.finish(a3, UpgradeFailed)
		b.s.FollowUpgrades(t.Context())
		if got := b.auditOf("wazuh_agent_upgrade_finished"); len(got) != 3 {
			t.Errorf("finished %q", got)
		}
		// Updated: waits for the sync; failed once: asked again
		plan = b.run()
		if st, _ := b.state(dev(1)); st != AgentInstalling {
			t.Errorf("updated, not synced yet: %s", st)
		}
		if len(b.f.up.batches) != 2 || !slices.Equal(b.f.up.batches[1], []string{a2, a3}) {
			t.Fatalf("second try %v", b.f.up.batches)
		}
		b.f.finish(a2, UpgradeFailed)
		b.f.finish(a3, UpgradeUpdated)
		b.s.FollowUpgrades(t.Context())
		// Failed twice: the ensure job takes over for that device only
		plan = b.run()
		if len(b.f.up.batches) != 2 || len(b.ro.jobs) != jobs+1 || b.ro.devices[len(b.ro.devices)-1] != dev(2) {
			t.Fatalf("fallback: batches %v, jobs %d, plan %+v", b.f.up.batches, len(b.ro.jobs)-jobs, plan.Queue)
		}
		var job agentJobJSON
		if err := json.Unmarshal(b.ro.jobs[len(b.ro.jobs)-1], &job); err != nil || job.Do != "ensure" || job.Packages[0].Version != "4.14.11" {
			t.Errorf("fallback job %+v %v", job, err)
		}
		// A refusal is a failure at once
		b.f.up.refuse = map[string]int{a1: 1822}
		b.f.mu.Lock()
		delete(b.f.up.tasks, a1)
		b.f.mu.Unlock()
		b.exec(`DELETE FROM wazuh_upgrades WHERE agent_id = ?`, a1)
		plan = b.run()
		if st, reason := b.state(dev(1)); st != AgentFailed || reason != "wazuh_1822" {
			t.Errorf("refused: %s %s %+v", st, reason, plan.Queue)
		}
	})
}

// A person's upgrade: only an agent NeoDesk manages, connected, older
// than the version wanted, and not while one runs.
func TestUpgradeAgentByHand(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		ctx := t.Context()
		b.on(RolloutInput{})
		b.installAll("4.14.10")
		req := UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"}
		view, err := b.s.UpgradeAgent(ctx, req)
		if err != nil || view.Upgrade == nil || view.Upgrade.State != UpgradeQueued || view.Upgrade.ToVersion != "4.14.11" ||
			view.Upgrade.RequestedBy != "admin" || view.Upgrade.FromVersion != "4.14.10" {
			t.Fatalf("upgrade %+v %v", view, err)
		}
		if _, err := b.s.UpgradeAgent(ctx, req); !errors.Is(err, ErrUpgradeBusy) {
			t.Errorf("twice: %v", err)
		}
		if got := b.auditOf("wazuh_agent_upgrade_requested"); len(got) != 0 {
			t.Errorf("the service wrote the person's entry: %q", got)
		}
		// Up to date
		b.listAt("4.14.11")
		if _, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(2)}); !errors.Is(err, ErrAgentUpToDate) {
			t.Errorf("current: %v", err)
		}
		// Not NeoDesk's: a person's link to an agent someone else installed
		b.device("300000009", "hand", "", "acme")
		b.f.mu.Lock()
		b.f.agents = append(b.f.agents, active("077", "hand", ""))
		b.f.agents[len(b.f.agents)-1].Version = "Wazuh v4.10.5"
		b.f.mu.Unlock()
		b.next()
		b.sync(b.c)
		if _, err := b.s.Link(ctx, b.c.ID, "077", "300000009", "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: "300000009"}); !errors.Is(err, ErrNoManagedAgent) {
			t.Errorf("someone else's agent: %v", err)
		}
		// Not connected
		b.exec(`UPDATE wazuh_agents SET status = 'disconnected' WHERE connection_id = ? AND device_id = ?`, b.c.ID, dev(2))
		if _, err := b.s.UpgradeAgent(ctx, UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(2)}); !errors.Is(err, ErrAgentNotActive) {
			t.Errorf("disconnected: %v", err)
		}
	})
}

// An upgrade ends as timed out after its limit also when Wazuh's results
// can't be read, for example because the role lost the right to.
func TestAnUpgradeTimesOutWhenItsResultsCantBeRead(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		b.on(RolloutInput{})
		b.installAll("4.14.10")
		if _, err := b.s.UpgradeAgent(t.Context(), UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(1), Account: "admin"}); err != nil {
			t.Fatal(err)
		}
		b.f.mu.Lock()
		b.f.up.down = errors.New("403")
		b.f.mu.Unlock()
		state := func() (state, code string) {
			b.s.FollowUpgrades(t.Context())
			if err := db.QueryRow(t.Context(), `SELECT state, code FROM wazuh_upgrades`).Scan(&state, &code); err != nil {
				t.Fatal(err)
			}
			return state, code
		}
		b.now = b.now.Add(upgradeLimit - time.Minute)
		if got, _ := state(); got != UpgradeQueued {
			t.Errorf("before the limit: %s", got)
		}
		b.now = b.now.Add(time.Minute)
		if got, code := state(); got != UpgradeTimedOut || code != "upgrade_timeout" {
			t.Errorf("after the limit: %s %s", got, code)
		}
	})
}

// An upgrade is asked only for an agent that is, read again right before
// Wazuh is asked, still linked to its device and managed through it; a
// device's report proves an agent NeoDesk's for 26 hours only (W74).
func TestUpgradeChecksTheLinkAgainAndTheReportsAge(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		ctx := t.Context()
		b.on(RolloutInput{})
		b.installAll("4.14.10")
		cl, _ := b.s.clientFor(b.c)
		// The run read the agent of device 1; a person unlinked it since
		read := b.agent(b.c, b.job(dev(1)).AgentID)
		b.exec(`UPDATE wazuh_agents SET device_id = '', link_kind = '' WHERE connection_id = ? AND agent_id = ?`, b.c.ID, read.AgentID)
		failed, err := b.s.upgradeAgents(ctx, b.c, cl, Version{4, 14, 11}, []upgradeTarget{{agent: read, device: dev(1), orgID: "acme"}}, "", 1)
		if err != nil || failed[read.AgentID] != "agent_not_managed" || len(b.f.up.batches) != 0 {
			t.Fatalf("an unlinked agent: %v %v, batches %v", failed, err, b.f.up.batches)
		}
		// Device 2's agent is NeoDesk's only by the device's report
		a2 := b.job(dev(2)).AgentID
		b.exec(`DELETE FROM wazuh_agent_jobs WHERE connection_id = ? AND device_id = ?`, b.c.ID, dev(2))
		b.exec(`UPDATE wazuh_agents SET registered_device_id = '', reported_device_id = ?, link_kind = 'reported' WHERE connection_id = ? AND agent_id = ?`,
			dev(2), b.c.ID, a2)
		report := func(age time.Duration) {
			b.exec(`DELETE FROM device_telemetry_snapshots WHERE device_id = ?`, dev(2))
			b.exec(`INSERT INTO device_telemetry_snapshots (device_id, kind, payload, received_at) VALUES (?, 'wazuh_agent', '{}', ?)`, dev(2),
				b.now.Add(-age).UTC().Format("2006-01-02 15:04:05"))
		}
		req := UpgradeRequest{ConnectionID: b.c.ID, DeviceID: dev(2), Account: "admin"}
		report(time.Hour)
		if view, err := b.s.UpgradeAgent(ctx, req); err != nil || view.Upgrade == nil || view.Upgrade.State != UpgradeQueued {
			t.Fatalf("a report of an hour ago: %+v %v", view, err)
		}
		b.exec(`DELETE FROM wazuh_upgrades`)
		report(27 * time.Hour)
		if _, err := b.s.UpgradeAgent(ctx, req); !errors.Is(err, ErrNoManagedAgent) {
			t.Errorf("a report of 27 hours ago: %v", err)
		}
	})
}

// A version change on a running rollout starts a new judgement (W86):
// when Wazuh refuses every upgrade and every fallback install fails, the
// rollout stops, although each device's install before the change went
// fine (the re-check's probe).
func TestRolloutStopsWhenUpgradesFailAfterAVersionChange(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 11)
		b.on(RolloutInput{Version: ptr("4.14.10")})
		b.installAll("4.14.10")
		if plan := b.run(); plan.Counts[AgentConnected] != 11 {
			t.Fatalf("installed: %v", plan.Counts)
		}
		refuse := map[string]int{}
		for i := 1; i <= 11; i++ {
			refuse[b.job(dev(i)).AgentID] = 1817
		}
		b.f.mu.Lock()
		b.f.up.refuse = refuse
		b.f.mu.Unlock()
		if _, err := b.s.UpdateRollout(t.Context(), b.c.ID, RolloutInput{Version: ptr("")}, "admin"); err != nil {
			t.Fatal(err)
		}
		failed := 0
		for run := 1; run <= 8; run++ {
			plan := b.run()
			if plan.Stopped != nil {
				if plan.Stopped.Code != "install_failed" || failed < 10 {
					t.Errorf("stop %+v after %d failed installs", plan.Stopped, failed)
				}
				return
			}
			for _, j := range plan.Queue {
				if j.Action == "ensure" {
					b.failJob(j.DeviceID, "install_failed")
					failed++
				}
			}
			b.s.FollowUpgrades(t.Context())
		}
		t.Fatalf("no stop after %d failed installs", failed)
	})
}
