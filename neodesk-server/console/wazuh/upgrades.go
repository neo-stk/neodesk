package wazuh

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// Upgrades through Wazuh's own upgrade module (plan part C4). When the
// version a rollout wants is newer than an agent NeoDesk manages, the run
// asks Wazuh to upgrade it (PUT /agents/upgrade, in batches of at most
// MaxUpgradeBatch, on the API of the connection, which is the master of a
// cluster), and follows the tasks every minute (GET
// /agents/upgrade_result) until they are done, failed or older than
// upgradeLimit. An agent Wazuh refused or failed to upgrade gets the
// ensure job instead, which installs the package of that version over it
// on the device. NeoDesk never asks for a version above the manager's.
// An upgrade a person asks for on one device works the same way.
//
//	wazuh_upgrades  one row per connection and agent: the last upgrade,
//	                its task, state and outcome

// upgradeLimit is how long an upgrade task may run before NeoDesk counts
// it as timed out; upgradeSettle how long an updated agent may still show
// its old version before the next sync is waited for no longer;
// upgradeTries how many upgrades of one version Wazuh gets before the
// ensure job takes over (measured on 4.14.11: an agent that started a
// minute ago answers "Upgrade module is disabled or not ready yet", and
// the task ends with Error at once).
const (
	upgradeLimit  = 30 * time.Minute
	upgradeSettle = time.Hour
	upgradeTries  = 2
)

var upgradeTables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS wazuh_upgrades (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			registered_ms INTEGER NOT NULL DEFAULT 0,
			device_id TEXT NOT NULL DEFAULT '',
			org_id TEXT,
			from_version TEXT NOT NULL DEFAULT '',
			to_version TEXT NOT NULL,
			task_id INTEGER NOT NULL DEFAULT 0,
			state TEXT NOT NULL,
			code TEXT NOT NULL DEFAULT '',
			wave INTEGER NOT NULL DEFAULT 0,
			tries INTEGER NOT NULL DEFAULT 1,
			requested_by TEXT NOT NULL DEFAULT '',
			requested_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL,
			PRIMARY KEY (connection_id, agent_id)
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_upgrades (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			registered_ms BIGINT NOT NULL DEFAULT 0,
			device_id TEXT NOT NULL DEFAULT '',
			org_id TEXT,
			from_version TEXT NOT NULL DEFAULT '',
			to_version TEXT NOT NULL,
			task_id BIGINT NOT NULL DEFAULT 0,
			state TEXT NOT NULL,
			code TEXT NOT NULL DEFAULT '',
			wave BIGINT NOT NULL DEFAULT 0,
			tries INTEGER NOT NULL DEFAULT 1,
			requested_by TEXT NOT NULL DEFAULT '',
			requested_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL,
			PRIMARY KEY (connection_id, agent_id)
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_upgrades_device ON wazuh_upgrades(device_id)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_upgrades_device ON wazuh_upgrades(device_id)`},
}

func init() { rolloutTables = append(rolloutTables, upgradeTables...) }

// upgradeRow is an agent's last upgrade.
type upgradeRow struct {
	ConnectionID, AgentID  string
	RegisteredMS           int64
	DeviceID, OrgID        string
	FromVersion, ToVersion string
	TaskID                 int64
	State, Code            string
	Wave                   int64
	// Tries counts the upgrades to ToVersion asked in a row
	Tries                  int
	RequestedBy            string
	RequestedMS, UpdatedMS int64
}

const upgradeColumns = `connection_id, agent_id, registered_ms, device_id, COALESCE(org_id, ''), from_version, to_version, task_id, state, code,
	wave, tries, requested_by, requested_ms, updated_ms`

func scanUpgrade(row scanner) (*upgradeRow, error) {
	var u upgradeRow
	err := row.Scan(&u.ConnectionID, &u.AgentID, &u.RegisteredMS, &u.DeviceID, &u.OrgID, &u.FromVersion, &u.ToVersion, &u.TaskID, &u.State,
		&u.Code, &u.Wave, &u.Tries, &u.RequestedBy, &u.RequestedMS, &u.UpdatedMS)
	return &u, err
}

// open reports whether Wazuh still works on the upgrade.
func (u *upgradeRow) open() bool { return u.State == UpgradeQueued || u.State == UpgradeRunning }

// failed reports whether the upgrade ended without the new version.
func (u *upgradeRow) failed() bool {
	return u.State == UpgradeFailed || u.State == UpgradeTimedOut
}

func loadUpgrades(ctx context.Context, q store.Querier, where string, args ...any) ([]*upgradeRow, error) {
	rows, err := q.Query(ctx, `SELECT `+upgradeColumns+` FROM wazuh_upgrades WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*upgradeRow
	for rows.Next() {
		u, err := scanUpgrade(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// upgradeTarget is an agent a run or a person upgrades.
type upgradeTarget struct {
	agent  *AgentRow
	device string
	orgID  string
}

// upgradeAgents asks Wazuh to upgrade the agents to version, in batches,
// and records each: a task Wazuh made is queued, an agent it refused is
// failed with Wazuh's number. Each agent is read again first: one that is
// no longer linked to its device, or no longer managed by NeoDesk
// through it, is not asked for (agent_not_managed). It answers how each
// agent it got to ended, by agent id: "" for one Wazuh took, else the
// code. After an error the agents of the batches it didn't get to are
// missing. It writes one audit entry per batch.
func (s *Service) upgradeAgents(ctx context.Context, c *Connection, cl Client, version Version, targets []upgradeTarget, by string, wave int64) (map[string]string, error) {
	ended := map[string]string{}
	s.expireReports(ctx, c.ID)
	kept := targets[:0:0]
	for _, t := range targets {
		if s.stillManaged(ctx, c, t) {
			kept = append(kept, t)
		} else {
			ended[t.agent.AgentID] = "agent_not_managed"
		}
	}
	targets = kept
	sort.Slice(targets, func(i, j int) bool { return targets[i].agent.AgentID < targets[j].agent.AgentID })
	for start := 0; start < len(targets); start += MaxUpgradeBatch {
		batch := targets[start:min(start+MaxUpgradeBatch, len(targets))]
		ids := make([]string, len(batch))
		for i, t := range batch {
			ids[i] = t.agent.AgentID
		}
		tasks, err := cl.UpgradeAgents(ctx, ids, version)
		if err != nil {
			return ended, err
		}
		byAgent := map[string]UpgradeTask{}
		for _, t := range tasks {
			byAgent[t.AgentID] = t
		}
		now := s.o.Now().UnixMilli()
		var took []string
		codes := map[string]string{}
		err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
			for _, t := range batch {
				task, ok := byAgent[t.agent.AgentID]
				state, code := UpgradeQueued, ""
				switch {
				case !ok:
					state, code = UpgradeFailed, "upgrade_not_taken"
				case task.Refused != 0:
					state, code = UpgradeFailed, fmt.Sprintf("wazuh_%d", task.Refused)
				default:
					took = append(took, t.agent.AgentID)
				}
				codes[t.agent.AgentID] = code
				// Asking for the same version again counts the tries
				tries := 1
				var before int
				var to string
				var at int64
				if tx.QueryRow(ctx, `SELECT tries, to_version, registered_ms FROM wazuh_upgrades WHERE connection_id = ? AND agent_id = ?`,
					c.ID, t.agent.AgentID).Scan(&before, &to, &at) == nil && to == version.String() && at == t.agent.RegisteredMS {
					tries = before + 1
				}
				if _, err := tx.Exec(ctx, `DELETE FROM wazuh_upgrades WHERE connection_id = ? AND agent_id = ?`, c.ID, t.agent.AgentID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO wazuh_upgrades (connection_id, agent_id, registered_ms, device_id, org_id, from_version,
					to_version, task_id, state, code, wave, tries, requested_by, requested_ms, updated_ms) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					c.ID, t.agent.AgentID, t.agent.RegisteredMS, t.device, nullable(t.orgID), plainVersion(t.agent.Version), version.String(),
					task.TaskID, state, code, wave, tries, by, now, now); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return ended, err
		}
		maps.Copy(ended, codes)
		if s.o.Audit != nil && by == "" {
			details := fmt.Sprintf("%s: upgrade of %d agents to %s asked of Wazuh (%s)", Label(c), len(batch), version, strings.Join(ids, ", "))
			if len(took) < len(batch) {
				details += fmt.Sprintf("; %d refused", len(batch)-len(took))
			}
			s.o.Audit(ConnectionRefs(ctx, c, ""), "wazuh_agent_upgrade_requested", details)
		}
	}
	return ended, nil
}

func plainVersion(v string) string { return strings.TrimPrefix(strings.TrimPrefix(v, "Wazuh "), "v") }

// Errors of UpgradeAgent.
var (
	ErrNoManagedAgent = errors.New("wazuh: the device has no agent NeoDesk manages on this connection")
	ErrAgentUpToDate  = errors.New("wazuh: the agent is as new as the version wanted")
	ErrUpgradeBusy    = errors.New("wazuh: an upgrade of the agent is still in work")
)

// UpgradeRequest asks for the upgrade of one device's agent.
type UpgradeRequest struct {
	ConnectionID, DeviceID, Account string
}

// UpgradeAgent has Wazuh upgrade the agent NeoDesk manages on one device
// to the rollout's version (the manager's when it names none).
func (s *Service) UpgradeAgent(ctx context.Context, req UpgradeRequest) (*AgentJobView, error) {
	c, err := s.agentConnection(ctx, req.ConnectionID)
	if err != nil {
		return nil, err
	}
	if !c.Enabled {
		return nil, ErrConnectionOff
	}
	if !c.Sync.Agents {
		return nil, ErrAgentsSyncOff
	}
	d, err := s.visibleDevice(ctx, c, req.DeviceID)
	if err != nil {
		return nil, err
	}
	a, err := s.managedAgent(ctx, c, d)
	if err != nil {
		return nil, err
	}
	if a.Status != "active" {
		return nil, ErrAgentNotActive
	}
	open, err := loadUpgrades(ctx, s.o.DB, `connection_id = ? AND agent_id = ?`, c.ID, a.AgentID)
	if err != nil {
		return nil, err
	}
	if len(open) > 0 && open[0].open() && s.o.Now().UnixMilli()-open[0].RequestedMS < upgradeLimit.Milliseconds() {
		return nil, ErrUpgradeBusy
	}
	cl, err := s.clientFor(c)
	if err != nil {
		return nil, err
	}
	info, err := cl.Info(ctx)
	if err != nil {
		return nil, err
	}
	if err := versionRefusal(cl, info.Version); err != nil {
		return nil, err
	}
	want := info.Version
	r, err := loadRollout(ctx, s.o.DB, c)
	if err != nil {
		return nil, err
	}
	if pinned, ok := ParseVersion(r.Version); ok && info.Version.AtLeast(pinned) {
		want = pinned
	}
	if v, ok := ParseVersion(a.Version); ok && v.AtLeast(want) {
		return nil, ErrAgentUpToDate
	}
	ended, err := s.upgradeAgents(ctx, c, cl, want, []upgradeTarget{{agent: a, device: d.ID, orgID: d.OrgID}}, req.Account, 0)
	if err != nil {
		return nil, err
	}
	if code := ended[a.AgentID]; code != "" {
		s.auditUpgrade(ctx, c, &upgradeRow{AgentID: a.AgentID, DeviceID: d.ID, ToVersion: want.String(), State: UpgradeFailed, Code: code})
	}
	return s.jobView(ctx, c, d.ID)
}

// managedAgent is the live agent linked to the device that NeoDesk
// manages (managedThrough). A device's report counts only while it is
// fresh (W74).
func (s *Service) managedAgent(ctx context.Context, c *Connection, d device) (*AgentRow, error) {
	s.expireReports(ctx, c.ID)
	linked, err := loadAgents(ctx, s.o.DB, `connection_id = ? AND device_id = ? AND gone_ms = 0`, c.ID, d.ID)
	if err != nil {
		return nil, err
	}
	if len(linked) != 1 || !linkFits(c, map[string]device{d.ID: d}, linked[0]) {
		return nil, ErrNoManagedAgent
	}
	if a := linked[0]; s.managedThrough(ctx, c, a, d) {
		return a, nil
	}
	return nil, ErrNoManagedAgent
}

// managedThrough reports whether NeoDesk manages the agent through the
// device: it registered the agent for the device, the device reports it
// with the key NeoDesk issued, NeoDesk installed it there, or a person
// had NeoDesk manage it there (an adoption of that device row and that
// registration).
func (s *Service) managedThrough(ctx context.Context, c *Connection, a *AgentRow, d device) bool {
	if a.RegisteredDeviceID == d.ID || a.ReportedDeviceID == d.ID {
		return true
	}
	if j, err := loadJob(ctx, s.o.DB, c.ID, d.ID); err == nil && j != nil && j.State == AgentInstalled && j.AgentID == a.AgentID {
		return true
	}
	ok, err := s.adopted(ctx, s.o.DB, c, a, d)
	return err == nil && ok
}

// stillManaged reads an upgrade's agent again: still the same live
// registration, linked to the device, managed through it.
func (s *Service) stillManaged(ctx context.Context, c *Connection, t upgradeTarget) bool {
	a, err := loadAgent(ctx, s.o.DB, c.ID, t.agent.AgentID)
	if err != nil || a.GoneMS != 0 || a.DeviceID != t.device || a.RegisteredMS != t.agent.RegisteredMS {
		return false
	}
	d, err := s.visibleDevice(ctx, c, t.device)
	return err == nil && s.managedThrough(ctx, c, a, d)
}

// FollowUpgrades reads the tasks of every connection's open upgrades;
// RunRollouts calls it every minute under the lease.
func (s *Service) FollowUpgrades(ctx context.Context) {
	rows, err := s.o.DB.Query(ctx, `SELECT DISTINCT connection_id FROM wazuh_upgrades WHERE state IN (?, ?) ORDER BY connection_id`,
		UpgradeQueued, UpgradeRunning)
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
		if c, err := s.usableConnection(ctx, id); err == nil && c.Enabled {
			if err := s.followUpgrades(ctx, c); err != nil && ctx.Err() == nil {
				logging.Logf("Wazuh", "%s: the agent upgrades could not be followed: %v", Label(c), err)
			}
		}
	}
}

// followUpgrades reads the open upgrades of a connection from Wazuh and
// writes how they ended; an updated agent's connection is synced soon.
// An upgrade older than upgradeLimit ends also when Wazuh can't be read.
func (s *Service) followUpgrades(ctx context.Context, c *Connection) error {
	open, err := loadUpgrades(ctx, s.o.DB, `connection_id = ? AND state IN (?, ?) ORDER BY agent_id`, c.ID, UpgradeQueued, UpgradeRunning)
	if err != nil || len(open) == 0 {
		return err
	}
	cl, failed := s.clientFor(c)
	now := s.o.Now().UnixMilli()
	updated := false
	for start := 0; start < len(open); start += MaxUpgradeBatch {
		batch := open[start:min(start+MaxUpgradeBatch, len(open))]
		ids := make([]string, len(batch))
		for i, u := range batch {
			ids[i] = u.AgentID
		}
		var results []UpgradeResult
		if failed == nil {
			results, failed = cl.UpgradeResults(ctx, ids)
		}
		byAgent := map[string]UpgradeResult{}
		for _, r := range results {
			byAgent[r.AgentID] = r
		}
		for _, u := range batch {
			r, ok := byAgent[u.AgentID]
			state, code := u.State, u.Code
			switch {
			case ok && r.TaskID != 0 && u.TaskID != 0 && r.TaskID != u.TaskID:
				// Someone else started another upgrade of the agent
				state, code = UpgradeFailed, "upgrade_replaced"
			case ok && r.Missing == 0:
				state = r.State
				switch state {
				case UpgradeFailed:
					code = "upgrade_failed"
				case UpgradeTimedOut:
					code = "upgrade_timeout"
				case UpgradeUnknown:
					// The agent can't report it: the sync's version tells
					state = UpgradeUpdated
				}
			}
			if (state == UpgradeQueued || state == UpgradeRunning) && now-u.RequestedMS >= upgradeLimit.Milliseconds() {
				state, code = UpgradeTimedOut, "upgrade_timeout"
			}
			if state == u.State && code == u.Code {
				continue
			}
			res, err := s.o.DB.Exec(ctx, `UPDATE wazuh_upgrades SET state = ?, code = ?, updated_ms = ? WHERE connection_id = ? AND agent_id = ?
				AND requested_ms = ? AND state = ?`, state, code, now, c.ID, u.AgentID, u.RequestedMS, u.State)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				continue
			}
			u.State, u.Code = state, code
			if !u.open() {
				s.auditUpgrade(ctx, c, u)
			}
			updated = updated || state == UpgradeUpdated
		}
	}
	if updated {
		s.syncSoon(c.ID)
	}
	return failed
}

// auditUpgrade writes the end of an agent's upgrade.
func (s *Service) auditUpgrade(ctx context.Context, c *Connection, u *upgradeRow) {
	if s.o.Audit == nil {
		return
	}
	outcome := u.State
	if u.Code != "" {
		outcome += " (" + u.Code + ")"
	}
	s.o.Audit(ConnectionRefs(ctx, c, u.DeviceID), "wazuh_agent_upgrade_finished",
		fmt.Sprintf("%s: agent %s of device %s, upgrade to %s: %s", Label(c), u.AgentID, u.DeviceID, u.ToVersion, outcome))
}

// UpgradeView is an agent's last upgrade as the device route shows it.
type UpgradeView struct {
	AgentID     string          `json:"agent_id"`
	FromVersion string          `json:"from_version"`
	ToVersion   string          `json:"to_version"`
	State       string          `json:"state"`
	Code        string          `json:"code"`
	RequestedBy string          `json:"requested_by"`
	RequestedAt httpx.MilliTime `json:"requested_at"`
	UpdatedAt   httpx.MilliTime `json:"updated_at"`
}

// deviceUpgrade reads the last upgrade of the device's agent on a
// connection; nil for none.
func deviceUpgrade(ctx context.Context, q store.Querier, connID, deviceID, agentID string) (*UpgradeView, error) {
	if agentID == "" {
		return nil, nil
	}
	u, err := scanUpgrade(q.QueryRow(ctx, `SELECT `+upgradeColumns+` FROM wazuh_upgrades WHERE connection_id = ? AND agent_id = ? AND device_id = ?`,
		connID, agentID, deviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &UpgradeView{AgentID: u.AgentID, FromVersion: u.FromVersion, ToVersion: u.ToVersion, State: u.State, Code: u.Code,
		RequestedBy: u.RequestedBy, RequestedAt: httpx.MilliTime(u.RequestedMS), UpdatedAt: httpx.MilliTime(u.UpdatedMS)}, nil
}
