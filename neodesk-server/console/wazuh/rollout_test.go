package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

func (f *fakeAgents) AgentGroupExists(ctx context.Context, group string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.reg.known, group) || slices.Contains(f.reg.made, group), nil
}

func (f *fakeAgents) CreateAgentGroup(ctx context.Context, group string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.reg.made, group) {
		f.reg.made = append(f.reg.made, group)
	}
	return nil
}

// rolloutBench is a server with n Linux devices of acme that are online
// and announce the job, a server-wide connection whose agent sync is on,
// and a fleet that queues.
type rolloutBench struct {
	*fleet
	c  *Connection
	f  *fakeAgents
	ro *fakeRollout
	// n is how many devices the bench made
	n int
}

func newRolloutBench(t *testing.T, db *store.DB, n int) *rolloutBench {
	t.Helper()
	fl := newFleet(t, db)
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("2%08d", i)
		fl.device(id, fmt.Sprintf("host-%02d", i), "", "acme")
		fl.exec(`UPDATE peers SET os = 'Ubuntu 24.04', status = 'ONLINE' WHERE id = ?`, id)
	}
	c, f := fl.connection(ScopeServer, "")
	fl.sync(c)
	ro := &fakeRollout{capable: true, keys: map[string][]byte{}, incapable: map[string]bool{}, restricted: map[string]string{}}
	fl.s.SetAgentFleet(ro)
	fl.s.fetchPackageFile = fakePackageFiles(nil)
	fl.s.syncAfterAnswer = func(string) {}
	fl.s.removeAfterEnd = func(connID string) { fl.s.processRemovals(t.Context(), connID) }
	return &rolloutBench{fleet: fl, c: c, f: f, ro: ro, n: n}
}

func dev(i int) string { return fmt.Sprintf("2%08d", i) }

// on switches the rollout on with in's settings.
func (b *rolloutBench) on(in RolloutInput) *Rollout {
	b.t.Helper()
	in.Enabled = new(true)
	r, err := b.s.UpdateRollout(b.t.Context(), b.c.ID, in, "admin")
	if err != nil {
		b.t.Fatal(err)
	}
	return r
}

// run runs the rollout at the next quarter hour.
func (b *rolloutBench) run() *RolloutPlan {
	b.t.Helper()
	b.now = b.now.Add(RolloutEvery)
	plan, err := b.s.RunRollout(b.t.Context(), b.c.ID)
	if err != nil {
		b.t.Fatal(err)
	}
	return plan
}

func (b *rolloutBench) job(deviceID string) *jobRow {
	b.t.Helper()
	j, err := loadJob(b.t.Context(), b.db, b.c.ID, deviceID)
	if err != nil {
		b.t.Fatal(err)
	}
	return j
}

// succeed has the device answer its job with the agent and the key
// NeoDesk issued.
func (b *rolloutBench) succeed(deviceID string) {
	b.t.Helper()
	j := b.job(deviceID)
	b.f.mu.Lock()
	key := b.f.reg.keys[j.AgentID]
	b.f.mu.Unlock()
	b.s.RunAnswered(b.t.Context(), deviceID, j.RunID, "success", success(j.AgentID, key))
}

// connectAll has Wazuh list every agent of an installed job active, and
// syncs.
func (b *rolloutBench) connectAll() {
	b.t.Helper()
	rows, err := b.db.Query(b.t.Context(), `SELECT agent_id, agent_name FROM wazuh_agent_jobs WHERE connection_id = ? AND state = ?`, b.c.ID, AgentInstalled)
	if err != nil {
		b.t.Fatal(err)
	}
	var agents []Agent
	for rows.Next() {
		var a Agent
		_ = rows.Scan(&a.ID, &a.Name)
		a.Status, a.Version, a.DateAdd = "active", "Wazuh v4.14.11", "2027-01-01T00:00:00+00:00"
		agents = append(agents, a)
	}
	rows.Close()
	b.f.set(agents...)
	b.next()
	b.sync(b.c)
}

// failJob has the device answer its job with a failure of code.
func (b *rolloutBench) failJob(deviceID, code string) {
	b.t.Helper()
	j := b.job(deviceID)
	b.s.RunAnswered(b.t.Context(), deviceID, j.RunID, "failed", []byte(`{"code":"`+code+`","output":"it failed"}`))
}

func (b *rolloutBench) state(deviceID string) (string, string) {
	b.t.Helper()
	var st, reason string
	_ = b.db.QueryRow(b.t.Context(), `SELECT state, reason FROM wazuh_rollout_devices WHERE connection_id = ? AND device_id = ?`, b.c.ID, deviceID).
		Scan(&st, &reason)
	return st, reason
}

func queuedIDs(p *RolloutPlan) []string {
	out := []string{}
	for _, j := range p.Queue {
		out = append(out, j.DeviceID)
	}
	return out
}

// A rollout lists every device it selects. Only devices whose system the
// package table covers and whose client announces the job are in scope;
// the others are listed with the reason and never queued. The rollout is
// off until switched on, and an organization's rollout and a device
// group's rollout select only their devices.
func TestRolloutScopeListsTheReasonAndQueuesOnlyWhatIsInScope(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 5)
		ctx := t.Context()
		b.exec(`UPDATE peers SET os = 'Windows 11' WHERE id = ?`, dev(2))
		b.exec(`UPDATE peers SET os = 'FreeBSD 14' WHERE id = ?`, dev(3))
		b.ro.incapable[dev(2)] = true
		b.ro.restricted[dev(4)] = "support_agent_restricted"
		b.device("300000001", "other", "", "globex")
		b.exec(`UPDATE peers SET os = 'Linux', status = 'ONLINE' WHERE id = '300000001'`)

		// Off: nothing runs
		if _, err := b.s.RunRollout(ctx, b.c.ID); !errors.Is(err, ErrRolloutBusy) {
			t.Fatalf("a rollout that is off ran: %v", err)
		}
		b.on(RolloutInput{Scope: new(RolloutScopeOrganization), ScopeOrgID: new("acme")})
		plan := b.run()
		if got := queuedIDs(plan); !slices.Equal(got, []string{dev(1), dev(5)}) {
			t.Fatalf("queued %v", got)
		}
		for id, want := range map[string]string{dev(2): ReasonClientCantInstall, dev(3): ReasonNoPackage, dev(4): ReasonFleetRestricted} {
			if st, reason := b.state(id); st != AgentNotInScope || reason != want {
				t.Errorf("%s: %s %s", id, st, reason)
			}
		}
		if st, _ := b.state("300000001"); st != "" {
			t.Errorf("a device of another organization is listed: %s", st)
		}
		if st, _ := b.state(dev(1)); st != AgentInstalling {
			t.Errorf("queued device: %s", st)
		}
		if !slices.Equal(b.ro.devices, []string{dev(1), dev(5)}) {
			t.Errorf("fleet got %v", b.ro.devices)
		}
		if j := b.job(dev(1)); j.Wave != 1 || j.RequestedBy != "admin" {
			t.Errorf("job %+v", j)
		}
		r, _ := b.s.Rollout(ctx, b.c.ID)
		if r.Counts[AgentNotInScope] != 3 || r.Counts[AgentInstalling] != 2 || r.State != RolloutRunning {
			t.Errorf("rollout %+v", r)
		}

		// A device group's rollout selects only its members
		gid, err := db.Insert(ctx, `INSERT INTO device_groups (guid, name) VALUES ('g1', 'Servers')`)
		if err != nil {
			t.Fatal(err)
		}
		b.exec(`INSERT INTO device_group_members (device_group_id, peer_id) VALUES (?, ?)`, gid, dev(5))
		b.exec(`INSERT INTO device_group_members (device_group_id, peer_id) VALUES (?, ?)`, gid, "300000001")
		if _, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{Scope: new(RolloutScopeGroup), ScopeGroupID: new(gid)}, "admin"); err != nil {
			t.Fatal(err)
		}
		b.run()
		var ids []string
		rows, _ := db.Query(ctx, `SELECT device_id FROM wazuh_rollout_devices WHERE connection_id = ? ORDER BY device_id`, b.c.ID)
		for rows.Next() {
			var id string
			_ = rows.Scan(&id)
			ids = append(ids, id)
		}
		rows.Close()
		if !slices.Equal(ids, []string{dev(5), "300000001"}) {
			t.Errorf("group selects %v", ids)
		}

		// An organization's connection never touches another
		// organization's device, whatever its rollout says
		g, _ := b.connection(ScopeOrganization, "globex")
		if _, err := b.s.UpdateRollout(ctx, g.ID, RolloutInput{Scope: new(RolloutScopeOrganization), ScopeOrgID: new("acme")}, "admin"); err == nil {
			t.Error("an organization's connection took another organization")
		}
		if _, err := b.s.UpdateRollout(ctx, g.ID, RolloutInput{Enabled: new(true), Scope: new(RolloutScopeGroup), ScopeGroupID: new(gid)}, "admin"); err != nil {
			t.Fatal(err)
		}
		b.fakes[g.ID] = b.f
		if _, err := b.s.RunRollout(ctx, g.ID); err != nil {
			t.Fatal(err)
		}
		var n int
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_rollout_devices WHERE connection_id = ? AND device_id <> '300000001'`, g.ID).Scan(&n)
		if n != 0 {
			t.Errorf("globex's rollout lists %d devices of acme", n)
		}
	})
}

// At most RolloutParallel of a connection's jobs wait or run: the rest
// wait for a slot, and the next run fills the slots that freed.
func TestRolloutQueuesAtMostFiftyAtATime(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, RolloutParallel+7)
		b.on(RolloutInput{})
		plan := b.run()
		if len(plan.Queue) != RolloutParallel || plan.Slots != RolloutParallel || len(plan.Waiting) != 7 {
			t.Fatalf("queued %d of %d slots, %d waiting", len(plan.Queue), plan.Slots, len(plan.Waiting))
		}
		for _, w := range plan.Waiting {
			if w.Wait != "slots" {
				t.Errorf("waiting %+v", w)
			}
		}
		if plan := b.run(); len(plan.Queue) != 0 || plan.Running != RolloutParallel {
			t.Fatalf("second run queued %d with %d running", len(plan.Queue), plan.Running)
		}
		for i := 1; i <= 3; i++ {
			b.succeed(dev(i))
		}
		if plan := b.run(); len(plan.Queue) != 3 || plan.Running != RolloutParallel-3 {
			t.Errorf("third run queued %d with %d running", len(plan.Queue), plan.Running)
		}
	})
}

// A wave stops when more than a tenth of the rollout's finished jobs
// failed, once ten finished: the rollout stops with the count and the
// commonest reason, writes an audit entry, raises its alert once and
// queues nothing until resumed. Lifecycle ends and offline devices are
// not failures.
func TestRolloutStopsAWaveAboveATenth(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 14)
		var notices []RolloutNotice
		b.s.SetRolloutNotice(func(ctx context.Context, n RolloutNotice) error {
			notices = append(notices, n)
			return nil
		})
		b.on(RolloutInput{})
		b.exec(`UPDATE peers SET status = 'OFFLINE' WHERE id IN (?, ?)`, dev(13), dev(14))
		if plan := b.run(); len(plan.Queue) != 12 {
			t.Fatalf("queued %d", len(plan.Queue))
		}
		// 9 finished, 2 failed: not judged before ten finished
		for i := 1; i <= 7; i++ {
			b.succeed(dev(i))
		}
		b.failJob(dev(8), "hash_mismatch")
		b.failJob(dev(9), "hash_mismatch")
		if plan := b.run(); plan.Stopped != nil {
			t.Fatalf("stopped after nine: %+v", plan.Stopped)
		}
		// A device that left with its job, and a cancel, are no failures
		b.s.RunAnswered(t.Context(), dev(10), b.job(dev(10)).RunID, "cancelled", nil)
		if plan := b.run(); plan.Stopped != nil {
			t.Fatalf("a cancel counted: %+v", plan.Stopped)
		}
		// Ten finished, two failed: a fifth
		b.succeed(dev(11))
		b.failJob(dev(12), "install_failed")
		plan := b.run()
		if plan.Stopped == nil || plan.Stopped.Failed != 3 || plan.Stopped.Finished != 11 || plan.Stopped.Code != "hash_mismatch" ||
			plan.Stopped.CodeCount != 2 || len(plan.Queue) != 0 {
			t.Fatalf("plan %+v stop %+v", plan, plan.Stopped)
		}
		r, _ := b.s.Rollout(t.Context(), b.c.ID)
		if r.State != RolloutStopped || r.Stop == nil || r.Stop.Failed != 3 {
			t.Errorf("rollout %+v", r)
		}
		if len(notices) != 1 || notices[0].Stop.Code != "hash_mismatch" || notices[0].ConnectionID != b.c.ID {
			t.Errorf("notices %+v", notices)
		}
		stopped := 0
		for _, e := range b.audit {
			if strings.HasPrefix(e, "wazuh_rollout_stopped|") && strings.Contains(e, "3 of the last 11") {
				stopped++
			}
		}
		if stopped != 1 {
			t.Errorf("audit %q", b.audit)
		}
		// Stopped: no run, the devices that came online wait
		b.exec(`UPDATE peers SET status = 'ONLINE' WHERE id IN (?, ?)`, dev(13), dev(14))
		if _, err := b.s.RunRollout(t.Context(), b.c.ID); !errors.Is(err, ErrRolloutBusy) {
			t.Errorf("a stopped rollout ran: %v", err)
		}
		// Resumed: it runs again, the failed devices with it (after the
		// devices that never failed)
		if _, err := b.s.ResumeRollout(t.Context(), b.c.ID, "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := b.s.ResumeRollout(t.Context(), b.c.ID, "admin"); !errors.Is(err, ErrRolloutNotStopped) {
			t.Errorf("resumed twice: %v", err)
		}
		b.connectAll()
		plan = b.run()
		if plan.Stopped != nil || !slices.Equal(queuedIDs(plan), []string{dev(13), dev(14), dev(8), dev(9), dev(10), dev(12)}) {
			t.Errorf("after the resume: %v %+v", queuedIDs(plan), plan.Stopped)
		}
		if len(notices) != 1 {
			t.Errorf("%d notices", len(notices))
		}
		// The devices that failed before are retries: failing again they
		// don't stop it, the devices new to the rollout count
		for _, id := range []string{dev(8), dev(9), dev(12)} {
			b.failJob(id, "hash_mismatch")
		}
		for _, id := range []string{dev(10), dev(13), dev(14)} {
			b.succeed(id)
		}
		if plan := b.run(); plan.Stopped != nil {
			t.Errorf("the retries stopped it again: %+v", plan.Stopped)
		}
	})
}

// Devices that slept through the day of their task don't stop a rollout;
// devices that took it and never finished do.
func TestRolloutGoesOnWhenDevicesSleep(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 3)
		b.on(RolloutInput{})
		b.run()
		for i := 1; i <= 3; i++ {
			b.s.RunAnswered(t.Context(), dev(i), b.job(dev(i)).RunID, RunNotPickedUp, nil)
		}
		if j := b.job(dev(1)); j.State != AgentFailed || j.Code != RunNotPickedUp {
			t.Fatalf("a sleeping device's job: %s %s", j.State, j.Code)
		}
		if plan := b.run(); plan.Stopped != nil {
			t.Fatalf("sleeping devices stopped it: %+v", plan.Stopped)
		}
		b.now = b.now.Add(24 * time.Hour)
		b.run()
		for i := 1; i <= 3; i++ {
			b.s.RunAnswered(t.Context(), dev(i), b.job(dev(i)).RunID, "timeout", nil)
		}
		if plan := b.run(); plan.Stopped == nil || plan.Stopped.Code != "timeout" {
			t.Fatalf("three timeouts didn't stop it: %+v", plan)
		}
	})
}

// After a resume the devices that failed before are retries: failing
// again they don't stop the rollout, while the devices new to it count.
func TestRolloutRetriesAfterAResumeDontStopItAgain(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 30)
		for i := 21; i <= 30; i++ {
			b.exec(`UPDATE peers SET status = 'OFFLINE' WHERE id = ?`, dev(i))
		}
		b.on(RolloutInput{})
		b.run()
		for i := 1; i <= 20; i++ {
			if i <= 3 {
				b.failJob(dev(i), "install_failed")
			} else {
				b.succeed(dev(i))
			}
		}
		if plan := b.run(); plan.Stopped == nil || plan.Stopped.Failed != 3 {
			t.Fatalf("three of twenty: %+v", plan.Stopped)
		}
		if _, err := b.s.ResumeRollout(t.Context(), b.c.ID, "admin"); err != nil {
			t.Fatal(err)
		}
		b.exec(`UPDATE peers SET status = 'ONLINE'`)
		b.connectAll()
		plan := b.run()
		if len(plan.Queue) != 13 {
			t.Fatalf("queued %v", queuedIDs(plan))
		}
		for _, j := range plan.Queue {
			if j.DeviceID <= dev(3) {
				b.failJob(j.DeviceID, "install_failed")
			} else {
				b.succeed(j.DeviceID)
			}
		}
		if plan := b.run(); plan.Stopped != nil {
			t.Errorf("the retries stopped it again: %+v", plan.Stopped)
		}
	})
}

// An agent that is NeoDesk's only by its device's report counts as the
// device's managed agent while the report is fresh, not after 26 hours
// (W74).
func TestRolloutTakesAReportForTwentySixHours(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		b.on(RolloutInput{})
		b.run()
		b.succeed(dev(1))
		b.connectAll()
		agent := b.job(dev(1)).AgentID
		b.exec(`DELETE FROM wazuh_agent_jobs WHERE connection_id = ?`, b.c.ID)
		b.exec(`UPDATE wazuh_agents SET registered_device_id = '', reported_device_id = ?, link_kind = 'reported' WHERE connection_id = ? AND agent_id = ?`,
			dev(1), b.c.ID, agent)
		report := func(age time.Duration) {
			b.exec(`DELETE FROM device_telemetry_snapshots WHERE device_id = ?`, dev(1))
			b.exec(`INSERT INTO device_telemetry_snapshots (device_id, kind, payload, received_at) VALUES (?, 'wazuh_agent', '{}', ?)`, dev(1),
				b.now.Add(-age).UTC().Format("2006-01-02 15:04:05"))
		}
		report(time.Hour)
		b.run()
		if st, _ := b.state(dev(1)); st != AgentConnected {
			t.Fatalf("a report of an hour ago: %s", st)
		}
		report(27 * time.Hour)
		b.run()
		if st, _ := b.state(dev(1)); st == AgentConnected {
			t.Errorf("a report of 27 hours ago still proves the agent: %s", st)
		}
	})
}

// A rollout whose every install fails while it is queued stops: the
// failure is the device's first result (W86), so Wazuh isn't asked for
// registration after registration (the re-check's probe: 30 devices, the
// fleet refuses every task after Wazuh registered the agent). Each failure
// counts once in the device's backoff.
func TestRolloutStopsWhenEveryQueueingFails(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 30)
		b.ro.queueErr = errors.New("the fleet refuses the task")
		b.on(RolloutInput{})
		if plan := b.run(); len(plan.Queue) != 30 || plan.Stopped != nil {
			t.Fatalf("first run: %d queued, stop %+v", len(plan.Queue), plan.Stopped)
		}
		var attempts int
		_ = db.QueryRow(t.Context(), `SELECT attempts FROM wazuh_rollout_devices WHERE device_id = ?`, dev(1)).Scan(&attempts)
		if attempts != 1 {
			t.Errorf("attempts after one failure: %d", attempts)
		}
		registered := len(b.f.reg.registers)
		plan := b.run()
		if plan.Stopped == nil || plan.Stopped.Failed != 30 || plan.Stopped.Finished != 30 || plan.Stopped.Code != "queue_failed" {
			t.Fatalf("second run: stop %+v", plan.Stopped)
		}
		_ = db.QueryRow(t.Context(), `SELECT attempts FROM wazuh_rollout_devices WHERE device_id = ?`, dev(1)).Scan(&attempts)
		if attempts != 1 || len(b.f.reg.registers) != registered {
			t.Errorf("after the stop: attempts %d, %d more registrations", attempts, len(b.f.reg.registers)-registered)
		}
	})
}

// installThenLose has the rollout install every device, Wazuh list them
// connected, then lose them, so that each device needs a repair an hour
// later.
func (b *rolloutBench) installThenLose() {
	b.t.Helper()
	b.run()
	for i := 1; i <= b.n; i++ {
		b.succeed(dev(i))
	}
	b.connectAll()
	b.run()
	b.f.set()
	b.now = b.now.Add(2 * time.Hour)
	b.next()
	b.sync(b.c)
	b.next()
	b.sync(b.c)
}

// A device whose install succeeded is judged by that first result: a
// later repair that fails doesn't count again, so a fleet that installed
// fine and loses agents doesn't stop the rollout. A change of what the
// rollout does to devices starts a new judgement (W86), and then such
// failures count.
func TestRolloutJudgesARepairOnlyAfterAChange(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprint("change=", change), func(t *testing.T) {
			eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
				b := newRolloutBench(t, db, 11)
				b.on(RolloutInput{})
				b.installThenLose()
				started := mustRollout(t, b).StartedAt
				// A change that gives no device new work keeps the judgement
				if _, err := b.s.UpdateRollout(t.Context(), b.c.ID, RolloutInput{ManagerPort: new(1515)}, "admin"); err != nil {
					t.Fatal(err)
				}
				if got := mustRollout(t, b).StartedAt; got != started {
					t.Fatalf("a port change restarted the judgement: %v → %v", started, got)
				}
				if change {
					if _, err := b.s.UpdateRollout(t.Context(), b.c.ID, RolloutInput{OrgGroups: new(true)}, "admin"); err != nil {
						t.Fatal(err)
					}
					if got := mustRollout(t, b).StartedAt; got == started {
						t.Fatal("a change of the groups kept the judgement")
					}
				}
				plan := b.run()
				if len(plan.Queue) != 11 {
					t.Fatalf("repairs queued: %v", queuedIDs(plan))
				}
				for i := 1; i <= 11; i++ {
					b.failJob(dev(i), "install_failed")
				}
				plan = b.run()
				if change && plan.Stopped == nil {
					t.Error("failed repairs after a change didn't stop it")
				}
				if !change && plan.Stopped != nil {
					t.Errorf("failed repairs after good installs stopped it: %+v", plan.Stopped)
				}
			})
		})
	}
}

// The stop's threshold is a tenth: one failure of ten doesn't stop a
// rollout, two of eleven do.
func TestRolloutStopsAboveATenthNotAtIt(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 11)
		b.on(RolloutInput{})
		b.run()
		for i := 1; i <= 9; i++ {
			b.succeed(dev(i))
		}
		b.failJob(dev(10), "install_failed")
		if plan := b.run(); plan.Stopped != nil {
			t.Fatalf("one of ten stopped it: %+v", plan.Stopped)
		}
		b.failJob(dev(11), "install_failed")
		if plan := b.run(); plan.Stopped == nil || plan.Stopped.Failed != 2 || plan.Stopped.Finished != 11 {
			t.Fatalf("two of eleven: %+v", plan.Stopped)
		}
	})
}

// A few devices that fail for good never stop a large rollout: each
// device counts once, by its first result, and their retries after the
// fleet is done don't count again (the review's probe: 300 devices, 6
// failing).
func TestRolloutStopCountsEachDeviceOnce(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 300)
		broken := map[string]bool{}
		for i := 50; i <= 300; i += 50 {
			broken[dev(i)] = true
		}
		b.on(RolloutInput{})
		answer := func(plan *RolloutPlan) {
			for _, j := range plan.Queue {
				if broken[j.DeviceID] {
					b.failJob(j.DeviceID, "install_failed")
				} else {
					b.succeed(j.DeviceID)
				}
			}
			b.connectAll()
		}
		for wave := 1; wave <= 6; wave++ {
			plan := b.run()
			if plan.Stopped != nil || len(plan.Queue) != 50 {
				t.Fatalf("wave %d: %d queued, stop %+v", wave, len(plan.Queue), plan.Stopped)
			}
			answer(plan)
		}
		retried := 0
		for range 10 {
			b.now = b.now.Add(6 * time.Hour)
			plan := b.run()
			if plan.Stopped != nil {
				t.Fatalf("stopped by the retries of %d devices: %+v", len(broken), plan.Stopped)
			}
			retried += len(plan.Queue)
			answer(plan)
		}
		if retried < 2*len(broken) {
			t.Errorf("only %d retries", retried)
		}
		r, _ := b.s.Rollout(t.Context(), b.c.ID)
		if r.State != RolloutRunning || r.Counts[AgentFailed] != len(broken) || r.Counts[AgentConnected] != 300-len(broken) {
			t.Errorf("rollout %s %v", r.State, r.Counts)
		}
	})
}

// A rollout runs as the account that last changed it. Each run asks for
// that account's device scope first: a device outside it is not in
// scope, and an account that can no longer manage devices stops the
// rollout before anything is registered in Wazuh.
func TestRolloutRunsAsItsAccountAndStopsWhenItCantManageDevices(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 3)
		ctx := t.Context()
		b.ro.outside = map[string]bool{dev(3): true}
		if r := b.on(RolloutInput{}); r.RunAs != "admin" {
			t.Fatalf("switched on: runs as %q", r.RunAs)
		}
		if plan := b.run(); !slices.Equal(queuedIDs(plan), []string{dev(1), dev(2)}) {
			t.Fatalf("queued %v", queuedIDs(plan))
		}
		if st, reason := b.state(dev(3)); st != AgentNotInScope || reason != ReasonAccountScope {
			t.Errorf("outside the account's scope: %s %s", st, reason)
		}
		// A second admin's change makes them the account; a save that
		// changes nothing doesn't
		b.exec(`INSERT INTO users (username, password_hash, role) VALUES ('second', 'x', 'admin')`)
		if r, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{OrgGroups: new(true)}, "second"); err != nil || r.RunAs != "second" {
			t.Fatalf("changed: %+v %v", r, err)
		}
		if r, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{OrgGroups: new(true)}, "third"); err != nil || r.RunAs != "second" {
			t.Fatalf("unchanged: %+v %v", r, err)
		}
		// The account lost org.manage_devices: the run stops the rollout
		// with that reason and registers nothing
		b.ro.refusal = "account_no_fleet"
		if plan, err := b.s.RolloutDryRun(ctx, b.c.ID, RolloutInput{}, "admin"); err != nil || plan.Error != "account_no_fleet" {
			t.Errorf("dry run: %+v %v", plan, err)
		}
		b.exec(`UPDATE wazuh_agent_jobs SET state = 'failed', code = 'cancelled'`)
		registered := len(b.f.reg.registers)
		plan := b.run()
		if plan.Stopped == nil || plan.Stopped.Code != "account_no_fleet" || len(plan.Queue) != 0 || len(b.f.reg.registers) != registered {
			t.Fatalf("plan %+v stop %+v, %d registered", plan, plan.Stopped, len(b.f.reg.registers)-registered)
		}
		r, _ := b.s.Rollout(ctx, b.c.ID)
		if r.State != RolloutStopped || r.Stop == nil || r.Stop.Code != "account_no_fleet" {
			t.Errorf("rollout %+v", r)
		}
		if n := len(b.audit); n == 0 || !strings.Contains(b.audit[n-1], `the account "second" it runs as may no longer manage devices`) {
			t.Errorf("audit %q", b.audit)
		}
		if r, err := b.s.ResumeRollout(ctx, b.c.ID, "fourth"); err != nil || r.RunAs != "fourth" {
			t.Errorf("resumed: %+v %v", r, err)
		}
	})
}

// A dry run counts every device, whatever its lists show: the jobs, the
// devices that wait by why, the devices out of scope by why; with a
// change it judges the rollout as changed. A run stores why a device
// waits, reads the devices' clients once and writes only the rows that
// changed.
func TestRolloutCountsEveryDeviceAndStoresWhyOnesWait(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 260)
		ctx := t.Context()
		b.exec(`UPDATE peers SET status = 'OFFLINE' WHERE id = ?`, dev(260))
		b.exec(`UPDATE peers SET os = 'FreeBSD 14' WHERE id = ?`, dev(259))
		b.on(RolloutInput{})
		plan, err := b.s.RolloutDryRun(ctx, b.c.ID, RolloutInput{}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if plan.State != RolloutRunning || plan.QueueCount != 50 || len(plan.Queue) != 50 || plan.WaitingCount != 209 || len(plan.Waiting) != maxPlanList ||
			plan.ActionCounts["ensure"] != 259 || plan.WaitCounts["slots"] != 208 || plan.WaitCounts["offline"] != 1 ||
			plan.ReasonCounts[ReasonNoPackage] != 1 || plan.Waiting[0].DeviceName == "" {
			t.Fatalf("plan %d/%d queued, %d/%d waiting, %v %v %v", plan.QueueCount, len(plan.Queue), plan.WaitingCount, len(plan.Waiting),
				plan.ActionCounts, plan.WaitCounts, plan.ReasonCounts)
		}
		// As changed: another organization's devices only
		plan, err = b.s.RolloutDryRun(ctx, b.c.ID, RolloutInput{Scope: new(RolloutScopeOrganization), ScopeOrgID: new("globex")}, "admin")
		if err != nil || plan.ActionCounts["ensure"] != 0 || len(plan.Counts) != 0 {
			t.Fatalf("as changed: %+v %v", plan, err)
		}
		b.ro.factReads = 0
		b.run()
		if b.ro.factReads != 1 {
			t.Errorf("the clients were read %d times", b.ro.factReads)
		}
		wait := func(id string) string {
			var w string
			_ = db.QueryRow(ctx, `SELECT wait FROM wazuh_rollout_devices WHERE connection_id = ? AND device_id = ?`, b.c.ID, id).Scan(&w)
			return w
		}
		if wait(dev(260)) != "offline" || wait(dev(258)) != "slots" || wait(dev(1)) != "" {
			t.Errorf("waits %q %q %q", wait(dev(260)), wait(dev(258)), wait(dev(1)))
		}
		list, err := b.s.RolloutDevices(ctx, b.c.ID, "", 259, 1, nil)
		if err != nil || len(list.Devices) != 1 || list.Devices[0].Wait != "offline" {
			t.Errorf("list %+v %v", list, err)
		}
		if v, err := b.s.jobView(ctx, b.c, dev(260)); err != nil || v.Rollout == nil || v.Rollout.Wait != "offline" {
			t.Errorf("the device's view: %+v %v", v, err)
		}
		updated := func(id string) int64 {
			var ms int64
			_ = db.QueryRow(ctx, `SELECT updated_ms FROM wazuh_rollout_devices WHERE connection_id = ? AND device_id = ?`, b.c.ID, id).Scan(&ms)
			return ms
		}
		before := updated(dev(259))
		b.run()
		if after := updated(dev(259)); after != before {
			t.Errorf("an unchanged row was written again: %d → %d", before, after)
		}
		// A stopped rollout's dry run says so
		if _, err := b.s.stopRollout(ctx, b.c, RolloutStop{Code: "account_gone"}, "test"); err != nil {
			t.Fatal(err)
		}
		plan, err = b.s.RolloutDryRun(ctx, b.c.ID, RolloutInput{}, "admin")
		if err != nil || plan.State != RolloutStopped || plan.Stopped == nil || plan.Stopped.Code != "account_gone" {
			t.Errorf("stopped: %+v %v", plan, err)
		}
	})
}

// A change saved after a run stopped the rollout, from a read before
// the stop, doesn't undo the stop: the save is refused and the change
// reads again.
func TestRolloutChangeKeepsAStopThatCameBetween(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		ctx := t.Context()
		b.on(RolloutInput{})
		read := mustRollout(t, b)
		if _, err := b.s.stopRollout(ctx, b.c, RolloutStop{Code: "account_gone"}, "test"); err != nil {
			t.Fatal(err)
		}
		read.OrgGroups = true
		if err := saveRollout(ctx, db, b.c, read); !errors.Is(err, errRolloutChanged) {
			t.Fatalf("saved over the stop: %v", err)
		}
		r, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{OrgGroups: new(true)}, "admin")
		if err != nil || r.State != RolloutStopped || r.Stop == nil || !r.OrgGroups {
			t.Errorf("changed after the stop: %+v %v", r, err)
		}
	})
}

// A device whose install failed waits before the next one: an hour after
// the first failure, four after the second; it is no longer tried every
// run. A device that connects is out of its backoff.
func TestRolloutBacksOffAFailedDevice(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		// Ten more devices succeed, so one failure doesn't stop the wave
		b := newRolloutBench(t, db, 11)
		b.on(RolloutInput{})
		b.run()
		for i := 2; i <= 11; i++ {
			b.succeed(dev(i))
		}
		b.connectAll()
		b.failJob(dev(1), "download_failed")
		plan := b.run()
		if len(plan.Queue) != 0 || len(plan.Waiting) != 1 || plan.Waiting[0].Wait != "backoff" || plan.Waiting[0].Reason != "download_failed" {
			t.Fatalf("right after the failure: %+v", plan)
		}
		if st, reason := b.state(dev(1)); st != AgentFailed || reason != "download_failed" {
			t.Errorf("state %s %s", st, reason)
		}
		b.now = b.now.Add(time.Hour - 2*RolloutEvery)
		if plan := b.run(); len(plan.Queue) != 1 {
			t.Fatalf("after an hour: %+v", plan)
		}
		b.failJob(dev(1), "download_failed")
		for range 3 {
			b.now = b.now.Add(time.Hour - RolloutEvery)
			if plan := b.run(); len(plan.Queue) != 0 {
				t.Fatalf("tried again within four hours: %+v", plan)
			}
		}
		b.now = b.now.Add(time.Hour)
		if plan := b.run(); len(plan.Queue) != 1 {
			t.Fatalf("after four hours: %+v", plan)
		}
		var attempts int
		_ = db.QueryRow(t.Context(), `SELECT attempts FROM wazuh_rollout_devices WHERE device_id = ?`, dev(1)).Scan(&attempts)
		if attempts != 2 {
			t.Errorf("attempts %d", attempts)
		}
		// Connected: the backoff is over
		b.succeed(dev(1))
		j := b.job(dev(1))
		b.f.set(Agent{ID: j.AgentID, Name: j.AgentName, Status: "active", Version: "Wazuh v4.14.11", DateAdd: "2027-01-01T00:00:00+00:00"})
		b.next()
		b.sync(b.c)
		b.run()
		_ = db.QueryRow(t.Context(), `SELECT attempts FROM wazuh_rollout_devices WHERE device_id = ?`, dev(1)).Scan(&attempts)
		if st, _ := b.state(dev(1)); st != AgentConnected || attempts != 0 {
			t.Errorf("connected: %s, attempts %d", st, attempts)
		}
	})
}

// Two instances never run one rollout at once: the run holds the
// rollout's row, a second run finds it held. Without the lease the job
// runs nothing.
func TestRolloutRunsOnceUnderTheLeaseAndItsClaim(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		b.on(RolloutInput{})
		b.now = b.now.Add(RolloutEvery)
		var second error
		b.s.beforeRolloutRun = func() {
			b.s.beforeRolloutRun = nil
			_, second = b.s.RunRollout(t.Context(), b.c.ID)
		}
		plan, err := b.s.RunRollout(t.Context(), b.c.ID)
		if err != nil || len(plan.Queue) != 2 {
			t.Fatalf("first run: %+v %v", plan, err)
		}
		if !errors.Is(second, ErrRolloutBusy) || len(b.ro.jobs) != 2 {
			t.Fatalf("second run: %v, %d jobs", second, len(b.ro.jobs))
		}
		// The lease: an instance that doesn't hold it runs nothing
		b.device(dev(3), "host-03", "", "acme")
		b.exec(`UPDATE peers SET os = 'Linux', status = 'ONLINE' WHERE id = ?`, dev(3))
		b.now = b.now.Add(RolloutEvery)
		asked := make(chan struct{}, 1)
		b.s.o.RolloutLease = func() bool {
			asked <- struct{}{}
			return false
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			b.s.RunRollouts(ctx)
			close(done)
		}()
		select {
		case <-asked:
		case <-time.After(10 * time.Second):
			t.Fatal("the job never asked for the lease")
		}
		cancel()
		<-done
		if len(b.ro.jobs) != 2 {
			t.Errorf("ran without the lease: %d jobs", len(b.ro.jobs))
		}
		// With it (what RunRollouts calls), a due rollout runs; one that
		// ran within the quarter hour doesn't
		b.s.RolloutsDue(t.Context())
		if len(b.ro.jobs) != 3 {
			t.Errorf("with the lease: %d jobs", len(b.ro.jobs))
		}
		b.device(dev(4), "host-04", "", "acme")
		b.exec(`UPDATE peers SET os = 'Linux', status = 'ONLINE' WHERE id = ?`, dev(4))
		b.s.RolloutsDue(t.Context())
		if len(b.ro.jobs) != 3 {
			t.Errorf("ran again within its quarter hour: %d jobs", len(b.ro.jobs))
		}
		// A last run an hour ahead (the clock was set back) holds it no hour
		b.exec(`UPDATE wazuh_rollouts SET last_run_ms = ? WHERE connection_id = ?`, b.now.Add(time.Hour).UnixMilli(), b.c.ID)
		b.s.RolloutsDue(t.Context())
		if len(b.ro.jobs) != 4 {
			t.Errorf("a last run in the future held the rollout: %d jobs", len(b.ro.jobs))
		}
	})
}

// A dry run lists what the next run would do, and does none of it.
func TestRolloutDryRunQueuesNothing(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 3)
		b.exec(`UPDATE peers SET status = 'OFFLINE' WHERE id = ?`, dev(3))
		b.on(RolloutInput{OrgGroups: new(true)})
		plan, err := b.s.RolloutDryRun(t.Context(), b.c.ID, RolloutInput{}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if !plan.DryRun || !slices.Equal(queuedIDs(plan), []string{dev(1), dev(2)}) || len(plan.Waiting) != 1 || plan.Waiting[0].Wait != "offline" {
			t.Fatalf("plan %+v", plan)
		}
		var rows int
		_ = db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wazuh_rollout_devices`).Scan(&rows)
		if len(b.ro.jobs) != 0 || len(b.f.reg.registers) != 0 || len(b.f.reg.made) != 0 || rows != 0 {
			t.Errorf("the dry run did something: %d jobs, %v, %v, %d rows", len(b.ro.jobs), b.f.reg.registers, b.f.reg.made, rows)
		}
		if j := b.job(dev(1)); j != nil {
			t.Errorf("job %+v", j)
		}
	})
}

// A device that leaves the scope while its job waits has the job ended
// (left_scope), and that is no failure of the wave. A job a person asked
// for is the person's and stays.
func TestRolloutEndsTheJobOfADeviceThatLeftTheScope(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 3)
		ctx := t.Context()
		gid, err := db.Insert(ctx, `INSERT INTO device_groups (guid, name) VALUES ('g1', 'Pilot')`)
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 2; i++ {
			b.exec(`INSERT INTO device_group_members (device_group_id, peer_id) VALUES (?, ?)`, gid, dev(i))
		}
		if _, err := b.s.InstallAgent(ctx, InstallRequest{ConnectionID: b.c.ID, DeviceID: dev(3), Account: "someone"}); err != nil {
			t.Fatal(err)
		}
		b.on(RolloutInput{Scope: new(RolloutScopeGroup), ScopeGroupID: new(gid)})
		if plan := b.run(); !slices.Equal(queuedIDs(plan), []string{dev(1), dev(2)}) {
			t.Fatalf("queued %v", queuedIDs(plan))
		}
		b.exec(`DELETE FROM device_group_members WHERE peer_id = ?`, dev(2))
		b.ro.incapable[dev(1)] = true
		plan := b.run()
		if !slices.Equal(plan.Ended, []string{dev(1), dev(2)}) {
			t.Fatalf("ended %v", plan.Ended)
		}
		for _, id := range []string{dev(1), dev(2)} {
			if j := b.job(id); j.State != AgentFailed || j.Code != "left_scope" {
				t.Errorf("%s: %+v", id, j)
			}
		}
		if j := b.job(dev(3)); j.State != AgentInstalling {
			t.Errorf("the person's job: %+v", j)
		}
		b.ro.mu.Lock()
		withdrawn := len(b.ro.withdrawn)
		b.ro.mu.Unlock()
		if withdrawn != 2 {
			t.Errorf("%d runs withdrawn", withdrawn)
		}
		if plan := b.run(); plan.Stopped != nil {
			t.Errorf("left_scope counted as a failure: %+v", plan.Stopped)
		}
	})
}

func mustRollout(t *testing.T, b *rolloutBench) *Rollout {
	t.Helper()
	r, err := loadRollout(t.Context(), b.db, b.c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The settings: a pinned version never above the manager's, groups that
// exist in Wazuh, organization groups made once per run and put on each
// new registration with the rollout's version, and a rollout needs the
// agent sync.
func TestRolloutSettingsVersionAndGroups(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		ctx := t.Context()
		b.exec(`UPDATE wazuh_connections SET version = '4.14.11' WHERE id = ?`, b.c.ID)
		if _, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{Version: new("4.14.12")}, "admin"); err == nil {
			t.Error("a version above the manager's was taken")
		}
		if _, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{Groups: &[]string{"servers"}}, "admin"); !errors.Is(err, ErrGroupMissing) ||
			MissingGroup(err) != "servers" {
			t.Errorf("a missing group: %v", err)
		}
		b.f.reg.known = []string{"servers"}
		b.on(RolloutInput{Version: new("4.10.5"), Groups: &[]string{"servers"}, OrgGroups: new(true)})
		b.run()
		if !slices.Equal(b.f.reg.made, []string{"neodesk-acme"}) {
			t.Errorf("made %v", b.f.reg.made)
		}
		if len(b.f.reg.groups) != 4 || !slices.Contains(b.f.reg.groups, "101:servers") || !slices.Contains(b.f.reg.groups, "102:neodesk-acme") {
			t.Errorf("assigned %v", b.f.reg.groups)
		}
		var job agentJobJSON
		if err := json.Unmarshal(b.ro.jobs[0], &job); err != nil {
			t.Fatal(err)
		}
		if job.Manager.Version != "4.14.11" || len(job.Packages) == 0 || job.Packages[0].Version != "4.10.5" || b.job(dev(1)).Version != "4.10.5" {
			t.Errorf("job %+v", job)
		}
		// The sync switched off: the rollout says so and queues nothing
		b.exec(`UPDATE wazuh_connections SET sync_agents = 0 WHERE id = ?`, b.c.ID)
		b.exec(`DELETE FROM wazuh_agent_jobs`)
		if plan := b.run(); plan.Error != "agents_sync_off" || len(plan.Queue) != 0 {
			t.Errorf("sync off: %+v", plan)
		}
		if _, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{Enabled: new(false)}, "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{Enabled: new(true)}, "admin"); !errors.Is(err, ErrAgentsSyncOff) {
			t.Errorf("switched on without the sync: %v", err)
		}
	})
}

// Every code a job, a run or a stop can end with has its words in the
// console's strings: the alert and the console never show a code.
func TestEveryJobCodeHasItsWords(t *testing.T) {
	raw, err := os.ReadFile("../static/files/lang/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var en struct {
		Rollout map[string]string `json:"wazuh_rollout"`
	}
	if err := json.Unmarshal(raw, &en); err != nil {
		t.Fatal(err)
	}
	codes := []string{"failed", "timeout", codeWazuhUnreadable, "cancelled", "not_picked_up", "not_confirmed", "wazuh_failed", "queue_failed",
		"version_above_manager", "agent_name_taken", "invalid_manager_address", "busy", "client_cant_install", "fleet_restricted", "other"}
	for _, m := range []map[string]bool{resultCodes, lifecycleCodes, unmanagedCodes} {
		for code := range m {
			codes = append(codes, code)
		}
	}
	for code := range accountRefusals {
		codes = append(codes, code)
	}
	for _, code := range codes {
		if en.Rollout["code_"+code] == "" {
			t.Errorf("no words for %s", code)
		}
	}
}

// The device's agent state offers what the agent actions take: an agent
// linked by hand that NeoDesk doesn't manage is "unmanaged" (the console
// offers to manage it), not "connected" (which offers a removal the
// server refuses); one NeoDesk registered for the device is "connected".
func TestAHandLinkedAgentIsOfferedToBeManaged(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		b.on(RolloutInput{})
		b.run()
		b.succeed(dev(1))
		b.connectAll()
		agent := b.job(dev(1)).AgentID
		b.exec(`DELETE FROM wazuh_agent_jobs WHERE connection_id = ?`, b.c.ID)
		state := func() string {
			b.t.Helper()
			states, err := b.s.DeviceAgentStates(b.t.Context(), dev(1))
			if err != nil || len(states) != 1 {
				b.t.Fatalf("states %+v %v", states, err)
			}
			return states[0].State
		}
		b.exec(`UPDATE wazuh_agents SET registered_device_id = '', reported_device_id = '', link_kind = 'manual' WHERE connection_id = ? AND agent_id = ?`,
			b.c.ID, agent)
		if got := state(); got != AgentUnmanaged {
			t.Errorf("an agent linked by hand: %s", got)
		}
		if _, err := b.s.managedAgent(b.t.Context(), b.c, mustDevice(t, b, dev(1))); !errors.Is(err, ErrNoManagedAgent) {
			t.Errorf("the actions take the hand-linked agent as managed: %v", err)
		}
		b.exec(`UPDATE wazuh_agents SET registered_device_id = ? WHERE connection_id = ? AND agent_id = ?`, dev(1), b.c.ID, agent)
		if got := state(); got != AgentConnected {
			t.Errorf("an agent NeoDesk registered for the device: %s", got)
		}
	})
}

func mustDevice(t *testing.T, b *rolloutBench, id string) device {
	t.Helper()
	d, err := b.s.visibleDevice(t.Context(), b.c, id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// A rollout whose device group or organization was deleted is switched off
// with enabled alone; any other change still names what is missing.
func TestRolloutOfADeletedGroupIsSwitchedOff(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		ctx := t.Context()
		gid, err := db.Insert(ctx, `INSERT INTO device_groups (guid, name) VALUES ('g1', 'Servers')`)
		if err != nil {
			t.Fatal(err)
		}
		b.on(RolloutInput{Scope: new(RolloutScopeGroup), ScopeGroupID: new(gid)})
		b.exec(`DELETE FROM device_groups WHERE id = ?`, gid)
		if _, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{RemoveOnDelete: new(true)}, "admin"); err == nil {
			t.Error("a running rollout of a deleted group took a change")
		}
		r, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{Enabled: new(false)}, "admin")
		if err != nil || r.State != RolloutOff {
			t.Fatalf("switched off: %+v, %v", r, err)
		}
		if _, err := b.s.UpdateRollout(ctx, b.c.ID, RolloutInput{Enabled: new(true)}, "admin"); err == nil {
			t.Error("switched on for a deleted group")
		}
	})
}
