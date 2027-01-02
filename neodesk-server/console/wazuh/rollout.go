package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/internal/sets"
)

// The rollout of a connection (plan part C2): which devices NeoDesk keeps
// a Wazuh agent on, in which version, in which Wazuh groups, and whether
// deleting a device removes its agent. It is off until an admin switches
// it on.
//
// The reconciler (RunRollouts) compares every device in scope with its
// link, its last install and its last report every RolloutEvery, under
// the lease wazuh-rollout and a claim on the rollout's row, and queues
// the agent job for the devices that differ: at most RolloutParallel of
// the connection's jobs wait or run at a time, and only for devices that
// are online, so a slot isn't held a day by a device that sleeps. A
// device whose install failed is tried again after a backoff
// (rolloutBackoff), not every run.
//
// The jobs a rollout queued carry its run's number (wave). The stop
// counts each device once, by the first of its jobs that ended since the
// rollout was switched on or resumed, or since a change of its devices,
// version or groups (W86); a failure while queueing the job counts as
// that result. The retries of a device that was failing already never
// count, so a few devices that fail for good don't stop a rollout. When more than a tenth of the last rolloutWindow
// devices counted failed, once rolloutMinFinished have a result (or every
// device in scope, when there are fewer), the rollout stops: it says how
// many and the commonest reason, writes an audit entry, raises a NeoDesk
// alert and queues nothing until an admin resumes it. Jobs a lifecycle
// change ended (the device deleted, moved or re-keyed, the connection
// changed) or that found an agent NeoDesk doesn't manage are not
// failures of the install.
//
// A rollout runs as the account that last changed it. Each run asks the
// fleet for that account's device scope before anything is registered in
// Wazuh: an account that is gone, disabled or may no longer manage
// devices stops the rollout with that reason, and a device outside its
// scope is not in scope.
//
// Only devices whose system the package table covers and whose NeoDesk
// client announces the job are in scope; the others are listed with the
// reason and never queued. A rollout belongs to its connection: an
// organization's connection never touches a device outside the
// organization (W60).
//
//	wazuh_rollouts         one row per connection: the settings, the
//	                       state, the stop and the claim of a run
//	wazuh_rollout_devices  one row per device the rollout selects: its
//	                       state as the last run saw it, the backoff

// The states of a rollout.
const (
	RolloutOff     = "off"
	RolloutRunning = "running"
	RolloutStopped = "stopped"
)

// The devices a rollout selects.
const (
	RolloutScopeAll          = "all"
	RolloutScopeOrganization = "organization"
	RolloutScopeGroup        = "group"
)

// AgentNotInScope is a device the rollout selects but can't install on;
// the reason says why.
const AgentNotInScope = "not_in_scope"

// Why a selected device is not in scope.
const (
	// ReasonNoPackage: the package table has no agent for its system
	ReasonNoPackage = "no_package"
	// ReasonClientCantInstall: its NeoDesk client can't install the agent
	// (yet)
	ReasonClientCantInstall = "client_cant_install"
	// ReasonFleetRestricted: it takes no fleet task (a generic
	// incoming-only build, a restricted support agent)
	ReasonFleetRestricted = "fleet_restricted"
	// ReasonAccountScope: it is outside the device scope of the account
	// the rollout runs as
	ReasonAccountScope = "account_scope"
)

const (
	// RolloutEvery is how often a rollout runs.
	RolloutEvery = 15 * time.Minute
	// RolloutParallel is how many of a connection's agent jobs wait or
	// run at a time.
	RolloutParallel = 50
	// rolloutWindow is how many finished jobs the stop looks at, and
	// rolloutMinFinished how many must have finished before it judges.
	rolloutWindow      = 50
	rolloutMinFinished = 10
	// rolloutClaim is how long a run holds its rollout.
	rolloutClaim = 10 * time.Minute
	// maxRolloutGroups is how many Wazuh groups a rollout names.
	maxRolloutGroups = 10
)

// rolloutBackoff is how long a device waits after its nth failed install
// (the last for every further one).
var rolloutBackoff = []time.Duration{time.Hour, 4 * time.Hour, 12 * time.Hour, 24 * time.Hour}

func backoffAfter(attempts int) time.Duration {
	return rolloutBackoff[min(attempts, len(rolloutBackoff))-1]
}

var rolloutTablesDDL = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS wazuh_rollouts (
			connection_id TEXT PRIMARY KEY,
			org_id TEXT,
			state TEXT NOT NULL DEFAULT 'off',
			scope TEXT NOT NULL DEFAULT 'all',
			scope_org_id TEXT NOT NULL DEFAULT '',
			scope_group_id INTEGER NOT NULL DEFAULT 0,
			version TEXT NOT NULL DEFAULT '',
			org_groups INTEGER NOT NULL DEFAULT 0,
			groups_json TEXT NOT NULL DEFAULT '[]',
			remove_on_delete INTEGER NOT NULL DEFAULT 0,
			manager_address TEXT NOT NULL DEFAULT '',
			manager_port INTEGER NOT NULL DEFAULT 0,
			run_as TEXT NOT NULL DEFAULT '',
			started_ms INTEGER NOT NULL DEFAULT 0,
			wave INTEGER NOT NULL DEFAULT 0,
			last_run_ms INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			stop_ms INTEGER NOT NULL DEFAULT 0,
			stop_failed INTEGER NOT NULL DEFAULT 0,
			stop_finished INTEGER NOT NULL DEFAULT 0,
			stop_code TEXT NOT NULL DEFAULT '',
			stop_code_count INTEGER NOT NULL DEFAULT 0,
			claim_token TEXT NOT NULL DEFAULT '',
			claim_until_ms INTEGER NOT NULL DEFAULT 0,
			updated_by TEXT NOT NULL DEFAULT '',
			updated_ms INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_rollouts (
			connection_id TEXT PRIMARY KEY,
			org_id TEXT,
			state TEXT NOT NULL DEFAULT 'off',
			scope TEXT NOT NULL DEFAULT 'all',
			scope_org_id TEXT NOT NULL DEFAULT '',
			scope_group_id BIGINT NOT NULL DEFAULT 0,
			version TEXT NOT NULL DEFAULT '',
			org_groups INTEGER NOT NULL DEFAULT 0,
			groups_json TEXT NOT NULL DEFAULT '[]',
			remove_on_delete INTEGER NOT NULL DEFAULT 0,
			manager_address TEXT NOT NULL DEFAULT '',
			manager_port INTEGER NOT NULL DEFAULT 0,
			run_as TEXT NOT NULL DEFAULT '',
			started_ms BIGINT NOT NULL DEFAULT 0,
			wave BIGINT NOT NULL DEFAULT 0,
			last_run_ms BIGINT NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			stop_ms BIGINT NOT NULL DEFAULT 0,
			stop_failed INTEGER NOT NULL DEFAULT 0,
			stop_finished INTEGER NOT NULL DEFAULT 0,
			stop_code TEXT NOT NULL DEFAULT '',
			stop_code_count INTEGER NOT NULL DEFAULT 0,
			claim_token TEXT NOT NULL DEFAULT '',
			claim_until_ms BIGINT NOT NULL DEFAULT 0,
			updated_by TEXT NOT NULL DEFAULT '',
			updated_ms BIGINT NOT NULL DEFAULT 0
		)`},
	{`CREATE TABLE IF NOT EXISTS wazuh_rollout_devices (
			connection_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			org_id TEXT,
			state TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			agent_id TEXT NOT NULL DEFAULT '',
			version TEXT NOT NULL DEFAULT '',
			wait TEXT NOT NULL DEFAULT '',
			attempts INTEGER NOT NULL DEFAULT 0,
			next_try_ms INTEGER NOT NULL DEFAULT 0,
			seen_ms INTEGER NOT NULL DEFAULT 0,
			last_code TEXT NOT NULL DEFAULT '',
			first_ms INTEGER NOT NULL DEFAULT 0,
			first_failed INTEGER NOT NULL DEFAULT 0,
			first_code TEXT NOT NULL DEFAULT '',
			updated_ms INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, device_id)
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_rollout_devices (
			connection_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			org_id TEXT,
			state TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			agent_id TEXT NOT NULL DEFAULT '',
			version TEXT NOT NULL DEFAULT '',
			wait TEXT NOT NULL DEFAULT '',
			attempts INTEGER NOT NULL DEFAULT 0,
			next_try_ms BIGINT NOT NULL DEFAULT 0,
			seen_ms BIGINT NOT NULL DEFAULT 0,
			last_code TEXT NOT NULL DEFAULT '',
			first_ms BIGINT NOT NULL DEFAULT 0,
			first_failed INTEGER NOT NULL DEFAULT 0,
			first_code TEXT NOT NULL DEFAULT '',
			updated_ms BIGINT NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, device_id)
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_rollout_devices_device ON wazuh_rollout_devices(device_id)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_rollout_devices_device ON wazuh_rollout_devices(device_id)`},
}

func init() { rolloutTables = append(rolloutTables, rolloutTablesDDL...) }

// Rollout is a connection's rollout as the routes show it.
type Rollout struct {
	ConnectionID string `json:"connection_id"`
	// State is off, running or stopped
	State string `json:"state"`
	// Scope is all (every device the connection serves), organization
	// (ScopeOrgID) or group (the device group ScopeGroupID)
	Scope        string `json:"scope"`
	ScopeOrgID   string `json:"scope_org_id"`
	ScopeGroupID int64  `json:"scope_group_id"`
	// Version is the agent version, "" for the manager's own
	Version string `json:"version"`
	// OrgGroups puts each device's agent into neodesk-<organization id>,
	// made in Wazuh when missing; Groups are further groups, which must
	// exist
	OrgGroups bool     `json:"org_groups"`
	Groups    []string `json:"groups"`
	// RemoveOnDelete removes a device's agent from Wazuh when the device
	// is deleted in NeoDesk
	RemoveOnDelete bool `json:"remove_on_delete"`
	// ManagerAddress and ManagerPort are where agents connect; the API's
	// host and 1514 when empty
	ManagerAddress string `json:"manager_address"`
	ManagerPort    int    `json:"manager_port"`
	// RunAs is the account the jobs run for: who last changed it
	RunAs     string          `json:"run_as"`
	StartedAt httpx.MilliTime `json:"started_at"`
	LastRunAt httpx.MilliTime `json:"last_run_at"`
	// LastError is why the last run queued nothing for every device (a
	// code), "" when it ran
	LastError string       `json:"last_error"`
	Stop      *RolloutStop `json:"stop"`
	// Counts are the devices by state as the last run saw them
	Counts    map[string]int  `json:"counts"`
	UpdatedBy string          `json:"updated_by"`
	UpdatedAt httpx.MilliTime `json:"updated_at"`

	orgID string
	wave  int64
	// read is the state and stop the row held when it was read, nil for
	// a rollout without a row
	read *rolloutRead
}

type rolloutRead struct {
	state  string
	stopMS int64
}

// RolloutStop is why a rollout stopped: Failed of Finished devices'
// first installs failed, Code the commonest reason (CodeCount of them);
// or, with no counts, the account the rollout runs as reaches no device
// (Code account_gone, account_disabled or account_no_fleet).
type RolloutStop struct {
	At        httpx.MilliTime `json:"at"`
	Failed    int             `json:"failed_count"`
	Finished  int             `json:"finished_count"`
	Code      string          `json:"code"`
	CodeCount int             `json:"code_count"`
}

// RolloutInput changes a rollout; a nil member stays as it is.
type RolloutInput struct {
	Enabled        *bool     `json:"enabled"`
	Scope          *string   `json:"scope"`
	ScopeOrgID     *string   `json:"scope_org_id"`
	ScopeGroupID   *int64    `json:"scope_group_id"`
	Version        *string   `json:"version"`
	OrgGroups      *bool     `json:"org_groups"`
	Groups         *[]string `json:"groups"`
	RemoveOnDelete *bool     `json:"remove_on_delete"`
	ManagerAddress *string   `json:"manager_address"`
	ManagerPort    *int      `json:"manager_port"`
}

// Errors of the rollout.
var (
	ErrRolloutNotStopped = errors.New("wazuh: the rollout is not stopped")
	ErrRolloutBusy       = errors.New("wazuh: a run of the rollout is working")
	ErrGroupMissing      = errors.New("wazuh: Wazuh has no agent group of this name")
	// errRolloutChanged is a rollout whose state or stop changed between
	// reading and writing it (a run stopped it): the change reads again
	errRolloutChanged = errors.New("wazuh: the rollout changed meanwhile")
)

type groupMissingError struct{ group string }

func (e *groupMissingError) Error() string { return ErrGroupMissing.Error() + ": " + e.group }
func (e *groupMissingError) Unwrap() error { return ErrGroupMissing }

// MissingGroup is the group an ErrGroupMissing names.
func MissingGroup(err error) string {
	var e *groupMissingError
	if errors.As(err, &e) {
		return e.group
	}
	return ""
}

const rolloutColumns = `connection_id, COALESCE(org_id, ''), state, scope, scope_org_id, scope_group_id, version, org_groups, groups_json,
	remove_on_delete, manager_address, manager_port, run_as, started_ms, wave, last_run_ms, last_error, stop_ms, stop_failed, stop_finished,
	stop_code, stop_code_count, updated_by, updated_ms`

func scanRollout(row scanner) (*Rollout, error) {
	var r Rollout
	var orgGroups, removeOnDelete int
	var groups string
	var started, lastRun, stopMS, updated int64
	var stop RolloutStop
	err := row.Scan(&r.ConnectionID, &r.orgID, &r.State, &r.Scope, &r.ScopeOrgID, &r.ScopeGroupID, &r.Version, &orgGroups, &groups,
		&removeOnDelete, &r.ManagerAddress, &r.ManagerPort, &r.RunAs, &started, &r.wave, &lastRun, &r.LastError, &stopMS, &stop.Failed,
		&stop.Finished, &stop.Code, &stop.CodeCount, &r.UpdatedBy, &updated)
	if err != nil {
		return nil, err
	}
	r.OrgGroups, r.RemoveOnDelete = orgGroups != 0, removeOnDelete != 0
	r.Groups = []string{}
	_ = json.Unmarshal([]byte(groups), &r.Groups)
	r.StartedAt, r.LastRunAt, r.UpdatedAt = httpx.MilliTime(started), httpx.MilliTime(lastRun), httpx.MilliTime(updated)
	r.read = &rolloutRead{state: r.State, stopMS: stopMS}
	if stopMS != 0 {
		stop.At = httpx.MilliTime(stopMS)
		r.Stop = &stop
	}
	return &r, nil
}

// defaultRollout is a connection's rollout before anyone changed it: off,
// every device the connection serves, the manager's version.
func defaultRollout(c *Connection) *Rollout {
	return &Rollout{ConnectionID: c.ID, State: RolloutOff, Scope: RolloutScopeAll, Groups: []string{}, orgID: c.OrgID}
}

func loadRollout(ctx context.Context, q store.Querier, c *Connection) (*Rollout, error) {
	r, err := scanRollout(q.QueryRow(ctx, `SELECT `+rolloutColumns+` FROM wazuh_rollouts WHERE connection_id = ?`, c.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return defaultRollout(c), nil
	}
	return r, err
}

// Rollout is a connection's rollout with its devices counted by state.
func (s *Service) Rollout(ctx context.Context, connID string) (*Rollout, error) {
	c, err := s.usableConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	r, err := loadRollout(ctx, s.o.DB, c)
	if err != nil {
		return nil, err
	}
	r.Counts, err = rolloutCounts(ctx, s.o.DB, c.ID, nil)
	return r, err
}

func rolloutCounts(ctx context.Context, db *store.DB, connID string, devices []string) (map[string]int, error) {
	where, args := `connection_id = ?`, []any{connID}
	if devices != nil {
		keep, arg := ofDevices(db, "device_id", devices)
		where, args = where+` AND `+keep, append(args, arg)
	}
	rows, err := db.Query(ctx, `SELECT state, COUNT(*) FROM wazuh_rollout_devices WHERE `+where+` GROUP BY state`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// UpdateRollout changes a connection's rollout. Any change makes by the
// account its jobs run for; switching it on starts it afresh; switching
// it off queues nothing more (jobs in work finish).
func (s *Service) UpdateRollout(ctx context.Context, connID string, in RolloutInput, by string) (*Rollout, error) {
	c, err := s.usableConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	// Groups the rollout doesn't name yet must exist in Wazuh: an agent
	// can't be put into a group Wazuh doesn't have
	if in.Groups != nil {
		known, err := loadRollout(ctx, s.o.DB, c)
		if err != nil {
			return nil, err
		}
		if err := s.checkGroups(ctx, c, known.Groups, *in.Groups); err != nil {
			return nil, err
		}
	}
	var out *Rollout
	err = s.saveRetrying(ctx, func(tx *store.Tx) error {
		r, err := loadRollout(ctx, tx, c)
		if err != nil {
			return err
		}
		before, work := rolloutSettings(r), rolloutWork(r)
		if err := s.applyRolloutInput(ctx, tx, c, r, in); err != nil {
			return err
		}
		now := s.o.Now().UnixMilli()
		state := r.State
		if in.Enabled != nil {
			switch {
			case *in.Enabled && r.State == RolloutOff:
				if !c.Sync.Agents {
					return ErrAgentsSyncOff
				}
				r.State, r.StartedAt, r.Stop = RolloutRunning, httpx.MilliTime(now), nil
				r.LastRunAt = 0
			case !*in.Enabled:
				r.State, r.Stop = RolloutOff, nil
			}
		}
		// Whoever changes the rollout is the account it runs as from now
		if r.State != state || rolloutSettings(r) != before {
			r.RunAs = by
		}
		// A change that gives devices new work starts a new judgement
		// for the stop, like a resume (W86)
		if state == RolloutRunning && r.State == RolloutRunning && rolloutWork(r) != work {
			r.StartedAt = httpx.MilliTime(now)
		}
		r.UpdatedBy, r.UpdatedAt = by, httpx.MilliTime(now)
		if err := saveRollout(ctx, tx, c, r); err != nil {
			return err
		}
		out = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	out.Counts, err = rolloutCounts(ctx, s.o.DB, c.ID, nil)
	return out, err
}

// saveRetrying runs a change of a rollout in a transaction, again when a
// run changed the rollout's state or stop in between (errRolloutChanged).
func (s *Service) saveRetrying(ctx context.Context, f func(tx *store.Tx) error) error {
	var err error
	for range 3 {
		if err = s.o.DB.InTx(ctx, f); !errors.Is(err, errRolloutChanged) {
			return err
		}
	}
	return err
}

// rolloutSettings is what a person sets of a rollout, to tell a change.
func rolloutSettings(r *Rollout) string {
	return fmt.Sprintf("%s|%s|%d|%s|%t|%q|%t|%s|%d", r.Scope, r.ScopeOrgID, r.ScopeGroupID, r.Version, r.OrgGroups, r.Groups,
		r.RemoveOnDelete, r.ManagerAddress, r.ManagerPort)
}

// rolloutWork is what decides the devices' work: which devices, the
// version, the groups.
func rolloutWork(r *Rollout) string {
	return fmt.Sprintf("%s|%s|%d|%s|%t|%q", r.Scope, r.ScopeOrgID, r.ScopeGroupID, r.Version, r.OrgGroups, r.Groups)
}

// checkGroups asks Wazuh for each group of groups that known doesn't
// hold.
func (s *Service) checkGroups(ctx context.Context, c *Connection, known, groups []string) error {
	var cl Client
	for _, g := range groups {
		g = strings.TrimSpace(g)
		if g == "" || slices.Contains(known, g) || !wazuhName.MatchString(g) {
			continue
		}
		if cl == nil {
			var err error
			if cl, err = s.clientFor(c); err != nil {
				return err
			}
		}
		ok, err := cl.AgentGroupExists(ctx, g)
		if err != nil {
			return err
		}
		if !ok {
			return &groupMissingError{group: g}
		}
	}
	return nil
}

// checkRolloutScope checks that what the rollout's scope names is there and
// empties what the scope doesn't use.
func checkRolloutScope(ctx context.Context, q store.Querier, c *Connection, r *Rollout) error {
	switch r.Scope {
	case RolloutScopeAll:
		r.ScopeOrgID, r.ScopeGroupID = "", 0
	case RolloutScopeOrganization:
		r.ScopeGroupID = 0
		if c.Scope == ScopeOrganization {
			// An organization's connection serves its organization only
			if r.ScopeOrgID != c.OrgID {
				return invalid("scope_org_id", "An organization's connection rolls out to its own organization only.")
			}
		}
		var n int
		if err := q.QueryRow(ctx, `SELECT COUNT(*) FROM organizations WHERE id = ?`, r.ScopeOrgID).Scan(&n); err != nil {
			return fmt.Errorf("read the rollout's organization: %w", err)
		}
		if n == 0 {
			return invalid("scope_org_id", "The organization doesn't exist.")
		}
	case RolloutScopeGroup:
		r.ScopeOrgID = ""
		var n int
		if err := q.QueryRow(ctx, `SELECT COUNT(*) FROM device_groups WHERE id = ?`, r.ScopeGroupID).Scan(&n); err != nil {
			return fmt.Errorf("read the rollout's device group: %w", err)
		}
		if n == 0 {
			return invalid("scope_group_id", "The device group doesn't exist.")
		}
	default:
		return invalid("scope", "The scope is all, organization or group.")
	}
	return nil
}

func (s *Service) applyRolloutInput(ctx context.Context, q store.Querier, c *Connection, r *Rollout, in RolloutInput) error {
	if in.Scope != nil {
		r.Scope = *in.Scope
	}
	if in.ScopeOrgID != nil {
		r.ScopeOrgID = strings.TrimSpace(*in.ScopeOrgID)
	}
	if in.ScopeGroupID != nil {
		r.ScopeGroupID = *in.ScopeGroupID
	}
	// A rollout whose organization or device group was deleted can still be
	// switched off
	named := in.Scope != nil || in.ScopeOrgID != nil || in.ScopeGroupID != nil
	off := in.Enabled != nil && !*in.Enabled
	if named || !off {
		if err := checkRolloutScope(ctx, q, c, r); err != nil {
			return err
		}
	}
	if in.Version != nil {
		v := strings.TrimSpace(*in.Version)
		if v != "" {
			parsed, ok := ParseVersion(v)
			if !ok {
				return invalid("version", "The version is X.Y.Z, or empty for the manager's own.")
			}
			if manager, ok := ParseVersion(c.Version); ok && !manager.AtLeast(parsed) {
				return invalid("version", "The agent version can't be newer than the manager's ("+manager.String()+").")
			}
			v = parsed.String()
		}
		r.Version = v
	}
	if in.OrgGroups != nil {
		r.OrgGroups = *in.OrgGroups
	}
	if in.Groups != nil {
		groups := []string{}
		for _, g := range *in.Groups {
			g = strings.TrimSpace(g)
			if g == "" || slices.Contains(groups, g) {
				continue
			}
			if !wazuhName.MatchString(g) {
				return invalid("groups", "A Wazuh group name holds letters, digits, dots, dashes and underscores only.")
			}
			groups = append(groups, g)
		}
		if len(groups) > maxRolloutGroups {
			return invalid("groups", fmt.Sprintf("A rollout names at most %d Wazuh groups.", maxRolloutGroups))
		}
		r.Groups = groups
	}
	if in.RemoveOnDelete != nil {
		r.RemoveOnDelete = *in.RemoveOnDelete
	}
	if in.ManagerAddress != nil {
		r.ManagerAddress = strings.TrimSpace(*in.ManagerAddress)
		if r.ManagerAddress != "" && !validManagerAddress(r.ManagerAddress) {
			return invalid("manager_address", "The manager address is a host name or an IP address.")
		}
	}
	if in.ManagerPort != nil {
		if *in.ManagerPort < 0 || *in.ManagerPort > 65535 {
			return invalid("manager_port", "The port is between 1 and 65535, or 0 for 1514.")
		}
		r.ManagerPort = *in.ManagerPort
	}
	return nil
}

// saveRollout writes r. A rollout read from its row is written only
// while the row's state and stop are as read, and a new one only while
// there is no row: a run that stopped the rollout in between isn't undone
// (errRolloutChanged; the change reads again).
func saveRollout(ctx context.Context, q store.Querier, c *Connection, r *Rollout) error {
	groups, _ := json.Marshal(r.Groups)
	var stopMS int64
	stop := RolloutStop{}
	if r.Stop != nil {
		stop, stopMS = *r.Stop, int64(r.Stop.At)
	}
	values := []any{store.NullIfEmpty(c.OrgID), r.State, r.Scope, r.ScopeOrgID, r.ScopeGroupID, r.Version, store.BoolInt(r.OrgGroups), string(groups),
		store.BoolInt(r.RemoveOnDelete), r.ManagerAddress, r.ManagerPort, r.RunAs, int64(r.StartedAt), int64(r.LastRunAt), stopMS, stop.Failed,
		stop.Finished, stop.Code, stop.CodeCount, r.UpdatedBy, int64(r.UpdatedAt), c.ID}
	var res sql.Result
	var err error
	if r.read == nil {
		res, err = q.Exec(ctx, `INSERT INTO wazuh_rollouts (org_id, state, scope, scope_org_id, scope_group_id, version, org_groups, groups_json,
			remove_on_delete, manager_address, manager_port, run_as, started_ms, last_run_ms, stop_ms, stop_failed, stop_finished, stop_code,
			stop_code_count, updated_by, updated_ms, connection_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (connection_id) DO NOTHING`, values...)
	} else {
		res, err = q.Exec(ctx, `UPDATE wazuh_rollouts SET org_id = ?, state = ?, scope = ?, scope_org_id = ?, scope_group_id = ?, version = ?,
			org_groups = ?, groups_json = ?, remove_on_delete = ?, manager_address = ?, manager_port = ?, run_as = ?, started_ms = ?,
			last_run_ms = ?, stop_ms = ?, stop_failed = ?, stop_finished = ?, stop_code = ?, stop_code_count = ?, updated_by = ?, updated_ms = ?
			WHERE connection_id = ? AND state = ? AND stop_ms = ?`, append(values, r.read.state, r.read.stopMS)...)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errRolloutChanged
	}
	r.read = &rolloutRead{state: r.State, stopMS: stopMS}
	return nil
}

// ResumeRollout starts a stopped rollout again, as by: the stop is
// cleared, the stop judges the devices' first results from now, and the
// devices that waited after a failure are tried at the next run. Their
// count of failures stays: their retries never count for the stop, and
// the next failure waits longer.
func (s *Service) ResumeRollout(ctx context.Context, connID, by string) (*Rollout, error) {
	c, err := s.usableConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	var out *Rollout
	err = s.saveRetrying(ctx, func(tx *store.Tx) error {
		r, err := loadRollout(ctx, tx, c)
		if err != nil {
			return err
		}
		if r.State != RolloutStopped {
			return ErrRolloutNotStopped
		}
		now := s.o.Now().UnixMilli()
		r.State, r.Stop, r.StartedAt, r.LastRunAt, r.UpdatedBy, r.UpdatedAt = RolloutRunning, nil, httpx.MilliTime(now), 0, by, httpx.MilliTime(now)
		r.RunAs = by
		if err := saveRollout(ctx, tx, c, r); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE wazuh_rollout_devices SET next_try_ms = 0, wait = '' WHERE connection_id = ?`, c.ID); err != nil {
			return err
		}
		out = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	out.Counts, err = rolloutCounts(ctx, s.o.DB, c.ID, nil)
	return out, err
}

// RolloutDevice is a device of a rollout as its last run saw it.
type RolloutDevice struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	OrgID      string `json:"org_id"`
	State      string `json:"state"`
	Reason     string `json:"reason"`
	// Wait is why the device waits for its job: offline, backoff (until
	// NextTryAt) or slots; "" when it doesn't
	Wait      string          `json:"wait"`
	AgentID   string          `json:"agent_id"`
	Version   string          `json:"version"`
	Attempts  int             `json:"attempts"`
	NextTryAt httpx.MilliTime `json:"next_try_at"`
	UpdatedAt httpx.MilliTime `json:"updated_at"`
}

// RolloutDeviceList is a page of a rollout's devices.
type RolloutDeviceList struct {
	Devices []RolloutDevice `json:"devices"`
	Total   int             `json:"total"`
	Counts  map[string]int  `json:"counts"`
}

// MaxRolloutDevices is the largest page of a rollout's devices.
const MaxRolloutDevices = 500

// RolloutStates are the states a rollout's device can have.
var RolloutStates = []string{AgentMissing, AgentInstalling, AgentInstalled, AgentConnected, AgentDisconnected, AgentOutdated, AgentFailed,
	AgentUnmanaged, AgentNotInScope, AgentRemoving}

// RolloutDevices lists a rollout's devices, of one state ("" all), by
// device id. devices, when not nil, are the only ones it lists and counts.
func (s *Service) RolloutDevices(ctx context.Context, connID, state string, offset, limit int, devices []string) (*RolloutDeviceList, error) {
	c, err := s.usableConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	where, args := `connection_id = ?`, []any{c.ID}
	if state != "" {
		where += ` AND state = ?`
		args = append(args, state)
	}
	if devices != nil {
		keep, arg := ofDevices(s.o.DB, "device_id", devices)
		where, args = where+` AND `+keep, append(args, arg)
	}
	out := &RolloutDeviceList{Devices: []RolloutDevice{}}
	if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_rollout_devices WHERE `+where, args...).Scan(&out.Total); err != nil {
		return nil, err
	}
	rows, err := s.o.DB.Query(ctx, `SELECT device_id, COALESCE(org_id, ''), state, reason, wait, agent_id, version, attempts, next_try_ms,
		updated_ms FROM wazuh_rollout_devices WHERE `+where+` ORDER BY device_id LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for rows.Next() {
		var d RolloutDevice
		var next, updated int64
		if err := rows.Scan(&d.DeviceID, &d.OrgID, &d.State, &d.Reason, &d.Wait, &d.AgentID, &d.Version, &d.Attempts, &next, &updated); err != nil {
			rows.Close()
			return nil, err
		}
		d.NextTryAt, d.UpdatedAt = httpx.MilliTime(next), httpx.MilliTime(updated)
		out.Devices = append(out.Devices, d)
		ids = append(ids, d.DeviceID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	names := s.deviceNames(ctx, ids)
	for i := range out.Devices {
		out.Devices[i].DeviceName = names[out.Devices[i].DeviceID]
	}
	out.Counts, err = rolloutCounts(ctx, s.o.DB, c.ID, devices)
	return out, err
}

// DeviceRollouts is a device in the rollouts that select it.
type DeviceRollouts struct {
	// State is the one that needs the most attention
	State string
	// ByConnection is its state in each rollout, by connection
	ByConnection map[string]string
}

// DeviceRolloutStates are the devices' states in the rollouts that select
// them, as their last runs saw them (the devices list's filter).
//
// connections, when not nil, are the only rollouts' connections that
// count: the ones whose rows the account reads.
func (s *Service) DeviceRolloutStates(ctx context.Context, ids []string, connections []string) (map[string]DeviceRollouts, error) {
	out := map[string]DeviceRollouts{}
	read := sets.Of(connections...)
	err := inSets(ids, func(marks string, args []any) error {
		rows, err := s.o.DB.Query(ctx, `SELECT d.device_id, d.state, d.connection_id FROM wazuh_rollout_devices d
			JOIN wazuh_rollouts r ON r.connection_id = d.connection_id WHERE r.state <> ? AND d.device_id IN (`+marks+`)`,
			append([]any{RolloutOff}, args...)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, st, conn string
			if err := rows.Scan(&id, &st, &conn); err != nil {
				return err
			}
			if connections != nil && !read[conn] {
				continue
			}
			d := out[id]
			if d.ByConnection == nil {
				d.ByConnection = map[string]string{}
			}
			d.ByConnection[conn] = st
			if rolloutRank(st) > rolloutRank(d.State) {
				d.State = st
			}
			out[id] = d
		}
		return rows.Err()
	})
	return out, err
}

// rolloutRank orders states by how much they ask of an admin.
func rolloutRank(state string) int {
	switch state {
	case AgentFailed:
		return 9
	case AgentDisconnected:
		return 8
	case AgentOutdated:
		return 7
	case AgentMissing:
		return 6
	case AgentInstalling, AgentInstalled, AgentRemoving:
		return 5
	case AgentUnmanaged:
		return 4
	case AgentNotInScope:
		return 3
	case AgentConnected:
		return 2
	case "":
		return 0
	}
	return 1
}
