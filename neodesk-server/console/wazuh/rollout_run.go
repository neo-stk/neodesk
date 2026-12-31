package wazuh

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A rollout's run: the facts of every device it selects, a verdict per
// device, the stop, and the jobs it queues (rollout.go says what for).

// installedGrace is how long a device's own "installed" stands without
// Wazuh linking the agent before the device counts as missing again.
const installedGrace = time.Hour

// rolloutTrack is a device's backoff in a rollout, and the result the
// stop counts of it.
type rolloutTrack struct {
	Attempts  int
	NextTryMS int64
	// SeenMS is the end of the last failed job counted
	SeenMS   int64
	LastCode string
	// FirstMS is when the device's first job the stop counts ended since
	// the rollout was switched on or resumed, 0 before; FirstFailed and
	// FirstCode its result. The device's later jobs don't count, and
	// neither does a retry of a device that was failing already.
	FirstMS     int64
	FirstFailed bool
	FirstCode   string
}

// savedDevice is a device's row as the last run wrote it.
type savedDevice struct {
	OrgID, State, Reason, AgentID, Version, Wait string
	Track                                        rolloutTrack
}

// rolloutFacts is what a verdict reads of one device.
type rolloutFacts struct {
	device
	Online bool
	// NotInScope is why the device is not in scope, "" when it is
	NotInScope string
	Job        *jobRow
	// Agent is the live agent linked to the device, nil for none
	Agent *AgentRow
	// Report is the device's fresh report, nil for none; ReportMS when it
	// came
	Report   *deviceReport
	ReportMS int64
	Track    rolloutTrack
	// Saved is the device's row of the last run, nil for none
	Saved *savedDevice
	// Upgrade is the last upgrade of the linked agent, nil for none
	Upgrade *upgradeRow
	// Adopted: NeoDesk manages the linked agent as an adoption
	Adopted bool
	// WantPolicy is the name of the NeoDesk client's policy the device
	// should have, "" for none (sca_policy.go); PolicyKnown is false in a
	// run that can't read this installation's servers, which judges no
	// policy
	WantPolicy  string
	PolicyKnown bool
}

// verdict is a device's state in the rollout and what the run does.
type verdict struct {
	DeviceID, OrgID string
	State, Reason   string
	AgentID         string
	Version         string
	// Need is the job the device needs ("ensure"), "" for none; Action
	// the job the run queues, Wait why the device waits for it instead
	// ("offline", "backoff", "slots")
	Need   string
	Action string
	Wait   string
	Track  rolloutTrack
	saved  *savedDevice
	// retry: the device's last job failed in a way the stop counts
	retry bool
}

// unmanagedCodes are the ends of an install that found an agent NeoDesk
// doesn't manage: the device is left alone.
var unmanagedCodes = map[string]bool{"agent_not_managed": true, "agent_managed_elsewhere": true}

// lifecycleCodes end an install because something around it changed, not
// because it failed on the device.
var lifecycleCodes = map[string]bool{"left_scope": true, "device_deleted": true, "device_changed": true, "device_moved": true,
	"device_rekeyed": true, "connection_deleted": true, "connection_off": true, "connection_changed": true}

// backoffCounts reports whether an install that ended with code makes
// the device wait before the next one. busy is no failure: another job
// held the device (on the device or still open here), and the next run
// tries again (W93)
func backoffCounts(code string) bool {
	return !lifecycleCodes[code] && !unmanagedCodes[code] && !retryNextRun[code]
}

// retryNextRun are ends that are no failure of the device: another job
// held it (busy), or NeoDesk's own earlier registration still waits for
// its removal in Wazuh (registration_pending). The next run tries again;
// neither backs off nor counts for the stop (W93).
var retryNextRun = map[string]bool{"busy": true, CodeRegistrationPending: true}

// failureCounts reports whether an install that ended with code is a
// failure for the rollout's stop: not a lifecycle end, not an agent
// someone else manages, not a device that didn't come online, not a
// person's cancel.
func failureCounts(code string) bool {
	return backoffCounts(code) && code != RunNotPickedUp && code != "cancelled"
}

// notQueueable are the refusals of a device the install can't serve at
// all (its client, its system, its fleet tasks, its open job): no result
// of the install.
var notQueueable = map[string]bool{"client_cant_install": true, "no_package": true, "fleet_restricted": true, "busy": true}

// queueFailureCounts reports whether a failure while queueing a device's
// job is a result for the stop (W86): Wazuh refused the registration, the
// fleet refused the task, the manager address is wrong.
func queueFailureCounts(code string) bool { return failureCounts(code) && !notQueueable[code] }

// judgeDevice is a device's verdict: its state from the facts, and the job it
// needs when it differs from what the rollout wants: ensure (install or
// put right) or upgrade (through Wazuh's upgrade module, the ensure job
// when that didn't bring the version). want is the agent version the
// rollout wants, now the run's time, since when the rollout runs
// (switched on or resumed).
func judgeDevice(f rolloutFacts, want Version, now, since int64) verdict {
	v := verdict{DeviceID: f.ID, OrgID: f.OrgID, Track: f.Track, saved: f.Saved}
	j, a := f.Job, f.Agent
	// A device whose last job failed in a way the stop counts is retried:
	// the retry never counts again
	retry := v.Track.Attempts > 0 && failureCounts(v.Track.LastCode)
	v.retry = retry
	// A failed install not counted yet starts the device's backoff; one
	// from before the rollout was resumed doesn't
	if j != nil && j.State == AgentFailed && j.UpdatedMS > v.Track.SeenMS && j.UpdatedMS >= since {
		v.Track.SeenMS, v.Track.LastCode = j.UpdatedMS, j.Code
		if backoffCounts(j.Code) {
			v.Track.Attempts++
			v.Track.NextTryMS = j.UpdatedMS + backoffAfter(v.Track.Attempts).Milliseconds()
		}
	}
	// The device's first job of the rollout since it was switched on or
	// resumed that ended in a way the stop counts is the device's result
	if j != nil && j.Wave > 0 && since > 0 && j.RequestedMS >= since && v.Track.FirstMS < since && !retry &&
		(j.State == AgentInstalled || (j.State == AgentFailed && failureCounts(j.Code))) {
		v.Track.FirstMS, v.Track.FirstFailed, v.Track.FirstCode = j.UpdatedMS, j.State == AgentFailed, ""
		if j.State == AgentFailed {
			v.Track.FirstCode = j.Code
		}
	}
	if a != nil {
		v.AgentID, v.Version = a.AgentID, strings.TrimPrefix(strings.TrimPrefix(a.Version, "Wazuh "), "v")
	}
	if f.NotInScope != "" {
		v.State, v.Reason = AgentNotInScope, f.NotInScope
		return v
	}
	// A person removed the agent: the rollout leaves the device alone
	// until someone installs it again by hand. A removal the device
	// didn't confirm stays a removal: the install never repairs that
	// agent
	if j != nil && j.Action == ActionRemove {
		switch {
		case j.open():
			v.State = AgentRemoving
		case j.State == AgentRemoved:
			v.State, v.Reason = AgentNotInScope, ReasonRemoved
		default:
			v.State, v.Reason = AgentNotInScope, ReasonRemovalFailed
		}
		return v
	}
	if j != nil && j.open() {
		v.State = AgentInstalling
		return v
	}
	needs := func(action string) {
		v.Need = action
		switch {
		case !f.Online:
			v.Wait = "offline"
		case now < v.Track.NextTryMS:
			v.Wait = "backoff"
		default:
			v.Action = action
		}
	}
	// The agent a failed install registered is on its way out of Wazuh:
	// the device's state is the failure
	if a != nil && j != nil && j.State == AgentFailed && j.AgentID == a.AgentID && a.Status != "active" {
		a = nil
	}
	if a != nil {
		managed := a.RegisteredDeviceID == f.ID || a.ReportedDeviceID == f.ID || f.Adopted ||
			(j != nil && j.State == AgentInstalled && j.AgentID == a.AgentID)
		if !managed {
			v.State = AgentUnmanaged
			return v
		}
		u := f.Upgrade
		if u != nil && u.open() {
			v.State, v.Reason = AgentInstalling, "upgrade"
			return v
		}
		switch a.Status {
		case "active":
			v.State = AgentConnected
			if wantNum := versionNum(want); wantNum > 0 && a.VersionNum > 0 && a.VersionNum < wantNum {
				v.State = AgentOutdated
				mine := u != nil && u.ToVersion == want.String()
				switch {
				case mine && u.State == UpgradeUpdated && now-u.UpdatedMS < upgradeSettle.Milliseconds():
					// Done in Wazuh: the next sync reads the new version
					v.State, v.Reason = AgentInstalling, "upgrade"
				case mine && u.Tries < upgradeTries:
					// Wazuh's upgrade failed once: ask once more, a run
					// later
					v.Reason = u.Code
					needs("upgrade")
				case mine && f.Adopted && a.RegisteredDeviceID != f.ID:
					// The job installs the package over an adopted agent,
					// keeping its key: NeoDesk has no registration of it
					v.Reason = u.Code
					needs(jobUpgrade)
				case mine:
					// Wazuh's upgrade didn't bring the version: the job
					// installs its package over the agent
					v.Reason = u.Code
					needs("ensure")
				default:
					needs("upgrade")
				}
				return v
			}
			// The device names another policy than it should have, in a
			// report newer than its last job: ensure places the right one,
			// manage for an adopted agent (whose upgrades go through
			// Wazuh and which gets no ensure)
			if policyDiffers(f) {
				v.Reason = ReasonPolicy
				if f.Adopted && a.RegisteredDeviceID != f.ID {
					needs(ActionManage)
				} else {
					needs("ensure")
				}
				return v
			}
			v.Track.Attempts, v.Track.NextTryMS = 0, 0
			return v
		case "pending", "never_connected":
			if j != nil && j.State == AgentInstalled && j.AgentID == a.AgentID && now-j.UpdatedMS < installedGrace.Milliseconds() {
				v.State = AgentInstalled
				return v
			}
		}
		v.State = AgentDisconnected
		// The device is up and its own report, newer than Wazuh's last
		// contact, says the agent isn't connected: ensure puts it right
		// with NeoDesk's registration
		if a.RegisteredDeviceID == f.ID && f.Report != nil && f.ReportMS > a.LastKeepAliveMS && (!f.Report.Installed || f.Report.State != "connected") {
			needs("ensure")
		}
		return v
	}
	if f.Report != nil && f.Report.Installed && !f.Report.Managed {
		v.State = AgentUnmanaged
		return v
	}
	switch {
	case j == nil:
		v.State = AgentMissing
	case j.State == AgentUnmanaged || unmanagedCodes[j.Code]:
		v.State = AgentUnmanaged
		return v
	case j.State == AgentInstalled && now-j.UpdatedMS < installedGrace.Milliseconds():
		v.State = AgentInstalled
		return v
	case j.State == AgentFailed && j.Code != "left_scope":
		v.State, v.Reason = AgentFailed, j.Code
	default:
		v.State = AgentMissing
	}
	needs("ensure")
	return v
}

// RolloutPlan is what a run did, or what the next one would do (a dry
// run): the jobs, the devices that differ but wait, and why.
type RolloutPlan struct {
	ConnectionID string `json:"connection_id"`
	DryRun       bool   `json:"dry_run"`
	// State is the rollout's state: a dry run of a rollout that is off or
	// stopped says what a run would do once it runs
	State string `json:"state"`
	// Stopped is the stop this run found, or a dry run's rollout's stop;
	// the run queued nothing
	Stopped *RolloutStop `json:"stopped"`
	// Error is why the run queued nothing at all (a code), "" when it ran
	Error string `json:"error"`
	// Running is how many of the connection's agent jobs wait or run;
	// Slots how many more may start
	Running int `json:"running_count"`
	Slots   int `json:"slots"`
	// Queue and Waiting list at most maxPlanList devices each; the counts
	// are exact: QueueCount and WaitingCount the devices queued and
	// waiting, ActionCounts the devices that need each job (queued or
	// waiting), WaitCounts the waiting ones by why, ReasonCounts the
	// devices not in scope by why
	Queue        []PlannedJob   `json:"queue"`
	Waiting      []PlannedJob   `json:"waiting"`
	QueueCount   int            `json:"queue_count"`
	WaitingCount int            `json:"waiting_count"`
	ActionCounts map[string]int `json:"action_counts"`
	WaitCounts   map[string]int `json:"wait_counts"`
	ReasonCounts map[string]int `json:"reason_counts"`
	Counts       map[string]int `json:"counts"`
	// Ended are the jobs of devices that left the scope
	Ended []string `json:"ended"`
	Wave  int64    `json:"wave_count"`
}

// PlannedJob is a device's job in a plan. Wait is why it waits:
// offline, backoff or slots; Code the refusal of a job that couldn't be
// queued.
type PlannedJob struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	Action     string `json:"action"`
	State      string `json:"state"`
	Reason     string `json:"reason"`
	Wait       string `json:"wait"`
	Code       string `json:"code"`
}

// NameOnly keeps the devices of a plan's lists that seen reports. The
// numbers stay those of the whole run.
func (p *RolloutPlan) NameOnly(seen func(deviceID string) bool) {
	hidden := func(j PlannedJob) bool { return !seen(j.DeviceID) }
	p.Queue, p.Waiting = slices.DeleteFunc(p.Queue, hidden), slices.DeleteFunc(p.Waiting, hidden)
	p.Ended = slices.DeleteFunc(p.Ended, func(id string) bool { return !seen(id) })
}

// maxPlanList bounds the lists of a plan.
const maxPlanList = 200

// RolloutDryRun is what the rollout's next run would do now, without
// queueing or writing anything. With a change in in, it is what the run
// would do after that change, run as by (a change makes its author the
// account the rollout runs as): what a person is asked to confirm.
func (s *Service) RolloutDryRun(ctx context.Context, connID string, in RolloutInput, by string) (*RolloutPlan, error) {
	c, err := s.agentConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	r, err := loadRollout(ctx, s.o.DB, c)
	if err != nil {
		return nil, err
	}
	if in != (RolloutInput{}) {
		if err := s.applyRolloutInput(ctx, s.o.DB, c, r, in); err != nil {
			return nil, err
		}
		r.RunAs = by
	}
	return s.planRollout(ctx, c, r, true)
}

// RunRollouts runs every rollout that is due, every minute, on the
// instance that holds the lease wazuh-rollout, until ctx ends.
func (s *Service) RunRollouts(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if s.o.RolloutLease == nil || s.o.RolloutLease() {
			s.FollowUpgrades(ctx)
			s.RolloutsDue(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RolloutsDue runs each running rollout whose last run is RolloutEvery or
// longer ago. A last run in the future was written by a clock that ran
// ahead: it holds nothing back.
func (s *Service) RolloutsDue(ctx context.Context) {
	now := s.o.Now().UnixMilli()
	rows, err := s.o.DB.Query(ctx, `SELECT connection_id FROM wazuh_rollouts WHERE state = ? AND (last_run_ms <= ? OR last_run_ms > ?)
		ORDER BY connection_id`, RolloutRunning, now-RolloutEvery.Milliseconds(), now)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		_, _ = s.RunRollout(ctx, id)
	}
}

// RunRollout runs a connection's rollout now, under a claim on its row:
// a second run, here or on another instance, finds it held and does
// nothing (ErrRolloutBusy).
func (s *Service) RunRollout(ctx context.Context, connID string) (*RolloutPlan, error) {
	c, err := s.agentConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	now := s.o.Now().UnixMilli()
	res, err := s.o.DB.Exec(ctx, `UPDATE wazuh_rollouts SET claim_token = ?, claim_until_ms = ? WHERE connection_id = ? AND state = ?
		AND claim_until_ms < ?`, token, now+rolloutClaim.Milliseconds(), c.ID, RolloutRunning, now)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrRolloutBusy
	}
	defer func() {
		_, _ = s.o.DB.Exec(context.WithoutCancel(ctx), `UPDATE wazuh_rollouts SET claim_token = '', claim_until_ms = 0, last_run_ms = ?
			WHERE connection_id = ? AND claim_token = ?`, s.o.Now().UnixMilli(), c.ID, token)
	}()
	if s.beforeRolloutRun != nil {
		s.beforeRolloutRun()
	}
	r, err := loadRollout(ctx, s.o.DB, c)
	if err != nil || r.State != RolloutRunning {
		return nil, err
	}
	return s.planRollout(ctx, c, r, false)
}

// planRollout judges every device the rollout selects; unless dry, it
// writes their rows, ends the jobs of devices that left the scope, checks
// the stop and queues the jobs.
func (s *Service) planRollout(ctx context.Context, c *Connection, r *Rollout, dry bool) (*RolloutPlan, error) {
	plan := &RolloutPlan{ConnectionID: c.ID, DryRun: dry, State: r.State, Queue: []PlannedJob{}, Waiting: []PlannedJob{}, Ended: []string{},
		ActionCounts: map[string]int{}, WaitCounts: map[string]int{}, ReasonCounts: map[string]int{}, Counts: map[string]int{}}
	if dry && r.State == RolloutStopped {
		plan.Stopped = r.Stop
	}
	now := s.o.Now().UnixMilli()
	fail := func(code string) (*RolloutPlan, error) {
		plan.Error = code
		if !dry {
			_, _ = s.o.DB.Exec(ctx, `UPDATE wazuh_rollouts SET last_error = ? WHERE connection_id = ?`, code, c.ID)
		}
		return plan, nil
	}
	// An account that no longer reaches the connection's organization (for
	// a connection of the server: that no longer acts server-wide) stops
	// the rollout before anything else is asked
	if r.RunAs != "" {
		reaches, err := s.accountReaches(ctx, r.RunAs, c)
		if err != nil {
			return nil, err
		}
		if !reaches {
			if dry {
				return fail("account_no_reach")
			}
			plan.Stopped, err = s.stopRollout(ctx, c, RolloutStop{Code: "account_no_reach"},
				fmt.Sprintf("the account %q it runs as %s", r.RunAs, accountRefusals["account_no_reach"]))
			return plan, err
		}
	}
	switch {
	case !c.Enabled:
		return fail("connection_off")
	case !c.Sync.Agents:
		return fail(CodeAgentsSyncOff)
	case s.fleet == nil:
		return fail("no_fleet")
	}
	// The account the jobs run as is asked before anything is registered
	// in Wazuh: one that is gone, disabled or may no longer manage
	// devices stops the rollout
	allowed, refusal, err := s.fleet.AccountScope(r.RunAs)
	if err != nil {
		return nil, err
	}
	if refusal != "" {
		if dry {
			return fail(refusal)
		}
		plan.Stopped, err = s.stopRollout(ctx, c, RolloutStop{Code: refusal}, fmt.Sprintf("the account %q it runs as %s", r.RunAs, accountRefusals[refusal]))
		return plan, err
	}
	cl, err := s.clientFor(c)
	if err != nil {
		return fail("wazuh_failed")
	}
	info, err := cl.Info(ctx)
	if err != nil || info.Version.IsZero() {
		return fail("wazuh_failed")
	}
	want := info.Version
	if r.Version != "" {
		pinned, ok := ParseVersion(r.Version)
		if !ok || !info.Version.AtLeast(pinned) {
			return fail("version_above_manager")
		}
		want = pinned
	}
	if !dry {
		_ = s.followUpgrades(ctx, c)
	}
	facts, err := s.rolloutFacts(ctx, c, r, allowed)
	if err != nil {
		return nil, err
	}
	verdicts := make([]verdict, 0, len(facts))
	for _, f := range facts {
		verdicts = append(verdicts, judgeDevice(f, want, now, int64(r.StartedAt)))
	}
	// The stop judges the devices' first results; a stopped rollout keeps
	// what this run judged and queues nothing
	if !dry {
		stop, err := s.rolloutStop(ctx, c, r, verdicts)
		if err != nil {
			return nil, err
		}
		if stop != nil {
			plan.Stopped = stop
			for i := range verdicts {
				verdicts[i].Action = ""
			}
			return plan, s.saveVerdicts(ctx, c, verdicts)
		}
	}
	// Jobs the rollout queued for devices it no longer selects, or that
	// left the scope, end before anything else
	selected := map[string]verdict{}
	for _, v := range verdicts {
		selected[v.DeviceID] = v
	}
	open, err := s.openJobs(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	for _, j := range open {
		if j.Wave == 0 {
			continue
		}
		if v, ok := selected[j.DeviceID]; ok && v.State != AgentNotInScope {
			continue
		}
		plan.Ended = append(plan.Ended, j.DeviceID)
		if !dry {
			s.endJob(ctx, c.ID, j.DeviceID, j.Ref, "left_scope", "The device left the rollout's scope.")
		}
	}
	upgrading, err := loadUpgrades(ctx, s.o.DB, `connection_id = ? AND state IN (?, ?)`, c.ID, UpgradeQueued, UpgradeRunning)
	if err != nil {
		return nil, err
	}
	plan.Running = len(open) - len(plan.Ended) + len(upgrading)
	plan.Slots = max(RolloutParallel-plan.Running, 0)
	// Who gets a slot: the devices with fewest failures first, then by id
	order := make([]int, 0, len(verdicts))
	for i, v := range verdicts {
		if v.Action != "" {
			order = append(order, i)
		}
	}
	sort.SliceStable(order, func(a, b int) bool {
		va, vb := verdicts[order[a]], verdicts[order[b]]
		if va.Track.Attempts != vb.Track.Attempts {
			return va.Track.Attempts < vb.Track.Attempts
		}
		return va.DeviceID < vb.DeviceID
	})
	queued := 0
	for _, i := range order {
		if queued >= plan.Slots {
			verdicts[i].Wait, verdicts[i].Action = "slots", ""
			continue
		}
		queued++
	}
	if !dry && queued > 0 {
		r.wave++
		if _, err := s.o.DB.Exec(ctx, `UPDATE wazuh_rollouts SET wave = ? WHERE connection_id = ?`, r.wave, c.ID); err != nil {
			return nil, err
		}
	}
	plan.Wave = r.wave
	// Upgrades go to Wazuh in batches
	var targets []upgradeTarget
	byDevice := map[string]rolloutFacts{}
	for _, f := range facts {
		byDevice[f.ID] = f
	}
	for _, i := range order {
		v := &verdicts[i]
		if v.Action != "upgrade" {
			continue
		}
		plan.QueueCount++
		if len(plan.Queue) < maxPlanList {
			plan.Queue = append(plan.Queue, PlannedJob{DeviceID: v.DeviceID, Action: v.Action, State: v.State, Reason: v.Reason})
		}
		targets = append(targets, upgradeTarget{agent: byDevice[v.DeviceID].Agent, device: v.DeviceID, orgID: v.OrgID})
	}
	if !dry && len(targets) > 0 {
		ended, err := s.upgradeAgents(ctx, c, cl, want, targets, "", r.wave)
		for _, i := range order {
			v := &verdicts[i]
			if v.Action != "upgrade" {
				continue
			}
			code, done := ended[v.AgentID]
			switch {
			case err != nil && !done:
				v.Reason = "wazuh_failed"
			case code != "":
				v.State, v.Reason = AgentFailed, code
			default:
				v.State, v.Reason = AgentInstalling, "upgrade"
			}
			for q := range plan.Queue {
				if plan.Queue[q].DeviceID == v.DeviceID && code != "" {
					plan.Queue[q].Code = code
				}
			}
		}
	}
	// The upgrade job of adopted agents, and manage for an adopted agent
	// whose policy differs
	for _, i := range order {
		v := &verdicts[i]
		if v.Action != jobUpgrade && v.Action != ActionManage {
			continue
		}
		job := PlannedJob{DeviceID: v.DeviceID, Action: v.Action, State: v.State, Reason: v.Reason}
		if !dry {
			action, reason := ActionUpgrade, "upgrade"
			if v.Action == ActionManage {
				action, reason = ActionManage, ReasonPolicy
			}
			_, err := s.queueAction(ctx, ActionRequest{ConnectionID: c.ID, DeviceID: v.DeviceID, Account: r.RunAs, Wave: r.wave,
				PublicURL: s.publicURL(), policy: v.Action == ActionManage}, action)
			if code := refusalCode(err); code != "" {
				job.Code = code
				if !retryNextRun[code] {
					v.Track.Attempts++
					v.Track.NextTryMS = now + backoffAfter(v.Track.Attempts).Milliseconds()
				}
				v.State, v.Reason = AgentFailed, code
			} else {
				v.State, v.Reason = AgentInstalling, reason
			}
		}
		plan.QueueCount++
		if len(plan.Queue) < maxPlanList {
			plan.Queue = append(plan.Queue, job)
		}
	}
	groups := s.rolloutGroups(ctx, cl, r, dry)
	installed := false
	for _, i := range order {
		v := &verdicts[i]
		if v.Action != "ensure" {
			continue
		}
		job := PlannedJob{DeviceID: v.DeviceID, Action: v.Action, State: v.State, Reason: v.Reason}
		if !dry {
			code := s.queueRolloutJob(ctx, c, r, v, &info, want, groups)
			if code != "" {
				job.Code = code
				if !retryNextRun[code] {
					v.Track.Attempts++
					v.Track.NextTryMS = now + backoffAfter(v.Track.Attempts).Milliseconds()
				}
				v.Track.LastCode = code
				// The failed job the install left is counted here: the next
				// run's judgement doesn't count it a second time
				end := s.o.Now().UnixMilli()
				if j, _ := loadJob(ctx, s.o.DB, c.ID, v.DeviceID); j != nil && j.State == AgentFailed {
					end = max(end, j.UpdatedMS)
				}
				v.Track.SeenMS = max(v.Track.SeenMS, end)
				// A failure while queueing is the device's first result
				// (W86)
				if queueFailureCounts(code) && !v.retry && v.Track.FirstMS < int64(r.StartedAt) {
					v.Track.FirstMS, v.Track.FirstFailed, v.Track.FirstCode = end, true, code
				}
				if unmanagedCodes[code] {
					v.State = AgentUnmanaged
				} else {
					v.State, v.Reason = AgentFailed, code
				}
			} else {
				v.State, v.Reason = AgentInstalling, ""
				installed = true
			}
		}
		plan.QueueCount++
		if len(plan.Queue) < maxPlanList {
			plan.Queue = append(plan.Queue, job)
		}
	}
	// One relink after the jobs links the agents they registered
	if installed {
		if _, err := s.Relink(ctx, c.ID); err != nil {
			return nil, err
		}
	}
	for _, v := range verdicts {
		if v.Need != "" {
			plan.ActionCounts[v.Need]++
		}
		if v.Wait != "" {
			plan.WaitingCount++
			plan.WaitCounts[v.Wait]++
			if len(plan.Waiting) < maxPlanList {
				plan.Waiting = append(plan.Waiting, PlannedJob{DeviceID: v.DeviceID, Action: v.Need, State: v.State, Reason: v.Reason, Wait: v.Wait})
			}
		}
		if v.State == AgentNotInScope {
			plan.ReasonCounts[v.Reason]++
		}
		plan.Counts[v.State]++
	}
	s.nameDevices(ctx, plan.Queue, plan.Waiting)
	if !dry {
		if err := s.saveVerdicts(ctx, c, verdicts); err != nil {
			return nil, err
		}
		_, _ = s.o.DB.Exec(ctx, `UPDATE wazuh_rollouts SET last_error = '' WHERE connection_id = ?`, c.ID)
	}
	return plan, nil
}

// nameDevices fills in the device names of a plan's lists.
func (s *Service) nameDevices(ctx context.Context, lists ...[]PlannedJob) {
	var ids []string
	for _, l := range lists {
		for _, j := range l {
			ids = append(ids, j.DeviceID)
		}
	}
	names := s.deviceNames(ctx, ids)
	for _, l := range lists {
		for i := range l {
			l[i].DeviceName = names[l[i].DeviceID]
		}
	}
}

// accountRefusals say why the account a rollout runs as reaches no device.
var accountRefusals = map[string]string{
	"account_gone":     "no longer exists",
	"account_disabled": "is disabled",
	"account_no_fleet": "may no longer manage devices (org.manage_devices)",
	"account_no_reach": "no longer reaches the connection's organization",
}

// queueRolloutJob queues a device's job through the install, as the
// rollout's account; "" when it is queued, else the refusal's code.
func (s *Service) queueRolloutJob(ctx context.Context, c *Connection, r *Rollout, v *verdict, info *Info, want Version, groups func(orgID string) []string) string {
	req := InstallRequest{ConnectionID: c.ID, DeviceID: v.DeviceID, Account: r.RunAs, ManagerAddress: r.ManagerAddress,
		ManagerPort: r.ManagerPort, PublicURL: s.publicURL(), Wave: r.wave, Groups: groups(v.OrgID), info: info, noRelink: true}
	if r.Version != "" {
		req.Version = want
	}
	_, err := s.InstallAgent(ctx, req)
	if err == nil {
		return ""
	}
	if code := refusalCode(err); code != "wazuh_failed" {
		return code
	}
	// The install's own failure is on its job row
	if j, _ := loadJob(ctx, s.o.DB, c.ID, v.DeviceID); j != nil && j.State == AgentFailed && j.Code != "" {
		return j.Code
	}
	return "wazuh_failed"
}

// jobUpgrade is the verdict's action for the upgrade job.
const jobUpgrade = "upgrade_job"

// refusalCode is the code of a refused queueing, "" for none.
func refusalCode(err error) string {
	if err == nil {
		return ""
	}
	var restricted *DeviceRestrictedError
	switch {
	case errors.Is(err, ErrAgentNotManaged):
		return "agent_not_managed"
	case errors.Is(err, ErrClientTooOld):
		return "client_cant_install"
	case errors.Is(err, ErrAgentOSUnsupported), errors.Is(err, ErrNoAgentPackage):
		return "no_package"
	case errors.Is(err, ErrAgentJobBusy):
		return "busy"
	case errors.Is(err, ErrManagerAddress):
		return "invalid_manager_address"
	case errors.Is(err, ErrRegistrationPending):
		return CodeRegistrationPending
	case errors.Is(err, ErrAgentNameTaken):
		return "agent_name_taken"
	case errors.As(err, &restricted):
		return "fleet_restricted"
	case errors.Is(err, ErrNoManagedAgent):
		return "agent_not_managed"
	}
	return "wazuh_failed"
}

// publicURL is the console's address for the label neodesk.url, when
// the server knows it (SetPublicURL).
func (s *Service) publicURL() string {
	if s.public != nil {
		return s.public()
	}
	return ""
}

// SetPublicURL names where the console's address comes from: the
// rollout's jobs label their agents with it.
func (s *Service) SetPublicURL(f func() string) { s.public = f }

// rolloutGroups gives the Wazuh groups of a device's new registration:
// the rollout's groups and, with OrgGroups, neodesk-<organization id>,
// made in Wazuh once a run when missing. A group Wazuh can't make is left
// out, so the install still runs.
func (s *Service) rolloutGroups(ctx context.Context, cl Client, r *Rollout, dry bool) func(orgID string) []string {
	made := map[string]bool{}
	return func(orgID string) []string {
		out := append([]string{}, r.Groups...)
		if !r.OrgGroups || orgID == "" {
			return out
		}
		name := OrgGroupName(orgID)
		if dry {
			return append(out, name)
		}
		ok, seen := made[name]
		if !seen {
			ok = cl.CreateAgentGroup(ctx, name) == nil
			made[name] = ok
		}
		if ok {
			out = append(out, name)
		}
		return out
	}
}

// OrgGroupName is the Wazuh group of an organization's agents:
// neodesk-<organization id>, with what Wazuh doesn't take in a group's
// name replaced.
func OrgGroupName(orgID string) string {
	name := "neodesk-" + strings.Trim(agentNameUnsafe.ReplaceAllString(orgID, "-"), "-.")
	if len(name) > 128 {
		name = name[:128]
	}
	return name
}

// openJobs are the connection's agent jobs that wait or run.
func (s *Service) openJobs(ctx context.Context, connID string) ([]*jobRow, error) {
	rows, err := s.o.DB.Query(ctx, `SELECT `+jobColumns+` FROM wazuh_agent_jobs WHERE connection_id = ? AND state IN `+openJobStates+`
		ORDER BY device_id`, connID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*jobRow
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// rolloutFacts reads what judgeDevice needs of every device the rollout
// selects: within the connection's scope always (W60), then the
// rollout's organization or device group. allowed is the device scope of
// the account the rollout runs as (nil for all). Every read covers all
// devices at once or in sets, none is made per device.
func (s *Service) rolloutFacts(ctx context.Context, c *Connection, r *Rollout, allowed func(string) bool) ([]rolloutFacts, error) {
	// A device's report proves its agent for ReportFresh only (W74)
	s.expireReports(ctx, c.ID)
	cond, args := scopeCondition(c)
	switch r.Scope {
	case RolloutScopeOrganization:
		cond += ` AND EXISTS (SELECT 1 FROM org_devices ro WHERE ro.device_id = p.id AND ro.org_id = ?)`
		args = append(args, r.ScopeOrgID)
	case RolloutScopeGroup:
		cond += ` AND EXISTS (SELECT 1 FROM device_group_members m WHERE m.peer_id = p.id AND m.device_group_id = ?)`
		args = append(args, r.ScopeGroupID)
	}
	rows, err := s.o.DB.Query(ctx, `SELECT p.id, COALESCE(p.hostname, ''), COALESCE(p.ip, ''), `+deviceOrg+`, `+deviceKey+`,
		COALESCE(p.os, ''), COALESCE(p.status, '') FROM peers p WHERE `+peersAlive(s.o.DB)+cond+` ORDER BY p.id`, args...)
	if err != nil {
		return nil, err
	}
	var facts []rolloutFacts
	var osTexts []string
	devices := map[string]device{}
	ids := []string{}
	for rows.Next() {
		var f rolloutFacts
		var addr, osText, status string
		if err := rows.Scan(&f.ID, &f.Host, &addr, &f.OrgID, &f.Key, &osText, &status); err != nil {
			rows.Close()
			return nil, err
		}
		f.Addr = normalAddr(addr)
		if c.Scope == ScopeOrganization {
			f.OrgID = c.OrgID
		}
		f.Online = strings.EqualFold(status, "online")
		facts = append(facts, f)
		osTexts = append(osTexts, osText)
		devices[f.ID] = f.device
		ids = append(ids, f.ID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// every organization of each device, which a server connection's
	// rows are held to (linkFits)
	orgs, err := s.OrgsOfDevices(ctx)
	if err != nil {
		return nil, err
	}
	for i := range facts {
		facts[i].Orgs = orgs[facts[i].ID]
		devices[facts[i].ID] = facts[i].device
	}
	fleet, err := s.fleet.Facts(ids)
	if err != nil {
		return nil, err
	}
	orgIDs := make([][]string, len(facts))
	for i := range facts {
		orgIDs[i] = facts[i].Orgs
	}
	policies, policyKnown := s.policyNames(ctx, c, ids, orgIDs, osTexts, fleet)
	for i := range facts {
		f, ff := &facts[i], fleet[facts[i].ID]
		f.WantPolicy, f.PolicyKnown = policies[f.ID], policyKnown
		switch {
		case osFamily(osTexts[i]) == "":
			f.NotInScope = ReasonNoPackage
		case !ff.Capable || signingFingerprint(ff.Key) == "":
			f.NotInScope = ReasonClientCantInstall
		case ff.Restriction != "":
			f.NotInScope = ReasonFleetRestricted
		case allowed != nil && !allowed(f.ID):
			f.NotInScope = ReasonAccountScope
		}
	}
	jobs := map[string]*jobRow{}
	jrows, err := s.o.DB.Query(ctx, `SELECT `+jobColumns+` FROM wazuh_agent_jobs WHERE connection_id = ?`, c.ID)
	if err != nil {
		return nil, err
	}
	for jrows.Next() {
		j, err := scanJob(jrows)
		if err != nil {
			jrows.Close()
			return nil, err
		}
		jobs[j.DeviceID] = j
	}
	jrows.Close()
	linked, err := loadAgents(ctx, s.o.DB, `connection_id = ? AND gone_ms = 0 AND device_id <> ''`, c.ID)
	if err != nil {
		return nil, err
	}
	agents := map[string]*AgentRow{}
	for _, a := range linked {
		if linkFits(c, devices, a) {
			agents[a.DeviceID] = a
		}
	}
	saved, err := s.savedDevices(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	reports, err := s.reportsWithTime(ctx, ids)
	if err != nil {
		return nil, err
	}
	upgrades, err := loadUpgrades(ctx, s.o.DB, `connection_id = ?`, c.ID)
	if err != nil {
		return nil, err
	}
	byAgent := map[string]*upgradeRow{}
	for _, u := range upgrades {
		byAgent[u.AgentID] = u
	}
	// The connection's adoptions, read once: an adoption holds for its
	// device row and its registration
	adoptions := map[string]bool{}
	arows, err := s.o.DB.Query(ctx, `SELECT agent_id, registered_ms, device_id, device_key FROM wazuh_adoptions WHERE connection_id = ? AND pending = 0`, c.ID)
	if err != nil {
		return nil, err
	}
	for arows.Next() {
		var agent, deviceID, key string
		var registered int64
		if err := arows.Scan(&agent, &registered, &deviceID, &key); err != nil {
			arows.Close()
			return nil, err
		}
		adoptions[fmt.Sprintf("%s|%d|%s|%s", agent, registered, deviceID, key)] = true
	}
	arows.Close()
	for i := range facts {
		f := &facts[i]
		f.Job, f.Agent = jobs[f.ID], agents[f.ID]
		if d, ok := saved[f.ID]; ok {
			f.Saved, f.Track = d, d.Track
		}
		if f.Agent != nil {
			f.Adopted = adoptions[fmt.Sprintf("%s|%d|%s|%s", f.Agent.AgentID, f.Agent.RegisteredMS, f.ID, f.Key)]
			if u := byAgent[f.Agent.AgentID]; u != nil && u.RegisteredMS == f.Agent.RegisteredMS {
				f.Upgrade = u
			}
		}
		if rep, ok := reports[f.ID]; ok {
			f.Report, f.ReportMS = &rep.r, rep.at
		}
	}
	return facts, nil
}

// savedDevices are the rollout's device rows as the last run wrote them.
func (s *Service) savedDevices(ctx context.Context, connID string) (map[string]*savedDevice, error) {
	rows, err := s.o.DB.Query(ctx, `SELECT device_id, COALESCE(org_id, ''), state, reason, agent_id, version, wait, attempts, next_try_ms,
		seen_ms, last_code, first_ms, first_failed, first_code FROM wazuh_rollout_devices WHERE connection_id = ?`, connID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*savedDevice{}
	for rows.Next() {
		var id string
		var d savedDevice
		var firstFailed int
		if err := rows.Scan(&id, &d.OrgID, &d.State, &d.Reason, &d.AgentID, &d.Version, &d.Wait, &d.Track.Attempts, &d.Track.NextTryMS,
			&d.Track.SeenMS, &d.Track.LastCode, &d.Track.FirstMS, &firstFailed, &d.Track.FirstCode); err != nil {
			return nil, err
		}
		d.Track.FirstFailed = firstFailed != 0
		out[id] = &d
	}
	return out, rows.Err()
}

// inSets calls f with each set of at most 500 of ids, as the marks of an
// IN list and their arguments.
func inSets(ids []string, f func(marks string, args []any) error) error {
	for start := 0; start < len(ids); start += 500 {
		set := ids[start:min(start+500, len(ids))]
		args := make([]any, len(set))
		for i, id := range set {
			args[i] = id
		}
		if err := f(strings.TrimSuffix(strings.Repeat("?, ", len(set)), ", "), args); err != nil {
			return err
		}
	}
	return nil
}

type timedReport struct {
	r  deviceReport
	at int64
}

// reportsWithTime are the fresh reports of the devices with when each
// came.
func (s *Service) reportsWithTime(ctx context.Context, ids []string) (map[string]timedReport, error) {
	out := map[string]timedReport{}
	now := s.o.Now()
	err := inSets(ids, func(marks string, args []any) error {
		rows, err := s.o.DB.Query(ctx, `SELECT device_id, CAST(payload AS TEXT), CAST(received_at AS TEXT) FROM device_telemetry_snapshots
			WHERE kind = 'wazuh_agent' AND device_id IN (`+marks+`)`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, payload, received string
			if err := rows.Scan(&id, &payload, &received); err != nil {
				return err
			}
			if r, ok := parseReport(payload, received, ReportFresh, now); ok {
				at, _ := snapshotTime(received)
				out[id] = timedReport{r: r, at: at.UnixMilli()}
			}
		}
		return rows.Err()
	})
	return out, err
}

// saveVerdicts writes the run's verdicts as the rollout's devices: only
// the rows that changed, and the rows of devices it no longer selects go.
func (s *Service) saveVerdicts(ctx context.Context, c *Connection, verdicts []verdict) error {
	now := s.o.Now().UnixMilli()
	saved, err := s.savedDevices(ctx, c.ID)
	if err != nil {
		return err
	}
	return s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		for _, v := range verdicts {
			row := savedDevice{OrgID: v.OrgID, State: v.State, Reason: v.Reason, AgentID: v.AgentID, Version: v.Version, Wait: v.Wait, Track: v.Track}
			old, ok := saved[v.DeviceID]
			delete(saved, v.DeviceID)
			if ok && *old == row {
				continue
			}
			args := []any{nullable(v.OrgID), v.State, v.Reason, v.AgentID, v.Version, v.Wait, v.Track.Attempts, v.Track.NextTryMS, v.Track.SeenMS,
				v.Track.LastCode, v.Track.FirstMS, boolInt(v.Track.FirstFailed), v.Track.FirstCode, now, c.ID, v.DeviceID}
			query := `UPDATE wazuh_rollout_devices SET org_id = ?, state = ?, reason = ?, agent_id = ?, version = ?, wait = ?, attempts = ?,
				next_try_ms = ?, seen_ms = ?, last_code = ?, first_ms = ?, first_failed = ?, first_code = ?, updated_ms = ?
				WHERE connection_id = ? AND device_id = ?`
			if !ok {
				query = `INSERT INTO wazuh_rollout_devices (org_id, state, reason, agent_id, version, wait, attempts, next_try_ms, seen_ms,
					last_code, first_ms, first_failed, first_code, updated_ms, connection_id, device_id)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
			}
			if _, err := tx.Exec(ctx, query, args...); err != nil {
				return err
			}
		}
		gone := make([]string, 0, len(saved))
		for id := range saved {
			gone = append(gone, id)
		}
		return inSets(gone, func(marks string, args []any) error {
			_, err := tx.Exec(ctx, `DELETE FROM wazuh_rollout_devices WHERE connection_id = ? AND device_id IN (`+marks+`)`,
				append([]any{c.ID}, args...)...)
			return err
		})
	})
}

// rolloutStop judges the devices' first results since the rollout was
// switched on or resumed (rolloutTrack.FirstMS): when more than a tenth
// of the last rolloutWindow failed, and enough devices have one, it stops
// the rollout and answers why; nil while it may go on.
func (s *Service) rolloutStop(ctx context.Context, c *Connection, r *Rollout, verdicts []verdict) (*RolloutStop, error) {
	since := int64(r.StartedAt)
	inScope := 0
	var firsts []rolloutTrack
	for _, v := range verdicts {
		if v.State != AgentNotInScope {
			inScope++
		}
		if since > 0 && v.Track.FirstMS >= since {
			firsts = append(firsts, v.Track)
		}
	}
	sort.Slice(firsts, func(a, b int) bool { return firsts[a].FirstMS > firsts[b].FirstMS })
	firsts = firsts[:min(len(firsts), rolloutWindow)]
	stop := RolloutStop{Finished: len(firsts)}
	codes := map[string]int{}
	for _, t := range firsts {
		if t.FirstFailed {
			stop.Failed++
			codes[t.FirstCode]++
		}
	}
	need := min(rolloutMinFinished, inScope)
	if stop.Finished == 0 || stop.Finished < need || stop.Failed*10 <= stop.Finished {
		return nil, nil
	}
	for code, n := range codes {
		if n > stop.CodeCount || (n == stop.CodeCount && code < stop.Code) {
			stop.Code, stop.CodeCount = code, n
		}
	}
	return s.stopRollout(ctx, c, stop, fmt.Sprintf("%d of the last %d installs failed, most with %s (%d)", stop.Failed, stop.Finished,
		stop.Code, stop.CodeCount))
}

// stopRollout stops a running rollout with stop, writes the audit entry
// with why and raises the NeoDesk alert, once: a rollout that isn't
// running any more is left as it is.
func (s *Service) stopRollout(ctx context.Context, c *Connection, stop RolloutStop, why string) (*RolloutStop, error) {
	now := s.o.Now().UnixMilli()
	stop.At = httpx.MilliTime(now)
	res, err := s.o.DB.Exec(ctx, `UPDATE wazuh_rollouts SET state = ?, stop_ms = ?, stop_failed = ?, stop_finished = ?, stop_code = ?,
		stop_code_count = ?, updated_ms = ? WHERE connection_id = ? AND state = ?`, RolloutStopped, now, stop.Failed, stop.Finished, stop.Code,
		stop.CodeCount, now, c.ID, RolloutRunning)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return &stop, nil
	}
	if s.o.Audit != nil {
		s.o.Audit(ConnectionRefs(ctx, c, ""), "wazuh_rollout_stopped", Label(c)+": stopped, "+why)
	}
	if s.rolloutNotice != nil {
		_ = s.rolloutNotice(context.WithoutCancel(ctx), RolloutNotice{ConnectionID: c.ID, ConnectionName: c.Name, OrgID: c.OrgID, Stop: stop})
	}
	return &stop, nil
}

// RolloutNotice is a stopped rollout, for the NeoDesk alert it raises.
type RolloutNotice struct {
	ConnectionID   string
	ConnectionName string
	OrgID          string
	Stop           RolloutStop
}

// SetRolloutNotice names what raises the NeoDesk alert of a stopped
// rollout.
func (s *Service) SetRolloutNotice(f func(ctx context.Context, n RolloutNotice) error) {
	s.rolloutNotice = f
}

// accountReaches reports whether the account a rollout runs as, by its
// name, still reaches the connection the way the routes hold it
// (routes/wazuh Reach): a server-level role reaches every connection, any
// other account only the connections of the organizations it is a member
// of. An account that is gone reaches nothing.
func (s *Service) accountReaches(ctx context.Context, account string, c *Connection) (bool, error) {
	var id int64
	var role string
	err := s.o.DB.QueryRow(ctx, `SELECT id, COALESCE(role, '') FROM users WHERE username = ?`, account).Scan(&id, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if auth.IsServerLevel(role) {
		return true, nil
	}
	if c.Scope != ScopeOrganization {
		return false, nil
	}
	// the membership the way MembershipsOf reads it, but a missing table is
	// an error too: a failed read refuses this run and doesn't stop the
	// rollout
	linked, err := columnCount(ctx, s.o.DB, "org_users", "server_user_id")
	if err != nil {
		return false, err
	}
	var n int
	if linked > 0 {
		err = s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM org_users WHERE org_id = ? AND server_user_id = ? AND server_user_id > 0`, c.OrgID, id).Scan(&n)
	} else {
		err = s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM org_users WHERE org_id = ? AND username = ?`, c.OrgID, account).Scan(&n)
	}
	return err == nil && n > 0, err
}
