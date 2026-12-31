package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The agent job's actions besides ensure (plan part C4; the wire format
// is in docs/wazuh-agent-job.md):
//
//	remove   the device uninstalls the agent NeoDesk manages, with its
//	         configuration and NeoDesk's record; once its answer says the
//	         agent is gone, NeoDesk deletes it in Wazuh (older_than=0s)
//	         after reading back its id, name and registration time
//	manage   the device adds NeoDesk's block (labels, enrolment off, the
//	         device audit file) to an agent someone else installed, keeps
//	         its key and registration, and records it as NeoDesk's; its
//	         answer names the agent and the fingerprint of the key it has,
//	         which NeoDesk records as an adoption
//	upgrade  the device installs the package of a version over the agent
//	         NeoDesk manages and keeps its block and key: the fallback for
//	         an adopted agent Wazuh's upgrade module couldn't upgrade (an
//	         agent NeoDesk registered gets ensure)
//
// None of them carries a key. A client takes them when it lists
// WazuhAgentActionsCapability; an older one is refused before anything is
// queued. Each is offered only for an agent NeoDesk manages (installed,
// registered or adopted), manage only for one it doesn't.
//
//	wazuh_adoptions  agents someone else installed that a person had
//	                 NeoDesk manage: the agent with its registration time,
//	                 the device row and the fingerprint of the key the
//	                 device reported when it took the block; pending while
//	                 Wazuh couldn't be read to check that fingerprint (the
//	                 job sweep checks again)

// The job's actions.
const (
	ActionEnsure  = "ensure"
	ActionRemove  = "remove"
	ActionManage  = "manage"
	ActionUpgrade = "upgrade"
)

// WazuhAgentActionsCapability is what a client lists when it takes the
// actions remove, manage and upgrade.
const WazuhAgentActionsCapability = "wazuh_agent_v2"

// WazuhTakeOverCapability is what a client lists when it takes over an
// agent that a former NeoDesk server of its device manages (take_over).
const WazuhTakeOverCapability = "wazuh_agent_v3"

// The states of a removal: the job waits or runs, the agent is gone.
const (
	AgentRemoving = "removing"
	AgentRemoved  = "removed"
)

// Why a device the rollout selects is left alone after a person's
// removal: the agent is gone (ReasonRemoved), or the removal ended
// without the device's confirmation (ReasonRemovalFailed). Either lasts
// until someone installs the agent again.
const (
	ReasonRemoved       = "removed"
	ReasonRemovalFailed = "removal_failed"
)

var adoptionTables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS wazuh_adoptions (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			registered_ms INTEGER NOT NULL,
			agent_name TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL,
			device_key TEXT NOT NULL,
			org_id TEXT,
			key_fp TEXT NOT NULL,
			adopted_by TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL,
			pending INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, agent_id)
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_adoptions (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			registered_ms BIGINT NOT NULL,
			agent_name TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL,
			device_key TEXT NOT NULL,
			org_id TEXT,
			key_fp TEXT NOT NULL,
			adopted_by TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL,
			pending INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, agent_id)
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_adoptions_device ON wazuh_adoptions(device_id)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_adoptions_device ON wazuh_adoptions(device_id)`},
}

func init() { rolloutTables = append(rolloutTables, adoptionTables...) }

// Errors of the actions.
var (
	ErrAgentManagedAlready = errors.New("wazuh: NeoDesk manages the device's agent already")
	ErrNoLinkedAgent       = errors.New("wazuh: no agent is linked to the device on this connection")
	ErrAgentNotReported    = errors.New("wazuh: the device doesn't report the linked agent as running")
)

// adopted reports whether NeoDesk manages agent a on device d as an
// adoption: recorded for that device row and that registration.
func (s *Service) adopted(ctx context.Context, q store.Querier, c *Connection, a *AgentRow, d device) (bool, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_adoptions WHERE connection_id = ? AND agent_id = ? AND registered_ms = ? AND device_id = ?
		AND device_key = ? AND pending = 0`, c.ID, a.AgentID, a.RegisteredMS, d.ID, d.Key).Scan(&n)
	return n > 0, err
}

// ActionRequest asks for a job action on one device's agent.
type ActionRequest struct {
	ConnectionID, DeviceID, Account string
	// PublicURL is the console's address for the label neodesk.url
	PublicURL string
	// Wave is the rollout run that asks (0: a person)
	Wave int64
	// policy: a rollout's manage of an agent NeoDesk manages as an
	// adoption already, to place the policy it should have
	policy bool
}

// RemoveAgent has the device uninstall the agent NeoDesk manages; Wazuh's
// registration goes once the device confirmed.
func (s *Service) RemoveAgent(ctx context.Context, req ActionRequest) (*AgentJobView, error) {
	return s.queueAction(ctx, req, ActionRemove)
}

// ManageAgent has the device add NeoDesk's block to the linked agent
// someone else installed, after which NeoDesk manages it.
func (s *Service) ManageAgent(ctx context.Context, req ActionRequest) (*AgentJobView, error) {
	return s.queueAction(ctx, req, ActionManage)
}

// actionJob is the wazuh_agent object of remove, manage and upgrade.
type actionJob struct {
	V          int               `json:"v"`
	Do         string            `json:"action"`
	Connection string            `json:"connection"`
	Ref        string            `json:"ref"`
	AgentID    string            `json:"agent_id"`
	Manager    *agentManager     `json:"manager,omitempty"`
	Packages   []AgentPackage    `json:"packages,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	AuditFile  *bool             `json:"audit_file,omitempty"`
	// SCAPolicy is the NeoDesk client's policy manage places
	SCAPolicy *ClientPolicy `json:"sca_policy,omitempty"`
	// TakeOver: the agent is one a former server manages (formerAgent)
	TakeOver bool `json:"take_over,omitempty"`
}

// queueAction checks the device and its agent for the action, reserves
// the device's job and has the fleet queue the task.
func (s *Service) queueAction(ctx context.Context, req ActionRequest, action string) (*AgentJobView, error) {
	if s.fleet == nil {
		return nil, ErrNoFleet
	}
	c, err := s.agentConnection(ctx, req.ConnectionID)
	if err != nil {
		return nil, err
	}
	if !c.Enabled {
		return nil, ErrConnectionOff
	}
	// A removal works without the sync: it only takes the agent away
	if action != ActionRemove && !c.Sync.Agents {
		return nil, ErrAgentsSyncOff
	}
	d, err := s.visibleDevice(ctx, c, req.DeviceID)
	if err != nil {
		return nil, err
	}
	var osText string
	_ = s.o.DB.QueryRow(ctx, `SELECT COALESCE(os, '') FROM peers WHERE id = ?`, d.ID).Scan(&osText)
	family := osFamily(osText)
	if family == "" {
		return nil, ErrAgentOSUnsupported
	}
	if !s.fleet.CapableOf(d.ID, WazuhAgentActionsCapability) {
		return nil, ErrClientTooOld
	}
	signing := signingFingerprint(s.fleet.DeviceKey(d.ID))
	if signing == "" {
		return nil, ErrClientTooOld
	}
	if reason := s.fleet.Restriction(d.ID); reason != "" {
		return nil, &DeviceRestrictedError{Reason: reason}
	}
	former, err := s.formerAgent(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	var a *AgentRow
	switch action {
	case ActionManage:
		linked, err := loadAgents(ctx, s.o.DB, `connection_id = ? AND device_id = ? AND gone_ms = 0`, c.ID, d.ID)
		if err != nil {
			return nil, err
		}
		if len(linked) != 1 || !linkFits(c, map[string]device{d.ID: d}, linked[0]) {
			return nil, ErrNoLinkedAgent
		}
		if _, err := s.managedAgent(ctx, c, d); err == nil && !req.policy {
			return nil, ErrAgentManagedAlready
		}
		a = linked[0]
		// The device must say it runs that agent: a link a person made
		// says which agent, the device's own report that it is there
		if rep, _, ok := s.deviceReportAt(ctx, d.ID); !ok || !rep.Installed || rep.AgentID != a.AgentID {
			return nil, ErrAgentNotReported
		}
	default:
		if action == ActionRemove && former != "" {
			// Only the device knows it: this connection's Wazuh has another
			// agent under that id, or none. One that a refused install
			// registered for the device isn't on it
			a = &AgentRow{AgentID: former}
			break
		}
		if a, err = s.managedAgent(ctx, c, d); err != nil {
			return nil, err
		}
	}
	takeOver := former != "" && a.AgentID == former
	if takeOver && !s.fleet.CapableOf(d.ID, WazuhTakeOverCapability) {
		return nil, ErrClientTooOld
	}
	ref, err := newToken()
	if err != nil {
		return nil, err
	}
	now := s.o.Now()
	nowMS := now.UnixMilli()
	j := &jobRow{ConnectionID: c.ID, DeviceID: d.ID, OrgID: d.OrgID, DeviceKey: d.Key, SigningFP: signing, ConnGen: c.InventoryGen,
		Ref: ref, State: jobReserved, RequestedBy: req.Account, RequestedMS: nowMS, UpdatedMS: nowMS, Action: action, Wave: req.Wave, TookOver: takeOver}
	if err := s.reserveJob(ctx, j, now); err != nil {
		return nil, err
	}
	fail := func(code string, cause error) (*AgentJobView, error) {
		s.endJob(context.WithoutCancel(ctx), c.ID, d.ID, ref, code, "")
		return nil, cause
	}
	job := actionJob{V: 1, Do: action, Connection: c.ID, Ref: ref, AgentID: a.AgentID, TakeOver: takeOver}
	if action != ActionRemove {
		address := managerHost(c.APIURL)
		r, err := loadRollout(ctx, s.o.DB, c)
		if err != nil {
			return fail("queue_failed", err)
		}
		if r.ManagerAddress != "" {
			address = r.ManagerAddress
		}
		port := r.ManagerPort
		if port == 0 {
			port = 1514
		}
		cl, err := s.clientFor(c)
		if err != nil {
			return fail("wazuh_failed", err)
		}
		info, err := cl.Info(ctx)
		if err != nil || info.Version.IsZero() {
			return fail("wazuh_failed", ErrManagerVersionUnset)
		}
		if err := versionRefusal(cl, info.Version); err != nil {
			return fail("wazuh_failed", err)
		}
		job.Manager = &agentManager{Address: address, Port: port, Protocol: "tcp", Version: info.Version.String()}
		if action == ActionUpgrade {
			want := info.Version
			if pinned, ok := ParseVersion(r.Version); ok && info.Version.AtLeast(pinned) {
				want = pinned
			}
			if job.Packages, err = s.AgentPackages(ctx, want, family); err != nil {
				return fail("no_package", err)
			}
		} else {
			on := true
			job.AuditFile = &on
			job.Labels = map[string]string{"neodesk.device_id": d.ID}
			if u := strings.TrimRight(req.PublicURL, "/"); strings.HasPrefix(u, "https://") {
				job.Labels["neodesk.url"] = labelValue(u + "/devices?open=" + d.ID)
			}
			if d.OrgID != "" {
				job.Labels["neodesk.org"] = labelValue(d.OrgID)
			}
			job.SCAPolicy = s.devicePolicy(ctx, c, d.ID, d.Orgs, osText)
		}
	}
	raw, err := json.Marshal(job)
	if err != nil {
		return fail("queue_failed", err)
	}
	if _, err := s.o.DB.Exec(ctx, `UPDATE wazuh_agent_jobs SET state = ?, agent_id = ?, agent_name = ?, registered_ms = ?, manager = ?, updated_ms = ?
		WHERE connection_id = ? AND device_id = ? AND ref = ? AND state = ?`, jobRegistered, a.AgentID, a.Name, a.RegisteredMS, c.ClusterName,
		s.o.Now().UnixMilli(), c.ID, d.ID, ref, jobReserved); err != nil {
		return fail("queue_failed", err)
	}
	names := map[string]string{ActionRemove: "Remove the Wazuh agent", ActionManage: "Let NeoDesk manage the Wazuh agent",
		ActionUpgrade: "Upgrade the Wazuh agent"}
	taskID, runID, err := s.fleet.Queue(req.Account, d.OrgID, d.ID, names[action], raw)
	if err != nil {
		return fail("queue_failed", err)
	}
	state := AgentInstalling
	if action == ActionRemove {
		state = AgentRemoving
	}
	res, err := s.o.DB.Exec(ctx, `UPDATE wazuh_agent_jobs SET state = ?, task_id = ?, run_id = ?, updated_ms = ? WHERE connection_id = ? AND device_id = ?
		AND ref = ? AND state = ?`, state, taskID, runID, s.o.Now().UnixMilli(), c.ID, d.ID, ref, jobRegistered)
	if n, _ := res.RowsAffected(); err != nil || n == 0 {
		s.fleet.Withdraw(taskID, runID, "Withdrawn: the job ended before its task was queued.")
		if err == nil {
			err = ErrAgentJobBusy
		}
		return fail("queue_failed", err)
	}
	return s.jobView(ctx, c, d.ID)
}

// actionAnswered takes a device's successful answer to remove, manage or
// upgrade (the binding was checked): removed, adopted or upgraded, or the
// job ends when the answer doesn't say so.
func (s *Service) actionAnswered(ctx context.Context, j *jobRow, r agentResult, message string) {
	nowMS := s.o.Now().UnixMilli()
	switch j.Action {
	case ActionManage:
		// The device proves the agent is its own as an install does: by
		// the fingerprint of the key Wazuh holds for that agent
		if r.Report.AgentID != j.AgentID || r.Report.KeyFP == "" {
			s.endJob(ctx, j.ConnectionID, j.DeviceID, j.Ref, "not_confirmed", "The device's answer doesn't prove the agent is its own.")
			return
		}
		fp, err := s.agentKeyFingerprint(ctx, j)
		if err != nil {
			// Wazuh couldn't be read: the adoption waits for the sweep
			s.holdAdoption(ctx, j, r.Report.KeyFP)
			return
		}
		if fp != r.Report.KeyFP {
			s.endJob(ctx, j.ConnectionID, j.DeviceID, j.Ref, "not_confirmed", "The device's answer doesn't prove the agent is its own.")
			return
		}
	case ActionRemove:
		// Wazuh's registration goes only while the agent is still linked
		// to this device and NeoDesk manages it through it. A former
		// server's agent has none here
		if !j.TookOver && !s.stillLinkedTo(ctx, j) {
			s.endJob(ctx, j.ConnectionID, j.DeviceID, j.Ref, "agent_not_managed", "The agent is no longer linked to this device or managed through it.")
			return
		}
	}
	var outcome string
	err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := guardGen(ctx, tx, j.ConnectionID, j.ConnGen); err != nil {
			return err
		}
		switch j.Action {
		case ActionRemove:
			if j.TookOver {
				// One that server only managed stays without NeoDesk
				gone := r.Report.Installed != nil && !*r.Report.Installed
				if !gone && (r.Report.Managed == nil || *r.Report.Managed) {
					return errNotConfirmed
				}
				outcome = "of a former server removed from the device"
				if !gone {
					outcome = "of a former server no longer managed by NeoDesk"
				}
				break
			}
			if r.Report.Installed == nil || *r.Report.Installed {
				return errNotConfirmed
			}
			// Wazuh's registration goes once read back as the same one
			if err := noteRemoval(ctx, tx, removalOf(j), "removed", nowMS); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM wazuh_adoptions WHERE connection_id = ? AND agent_id = ?`, j.ConnectionID, j.AgentID); err != nil {
				return err
			}
			outcome = "removed from the device"
		case ActionManage:
			var deviceKey string
			if err := tx.QueryRow(ctx, `SELECT device_key FROM wazuh_agent_jobs WHERE connection_id = ? AND device_id = ? AND ref = ?`,
				j.ConnectionID, j.DeviceID, j.Ref).Scan(&deviceKey); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM wazuh_adoptions WHERE connection_id = ? AND agent_id = ?`, j.ConnectionID, j.AgentID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO wazuh_adoptions (connection_id, agent_id, registered_ms, agent_name, device_id, device_key, org_id,
				key_fp, adopted_by, created_ms) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, j.ConnectionID, j.AgentID, j.RegisteredMS, j.AgentName,
				j.DeviceID, deviceKey, store.NullIfEmpty(j.OrgID), r.Report.KeyFP, j.RequestedBy, nowMS); err != nil {
				return err
			}
			outcome = "managed by NeoDesk"
		case ActionUpgrade:
			if r.Report.AgentID != j.AgentID {
				return errNotConfirmed
			}
			outcome = "upgraded"
			if r.Report.Version != "" {
				outcome += " to " + r.Report.Version
			}
		}
		state := AgentInstalled
		if j.Action == ActionRemove {
			state = AgentRemoved
		}
		_, err := tx.Exec(ctx, `UPDATE wazuh_agent_jobs SET state = ?, code = '', message = ?, version = CASE WHEN ? <> '' THEN ? ELSE version END,
			updated_ms = ? WHERE connection_id = ? AND device_id = ? AND ref = ?`, state, message, r.Report.Version, r.Report.Version, nowMS,
			j.ConnectionID, j.DeviceID, j.Ref)
		return err
	})
	if errors.Is(err, errNotConfirmed) {
		s.endJob(ctx, j.ConnectionID, j.DeviceID, j.Ref, "not_confirmed", "The device's answer doesn't confirm the action.")
		return
	}
	if err != nil {
		return
	}
	s.auditAction(ctx, j, outcome)
	if j.Action == ActionRemove && !j.TookOver {
		s.removeSoon(j.ConnectionID)
	}
	s.syncSoon(j.ConnectionID)
}

var errNotConfirmed = errors.New("wazuh: the device's answer doesn't confirm the action")

// agentKeyFingerprint is the fingerprint of the key Wazuh holds for the
// job's agent (GET /agents/{id}/key); an error when Wazuh couldn't be read.
func (s *Service) agentKeyFingerprint(ctx context.Context, j *jobRow) (string, error) {
	c, err := loadConnection(ctx, s.o.DB, j.ConnectionID)
	if err != nil {
		return "", err
	}
	cl, err := s.clientFor(c)
	if err != nil {
		return "", err
	}
	reg, err := cl.AgentKey(ctx, j.AgentID, j.AgentName)
	if err != nil {
		return "", err
	}
	if reg.Key == "" {
		return "", errors.New("wazuh: the agent's key is empty")
	}
	fp := KeyFingerprint(reg.Key)
	reg.Key = ""
	return fp, nil
}

// waitingForWazuh is the message of a manage job whose answer waits for
// Wazuh to be read; codeWazuhUnreadable its code while it stays open.
const (
	waitingForWazuh     = "Wazuh couldn't be read to check the agent's key; NeoDesk tries again."
	codeWazuhUnreadable = "wazuh_unreadable"
)

// holdAdoption records a manage answer whose fingerprint Wazuh couldn't
// be read to check: the adoption is pending and the job stays open until
// the job sweep checks it (confirmAdoptions).
func (s *Service) holdAdoption(ctx context.Context, j *jobRow, keyFP string) {
	_ = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := guardGen(ctx, tx, j.ConnectionID, j.ConnGen); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wazuh_adoptions WHERE connection_id = ? AND agent_id = ?`, j.ConnectionID, j.AgentID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wazuh_adoptions (connection_id, agent_id, registered_ms, agent_name, device_id, device_key, org_id,
			key_fp, adopted_by, created_ms, pending) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)`, j.ConnectionID, j.AgentID, j.RegisteredMS,
			j.AgentName, j.DeviceID, j.DeviceKey, store.NullIfEmpty(j.OrgID), keyFP, j.RequestedBy, s.o.Now().UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE wazuh_agent_jobs SET code = ?, message = ?, updated_ms = ? WHERE connection_id = ? AND device_id = ?
			AND ref = ?`, codeWazuhUnreadable, waitingForWazuh, s.o.Now().UnixMilli(), j.ConnectionID, j.DeviceID, j.Ref)
		return err
	})
}

// confirmAdoptions checks the pending adoptions against Wazuh: the
// fingerprint matches, the agent is NeoDesk's and the job installed; it
// doesn't, the job ends not_confirmed; Wazuh still can't be read, it waits,
// for jobCutoff at most. It answers the jobs that still wait (connection
// and device), which the sweep leaves open.
func (s *Service) confirmAdoptions(ctx context.Context) map[string]bool {
	waiting := map[string]bool{}
	rows, err := s.o.DB.Query(ctx, `SELECT connection_id, agent_id, device_id, key_fp, created_ms FROM wazuh_adoptions WHERE pending = 1`)
	if err != nil {
		return waiting
	}
	type pendingRow struct {
		conn, agent, device, fp string
		created                 int64
	}
	var list []pendingRow
	for rows.Next() {
		var p pendingRow
		if rows.Scan(&p.conn, &p.agent, &p.device, &p.fp, &p.created) == nil {
			list = append(list, p)
		}
	}
	rows.Close()
	now := s.o.Now().UnixMilli()
	for _, p := range list {
		drop := func() {
			_, _ = s.o.DB.Exec(ctx, `DELETE FROM wazuh_adoptions WHERE connection_id = ? AND agent_id = ? AND pending = 1`, p.conn, p.agent)
		}
		j, err := loadJob(ctx, s.o.DB, p.conn, p.device)
		if err != nil {
			waiting[p.conn+"/"+p.device] = true
			continue
		}
		if j == nil || j.Action != ActionManage || j.State != AgentInstalling || j.AgentID != p.agent {
			drop()
			continue
		}
		fp, err := s.agentKeyFingerprint(ctx, j)
		switch {
		case err != nil && now-p.created < jobCutoff.Milliseconds():
			waiting[p.conn+"/"+p.device] = true
		case err != nil:
			drop()
			s.endJob(ctx, j.ConnectionID, j.DeviceID, j.Ref, "wazuh_failed", "Wazuh couldn't be read to check the agent's key.")
		case fp != p.fp:
			drop()
			s.endJob(ctx, j.ConnectionID, j.DeviceID, j.Ref, "not_confirmed", "The device's answer doesn't prove the agent is its own.")
		default:
			err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE wazuh_adoptions SET pending = 0 WHERE connection_id = ? AND agent_id = ?`, p.conn, p.agent); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `UPDATE wazuh_agent_jobs SET state = ?, code = '', message = '', updated_ms = ? WHERE connection_id = ?
					AND device_id = ? AND ref = ?`, AgentInstalled, now, j.ConnectionID, j.DeviceID, j.Ref)
				return err
			})
			if err == nil {
				s.auditAction(ctx, j, "managed by NeoDesk")
				s.syncSoon(j.ConnectionID)
			}
		}
	}
	return waiting
}

// stillLinkedTo reads the job's agent again: the same live registration,
// linked to the job's device row, managed by NeoDesk through it.
func (s *Service) stillLinkedTo(ctx context.Context, j *jobRow) bool {
	c, err := loadConnection(ctx, s.o.DB, j.ConnectionID)
	if err != nil {
		return false
	}
	s.expireReports(ctx, c.ID)
	a, err := loadAgent(ctx, s.o.DB, c.ID, j.AgentID)
	if err != nil || a.GoneMS != 0 || a.DeviceID != j.DeviceID || a.RegisteredMS != j.RegisteredMS {
		return false
	}
	d, err := s.visibleDevice(ctx, c, j.DeviceID)
	return err == nil && d.Key == j.DeviceKey && s.managedThrough(ctx, c, a, d)
}

// auditAction writes the end of a job action.
func (s *Service) auditAction(ctx context.Context, j *jobRow, outcome string) {
	if s.o.Audit == nil {
		return
	}
	label := j.ConnectionID
	c, err := loadConnection(ctx, s.o.DB, j.ConnectionID)
	if err == nil {
		label = Label(c)
	}
	ctx = ConnectionRefs(ctx, c, j.DeviceID)
	details := fmt.Sprintf("%s: agent %s of device %s, run %d: %s", label, j.AgentID, j.DeviceID, j.RunID, outcome)
	switch j.Action {
	case ActionRemove:
		s.o.Audit(ctx, "wazuh_agent_remove_finished", details)
	case ActionManage:
		s.o.Audit(ctx, "wazuh_agent_manage_finished", details)
	case ActionUpgrade:
		s.o.Audit(ctx, "wazuh_agent_upgrade_finished", details)
	}
}
