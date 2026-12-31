package wazuh

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// Installing the Wazuh agent on a device (plan part C1, W70; the wire
// format is in docs/wazuh-agent-job.md).
//
// InstallAgent reserves the device's job first, so two requests can't
// both pass and a heartbeat that comes early finds it; then registers
// the agent through the connection under <host name>-<device id> (or
// takes the registration NeoDesk made for the device row before, when
// Wazuh still has it with the same registration time), records the
// registration with a fingerprint of its key, seals the key into
// wazuh_enrolments, and has the fleet queue one wazuh_agent task. Each
// step leaves the job in a state the sweep (RunEnrolments) can finish or
// undo: a registration a failed attempt left behind is removed from
// Wazuh.
//
// An enrolment belongs to one run, one device row with its signing key,
// one organization and one generation of the connection. The fleet asks
// for it while it seals the answer for the device (Enrolment): any of
// them changed ends it, and the command is withdrawn before it leaves. So
// does a cancelled or timed out run, the sweep, and the device's
// lifecycle in its own transaction (db/wazuh_links.go). Ending it deletes
// the sealed key and has the registration made for it removed from
// Wazuh (older_than=0s), or noted in wazuh_removals until Wazuh can be
// reached.
//
//	wazuh_agent_jobs      one row per connection and device: the last
//	                      install with what it is bound to, its task, run
//	                      and state
//	wazuh_enrolments      the sealed key of a job's run, kept until the
//	                      device's answer names the agent and the key's
//	                      fingerprint, at most EnrolmentWait
//	wazuh_registrations   the agents NeoDesk registered: device row,
//	                      registration time and the key's fingerprint
//	wazuh_removals        registrations still to remove from Wazuh
//
// The key is in no answer, log line, audit entry, error or metric: it
// passes from Wazuh's answer (Registration) into Box.Seal and the
// fingerprint, and out of Box.Open into the enrolment object of the
// sealed answer.

// The states of a device's agent (PLAN.md C2), as the device route shows
// them. installed is the device's word ("installed, waiting for Wazuh");
// connected, disconnected and outdated are always Wazuh's.
const (
	AgentMissing      = "missing"
	AgentInstalling   = "installing"
	AgentInstalled    = "installed"
	AgentConnected    = "connected"
	AgentDisconnected = "disconnected"
	AgentOutdated     = "outdated"
	AgentFailed       = "failed"
	AgentUnmanaged    = "unmanaged"
)

// The job's own states while it is queued.
const (
	jobReserved   = "reserved"
	jobRegistered = "registered"
)

// The clocks of a job, lined up: the key is kept as long as the command
// waits for its device (api.WazuhAgentWait); a run that started has its
// own time limit and the fleet's slack after it; a job no answer ended
// fails after all of them.
const (
	EnrolmentWait = 24 * time.Hour
	jobRunLimit   = 15*time.Minute + 10*time.Minute
	jobCutoff     = EnrolmentWait + jobRunLimit
	// queueLimit is how long a job may stay reserved or registered: the
	// request that queues it takes seconds
	queueLimit = 15 * time.Minute
)

// KeyFingerprintPrefix is what the key's fingerprint hashes before the
// key (docs/wazuh-agent-job.md): the client computes the same.
const KeyFingerprintPrefix = "neodesk-wazuh-agent-key-v1:"

// KeyFingerprint is the SHA-256 of KeyFingerprintPrefix and the key, in
// hex: it names a key without revealing it.
func KeyFingerprint(key string) string {
	sum := sha256.Sum256([]byte(KeyFingerprintPrefix + key))
	return hex.EncodeToString(sum[:])
}

func signingFingerprint(pk []byte) string {
	if len(pk) == 0 {
		return ""
	}
	sum := sha256.Sum256(pk)
	return hex.EncodeToString(sum[:])
}

// EnrolmentDecision is what becomes of a wazuh_agent command in a sealed
// answer (api.EnrolmentDecision, in the same order).
type EnrolmentDecision int

const (
	EnrolmentSend EnrolmentDecision = iota
	EnrolmentHold
	EnrolmentWithdraw
)

// AgentFleet is what the fleet gives the service (main wires the API
// server in).
type AgentFleet interface {
	// Capable reports whether the device's client takes the task.
	Capable(deviceID string) bool
	// CapableOf reports whether the device's client lists capability.
	CapableOf(deviceID, capability string) bool
	// Restriction is why the device takes no fleet task, "" if it does.
	Restriction(deviceID string) string
	// DeviceKey is the signing key the server pinned for the device.
	DeviceKey(deviceID string) []byte
	// Queue makes and starts a wazuh_agent task for the device.
	Queue(account, orgID, deviceID, name string, job json.RawMessage) (taskID, runID int64, err error)
	// Withdraw ends a run before its device ran it; its command never
	// goes out.
	Withdraw(taskID, runID int64, note string) bool
	// Facts reads Capable, Restriction and DeviceKey of many devices in
	// sets; a device it can't read is missing.
	Facts(deviceIDs []string) (map[string]FleetFacts, error)
	// AccountScope is the device scope of the account tasks run for: the
	// devices it reaches (nil for all), or the refusal ("account_gone",
	// "account_disabled", "account_no_fleet") of an account that reaches
	// none.
	AccountScope(account string) (allowed func(deviceID string) bool, refusal string, err error)
}

// FleetFacts is what the rollout reads of a device's client: whether it
// takes the job (Capable) and which capabilities it announced, why it
// takes no fleet task, its signing key and its product.
type FleetFacts struct {
	Capable      bool
	Capabilities []string
	Restriction  string
	Key          []byte
	// Product is the client's product SKU, "" when unknown; Companion:
	// the installed Companion (companion=Y, from the MSI's install-time
	// file)
	Product   string
	Companion bool
}

// SetAgentFleet names the fleet; nil: no agent can be installed.
func (s *Service) SetAgentFleet(f AgentFleet) { s.fleet = f }

var rolloutTables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS wazuh_agent_jobs (
			connection_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			org_id TEXT,
			device_key TEXT NOT NULL DEFAULT '',
			signing_fp TEXT NOT NULL DEFAULT '',
			conn_gen INTEGER NOT NULL DEFAULT 0,
			ref TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			code TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL DEFAULT '',
			agent_id TEXT NOT NULL DEFAULT '',
			agent_name TEXT NOT NULL DEFAULT '',
			registered_ms INTEGER NOT NULL DEFAULT 0,
			manager TEXT NOT NULL DEFAULT '',
			fresh INTEGER NOT NULL DEFAULT 0,
			version TEXT NOT NULL DEFAULT '',
			task_id INTEGER NOT NULL DEFAULT 0,
			run_id INTEGER NOT NULL DEFAULT 0,
			requested_by TEXT NOT NULL DEFAULT '',
			requested_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL,
			action TEXT NOT NULL DEFAULT 'ensure',
			wave INTEGER NOT NULL DEFAULT 0,
			took_over INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, device_id)
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_agent_jobs (
			connection_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			org_id TEXT,
			device_key TEXT NOT NULL DEFAULT '',
			signing_fp TEXT NOT NULL DEFAULT '',
			conn_gen BIGINT NOT NULL DEFAULT 0,
			ref TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			code TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL DEFAULT '',
			agent_id TEXT NOT NULL DEFAULT '',
			agent_name TEXT NOT NULL DEFAULT '',
			registered_ms BIGINT NOT NULL DEFAULT 0,
			manager TEXT NOT NULL DEFAULT '',
			fresh INTEGER NOT NULL DEFAULT 0,
			version TEXT NOT NULL DEFAULT '',
			task_id BIGINT NOT NULL DEFAULT 0,
			run_id BIGINT NOT NULL DEFAULT 0,
			requested_by TEXT NOT NULL DEFAULT '',
			requested_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL,
			action TEXT NOT NULL DEFAULT 'ensure',
			wave BIGINT NOT NULL DEFAULT 0,
			took_over INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, device_id)
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_agent_jobs_run ON wazuh_agent_jobs(run_id)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_agent_jobs_run ON wazuh_agent_jobs(run_id)`},
	{`CREATE TABLE IF NOT EXISTS wazuh_enrolments (
			connection_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			org_id TEXT,
			ref TEXT NOT NULL,
			run_id INTEGER NOT NULL DEFAULT 0,
			key_sealed TEXT NOT NULL,
			created_ms INTEGER NOT NULL,
			expires_ms INTEGER NOT NULL,
			PRIMARY KEY (connection_id, device_id)
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_enrolments (
			connection_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			org_id TEXT,
			ref TEXT NOT NULL,
			run_id BIGINT NOT NULL DEFAULT 0,
			key_sealed TEXT NOT NULL,
			created_ms BIGINT NOT NULL,
			expires_ms BIGINT NOT NULL,
			PRIMARY KEY (connection_id, device_id)
		)`},
	{`CREATE TABLE IF NOT EXISTS wazuh_registrations (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			registered_ms INTEGER NOT NULL,
			agent_name TEXT NOT NULL DEFAULT '',
			conn_gen INTEGER NOT NULL DEFAULT 0,
			manager TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL,
			device_key TEXT NOT NULL,
			org_id TEXT,
			key_fp TEXT NOT NULL,
			created_ms INTEGER NOT NULL,
			PRIMARY KEY (connection_id, agent_id)
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_registrations (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			registered_ms BIGINT NOT NULL,
			agent_name TEXT NOT NULL DEFAULT '',
			conn_gen BIGINT NOT NULL DEFAULT 0,
			manager TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL,
			device_key TEXT NOT NULL,
			org_id TEXT,
			key_fp TEXT NOT NULL,
			created_ms BIGINT NOT NULL,
			PRIMARY KEY (connection_id, agent_id)
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_registrations_device ON wazuh_registrations(device_id)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_registrations_device ON wazuh_registrations(device_id)`},
	{`CREATE TABLE IF NOT EXISTS wazuh_removals (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			registered_ms INTEGER NOT NULL,
			agent_name TEXT NOT NULL DEFAULT '',
			conn_gen INTEGER NOT NULL DEFAULT 0,
			manager TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			manual INTEGER NOT NULL DEFAULT 0,
			created_ms INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, agent_id, registered_ms, agent_name)
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_removals (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			registered_ms BIGINT NOT NULL,
			agent_name TEXT NOT NULL DEFAULT '',
			conn_gen BIGINT NOT NULL DEFAULT 0,
			manager TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			manual INTEGER NOT NULL DEFAULT 0,
			created_ms BIGINT NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, agent_id, registered_ms, agent_name)
		)`},
}

func ensureRollout(ctx context.Context, db *store.DB) error {
	for _, t := range rolloutTables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("wazuh: %w", err)
		}
	}
	// A one-group connection's registration that waits for its group
	// (group_wait.go), and when it was asked for
	for _, c := range []struct{ name, def string }{
		{"group_pending", "INTEGER NOT NULL DEFAULT 0"},
		{"asked_ms", "BIGINT NOT NULL DEFAULT 0"},
	} {
		if err := ensureColumn(ctx, db, "wazuh_registrations", c.name, c.def); err != nil {
			return fmt.Errorf("wazuh: %w", err)
		}
	}
	// A removal carries the organization of its agent's device, as every
	// row of this build does (design rule 7)
	if err := ensureColumn(ctx, db, "wazuh_removals", "org_id", "TEXT"); err != nil {
		return err
	}
	// An install's action and rollout wave, added after wazuh_agent_jobs
	// was first made (#1132)
	for _, c := range []struct{ name, def string }{
		{"action", "TEXT NOT NULL DEFAULT 'ensure'"},
		{"wave", "BIGINT NOT NULL DEFAULT 0"},
		{"took_over", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := ensureColumn(ctx, db, "wazuh_agent_jobs", c.name, c.def); err != nil {
			return err
		}
	}
	return nil
}

// Errors of InstallAgent.
var (
	ErrNoFleet       = errors.New("wazuh: this server can't queue tasks for devices")
	ErrConnectionOff = errors.New("wazuh: the connection is switched off")
	// ErrAgentsSyncOff: installing, taking over or upgrading an agent, by
	// hand or by the rollout, needs the connection's agents sync, which
	// alone sees the agent connected (#1010, W90)
	ErrAgentsSyncOff       = errors.New("wazuh: installing and managing agents needs the connection's agents sync")
	ErrAgentOSUnsupported  = errors.New("wazuh: NeoDesk has no Wazuh agent package for the device's system")
	ErrClientTooOld        = errors.New("wazuh: the device's NeoDesk client can't install the Wazuh agent")
	ErrAgentNotManaged     = errors.New("wazuh: the device has a Wazuh agent NeoDesk didn't install")
	ErrAgentJobBusy        = errors.New("wazuh: the device's last install is still waiting or running")
	ErrManagerAddress      = errors.New("wazuh: the manager address is not a host name or an address")
	ErrManagerVersionUnset = errors.New("wazuh: the manager's version is not known; test the connection")
	ErrVersionAboveManager = errors.New("wazuh: the agent version is newer than the manager's")
	// errRegistrationUnreadable: Wazuh's id and registration time of an
	// agent can't be read; nothing is reused or recorded
	errRegistrationUnreadable = &RequestError{Target: TargetAPI, Kind: KindFailed, Message: "the agent's registration can't be read"}
)

// CodeAgentsSyncOff is the code of ErrAgentsSyncOff on the API, the CLI
// and a rollout run's error.
const CodeAgentsSyncOff = "agents_sync_off"

// DeviceRestrictedError is a device the fleet sends no task.
type DeviceRestrictedError struct{ Reason string }

func (e *DeviceRestrictedError) Error() string {
	return "wazuh: the device takes no fleet task (" + e.Reason + ")"
}

// InstallRequest asks for the agent on one device.
type InstallRequest struct {
	ConnectionID string
	DeviceID     string
	// Account is the console account the task runs for (its device
	// scope holds)
	Account string
	// ManagerAddress and ManagerPort are where the agent connects; the
	// API's host and 1514 when empty
	ManagerAddress string
	ManagerPort    int
	// PublicURL is the console's address for the label neodesk.url; ""
	// leaves the label empty
	PublicURL string
	// Version is the agent version to install, never above the
	// manager's; zero: the manager's own
	Version Version
	// Groups are Wazuh groups the new registration is put into besides
	// the connection's agent group; they must exist
	Groups []string
	// Wave is the rollout run that asks (0: a person)
	Wave int64
	// info is the manager's version and kind when the caller read it
	// already (a rollout run reads it once)
	info *Info
	// noRelink leaves linking the new agent to the caller: a rollout run
	// relinks once after its jobs
	noRelink bool
}

// AgentJobView is a device's agent as the device route shows it, per
// connection.
type AgentJobView struct {
	ConnectionID   string          `json:"connection_id"`
	ConnectionName string          `json:"connection_name"`
	State          string          `json:"state"`
	Code           string          `json:"code"`
	Message        string          `json:"message"`
	AgentID        string          `json:"agent_id"`
	Version        string          `json:"version"`
	TaskID         int64           `json:"task_id"`
	RunID          int64           `json:"run_id"`
	RequestedBy    string          `json:"requested_by"`
	RequestedAt    httpx.MilliTime `json:"requested_at"`
	UpdatedAt      httpx.MilliTime `json:"updated_at"`
	// LeftInWazuh are registrations NeoDesk made for this device's
	// installs that ended and that it can't prove are its own any more:
	// an admin removes them in Wazuh if they are still there (W74).
	LeftInWazuh []LeftRegistration `json:"left_in_wazuh"`
	// Rollout is the device in the connection's rollout as its last run
	// saw it; nil when the rollout is off or doesn't select the device
	Rollout *DeviceRollout `json:"rollout"`
	// Upgrade is the last upgrade of the linked agent through Wazuh's
	// upgrade module; nil for none
	Upgrade *UpgradeView `json:"upgrade"`
	// AgentsSync is whether the connection's agents sync is on: without
	// it install, manage and upgrade are refused (agents_sync_off)
	AgentsSync bool `json:"agents_sync"`
	// FormerServer: the device runs an agent that a NeoDesk server it was
	// on before manages. Install takes it over, remove takes it away
	FormerServer bool `json:"former_server,omitempty"`
}

// DeviceRollout is a device's state in a rollout: Reason says why it is
// not in scope or why its last install failed; NextTryAt is when a
// failed device is tried again.
type DeviceRollout struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
	// Wait is why the device waits for its job (offline, backoff, slots),
	// "" when it doesn't
	Wait      string          `json:"wait"`
	Attempts  int             `json:"attempts"`
	NextTryAt httpx.MilliTime `json:"next_try_at"`
	UpdatedAt httpx.MilliTime `json:"updated_at"`
}

// deviceRollout reads a device's row of a connection's rollout that is
// not off.
func deviceRollout(ctx context.Context, q store.Querier, connID, deviceID string) (*DeviceRollout, error) {
	var d DeviceRollout
	var next, updated int64
	err := q.QueryRow(ctx, `SELECT d.state, d.reason, d.wait, d.attempts, d.next_try_ms, d.updated_ms FROM wazuh_rollout_devices d
		JOIN wazuh_rollouts r ON r.connection_id = d.connection_id WHERE d.connection_id = ? AND d.device_id = ? AND r.state <> ?`,
		connID, deviceID, RolloutOff).Scan(&d.State, &d.Reason, &d.Wait, &d.Attempts, &next, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	d.NextTryAt, d.UpdatedAt = httpx.MilliTime(next), httpx.MilliTime(updated)
	return &d, err
}

// LeftRegistration is a registration NeoDesk made for an install that
// ended, listed for the admin instead of removed: Wazuh couldn't be read
// to prove it NeoDesk's, its registration time was never read, or the
// connection points at another manager since.
type LeftRegistration struct {
	AgentID      string          `json:"agent_id"`
	AgentName    string          `json:"agent_name"`
	RegisteredAt httpx.MilliTime `json:"registered_at"`
	DeviceID     string          `json:"device_id"`
	Reason       string          `json:"reason"`
	NotedAt      httpx.MilliTime `json:"noted_at"`
}

// leftRegistrations lists a connection's registrations for the admin
// (deviceID "" for every device), oldest first, at most 200.
func leftRegistrations(ctx context.Context, q store.Querier, connID, deviceID string) ([]LeftRegistration, error) {
	query := `SELECT agent_id, agent_name, registered_ms, device_id, reason, created_ms FROM wazuh_removals WHERE connection_id = ? AND manual = 1`
	args := []any{connID}
	if deviceID != "" {
		query += ` AND device_id = ?`
		args = append(args, deviceID)
	}
	rows, err := q.Query(ctx, query+` ORDER BY created_ms, agent_id LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LeftRegistration{}
	for rows.Next() {
		var l LeftRegistration
		var at, noted int64
		if err := rows.Scan(&l.AgentID, &l.AgentName, &at, &l.DeviceID, &l.Reason, &noted); err != nil {
			return nil, err
		}
		l.RegisteredAt, l.NotedAt = httpx.MilliTime(at), httpx.MilliTime(noted)
		out = append(out, l)
	}
	return out, rows.Err()
}

// agentJobJSON is the wazuh_agent object of the task, without the
// enrolment (docs/wazuh-agent-job.md).
type agentJobJSON struct {
	V          int               `json:"v"`
	Do         string            `json:"action"`
	Connection string            `json:"connection"`
	Ref        string            `json:"ref"`
	Manager    agentManager      `json:"manager"`
	Packages   []AgentPackage    `json:"packages"`
	Labels     map[string]string `json:"labels"`
	AuditFile  bool              `json:"audit_file"`
	// SCAPolicy is the NeoDesk client's policy the device places, nil for
	// none: a device that has one then removes it
	SCAPolicy *ClientPolicy `json:"sca_policy,omitempty"`
	// TakeOver: the agent that is there is a former server's (formerAgent)
	TakeOver bool `json:"take_over,omitempty"`
}

type agentManager struct {
	Address  string `json:"address"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	Version  string `json:"version"`
}

// agentNameUnsafe is what a host name loses in an agent name.
var agentNameUnsafe = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// AgentNameFor is the name NeoDesk registers a device's agent under:
// <host name>-<device id>, the host name reduced to what Wazuh takes.
func AgentNameFor(host, deviceID string) string {
	h := strings.Trim(agentNameUnsafe.ReplaceAllString(host, "-"), "-.")
	if h == "" {
		h = "device"
	}
	if max := 128 - len(deviceID) - 1; len(h) > max {
		h = h[:max]
	}
	return h + "-" + deviceID
}

// managerHost is where agents connect by default: the API's host.
func managerHost(apiURL string) string {
	u, err := url.Parse(apiURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// validManagerAddress is a DNS name or an address, as the client checks it.
func validManagerAddress(address string) bool {
	if _, err := netip.ParseAddr(address); err == nil {
		return true
	}
	name := strings.TrimSuffix(address, ".")
	if name == "" || len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// osFamily is the system of a device's OS text whose agent packages the
// package table names ("linux", "windows", "macos"), "" for any other.
// Whether the device's client runs the job there is its capability
// (W70: only Linux clients announce it so far).
func osFamily(os string) string {
	l := strings.ToLower(os)
	switch {
	case strings.Contains(l, "windows"):
		return "windows"
	case strings.Contains(l, "mac") || strings.Contains(l, "darwin"):
		return "macos"
	case strings.Contains(l, "linux") || strings.Contains(l, "ubuntu") || strings.Contains(l, "debian") ||
		strings.Contains(l, "fedora") || strings.Contains(l, "centos") || strings.Contains(l, "red hat") || strings.Contains(l, "suse"):
		return "linux"
	}
	return ""
}

// labelValue keeps a label value to what the client takes: no XML
// characters, no control characters, at most 256 characters.
func labelValue(v string) string {
	v = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>&"'`, r) {
			return -1
		}
		return r
	}, v)
	if r := []rune(v); len(r) > 256 {
		v = string(r[:256])
	}
	return v
}

// jobRow is a device's job on a connection.
type jobRow struct {
	ConnectionID, DeviceID, OrgID, DeviceKey, SigningFP string
	ConnGen                                             int64
	Ref, State, Code, Message                           string
	AgentID, AgentName                                  string
	RegisteredMS                                        int64
	Manager                                             string
	Fresh                                               bool
	Version                                             string
	TaskID, RunID                                       int64
	RequestedBy                                         string
	RequestedMS, UpdatedMS                              int64
	// Action is the job's action (ensure); Wave the rollout run that
	// queued it, 0 for one a person asked for
	Action string
	Wave   int64
	// TookOver: the job is for an agent a former NeoDesk server of the
	// device manages (formerAgent)
	TookOver bool
}

const jobColumns = `connection_id, device_id, COALESCE(org_id, ''), device_key, signing_fp, conn_gen, ref, state, code, message, agent_id,
	agent_name, registered_ms, manager, fresh, version, task_id, run_id, requested_by, requested_ms, updated_ms, action, wave, took_over`

func scanJob(row scanner) (*jobRow, error) {
	var j jobRow
	var fresh, tookOver int
	err := row.Scan(&j.ConnectionID, &j.DeviceID, &j.OrgID, &j.DeviceKey, &j.SigningFP, &j.ConnGen, &j.Ref, &j.State, &j.Code, &j.Message,
		&j.AgentID, &j.AgentName, &j.RegisteredMS, &j.Manager, &fresh, &j.Version, &j.TaskID, &j.RunID, &j.RequestedBy, &j.RequestedMS, &j.UpdatedMS,
		&j.Action, &j.Wave, &tookOver)
	j.Fresh, j.TookOver = fresh != 0, tookOver != 0
	return &j, err
}

func loadJob(ctx context.Context, q store.Querier, connID, deviceID string) (*jobRow, error) {
	j, err := scanJob(q.QueryRow(ctx, `SELECT `+jobColumns+` FROM wazuh_agent_jobs WHERE connection_id = ? AND device_id = ?`, connID, deviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return j, err
}

// queueing reports whether a job is still being queued.
func (j *jobRow) queueing() bool { return j.State == jobReserved || j.State == jobRegistered }

// open reports whether a job still waits or runs.
func (j *jobRow) open() bool {
	return j.queueing() || j.State == AgentInstalling || j.State == AgentRemoving
}

// running reports whether a job's task waits for its device or runs.
func (j *jobRow) running() bool { return j.State == AgentInstalling || j.State == AgentRemoving }

// InstallAgent reserves the device's job, registers its agent and queues
// its task.
func (s *Service) InstallAgent(ctx context.Context, req InstallRequest) (*AgentJobView, error) {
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
	if !c.Sync.Agents {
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
	if !s.fleet.Capable(d.ID) {
		return nil, ErrClientTooOld
	}
	signing := signingFingerprint(s.fleet.DeviceKey(d.ID))
	if signing == "" {
		return nil, ErrClientTooOld
	}
	if reason := s.fleet.Restriction(d.ID); reason != "" {
		return nil, &DeviceRestrictedError{Reason: reason}
	}
	// The device's report of an agent NeoDesk doesn't manage refuses
	// before anything is registered, when it is newer than the device's
	// last install on the connection: a report from before that answer
	// stays until the next hourly one, and the person may have removed
	// the agent since, so the next install asks the device, which checks
	// its own state.
	if rep, at, ok := s.deviceReportAt(ctx, d.ID); ok && rep.Installed && !rep.Managed && at.After(s.lastInstallEnd(ctx, c.ID, d.ID)) {
		return nil, ErrAgentNotManaged
	}
	// An agent a former server of the device manages is taken over
	former, err := s.formerAgent(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	if former != "" && !s.fleet.CapableOf(d.ID, WazuhTakeOverCapability) {
		return nil, ErrClientTooOld
	}
	// Nor does it replace an agent another connection manages on the
	// device (a device of two organizations, W98): the device reports an
	// agent NeoDesk registered or took over through another connection
	if rep, _, ok := s.deviceReportAt(ctx, d.ID); former == "" && ok && rep.Installed && rep.Managed && rep.AgentID != "" {
		var n int
		if err := s.o.DB.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM wazuh_registrations WHERE device_id = ? AND agent_id = ? AND connection_id <> ?)
			+ (SELECT COUNT(*) FROM wazuh_adoptions WHERE device_id = ? AND agent_id = ? AND connection_id <> ?)`,
			d.ID, rep.AgentID, c.ID, d.ID, rep.AgentID, c.ID).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, ErrAgentManagedAlready
		}
	}
	address := req.ManagerAddress
	if address == "" {
		address = managerHost(c.APIURL)
	}
	if !validManagerAddress(address) {
		return nil, ErrManagerAddress
	}
	port := req.ManagerPort
	if port == 0 {
		port = 1514
	}
	if port < 1 || port > 65535 {
		return nil, ErrManagerAddress
	}
	// 1. The job is reserved before anything else happens
	ref, err := newToken()
	if err != nil {
		return nil, err
	}
	now := s.o.Now()
	nowMS := now.UnixMilli()
	j := &jobRow{ConnectionID: c.ID, DeviceID: d.ID, OrgID: d.OrgID, DeviceKey: d.Key, SigningFP: signing, ConnGen: c.InventoryGen,
		Ref: ref, State: jobReserved, RequestedBy: req.Account, RequestedMS: nowMS, UpdatedMS: nowMS, Action: "ensure", Wave: req.Wave, TookOver: former != ""}
	if err := s.reserveJob(ctx, j, now); err != nil {
		return nil, err
	}
	fail := func(code string, cause error) (*AgentJobView, error) {
		s.endJob(context.WithoutCancel(ctx), c.ID, d.ID, ref, code, "")
		return nil, cause
	}
	// 2. Wazuh: the manager's version, the packages, the registration
	cl, err := s.clientFor(c)
	if err != nil {
		return fail("wazuh_failed", err)
	}
	info := req.info
	if info == nil {
		read, err := cl.Info(ctx)
		if err != nil {
			return fail("wazuh_failed", err)
		}
		info = &read
	}
	v := info.Version
	if v.IsZero() {
		return fail("wazuh_failed", ErrManagerVersionUnset)
	}
	if err := versionRefusal(cl, v); err != nil {
		return fail("wazuh_failed", err)
	}
	// The agent is never newer than its manager: Wazuh refuses it (4.7)
	want := v
	if !req.Version.IsZero() {
		if !v.AtLeast(req.Version) {
			return fail("version_above_manager", ErrVersionAboveManager)
		}
		want = req.Version
	}
	packages, err := s.AgentPackages(ctx, want, family)
	if err != nil {
		return fail("no_package", err)
	}
	reg, err := s.registerFor(ctx, c, cl, d, ref, req.Groups)
	if err != nil {
		code := "wazuh_failed"
		switch {
		case errors.Is(err, ErrRegistrationPending):
			code = CodeRegistrationPending
		case errors.Is(err, ErrAgentNameTaken):
			code = "agent_name_taken"
		}
		return fail(code, err)
	}
	// 3. The key, sealed, then the task
	sealed, err := s.o.Box.Seal(sealKind, c.ID+"/"+d.ID, "enrolment_key", reg.Key)
	reg.Key = ""
	if err != nil {
		return fail("queue_failed", err)
	}
	job := agentJobJSON{V: 1, Do: "ensure", Connection: c.ID, Ref: ref,
		Manager:  agentManager{Address: address, Port: port, Protocol: "tcp", Version: v.String()},
		Packages: packages, Labels: map[string]string{"neodesk.device_id": d.ID}, AuditFile: true, TakeOver: former != ""}
	if u := strings.TrimRight(req.PublicURL, "/"); strings.HasPrefix(u, "https://") {
		job.Labels["neodesk.url"] = labelValue(u + "/devices?open=" + d.ID)
	}
	if d.OrgID != "" {
		job.Labels["neodesk.org"] = labelValue(d.OrgID)
	}
	job.SCAPolicy = s.devicePolicy(ctx, c, d.ID, d.Orgs, osText)
	raw, err := json.Marshal(job)
	if err != nil {
		return fail("queue_failed", err)
	}
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM wazuh_enrolments WHERE connection_id = ? AND device_id = ?`, c.ID, d.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO wazuh_enrolments (connection_id, device_id, org_id, ref, run_id, key_sealed, created_ms, expires_ms)
			VALUES (?, ?, ?, ?, 0, ?, ?, ?)`, c.ID, d.ID, nullable(d.OrgID), ref, sealed, nowMS, nowMS+EnrolmentWait.Milliseconds())
		return err
	})
	if err != nil {
		return fail("queue_failed", err)
	}
	taskID, runID, err := s.fleet.Queue(req.Account, d.OrgID, d.ID, "Install the Wazuh agent", raw)
	if err != nil {
		return fail("queue_failed", err)
	}
	var stillOurs bool
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		res, err := tx.Exec(ctx, `UPDATE wazuh_agent_jobs SET state = ?, version = ?, task_id = ?, run_id = ?, updated_ms = ?
			WHERE connection_id = ? AND device_id = ? AND ref = ? AND state = ?`, AgentInstalling, want.String(), taskID, runID, s.o.Now().UnixMilli(),
			c.ID, d.ID, ref, jobRegistered)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		stillOurs = true
		_, err = tx.Exec(ctx, `UPDATE wazuh_enrolments SET run_id = ? WHERE connection_id = ? AND device_id = ? AND ref = ?`, runID, c.ID, d.ID, ref)
		return err
	})
	if err != nil || !stillOurs {
		// The job ended meanwhile (the sweep, a lifecycle change): the run
		// it no longer knows goes too
		s.fleet.Withdraw(taskID, runID, "Withdrawn: the install ended before its task was queued.")
		if err == nil {
			err = ErrAgentJobBusy
		}
		return fail("queue_failed", err)
	}
	if req.noRelink {
		return nil, nil
	}
	if _, err := s.Relink(ctx, c.ID); err != nil {
		return nil, err
	}
	return s.jobView(ctx, c, d.ID)
}

// lastInstallEnd is when the device's last install on the connection
// last changed; zero without one.
func (s *Service) lastInstallEnd(ctx context.Context, connID, deviceID string) time.Time {
	var ms int64
	if s.o.DB.QueryRow(ctx, `SELECT updated_ms FROM wazuh_agent_jobs WHERE connection_id = ? AND device_id = ?`, connID, deviceID).Scan(&ms) != nil {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// reserveJob writes the job as reserved unless the device's job still
// waits or runs. Concurrent requests don't both pass: a request that
// replaces an ended job deletes exactly the row it read.
func (s *Service) reserveJob(ctx context.Context, j *jobRow, now time.Time) error {
	return s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		old, err := loadJob(ctx, tx, j.ConnectionID, j.DeviceID)
		if err != nil {
			return err
		}
		if old != nil {
			if old.open() && now.UnixMilli()-old.RequestedMS < jobCutoff.Milliseconds() {
				return ErrAgentJobBusy
			}
			res, err := tx.Exec(ctx, `DELETE FROM wazuh_agent_jobs WHERE connection_id = ? AND device_id = ? AND ref = ? AND state = ? AND updated_ms = ?`,
				old.ConnectionID, old.DeviceID, old.Ref, old.State, old.UpdatedMS)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return ErrAgentJobBusy
			}
		}
		if j.Action == "" {
			j.Action = "ensure"
		}
		_, err = tx.Exec(ctx, `INSERT INTO wazuh_agent_jobs (connection_id, device_id, org_id, device_key, signing_fp, conn_gen, ref, state,
			requested_by, requested_ms, updated_ms, action, wave, took_over) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			j.ConnectionID, j.DeviceID, nullable(j.OrgID), j.DeviceKey, j.SigningFP, j.ConnGen, j.Ref, j.State, j.RequestedBy, j.RequestedMS, j.UpdatedMS,
			j.Action, j.Wave, boolInt(j.TookOver))
		if err != nil && isUniqueViolation(err) {
			return ErrAgentJobBusy
		}
		return err
	})
}

// registerFor gives the device's agent: the one NeoDesk registered for
// this device row before, while Wazuh has it under the same id and
// registration time, else a new one. It fails closed: an id and
// registration time that can't be read are never reused or recorded.
func (s *Service) registerFor(ctx context.Context, c *Connection, cl Client, d device, ref string, groups []string) (*Registration, error) {
	// A registration waiting for its removal proves nothing and isn't
	// reused, nor one made on the manager before a re-point (W74)
	rows, err := s.o.DB.Query(ctx, `SELECT r.agent_id, r.registered_ms, r.key_fp, r.group_pending FROM wazuh_registrations r
		WHERE r.connection_id = ? AND r.device_id = ? AND r.device_key = ? AND r.conn_gen = ? AND r.manager = ? AND NOT EXISTS (
			SELECT 1 FROM wazuh_removals m WHERE m.connection_id = r.connection_id AND m.agent_id = r.agent_id AND m.registered_ms = r.registered_ms)
		ORDER BY r.created_ms DESC`, c.ID, d.ID, d.Key, c.InventoryGen, c.ClusterName)
	if err != nil {
		return nil, err
	}
	type rec struct {
		agent   string
		at      int64
		fp      string
		waiting int
	}
	var recs []rec
	for rows.Next() {
		var r rec
		if err := rows.Scan(&r.agent, &r.at, &r.fp, &r.waiting); err != nil {
			rows.Close()
			return nil, err
		}
		recs = append(recs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, r := range recs {
		// A registration that waits for its group can't be read by the
		// one-group role yet (group_wait.go): the device's install isn't
		// over until the agent connected and joined the group
		if r.waiting == 1 {
			return nil, ErrAgentJobBusy
		}
		a, err := readRegistration(ctx, cl, r.agent)
		if err != nil {
			return nil, err
		}
		if a == nil || a.RegisteredMS != r.at {
			// Gone, or Wazuh gave the id to another registration
			if _, err := s.o.DB.Exec(ctx, `DELETE FROM wazuh_registrations WHERE connection_id = ? AND agent_id = ? AND registered_ms = ?`,
				c.ID, r.agent, r.at); err != nil {
				return nil, err
			}
			continue
		}
		reg, err := cl.AgentKey(ctx, a.AgentID, a.Name)
		if err != nil {
			return nil, err
		}
		if KeyFingerprint(reg.Key) != r.fp {
			reg.Key = ""
			return nil, errRegistrationUnreadable
		}
		reg.RegisteredMS = a.RegisteredMS
		return reg, s.noteRegistration(ctx, c, d, ref, reg, false, 0)
	}
	name := AgentNameFor(d.Host, d.ID)
	asked := s.o.Now().UnixMilli()
	reg, err := s.registerNamed(ctx, c, cl, name)
	if errors.Is(err, ErrAgentNameTaken) {
		// The name may be NeoDesk's own earlier registration for this
		// device that waits for its removal (a registration whose group
		// or read-back failed): removed now when it can be proven
		// NeoDesk's, then registered once more; never reported as an
		// agent NeoDesk didn't register
		var own bool
		if own, err = s.removeOwnEarlier(ctx, c, cl, name); err != nil {
			return nil, err
		}
		if !own {
			return nil, &NameTakenError{Name: name}
		}
		reg, err = s.registerNamed(ctx, c, cl, name)
		if errors.Is(err, ErrAgentNameTaken) {
			return nil, ErrRegistrationPending
		}
	}
	if err != nil {
		return nil, err
	}
	// A one-group connection's agent is in no group until it first
	// connects, which the role can neither read nor move yet: it is noted
	// as waiting, and the agents sync puts it into the group (W100)
	if RoleGroup(c) != "" {
		reg.RegisteredMS = 0
		return reg, s.noteRegistration(ctx, c, d, ref, reg, true, asked)
	}
	// The registration's id, name and time are read back before anything
	// else can fail: a removal noted with them can be carried out (W74),
	// one without them only listed for the admin
	readBack := int64(0)
	fresh := func(cause error) (*Registration, error) {
		reg.Key = ""
		s.noteRemoval(ctx, removal{conn: c.ID, agent: reg.ID, name: reg.Name, at: readBack, gen: c.InventoryGen, manager: c.ClusterName, device: d.ID, org: d.OrgID},
			"registration_unreadable")
		return nil, cause
	}
	// Read back a few times within seconds: a removal noted without the
	// time is only listed for the admin, and the device's next install
	// would wait for that
	var a *AgentRow
	for try, wait := range []time.Duration{0, 500 * time.Millisecond, time.Second, 2 * time.Second} {
		if try > 0 {
			if s.readBackWait != nil {
				s.readBackWait(wait)
			} else if sleepCtx(ctx, wait) != nil {
				break
			}
		}
		if a, err = readRegistration(ctx, cl, reg.ID); err == nil && a != nil && a.RegisteredMS != 0 && a.Name == reg.Name {
			break
		}
	}
	if err != nil || a == nil || a.RegisteredMS == 0 || a.Name != reg.Name {
		return fresh(errRegistrationUnreadable)
	}
	readBack = a.RegisteredMS
	reg.RegisteredMS = a.RegisteredMS
	for _, g := range append([]string{c.AgentGroup}, groups...) {
		if g == "" {
			continue
		}
		if err := cl.AssignAgentGroup(ctx, reg.ID, g); err != nil {
			return fresh(err)
		}
	}
	if err := s.storeAgentRow(ctx, c, a); err != nil {
		return fresh(err)
	}
	return reg, s.noteRegistration(ctx, c, d, ref, reg, true, 0)
}

// sleepCtx waits d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ErrRegistrationPending is an install whose name Wazuh still has for
// NeoDesk's own earlier registration of the device, which NeoDesk can't
// remove yet (Wazuh can't be read or refuses the delete) or may not
// remove (no registration time was read, or it is listed for the admin).
var ErrRegistrationPending = errors.New("wazuh: NeoDesk is still removing its earlier registration of this device")

// CodeRegistrationPending is ErrRegistrationPending's code on the API and
// in the rollout.
const CodeRegistrationPending = "registration_pending"

// removeOwnEarlier carries out, now, the noted removals of registrations
// NeoDesk made on this connection under name: own is false when there is
// none, or none of them is in Wazuh any more (the name is someone
// else's). A removal is carried out as the
// removal worker does (W74): on the same manager and generation, with a
// recorded registration time, read back just before the delete with the
// same id, name and time. ErrRegistrationPending when one is there but
// can't be carried out now.
func (s *Service) removeOwnEarlier(ctx context.Context, c *Connection, cl Client, name string) (own bool, err error) {
	rows, err := s.o.DB.Query(ctx, `SELECT agent_id, registered_ms, conn_gen, manager FROM wazuh_removals WHERE connection_id = ? AND agent_name = ?`,
		c.ID, name)
	if err != nil {
		return false, err
	}
	type noted struct {
		agent, manager string
		at, gen        int64
	}
	var list []noted
	for rows.Next() {
		var r noted
		if err := rows.Scan(&r.agent, &r.at, &r.gen, &r.manager); err != nil {
			rows.Close()
			return false, err
		}
		list = append(list, r)
	}
	rows.Close()
	if len(list) == 0 {
		return false, nil
	}
	pending, removed := false, false
	for _, r := range list {
		which := []any{c.ID, r.agent, r.at, name, r.gen, r.manager}
		const where = `connection_id = ? AND agent_id = ? AND registered_ms = ? AND agent_name = ? AND conn_gen = ? AND manager = ?`
		done := func() {
			_, _ = s.o.DB.Exec(ctx, `DELETE FROM wazuh_removals WHERE `+where, which...)
			_, _ = s.o.DB.Exec(ctx, `DELETE FROM wazuh_registrations WHERE connection_id = ? AND agent_id = ? AND registered_ms = ? AND agent_name = ?`,
				c.ID, r.agent, r.at, name)
		}
		if r.gen != c.InventoryGen || r.manager != c.ClusterName || r.at == 0 {
			// Not provably NeoDesk's on this manager: the admin removes it
			pending = true
			continue
		}
		a, err := readRegistration(ctx, cl, r.agent)
		switch {
		case err != nil:
			pending = true
			continue
		case a == nil || a.RegisteredMS != r.at || a.Name != name:
			// Gone, or the id belongs to another registration now
			done()
			continue
		}
		// Read back just now as NeoDesk's own: deleted, also when the
		// worker listed it for the admin after a delete that failed
		if err := cl.RemoveAgent(ctx, r.agent); err != nil {
			pending = true
			continue
		}
		done()
		removed = true
	}
	if pending {
		return true, ErrRegistrationPending
	}
	// Every noted registration was gone already: the name is someone
	// else's
	return removed, nil
}

// readRegistration reads an agent's id, name and registration time from
// Wazuh: nil when Wazuh doesn't have it, an error when it can't be read.
func readRegistration(ctx context.Context, cl Client, id string) (*AgentRow, error) {
	page, err := cl.Agents(ctx, AgentQuery{IDs: []string{id}, Limit: 1})
	if err != nil || page.Partial {
		return nil, errRegistrationUnreadable
	}
	for _, a := range page.Agents {
		if a.ID != id {
			continue
		}
		row, ok := cleanAgent(a)
		if !ok || row.RegisteredMS == 0 {
			return nil, errRegistrationUnreadable
		}
		return &row, nil
	}
	return nil, nil
}

// storeAgentRow writes the agent NeoDesk just registered into the
// connection's agents, as a sync would (a new registration under an old
// id starts afresh). A sync that runs at the same moment can store the
// same agent first: the insert then meets its row (PostgreSQL: a unique
// violation; SQLite: that, or a snapshot that can't write any more), and
// a second look finds it the same registration, which is all this needs.
// Seen in CI on Wazuh 4.10.5: the install failed after Wazuh registered
// the name, and its next try met that name.
func (s *Service) storeAgentRow(ctx context.Context, c *Connection, a *AgentRow) error {
	err := s.storeAgentRowOnce(ctx, c, a)
	if err != nil && !errors.Is(err, errSuperseded) && ctx.Err() == nil {
		err = s.storeAgentRowOnce(ctx, c, a)
	}
	return err
}

func (s *Service) storeAgentRowOnce(ctx context.Context, c *Connection, a *AgentRow) error {
	nowMS := s.o.Now().UnixMilli()
	return s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := guardGen(ctx, tx, c.ID, c.InventoryGen); err != nil {
			return err
		}
		old, err := loadAgent(ctx, tx, c.ID, a.AgentID)
		switch {
		case errors.Is(err, ErrAgentNotFound):
		case err != nil:
			return err
		case old.RegisteredMS == a.RegisteredMS:
			return nil
		default:
			if err := s.removeAgentIn(ctx, tx, c.ID, a.AgentID); err != nil {
				return err
			}
		}
		row := *a
		row.ConnectionID, row.FirstSeenMS, row.LastSeenMS = c.ID, nowMS, nowMS
		if c.Scope == ScopeOrganization {
			row.OrgID = c.OrgID
		}
		if hook := s.beforeAgentInsert; hook != nil {
			hook(ctx, tx, &row)
		}
		return insertAgent(ctx, tx, &row)
	})
}

// noteRegistration records the registration with the key's fingerprint
// and puts it on the job, against the connection's generation and the
// job it was made for.
// asked is when the registration was asked for, for one that waits for
// its group (group_wait.go); 0 for one in its groups.
func (s *Service) noteRegistration(ctx context.Context, c *Connection, d device, ref string, reg *Registration, fresh bool, asked int64) error {
	nowMS := s.o.Now().UnixMilli()
	fp := KeyFingerprint(reg.Key)
	err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := guardGen(ctx, tx, c.ID, c.InventoryGen); err != nil {
			return err
		}
		res, err := tx.Exec(ctx, `UPDATE wazuh_agent_jobs SET state = ?, agent_id = ?, agent_name = ?, registered_ms = ?, manager = ?, fresh = ?, updated_ms = ?
			WHERE connection_id = ? AND device_id = ? AND ref = ? AND state = ?`, jobRegistered, reg.ID, reg.Name, reg.RegisteredMS, c.ClusterName, boolInt(fresh), nowMS,
			c.ID, d.ID, ref, jobReserved)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrAgentJobBusy
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wazuh_registrations WHERE connection_id = ? AND agent_id = ?`, c.ID, reg.ID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO wazuh_registrations (connection_id, agent_id, registered_ms, agent_name, conn_gen, manager, device_id, device_key, org_id, key_fp, created_ms,
			group_pending, asked_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, reg.ID, reg.RegisteredMS, reg.Name, c.InventoryGen, c.ClusterName, d.ID, d.Key, nullable(d.OrgID), fp, nowMS,
			boolInt(asked != 0), asked)
		return err
	})
	if err != nil && fresh {
		s.noteRemoval(ctx, removal{conn: c.ID, agent: reg.ID, name: reg.Name, at: reg.RegisteredMS, gen: c.InventoryGen, manager: c.ClusterName, device: d.ID, org: d.OrgID}, "queue_failed")
	}
	return err
}

// guardGen checks in q that the connection is still of generation gen
// (its address and group are the ones read), locking its row.
func guardGen(ctx context.Context, q store.Querier, connID string, gen int64) error {
	res, err := q.Exec(ctx, `UPDATE wazuh_connections SET inventory_gen = inventory_gen WHERE id = ? AND inventory_gen = ?`, connID, gen)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errSuperseded
	}
	return nil
}

// removal names a registration NeoDesk made, for its removal: the id,
// name and registration time Wazuh gave it, and the manager it was made
// on (the connection's generation and the manager's cluster name).
type removal struct {
	conn, agent, name    string
	at, gen              int64
	manager, device, org string
}

// removalOf is the removal of a job's registration.
func removalOf(j *jobRow) removal {
	return removal{conn: j.ConnectionID, agent: j.AgentID, name: j.AgentName, at: j.RegisteredMS, gen: j.ConnGen, manager: j.Manager, device: j.DeviceID, org: j.OrgID}
}

// noteRemoval notes a registration NeoDesk made for removal from Wazuh
// (W74). Without the registration time NeoDesk can't prove it is its
// own: it goes straight onto the list for the admin (manual).
func noteRemoval(ctx context.Context, q store.Querier, r removal, reason string, nowMS int64) error {
	if r.agent == "" {
		return nil
	}
	_, err := q.Exec(ctx, `INSERT INTO wazuh_removals (connection_id, agent_id, registered_ms, agent_name, conn_gen, manager, device_id, org_id, reason, manual, created_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, r.conn, r.agent, r.at, r.name, r.gen, r.manager, r.device, nullable(r.org), reason,
		boolInt(r.at == 0 || r.name == ""), nowMS)
	return err
}

func (s *Service) noteRemoval(ctx context.Context, r removal, reason string) {
	_ = noteRemoval(context.WithoutCancel(ctx), s.o.DB, r, reason, s.o.Now().UnixMilli())
}

// Enrolment decides on a device's wazuh_agent command while the fleet
// seals the answer for it: the enrolment object when the job, its run,
// the device row and signing key, the organization and the connection's
// generation are the ones it was made for; hold while the job is still
// being queued; otherwise the enrolment ends and the command is
// withdrawn.
func (s *Service) Enrolment(ctx context.Context, deviceID string, runID int64, raw json.RawMessage, deviceKey []byte) (json.RawMessage, EnrolmentDecision) {
	var job struct {
		Connection string `json:"connection"`
		Ref        string `json:"ref"`
		Action     string `json:"action"`
	}
	if json.Unmarshal(raw, &job) != nil || job.Connection == "" || job.Ref == "" {
		return nil, EnrolmentWithdraw
	}
	switch job.Action {
	case ActionEnsure, ActionRemove, ActionManage, ActionUpgrade:
	default:
		return nil, EnrolmentWithdraw
	}
	j, err := loadJob(ctx, s.o.DB, job.Connection, deviceID)
	if err != nil {
		return nil, EnrolmentHold
	}
	if j == nil || j.Ref != job.Ref || j.Action != job.Action {
		return nil, EnrolmentWithdraw
	}
	if j.RunID == 0 && j.queueing() && s.o.Now().UnixMilli()-j.RequestedMS < queueLimit.Milliseconds() {
		return nil, EnrolmentHold
	}
	if j.RunID != runID || !j.running() {
		return nil, EnrolmentWithdraw
	}
	problem, err := s.bindingProblem(ctx, j, deviceKey)
	if err != nil {
		return nil, EnrolmentHold
	}
	if problem != "" {
		s.endJob(ctx, j.ConnectionID, deviceID, j.Ref, problem, "")
		return nil, EnrolmentWithdraw
	}
	// Only ensure carries a key
	if j.Action != ActionEnsure {
		return nil, EnrolmentSend
	}
	var sealed string
	var expires, enrolledRun int64
	err = s.o.DB.QueryRow(ctx, `SELECT key_sealed, expires_ms, run_id FROM wazuh_enrolments WHERE connection_id = ? AND device_id = ? AND ref = ?`,
		j.ConnectionID, deviceID, j.Ref).Scan(&sealed, &expires, &enrolledRun)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, EnrolmentWithdraw
	}
	if err != nil {
		return nil, EnrolmentHold
	}
	if enrolledRun != runID {
		return nil, EnrolmentWithdraw
	}
	if expires <= s.o.Now().UnixMilli() {
		s.endJob(ctx, j.ConnectionID, deviceID, j.Ref, RunNotPickedUp, notPickedUpText)
		return nil, EnrolmentWithdraw
	}
	key, err := s.o.Box.Open(sealKind, j.ConnectionID+"/"+deviceID, "enrolment_key", sealed)
	if err != nil {
		return nil, EnrolmentWithdraw
	}
	out, _ := json.Marshal(map[string]string{"agent_id": j.AgentID, "agent_name": j.AgentName, "key": key})
	return out, EnrolmentSend
}

// bindingProblem is the code of what changed since the job was made, ""
// when nothing did. deviceKey is the device's signing key now (nil: ask
// the fleet). An error means it can't be told now, which ends no job.
func (s *Service) bindingProblem(ctx context.Context, j *jobRow, deviceKey []byte) (string, error) {
	c, err := loadConnection(ctx, s.o.DB, j.ConnectionID)
	switch {
	case errors.Is(err, ErrNotFound):
		return "connection_deleted", nil
	case err != nil:
		return "", err
	case !c.Enabled || groupMissing(c):
		return "connection_off", nil
	case c.InventoryGen != j.ConnGen:
		return "connection_changed", nil
	}
	err = orgGone(ctx, s.o.DB, c)
	if errors.Is(err, errOrgGone) {
		return "connection_off", nil
	}
	if err != nil {
		return "", err
	}
	d, err := s.visibleDevice(ctx, c, j.DeviceID)
	if err != nil && !errors.Is(err, ErrDeviceNotVisible) {
		return "", err
	}
	if err != nil || d.Key != j.DeviceKey {
		return "device_changed", nil
	}
	if d.OrgID != j.OrgID {
		return "device_moved", nil
	}
	if deviceKey == nil && s.fleet != nil {
		deviceKey = s.fleet.DeviceKey(j.DeviceID)
	}
	if signingFingerprint(deviceKey) != j.SigningFP {
		return "device_rekeyed", nil
	}
	return "", nil
}

// endJob ends a device's job that still waits or runs (ref names it; ""
// whichever job it is): its key goes, its run is withdrawn, and a
// registration it made that the device never confirmed is noted for
// removal from Wazuh, which happens at once in the background and else
// in the sweep.
func (s *Service) endJob(ctx context.Context, connID, deviceID, ref, code, message string) {
	ctx = context.WithoutCancel(ctx)
	var ended *jobRow
	err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		j, err := loadJob(ctx, tx, connID, deviceID)
		if err != nil || j == nil || (ref != "" && j.Ref != ref) || !j.open() {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wazuh_enrolments WHERE connection_id = ? AND device_id = ?`, connID, deviceID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE wazuh_agent_jobs SET state = ?, code = ?, message = ?, updated_ms = ? WHERE connection_id = ? AND device_id = ? AND ref = ?`,
			AgentFailed, code, cutText(message, 500), s.o.Now().UnixMilli(), connID, deviceID, j.Ref); err != nil {
			return err
		}
		// Only a registration made for this install goes: one it reused
		// belongs to an agent an earlier install enrolled
		if j.AgentID != "" && j.Fresh {
			if err := noteRemoval(ctx, tx, removalOf(j), code, s.o.Now().UnixMilli()); err != nil {
				return err
			}
		}
		ended = j
		return nil
	})
	if err != nil || ended == nil {
		return
	}
	if ended.RunID > 0 && s.fleet != nil {
		s.fleet.Withdraw(ended.TaskID, ended.RunID, "Withdrawn: "+strings.ReplaceAll(code, "_", " ")+".")
	}
	s.auditJob(ctx, connID, deviceID, ended.RunID, "failed ("+code+")")
	s.removeSoon(connID)
}

// openJobStates are the states of an install that hasn't ended.
const openJobStates = `('` + jobReserved + `', '` + jobRegistered + `', '` + AgentInstalling + `', '` + AgentRemoving + `')`

// endJobsIn ends, in q's transaction, the open installs of the
// connection: what ends them (a re-point) ends them in its own
// transaction (W74). Their sealed keys go, their waiting commands are
// cancelled before they go out, the registrations they made are noted
// for removal (the worker proves them NeoDesk's or lists them for the
// admin) and the jobs fail with reason. It answers the ended jobs, for
// the fleet's runs.
func endJobsIn(ctx context.Context, q store.Querier, connID, reason string, nowMS int64) ([]*jobRow, error) {
	rows, err := q.Query(ctx, `SELECT `+jobColumns+` FROM wazuh_agent_jobs WHERE connection_id = ? AND state IN `+openJobStates, connID)
	if err != nil {
		return nil, err
	}
	var ended []*jobRow
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		ended = append(ended, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, j := range ended {
		if j.AgentID != "" && j.Fresh {
			if err := noteRemoval(ctx, q, removalOf(j), reason, nowMS); err != nil {
				return nil, err
			}
		}
		if j.RunID > 0 {
			if _, err := q.Exec(ctx, `UPDATE device_telemetry_commands SET status = 'cancelled', completed_at = CURRENT_TIMESTAMP
				WHERE device_id = ? AND status = 'pending' AND id IN (SELECT command_id FROM fleet_task_runs WHERE id = ?)`, j.DeviceID, j.RunID); err != nil {
				return nil, err
			}
		}
	}
	if _, err := q.Exec(ctx, `DELETE FROM wazuh_enrolments WHERE connection_id = ?`, connID); err != nil {
		return nil, err
	}
	_, err = q.Exec(ctx, `UPDATE wazuh_agent_jobs SET state = ?, code = ?, message = '', updated_ms = ? WHERE connection_id = ? AND state IN `+openJobStates,
		AgentFailed, reason, nowMS, connID)
	return ended, err
}

// afterJobsEnded finishes the fleet's runs of installs a transaction
// ended (their commands were cancelled in it), audits them and starts the
// removal worker.
func (s *Service) afterJobsEnded(ctx context.Context, connID string, ended []*jobRow, code string) {
	if len(ended) == 0 {
		return
	}
	for _, j := range ended {
		if j.RunID > 0 && s.fleet != nil {
			s.fleet.Withdraw(j.TaskID, j.RunID, "Withdrawn: "+strings.ReplaceAll(code, "_", " ")+".")
		}
		s.auditJob(ctx, connID, j.DeviceID, j.RunID, "failed ("+code+")")
	}
	s.removeSoon(connID)
}

// removeSoon removes the noted registrations of a connection in the
// background (tests replace it).
func (s *Service) removeSoon(connID string) {
	if s.removeAfterEnd != nil {
		s.removeAfterEnd(connID)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		s.processRemovals(ctx, connID)
	}()
}

// processRemovals works through the noted removals of a connection (all
// connections for ""). NeoDesk removes a registration from Wazuh only
// when it can prove it is its own (W74): the connection still points at
// the manager it was made on, and Wazuh, read just before the delete,
// still has the id with the recorded name and registration time. Wazuh
// can't make the delete itself conditional: the moment between that read
// and the delete stays. A registration that can't be proven so (the read
// fails, the time is missing, the connection was re-pointed) is listed
// for the admin instead (manual); one Wazuh no longer has, or has given
// to another agent, needs nothing. A listed one leaves the list once a
// read shows it gone. A connection that is gone takes its notes with it;
// one that is off or can't be reached keeps them for the next sweep.
func (s *Service) processRemovals(ctx context.Context, connID string) {
	q := `SELECT connection_id, agent_id, registered_ms, agent_name, conn_gen, manager, device_id, manual FROM wazuh_removals`
	args := []any{}
	if connID != "" {
		q += ` WHERE connection_id = ?`
		args = append(args, connID)
	}
	rows, err := s.o.DB.Query(ctx, q+` ORDER BY created_ms`, args...)
	if err != nil {
		return
	}
	type noted struct {
		removal
		manual bool
	}
	var list []noted
	for rows.Next() {
		var r noted
		var manual int
		if rows.Scan(&r.conn, &r.agent, &r.at, &r.name, &r.gen, &r.manager, &r.device, &manual) == nil {
			r.manual = manual != 0
			list = append(list, r)
		}
	}
	rows.Close()
	// Every change to a note names it by its whole identity
	const which = `connection_id = ? AND agent_id = ? AND registered_ms = ? AND agent_name = ? AND conn_gen = ? AND manager = ?`
	id := func(r noted) []any { return []any{r.conn, r.agent, r.at, r.name, r.gen, r.manager} }
	done := func(r noted) {
		_, _ = s.o.DB.Exec(ctx, `DELETE FROM wazuh_removals WHERE `+which, id(r)...)
		_, _ = s.o.DB.Exec(ctx, `DELETE FROM wazuh_registrations WHERE connection_id = ? AND agent_id = ? AND registered_ms = ? AND agent_name = ?`,
			r.conn, r.agent, r.at, r.name)
	}
	manual := func(r noted) {
		_, _ = s.o.DB.Exec(ctx, `UPDATE wazuh_removals SET manual = 1 WHERE `+which, id(r)...)
		_, _ = s.o.DB.Exec(ctx, `DELETE FROM wazuh_registrations WHERE connection_id = ? AND agent_id = ? AND registered_ms = ? AND agent_name = ?`,
			r.conn, r.agent, r.at, r.name)
	}
	for _, r := range list {
		c, err := loadConnection(ctx, s.o.DB, r.conn)
		if errors.Is(err, ErrNotFound) {
			done(r)
			continue
		}
		if err != nil || !c.Enabled || s.orgMissing(ctx, c) {
			continue
		}
		samePlace := c.InventoryGen == r.gen && c.ClusterName == r.manager
		if !samePlace || r.at == 0 || r.name == "" {
			// Not provably NeoDesk's on this manager: listed, never
			// deleted, and nothing to read back where it was made
			if !r.manual {
				manual(r)
			}
			continue
		}
		cl, err := s.clientFor(c)
		if err != nil {
			continue
		}
		// Nothing is removed on a version NeoDesk doesn't support: the
		// note waits
		if info, err := cl.Info(ctx); err != nil || cl.Supported(info.Version) != "" {
			continue
		}
		a, err := readRegistration(ctx, cl, r.agent)
		switch {
		case err != nil:
			if !r.manual {
				manual(r)
			}
			continue
		case a == nil || a.RegisteredMS != r.at || a.Name != r.name:
			// Gone, or the id belongs to another registration now
			done(r)
			continue
		case r.manual:
			// Still there: the admin removes it
			continue
		}
		if err := cl.RemoveAgent(ctx, r.agent); err != nil {
			manual(r)
			continue
		}
		done(r)
	}
}

// agentResult is what NeoDesk reads of a wazuh_agent run's result.
type agentResult struct {
	Code    string   `json:"code"`
	Output  string   `json:"output"`
	Changes []string `json:"changes"`
	Report  struct {
		// Installed and Managed are nil when the report doesn't say
		Installed *bool  `json:"installed"`
		Managed   *bool  `json:"managed"`
		AgentID   string `json:"agent_id"`
		KeyFP     string `json:"key_fp"`
		Version   string `json:"version"`
		State     string `json:"state"`
	} `json:"wazuh_agent"`
}

// resultCodes are the codes a run's result may name (docs/wazuh-agent-job.md).
var resultCodes = map[string]bool{"invalid_job": true, "unsupported_action": true, "no_package": true, "package_newer_than_manager": true,
	"agent_newer_than_manager": true, "agent_not_managed": true, "agent_managed_elsewhere": true, "enrolment_missing": true,
	"download_failed": true, "download_too_large": true, "hash_mismatch": true, "install_failed": true, "config_failed": true,
	"keys_failed": true, "service_failed": true, "not_connected": true, "version_unreadable": true, "agent_folder_unsafe": true,
	"not_elevated": true, "unsupported_os": true, "file_changed": true, "block_changed": true, "rollback_failed": true, "unsupported_type": true, "support_agent_restricted": true, "interrupted": true,
	"result_lost": true, "uninstall_failed": true, "agent_missing": true, "busy": true}

// RunNotPickedUp is RunAnswered's status of a run that timed out before
// its device started it: a device that sleeps, not a failed install.
const RunNotPickedUp = "not_picked_up"

const notPickedUpText = "The device did not take the task within a day."

// RunAnswered takes a device's answer to its wazuh_agent run and the
// run's end by a cancel or a timeout. status is the run's state after it
// (db.FleetRun*, or RunNotPickedUp). A success that names the agent and the fingerprint of
// the key NeoDesk issued confirms it: the key goes and the job is
// installed. Every other end ends the job.
func (s *Service) RunAnswered(ctx context.Context, deviceID string, runID int64, status string, result json.RawMessage) {
	if status == "running" || status == "pending" {
		return
	}
	j, err := scanJob(s.o.DB.QueryRow(ctx, `SELECT `+jobColumns+` FROM wazuh_agent_jobs WHERE run_id = ? AND device_id = ?`, runID, deviceID))
	if err != nil || !j.running() {
		return
	}
	var r agentResult
	_ = json.Unmarshal(result, &r)
	if !resultCodes[r.Code] {
		r.Code = ""
	}
	if _, ok := ParseVersion(r.Report.Version); !ok {
		r.Report.Version = ""
	}
	// The registration it confirms, while no removal waits for it
	var fp string
	_ = s.o.DB.QueryRow(ctx, `SELECT r.key_fp FROM wazuh_registrations r WHERE r.connection_id = ? AND r.agent_id = ? AND r.registered_ms = ?
		AND NOT EXISTS (SELECT 1 FROM wazuh_removals m WHERE m.connection_id = r.connection_id AND m.agent_id = r.agent_id AND m.registered_ms = r.registered_ms)`,
		j.ConnectionID, j.AgentID, j.RegisteredMS).Scan(&fp)
	message := cutText(r.Output, 500)
	if status != "success" {
		code := r.Code
		switch {
		case status == "cancelled":
			code, message = "cancelled", "The task was cancelled."
		case status == RunNotPickedUp:
			code, message = RunNotPickedUp, notPickedUpText
		case status == "timeout":
			code, message = "timeout", "The device did not finish the task in time."
		case code == "":
			code = "failed"
		}
		s.endJob(ctx, j.ConnectionID, deviceID, j.Ref, code, message)
		if code == "agent_not_managed" || code == "agent_managed_elsewhere" {
			_, _ = s.o.DB.Exec(ctx, `UPDATE wazuh_agent_jobs SET state = ? WHERE connection_id = ? AND device_id = ? AND ref = ?`,
				AgentUnmanaged, j.ConnectionID, deviceID, j.Ref)
		}
		return
	}
	// A late success for an install whose binding changed confirms
	// nothing: the install ends as it would have before delivery (W74).
	// The answer comes only once, so a failed read is tried again
	problem, err := s.bindingProblem(ctx, j, nil)
	if err != nil {
		problem, err = s.bindingProblem(ctx, j, nil)
	}
	if err != nil {
		logging.Logf("Wazuh", "the answer of device %s to its agent task could not be taken: %v", deviceID, err)
		return
	}
	if problem != "" {
		s.endJob(ctx, j.ConnectionID, deviceID, j.Ref, problem, "")
		return
	}
	if j.Action != ActionEnsure {
		s.actionAnswered(ctx, j, r, message)
		return
	}
	if r.Report.AgentID != j.AgentID || fp == "" || r.Report.KeyFP != fp {
		s.endJob(ctx, j.ConnectionID, deviceID, j.Ref, "not_confirmed", "The device's answer names another agent or key.")
		return
	}
	nowMS := s.o.Now().UnixMilli()
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := guardGen(ctx, tx, j.ConnectionID, j.ConnGen); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wazuh_enrolments WHERE connection_id = ? AND device_id = ?`, j.ConnectionID, deviceID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE wazuh_agent_jobs SET state = ?, code = '', message = ?, version = CASE WHEN ? <> '' THEN ? ELSE version END,
			updated_ms = ? WHERE connection_id = ? AND device_id = ? AND ref = ? AND state = ?`, AgentInstalled, message, r.Report.Version,
			r.Report.Version, nowMS, j.ConnectionID, deviceID, j.Ref, AgentInstalling)
		return err
	})
	if err != nil {
		return
	}
	s.auditJob(ctx, j.ConnectionID, deviceID, runID, "installed, waiting for Wazuh")
	s.syncSoon(j.ConnectionID)
}

func (s *Service) auditJob(ctx context.Context, connID, deviceID string, runID int64, outcome string) {
	if s.o.Audit == nil {
		return
	}
	label := connID
	c, err := loadConnection(ctx, s.o.DB, connID)
	if err == nil {
		label = Label(c)
	}
	s.o.Audit(ConnectionRefs(ctx, c, deviceID), "wazuh_agent_install_finished",
		fmt.Sprintf("%s: device %s, run %d: %s", label, deviceID, runID, outcome))
}

// syncSoon reads the connection's agents now, and once more when Wazuh
// has had the agent's first keepalive: the device's report links the
// agent, Wazuh's state says it connected.
func (s *Service) syncSoon(connID string) {
	if s.syncAfterAnswer != nil {
		s.syncAfterAnswer(connID)
		return
	}
	go func() {
		for i, wait := range []time.Duration{0, time.Minute} {
			if i > 0 {
				time.Sleep(wait)
			}
			sctx, cancel := context.WithTimeout(context.Background(), agentSyncDeadline)
			_, _ = s.SyncAgentsNow(sctx, connID)
			cancel()
		}
	}()
}

// cutText cuts text to max runes, without control characters but line
// breaks.
func cutText(text string, max int) string {
	text = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' || r == 0x7f {
			return -1
		}
		return r
	}, text)
	if r := []rune(text); len(r) > max {
		return string(r[:max]) + "…"
	}
	return text
}

// RunEnrolments is the job "wazuh enrolments": every five minutes it
// ends the jobs whose binding changed, whose key expired, that stayed
// queued too long or that no answer ended, and removes the noted
// registrations from Wazuh.
func (s *Service) RunEnrolments(ctx context.Context) {
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	for {
		s.sweepJobs(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Service) sweepJobs(ctx context.Context) {
	rows, err := s.o.DB.Query(ctx, `SELECT `+jobColumns+` FROM wazuh_agent_jobs WHERE state IN (?, ?, ?)`, jobReserved, jobRegistered, AgentInstalling)
	if err != nil {
		return
	}
	var jobs []*jobRow
	for rows.Next() {
		if j, err := scanJob(rows); err == nil {
			jobs = append(jobs, j)
		}
	}
	rows.Close()
	// Manage answers that wait for Wazuh are checked first and stay open
	waiting := s.confirmAdoptions(ctx)
	now := s.o.Now().UnixMilli()
	for _, j := range jobs {
		if waiting[j.ConnectionID+"/"+j.DeviceID] {
			continue
		}
		var expires int64
		_ = s.o.DB.QueryRow(ctx, `SELECT expires_ms FROM wazuh_enrolments WHERE connection_id = ? AND device_id = ? AND ref = ?`,
			j.ConnectionID, j.DeviceID, j.Ref).Scan(&expires)
		switch {
		case j.queueing() && now-j.RequestedMS >= queueLimit.Milliseconds():
			s.endJob(ctx, j.ConnectionID, j.DeviceID, j.Ref, "queue_failed", "")
		case now-j.RequestedMS >= jobCutoff.Milliseconds():
			s.endJob(ctx, j.ConnectionID, j.DeviceID, j.Ref, RunNotPickedUp, notPickedUpText)
		case j.State == AgentInstalling && expires != 0 && expires <= now:
			s.endJob(ctx, j.ConnectionID, j.DeviceID, j.Ref, RunNotPickedUp, notPickedUpText)
		default:
			if problem, err := s.bindingProblem(ctx, j, nil); err == nil && problem != "" {
				s.endJob(ctx, j.ConnectionID, j.DeviceID, j.Ref, problem, "")
			}
		}
	}
	s.processRemovals(ctx, "")
}

// jobView is the device's agent on one connection.
func (s *Service) jobView(ctx context.Context, c *Connection, deviceID string) (*AgentJobView, error) {
	views, err := s.agentStates(ctx, deviceID, map[string]*Connection{c.ID: c})
	if err != nil || len(views) == 0 {
		return nil, err
	}
	return &views[0], nil
}

// DeviceAgentStates is the device's agent on each connection that sees
// the device: the last install's state, else what Wazuh says of the
// linked agent, else missing.
func (s *Service) DeviceAgentStates(ctx context.Context, deviceID string) ([]AgentJobView, error) {
	all, err := listConnections(ctx, s.o.DB)
	if err != nil {
		return nil, err
	}
	conns := map[string]*Connection{}
	for _, c := range all {
		if !c.Enabled || s.showsNothing(ctx, c) {
			continue
		}
		if _, err := s.visibleDevice(ctx, c, deviceID); err != nil {
			continue
		}
		conns[c.ID] = c
	}
	return s.agentStates(ctx, deviceID, conns)
}

// agentStates: a job that waits or runs is installing, one that failed
// says why; a device's success is "installed" until a sync saw the agent
// connected after it; connected, disconnected and outdated come from
// Wazuh for an agent NeoDesk manages, and a linked agent it doesn't
// manage is unmanaged.
func (s *Service) agentStates(ctx context.Context, deviceID string, conns map[string]*Connection) ([]AgentJobView, error) {
	out := []AgentJobView{}
	former, err := s.formerAgent(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	for _, c := range sortedConnections(conns) {
		v := AgentJobView{ConnectionID: c.ID, ConnectionName: c.Name, State: AgentMissing, AgentsSync: c.Sync.Agents}
		j, err := loadJob(ctx, s.o.DB, c.ID, deviceID)
		if err != nil {
			return nil, err
		}
		if v.LeftInWazuh, err = leftRegistrations(ctx, s.o.DB, c.ID, deviceID); err != nil {
			return nil, err
		}
		if v.Rollout, err = deviceRollout(ctx, s.o.DB, c.ID, deviceID); err != nil {
			return nil, err
		}
		if j != nil {
			v.State, v.Code, v.Message, v.AgentID, v.Version = j.State, j.Code, j.Message, j.AgentID, j.Version
			v.TaskID, v.RunID, v.RequestedBy = j.TaskID, j.RunID, j.RequestedBy
			v.RequestedAt, v.UpdatedAt = httpx.MilliTime(j.RequestedMS), httpx.MilliTime(j.UpdatedMS)
			if j.queueing() {
				v.State = AgentInstalling
			}
			// Installed on the device, but the agent waits for its first
			// connection before NeoDesk puts it into the group (W100)
			if (j.State == AgentInstalling || j.State == AgentInstalled) && j.AgentID != "" && s.groupWaiting(ctx, c.ID, deviceID, j.AgentID) {
				v.State, v.Code, v.Message = AgentInstalling, CodeGroupPending, groupPendingMessage
			}
		}
		if j == nil || j.State == AgentInstalled {
			// The same proofs as the agent actions' (managedAgent); the view
			// writes nothing, so a report expires when the rollout or an
			// action next looks
			linked, err := loadAgents(ctx, s.o.DB, `connection_id = ? AND device_id = ? AND gone_ms = 0`, c.ID, deviceID)
			if err != nil {
				return nil, err
			}
			if len(linked) == 1 {
				a := linked[0]
				seenAfter := j == nil || (a.AgentID == j.AgentID && a.LastSeenMS >= j.UpdatedMS)
				v.AgentID = a.AgentID
				if a.Version != "" {
					v.Version = a.Version
				}
				// An agent NeoDesk doesn't manage (linked by hand, by a
				// suggestion or by its IP, W85) is offered to be managed,
				// never removed or upgraded: those would be refused
				managed := false
				if d, err := s.visibleDevice(ctx, c, deviceID); err == nil {
					managed = s.managedThrough(ctx, c, a, d)
				}
				switch {
				case !managed:
					v.State = AgentUnmanaged
				case !seenAfter:
				case a.Status == "active" && a.VersionNum > 0 && a.VersionNum < s.managerVersion(ctx, c):
					v.State = AgentOutdated
				case a.Status == "active":
					v.State = AgentConnected
				case j != nil && (a.Status == "pending" || a.Status == "never_connected"):
					// connecting: still the device's "installed"
				default:
					v.State = AgentDisconnected
				}
			}
		}
		switch v.State {
		case AgentMissing, AgentFailed, AgentRemoved:
			v.FormerServer = former != ""
		}
		if v.Upgrade, err = deviceUpgrade(ctx, s.o.DB, c.ID, deviceID, v.AgentID); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func sortedConnections(conns map[string]*Connection) []*Connection {
	out := make([]*Connection, 0, len(conns))
	for _, c := range conns {
		out = append(out, c)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].ID < out[j-1].ID; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
