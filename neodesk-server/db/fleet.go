package db

// Fleet tasks: resources the devices of an organization receive, tasks
// run on many devices, saved workflows and compliance results. The work
// goes to the devices as heartbeat telemetry commands (fleet.run,
// fleet.resources, fleet.compliance); these tables hold what was asked
// and what the devices answered.
//
// Both engines share one implementation (fleetStore) over a small backend
// that runs a statement on SQLite or PostgreSQL. Every time the store
// writes itself is RFC 3339 text in UTC, on both engines, so the rows read
// back the same and compare as text.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/anylist"
)

// ErrFleetNotFound is a fleet row that does not exist.
var ErrFleetNotFound = errors.New("fleet: not found")

// Run states of one device's part of a task run.
const (
	FleetRunPending     = "pending"
	FleetRunRunning     = "running"
	FleetRunSuccess     = "success"
	FleetRunFailed      = "failed"
	FleetRunTimeout     = "timeout"
	FleetRunUnsupported = "unsupported"
	// FleetRunSkipped is a device the run left out: it is outside the
	// device scope of the account the task runs for. The run's output
	// says why.
	FleetRunSkipped = "skipped"
	// FleetRunCancelled is a run someone cancelled before the device
	// answered: the device skips it, or its answer is not taken.
	FleetRunCancelled = "cancelled"
)

// FleetRunOutputMax is the most output a run keeps: the last 64 KiB.
const FleetRunOutputMax = 64 * 1024

// FleetResource is a printer, network drive, DNS, VPN or proxy setting the
// devices of an organization receive. Scope says which of them: all of
// the organization ("org"), the members of a device group ("group",
// ScopeValue its name or guid) or devices by id ("device", ScopeValue the
// ids).
type FleetResource struct {
	ID         int64      `json:"id"`
	OrgID      string     `json:"org_id"`
	Name       string     `json:"name"`
	Type       string     `json:"type"`
	Address    string     `json:"address"`
	Scope      string     `json:"scope"`
	ScopeValue string     `json:"scope_value"`
	Active     bool       `json:"active"`
	CreatedAt  httpx.Time `json:"created_at"`
	UpdatedAt  httpx.Time `json:"updated_at"`
}

// FleetResourceItem is one resource as a device gets it.
type FleetResourceItem struct {
	ID      int64  `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Address string `json:"address"`
}

// FleetResourceRevision is the revision of a device's resource list: the
// SHA-256 of its JSON with the items in id order.
func FleetResourceRevision(items []FleetResourceItem) string {
	sorted := append([]FleetResourceItem{}, items...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	raw, _ := json.Marshal(sorted)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// FleetEmptyRevision is the revision of the empty list. A device that
// never got a list has applied it.
var FleetEmptyRevision = FleetResourceRevision(nil)

// FleetDeviceResources is what the server sent a device of its resources
// and what the device applied.
type FleetDeviceResources struct {
	DeviceID string `json:"device_id"`
	// Sent is the revision of the last list queued, CommandID its command.
	Sent      string `json:"revision_sent"`
	CommandID int64  `json:"command_id"`
	// Applied is the revision the device last reported as applied.
	Applied string `json:"revision_applied"`
	// Status is "pending" while the device has not answered the last
	// list, "applied" or "failed" after.
	Status    string     `json:"status"`
	Items     string     `json:"items"` // the device's per-item answer, JSON
	UpdatedAt httpx.Time `json:"updated_at"`
	// Known are the resources the device may have in place, []FleetResourceItem
	// as JSON: the ones sent, and earlier ones it hasn't removed yet. A
	// resource that was deleted has its name only here.
	Known string `json:"-"`
	// Left are the ones it said it couldn't remove, []FleetResourceLeft as JSON.
	Left string `json:"-"`
}

// FleetResourceLeft is a resource a device could not remove, with the reason
// it gave.
type FleetResourceLeft struct {
	ID      int64  `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Message string `json:"message"`
}

// FleetTask is a job run on many devices, now, once at a time or on a
// cron schedule.
type FleetTask struct {
	ID    int64  `json:"id"`
	OrgID string `json:"org_id"`
	Name  string `json:"name"`
	Type  string `json:"type"`
	// Targets is the text the devices were entered as.
	Targets       string     `json:"targets"`
	ScheduleType  string     `json:"schedule_type"`
	ScheduleValue string     `json:"schedule_value"`
	Script        string     `json:"script"`
	Retries       int        `json:"retries"`
	Timeout       int        `json:"timeout_seconds"`
	Status        string     `json:"status"`
	CreatedBy     string     `json:"created_by"`
	CreatedAt     httpx.Time `json:"created_at"`
	UpdatedAt     httpx.Time `json:"updated_at"`
	LastRun       string     `json:"last_run"`
	NextRun       string     `json:"next_run"`
	// UpdatedBy is who changed the task last, "" when nobody has since it
	// was made. The task runs within that account's device scope, else
	// within its creator's.
	UpdatedBy string `json:"-"`
	// Batch counts the task's runs: its runs on the devices carry the
	// number of the run they belong to.
	Batch      int   `json:"batch"`
	WorkflowID int64 `json:"workflow_id,omitempty"`
	// HoldAlerts: every run of the task, whatever started it, holds the
	// alerts of its devices with a maintenance window the console opens
	// (#618). HoldGraceMin is the window's grace time in minutes, nil for
	// the console's default.
	HoldAlerts   bool `json:"hold_alerts,omitempty"`
	HoldGraceMin *int `json:"hold_grace_minutes,omitempty"`
	// Counts are the states of the devices in the last run (list reads).
	Counts map[string]int `json:"counts,omitempty"`
}

// FleetRun is one device's part of one run of a task.
type FleetRun struct {
	ID         int64      `json:"id"`
	TaskID     int64      `json:"task_id"`
	Batch      int        `json:"batch"`
	DeviceID   string     `json:"device_id"`
	CommandID  int64      `json:"command_id"`
	Attempt    int        `json:"attempt"`
	Status     string     `json:"status"`
	ExitCode   *int64     `json:"exit_code"`
	Output     string     `json:"output"`
	StartedAt  httpx.Time `json:"started_at"`
	FinishedAt httpx.Time `json:"finished_at"`
	CreatedAt  httpx.Time `json:"created_at"`
	UpdatedAt  httpx.Time `json:"updated_at"`
	// TaskType and ScriptSHA256 are what the attempt sent, noted when it
	// was dispatched: an edit of the task afterwards doesn't change them.
	TaskType     string `json:"-"`
	ScriptSHA256 string `json:"-"`
}

// Open reports whether the run still waits for the device.
func (r *FleetRun) Open() bool {
	return r.Status == FleetRunPending || r.Status == FleetRunRunning
}

// FleetTaskFilter narrows ListFleetTasks; empty fields match all.
type FleetTaskFilter struct {
	OrgID    string
	Status   string
	DeviceID string
}

// FleetWorkflow is a saved workflow: its steps and their connections as
// the builder saves them (JSON lists).
type FleetWorkflow struct {
	ID          int64      `json:"id"`
	OrgID       string     `json:"org_id"`
	Name        string     `json:"name"`
	Nodes       string     `json:"nodes"`
	Connections string     `json:"connections"`
	CreatedBy   string     `json:"created_by"`
	CreatedAt   httpx.Time `json:"created_at"`
	UpdatedAt   httpx.Time `json:"updated_at"`
	// UpdatedBy is who changed the workflow last ("" for nobody yet), as
	// on a task
	UpdatedBy string `json:"-"`
}

// FleetWorkflowRun is one execution (or dry run) of a workflow.
type FleetWorkflowRun struct {
	ID         int64      `json:"id"`
	WorkflowID int64      `json:"workflow_id"`
	DryRun     bool       `json:"dry_run"`
	Status     string     `json:"status"`
	Output     string     `json:"output"`
	TaskIDs    string     `json:"task_ids"` // JSON list
	StartedBy  string     `json:"started_by"`
	CreatedAt  httpx.Time `json:"created_at"`
	// TriggerID, DeviceID and EventID are set for a run an event trigger
	// started: the trigger step, the device the event is about and the
	// event's id. A workflow has one run per trigger and event.
	TriggerID string `json:"trigger_id,omitempty"`
	DeviceID  string `json:"device_id,omitempty"`
	EventID   string `json:"event_id,omitempty"`
}

// ErrFleetRunExists is an event run that was started before: the same
// workflow, trigger and event.
var ErrFleetRunExists = errors.New("this event started the trigger before")

// ErrFleetTaskStarted is a task that was started, or deleted, since the
// caller read it.
var ErrFleetTaskStarted = errors.New("the task was started by somebody else at the same moment")

// FleetCompliance is a device's last compliance scan.
type FleetCompliance struct {
	DeviceID string `json:"device_id"`
	// Score is passed checks / all checks * 100, Issues the failed checks.
	Score    int    `json:"score"`
	Issues   int    `json:"issues"`
	Checks   string `json:"checks"`   // JSON list
	Software string `json:"software"` // JSON list
	LastScan string `json:"last_scan"`
	// CommandID and RequestedAt are the last scan asked for.
	CommandID   int64      `json:"command_id"`
	RequestedAt httpx.Time `json:"requested_at"`
	Remediate   bool       `json:"remediate"`
	Status      string     `json:"status"` // pending, ok, error
}

// FleetStore keeps the fleet tables. Both engines give one (Fleet).
type FleetStore interface {
	ListFleetResources(orgID string) ([]*FleetResource, error)
	GetFleetResource(orgID string, id int64) (*FleetResource, error)
	CreateFleetResource(r *FleetResource) error
	UpdateFleetResource(r *FleetResource) error
	DeleteFleetResource(orgID string, id int64) error

	GetFleetDeviceResources(deviceID string) (*FleetDeviceResources, error)
	ListFleetDeviceResources(deviceIDs []string) (map[string]*FleetDeviceResources, error)
	// SaveFleetResourcesSent notes that revision went to the device with
	// commandID; the device has not answered it yet.
	SaveFleetResourcesSent(deviceID, revision string, commandID int64) error
	// SaveFleetResourcesResult stores the device's answer to commandID:
	// applied says whether it applied revision. An answer to another
	// command than the last one sent changes nothing.
	SaveFleetResourcesResult(deviceID string, commandID int64, applied bool, revision, items string) error
	// SaveFleetResourcesDeferred stores a temporary failure of commandID
	// (such as a user-scoped drive while nobody is signed in) so the next
	// heartbeat sync tries the same revision again.
	SaveFleetResourcesDeferred(deviceID string, commandID int64, items string) error
	SaveFleetResourcesLeft(deviceID string, commandID int64, known, left string) error
	// ForgetFleetResources makes the device's list go to it again: what it
	// has in place is no longer known, and an answer still on its way counts
	// for nothing. A device that was never sent a list stays without one.
	ForgetFleetResources(deviceID string) error
	// ForgetAllFleetResources is ForgetFleetResources for every device but
	// those that have an empty list in place.
	ForgetAllFleetResources() error

	CreateFleetTask(t *FleetTask) error
	UpdateFleetTask(t *FleetTask) error
	GetFleetTask(id int64) (*FleetTask, error)
	ListFleetTasks(f FleetTaskFilter) ([]*FleetTask, error)
	DeleteFleetTask(id int64) error
	// ListDueFleetTasks are the tasks whose next run is at now or before.
	ListDueFleetTasks(now time.Time) ([]*FleetTask, error)
	// RefreshFleetTaskStatus sets the task's status from its last run and
	// returns it.
	RefreshFleetTaskStatus(id int64) (string, error)

	// StartFleetRuns starts the run batch of the task, the one after its
	// last: it counts it, sets when the schedule runs the task again
	// (nextRun, "" never) and stores its device runs and its start's event,
	// all or none. ErrFleetTaskStarted when another start came first, in
	// any process.
	StartFleetRuns(taskID int64, batch int, nextRun string, runs []*FleetRun, started *FleetEvent) error
	// AdvanceFleetTaskNextRun updates next_run without advancing batch when
	// every target still has an open run from an earlier batch.
	AdvanceFleetTaskNextRun(taskID int64, batch int, nextRun string) error
	// QueueFleetAttempt atomically claims the run's next attempt, inserts
	// its telemetry command and links the command ID on the run. Returns
	// ErrFleetRunExists when another server already claimed it.
	QueueFleetAttempt(r *FleetRun, command, args string, expires time.Time) error
	UpdateFleetRun(r *FleetRun) error
	// FailFleetRun is UpdateFleetRun for an attempt that ends before its
	// device hears of it, with the event of its end.
	FailFleetRun(r *FleetRun, ended *FleetEvent) error
	// ProgressFleetRun writes a "running" answer of the run's command:
	// only while the run is open and still on that command and attempt,
	// and reports whether it did.
	ProgressFleetRun(r *FleetRun) (bool, error)
	// FinishFleetRun ends an open run (FinishFleetRun of fleetStore) and
	// stores the event of its end with it.
	FinishFleetRun(r *FleetRun, ended *FleetEvent) (bool, error)
	// ExpireFleetRun ends an open run as timed out only while its command
	// has neither an open lease nor a stored final answer.
	ExpireFleetRun(r *FleetRun, ended *FleetEvent) (bool, error)
	// DeleteFleetEvents deletes the events stored before a time that
	// nobody took (a server without a console), and answers how many.
	DeleteFleetEvents(before time.Time) (int64, error)
	GetFleetRunByCommand(deviceID string, commandID int64) (*FleetRun, error)
	// FleetResult returns the stored final status and JSON result of a
	// completed telemetry command, or empty strings when it has none yet.
	FleetResult(device string, id int64) (status, result string, err error)
	// ListFleetRuns are the device runs of one run of the task (batch 0:
	// the last one), in device order.
	ListFleetRuns(taskID int64, batch int) ([]*FleetRun, error)
	// ListOpenFleetRuns are the task's device runs that wait for their
	// device, of any of its runs.
	ListOpenFleetRuns(taskID int64) ([]*FleetRun, error)
	// LatestFleetRunFinished is the newest completion timestamp of any
	// closed run of the task across batches, or "" when none finished.
	LatestFleetRunFinished(taskID int64) (string, error)
	// ListStaleFleetRuns are the open runs whose command the device can no
	// longer answer: expired, closed without a result, or gone.
	ListStaleFleetRuns() ([]*FleetRun, error)

	CreateFleetWorkflow(w *FleetWorkflow) error
	UpdateFleetWorkflow(w *FleetWorkflow) error
	GetFleetWorkflow(id int64) (*FleetWorkflow, error)
	ListFleetWorkflows(orgID string) ([]*FleetWorkflow, error)
	DeleteFleetWorkflow(id int64) error
	AddFleetWorkflowRun(r *FleetWorkflowRun) error
	ListFleetWorkflowRuns(workflowID int64, limit int) ([]*FleetWorkflowRun, error)
	// ClaimFleetEventRun stores the run an event trigger starts before it
	// runs, with the status "running": ErrFleetRunExists when the same
	// workflow, trigger and event have one. over gets the trigger's runs
	// since a time with this one, for its device and for every device, those
	// of the status "limited" left out: a text it answers stores the run as
	// "limited" with that output instead. The claims of a workflow wait for
	// each other, in every process, so the limit holds under parallel
	// deliveries; an error stores nothing, and the event can be tried again.
	ClaimFleetEventRun(r *FleetWorkflowRun, since time.Time, over func(device, all int) string) error
	// FinishFleetEventRun stores a claimed run's status, output and tasks.
	FinishFleetEventRun(r *FleetWorkflowRun) error
	// DeleteLimitedFleetRuns deletes the "limited" rows of event runs made
	// before a time, and answers how many.
	DeleteLimitedFleetRuns(before time.Time) (int64, error)

	GetFleetCompliance(deviceID string) (*FleetCompliance, error)
	ListFleetCompliance(deviceIDs []string) (map[string]*FleetCompliance, error)
	SaveFleetComplianceRequest(deviceID string, commandID int64, remediate bool) error
	// SaveFleetComplianceResult stores the scan the device answered
	// commandID with. An answer to another command changes nothing.
	SaveFleetComplianceResult(c *FleetCompliance) error
	// SaveFleetSoftware stores the programs (a JSON list) a device reported
	// outside a scan. The last scan and an open one stay as they are.
	SaveFleetSoftware(deviceID, software string) error
}

// Compile-time checks: both engines give a FleetStore.
var (
	_ FleetStore = (*fleetStore)(nil)
)

// Fleet returns the fleet tables of the SQLite database.
func (s *SQLiteDB) Fleet() FleetStore { return &fleetStore{b: sqliteFleet{s}, now: time.Now} }

// Fleet returns the fleet tables of the PostgreSQL database.
func (pg *PostgresDB) Fleet() FleetStore { return &fleetStore{b: pgFleet{pg}, now: time.Now} }

// fleetSchema is the fleet tables, with serial the id column of the engine.
func fleetSchema(serial, bigint string) []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS fleet_resources (
			id ` + serial + `,
			org_id TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			type TEXT NOT NULL DEFAULT '',
			address TEXT NOT NULL DEFAULT '',
			scope TEXT NOT NULL DEFAULT 'org',
			scope_value TEXT NOT NULL DEFAULT '',
			active ` + bigint + ` NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fleet_resources_org ON fleet_resources(org_id)`,
		`CREATE TABLE IF NOT EXISTS fleet_device_resources (
			device_id TEXT PRIMARY KEY,
			revision_sent TEXT NOT NULL DEFAULT '',
			command_id ` + bigint + ` NOT NULL DEFAULT 0,
			revision_applied TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT '',
			items TEXT NOT NULL DEFAULT '[]',
			updated_at TEXT NOT NULL DEFAULT '',
			known_items TEXT NOT NULL DEFAULT '[]',
			left_items TEXT NOT NULL DEFAULT '[]'
		)`,
		`CREATE TABLE IF NOT EXISTS fleet_tasks (
			id ` + serial + `,
			org_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL DEFAULT '',
			type TEXT NOT NULL DEFAULT '',
			targets TEXT NOT NULL DEFAULT '',
			schedule_type TEXT NOT NULL DEFAULT 'immediate',
			schedule_value TEXT NOT NULL DEFAULT '',
			script TEXT NOT NULL DEFAULT '',
			retries ` + bigint + ` NOT NULL DEFAULT 0,
			timeout ` + bigint + ` NOT NULL DEFAULT 300,
			status TEXT NOT NULL DEFAULT 'pending',
			created_by TEXT NOT NULL DEFAULT '',
			updated_by TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT '',
			last_run TEXT NOT NULL DEFAULT '',
			next_run TEXT NOT NULL DEFAULT '',
			batch ` + bigint + ` NOT NULL DEFAULT 0,
			workflow_id ` + bigint + ` NOT NULL DEFAULT 0,
			hold_alerts ` + bigint + ` NOT NULL DEFAULT 0,
			hold_grace_min ` + bigint + ` NOT NULL DEFAULT -1
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fleet_tasks_next_run ON fleet_tasks(next_run)`,
		`CREATE TABLE IF NOT EXISTS fleet_task_runs (
			id ` + serial + `,
			task_id ` + bigint + ` NOT NULL,
			batch ` + bigint + ` NOT NULL DEFAULT 1,
			device_id TEXT NOT NULL,
			command_id ` + bigint + ` NOT NULL DEFAULT 0,
			attempt ` + bigint + ` NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'pending',
			exit_code ` + bigint + `,
			output TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL DEFAULT '',
			finished_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT '',
			task_type TEXT NOT NULL DEFAULT '',
			script_sha256 TEXT NOT NULL DEFAULT ''
		)`,
		// The events of runs until the integrations take them (FleetEvent)
		`CREATE TABLE IF NOT EXISTS fleet_run_events (
			id ` + serial + `,
			type TEXT NOT NULL,
			data TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fleet_task_runs_task ON fleet_task_runs(task_id, batch)`,
		`CREATE INDEX IF NOT EXISTS idx_fleet_task_runs_command ON fleet_task_runs(device_id, command_id)`,
		`CREATE INDEX IF NOT EXISTS idx_fleet_open_runs ON fleet_task_runs(id) WHERE status IN ('pending', 'running')`,
		`CREATE TABLE IF NOT EXISTS fleet_workflows (
			id ` + serial + `,
			org_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL DEFAULT '',
			nodes TEXT NOT NULL DEFAULT '[]',
			connections TEXT NOT NULL DEFAULT '[]',
			created_by TEXT NOT NULL DEFAULT '',
			updated_by TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS fleet_workflow_runs (
			id ` + serial + `,
			workflow_id ` + bigint + ` NOT NULL,
			dry_run ` + bigint + ` NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT '',
			output TEXT NOT NULL DEFAULT '',
			task_ids TEXT NOT NULL DEFAULT '[]',
			started_by TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			trigger_id TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL DEFAULT '',
			event_id TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fleet_workflow_runs_workflow ON fleet_workflow_runs(workflow_id)`,
		`CREATE TABLE IF NOT EXISTS fleet_compliance (
			device_id TEXT PRIMARY KEY,
			score ` + bigint + ` NOT NULL DEFAULT 0,
			issues ` + bigint + ` NOT NULL DEFAULT 0,
			checks TEXT NOT NULL DEFAULT '[]',
			software TEXT NOT NULL DEFAULT '[]',
			last_scan TEXT NOT NULL DEFAULT '',
			command_id ` + bigint + ` NOT NULL DEFAULT 0,
			requested_at TEXT NOT NULL DEFAULT '',
			remediate ` + bigint + ` NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT ''
		)`,
	}
}

// fleetBackend runs the store's statements on one engine. Statements are
// written with ? placeholders.
type fleetBackend interface {
	// tx runs fn in one transaction: all of its statements or none.
	tx(fn func(b fleetBackend) error) error
	exec(query string, args ...any) (int64, error)
	insert(query string, args ...any) (int64, error) // query answers one number: RETURNING id, or a count
	each(query string, args []any, row func(scan func(dest ...any) error) error) error
	// openCommand is the condition on device_telemetry_commands c that
	// the command still takes an answer.
	openCommand() string
	// nowSQL is the engine's current time for device_telemetry_commands.
	nowSQL() string
}

type sqliteFleet struct{ s *SQLiteDB }

func (b sqliteFleet) exec(query string, args ...any) (int64, error) {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	res, err := b.s.db.Exec(query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (b sqliteFleet) insert(query string, args ...any) (int64, error) {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	var id int64
	err := b.s.db.QueryRow(query, args...).Scan(&id)
	return id, err
}

func (b sqliteFleet) each(query string, args []any, row func(scan func(dest ...any) error) error) error {
	b.s.mu.RLock()
	defer b.s.mu.RUnlock()
	rows, err := b.s.db.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := row(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (sqliteFleet) nowSQL() string { return `datetime('now')` }

func (sqliteFleet) openCommand() string {
	return `c.status IN ('pending', 'running') AND (c.expires_at = '' OR c.expires_at > datetime('now'))`
}

func (b sqliteFleet) tx(fn func(fleetBackend) error) error {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	tx, err := b.s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(sqliteFleetTx{sqliteFleet: b, sql: tx}); err != nil {
		return err
	}
	return tx.Commit()
}

// sqliteFleetTx is sqliteFleet within a transaction, which holds the lock.
type sqliteFleetTx struct {
	sqliteFleet
	sql *sql.Tx
}

func (b sqliteFleetTx) exec(query string, args ...any) (int64, error) {
	res, err := b.sql.Exec(query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (b sqliteFleetTx) insert(query string, args ...any) (int64, error) {
	var id int64
	err := b.sql.QueryRow(query, args...).Scan(&id)
	return id, err
}

func (b sqliteFleetTx) each(string, []any, func(func(dest ...any) error) error) error {
	return errFleetTxReads
}

func (b sqliteFleetTx) tx(fn func(fleetBackend) error) error { return fn(b) }

// errFleetTxReads refuses a list read in a transaction: none needs one.
var errFleetTxReads = errors.New("fleet: no list is read in a transaction")

type pgFleet struct{ pg *PostgresDB }

func (b pgFleet) tx(fn func(fleetBackend) error) error {
	tx, err := b.pg.pool.Begin(b.pg.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(b.pg.ctx) }()
	if err := fn(pgFleetTx{pgFleet: b, pgx: tx}); err != nil {
		return err
	}
	return tx.Commit(b.pg.ctx)
}

// pgFleetTx is pgFleet within a transaction.
type pgFleetTx struct {
	pgFleet
	pgx pgx.Tx
}

func (b pgFleetTx) exec(query string, args ...any) (int64, error) {
	tag, err := b.pgx.Exec(b.pg.ctx, rebind(query), args...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (b pgFleetTx) insert(query string, args ...any) (int64, error) {
	var id int64
	err := b.pgx.QueryRow(b.pg.ctx, rebind(query), args...).Scan(&id)
	return id, err
}

func (b pgFleetTx) each(string, []any, func(func(dest ...any) error) error) error {
	return errFleetTxReads
}

func (b pgFleetTx) tx(fn func(fleetBackend) error) error { return fn(b) }

// rebind turns ? placeholders into $1, $2, ...
func rebind(query string) string {
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (b pgFleet) exec(query string, args ...any) (int64, error) {
	tag, err := b.pg.pool.Exec(b.pg.ctx, rebind(query), args...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (b pgFleet) insert(query string, args ...any) (int64, error) {
	var id int64
	err := b.pg.pool.QueryRow(b.pg.ctx, rebind(query), args...).Scan(&id)
	return id, err
}

func (b pgFleet) each(query string, args []any, row func(scan func(dest ...any) error) error) error {
	rows, err := b.pg.pool.Query(b.pg.ctx, rebind(query), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := row(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (pgFleet) nowSQL() string { return `NOW()` }

func (pgFleet) openCommand() string {
	return `c.status IN ('pending', 'running') AND c.expires_at > NOW()`
}

type fleetStore struct {
	b   fleetBackend
	now func() time.Time
}

func (f *fleetStore) stamp() string { return f.now().UTC().Format(time.RFC3339) }

func boolInt(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

// inList is "?, ?, ?" for n values.
func inList(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// limitOr is a list's limit, fallback for one that is missing or above most.
func limitOr(limit, fallback, most int) int {
	if limit <= 0 || limit > most {
		return fallback
	}
	return limit
}

func stringArgs(values []string) []any { return anylist.Of(values) }

// ── Resources ──────────────────────────────────────────────────────────

const fleetResourceColumns = `id, org_id, name, type, address, scope, scope_value, active, created_at, updated_at`

func scanFleetResource(scan func(dest ...any) error) (*FleetResource, error) {
	r := &FleetResource{}
	var active int64
	if err := scan(&r.ID, &r.OrgID, &r.Name, &r.Type, &r.Address, &r.Scope, &r.ScopeValue, &active, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	r.Active = active != 0
	return r, nil
}

func (f *fleetStore) ListFleetResources(orgID string) ([]*FleetResource, error) {
	out := []*FleetResource{}
	err := f.b.each(`SELECT `+fleetResourceColumns+` FROM fleet_resources WHERE org_id = ? ORDER BY id`, []any{orgID},
		func(scan func(dest ...any) error) error {
			r, err := scanFleetResource(scan)
			if err == nil {
				out = append(out, r)
			}
			return err
		})
	return out, err
}

func (f *fleetStore) GetFleetResource(orgID string, id int64) (*FleetResource, error) {
	var found *FleetResource
	err := f.b.each(`SELECT `+fleetResourceColumns+` FROM fleet_resources WHERE org_id = ? AND id = ?`, []any{orgID, id},
		func(scan func(dest ...any) error) error {
			r, err := scanFleetResource(scan)
			found = r
			return err
		})
	if err == nil && found == nil {
		err = ErrFleetNotFound
	}
	return found, err
}

func (f *fleetStore) CreateFleetResource(r *FleetResource) error {
	now := f.stamp()
	r.CreatedAt, r.UpdatedAt = httpx.StoredTime(now), httpx.StoredTime(now)
	id, err := f.b.insert(`INSERT INTO fleet_resources (org_id, name, type, address, scope, scope_value, active, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		r.OrgID, r.Name, r.Type, r.Address, r.Scope, r.ScopeValue, boolInt(r.Active), now, now)
	r.ID = id
	return err
}

func (f *fleetStore) UpdateFleetResource(r *FleetResource) error {
	r.UpdatedAt = httpx.StoredTime(f.stamp())
	n, err := f.b.exec(`UPDATE fleet_resources SET name = ?, type = ?, address = ?, scope = ?, scope_value = ?, active = ?, updated_at = ?
		WHERE org_id = ? AND id = ?`,
		r.Name, r.Type, r.Address, r.Scope, r.ScopeValue, boolInt(r.Active), rfc3339Text(r.UpdatedAt), r.OrgID, r.ID)
	if err == nil && n == 0 {
		err = ErrFleetNotFound
	}
	return err
}

func (f *fleetStore) DeleteFleetResource(orgID string, id int64) error {
	n, err := f.b.exec(`DELETE FROM fleet_resources WHERE org_id = ? AND id = ?`, orgID, id)
	if err == nil && n == 0 {
		err = ErrFleetNotFound
	}
	return err
}

const fleetDeviceColumns = `device_id, revision_sent, command_id, revision_applied, status, items, updated_at, known_items, left_items`

func scanFleetDevice(scan func(dest ...any) error) (*FleetDeviceResources, error) {
	d := &FleetDeviceResources{}
	err := scan(&d.DeviceID, &d.Sent, &d.CommandID, &d.Applied, &d.Status, &d.Items, &d.UpdatedAt, &d.Known, &d.Left)
	return d, err
}

func (f *fleetStore) GetFleetDeviceResources(deviceID string) (*FleetDeviceResources, error) {
	var found *FleetDeviceResources
	err := f.b.each(`SELECT `+fleetDeviceColumns+` FROM fleet_device_resources WHERE device_id = ?`, []any{deviceID},
		func(scan func(dest ...any) error) error {
			d, err := scanFleetDevice(scan)
			found = d
			return err
		})
	return found, err
}

func (f *fleetStore) ListFleetDeviceResources(deviceIDs []string) (map[string]*FleetDeviceResources, error) {
	out := map[string]*FleetDeviceResources{}
	if len(deviceIDs) == 0 {
		return out, nil
	}
	err := f.b.each(`SELECT `+fleetDeviceColumns+` FROM fleet_device_resources WHERE device_id IN (`+inList(len(deviceIDs))+`)`,
		stringArgs(deviceIDs), func(scan func(dest ...any) error) error {
			d, err := scanFleetDevice(scan)
			if err == nil {
				out[d.DeviceID] = d
			}
			return err
		})
	return out, err
}

func (f *fleetStore) SaveFleetResourcesSent(deviceID, revision string, commandID int64) error {
	_, err := f.b.exec(`INSERT INTO fleet_device_resources (device_id, revision_sent, command_id, status, updated_at)
		VALUES (?, ?, ?, 'pending', ?)
		ON CONFLICT (device_id) DO UPDATE SET revision_sent = excluded.revision_sent, command_id = excluded.command_id,
			status = 'pending', updated_at = excluded.updated_at`,
		deviceID, revision, commandID, f.stamp())
	return err
}

func (f *fleetStore) SaveFleetResourcesResult(deviceID string, commandID int64, applied bool, revision, items string) error {
	if items == "" {
		items = "[]"
	}
	if applied {
		_, err := f.b.exec(`UPDATE fleet_device_resources SET revision_applied = ?, status = 'applied', items = ?, updated_at = ?
			WHERE device_id = ? AND command_id = ?`, revision, items, f.stamp(), deviceID, commandID)
		return err
	}
	_, err := f.b.exec(`UPDATE fleet_device_resources SET status = 'failed', items = ?, updated_at = ?
		WHERE device_id = ? AND command_id = ?`, items, f.stamp(), deviceID, commandID)
	return err
}

// SaveFleetResourcesLeft writes Known and Left beside the state of a command.
func (f *fleetStore) SaveFleetResourcesLeft(deviceID string, commandID int64, known, left string) error {
	_, err := f.b.exec(`UPDATE fleet_device_resources SET known_items = ?, left_items = ? WHERE device_id = ? AND command_id = ?`,
		known, left, deviceID, commandID)
	return err
}

func (f *fleetStore) SaveFleetResourcesDeferred(deviceID string, commandID int64, items string) error {
	if items == "" {
		items = "[]"
	}
	_, err := f.b.exec(`UPDATE fleet_device_resources SET status = 'deferred', items = ?, updated_at = ?
		WHERE device_id = ? AND command_id = ?`, items, f.stamp(), deviceID, commandID)
	return err
}

// fleetResourcesForgotten leaves a row as if a list had been sent whose
// command is gone, so the next look at the device sends the current one, an
// empty one too.
const fleetResourcesForgotten = `UPDATE fleet_device_resources
	SET revision_applied = '', command_id = 0, status = 'pending', items = '[]', updated_at = ?`

func (f *fleetStore) ForgetFleetResources(deviceID string) error {
	_, err := f.b.exec(fleetResourcesForgotten+` WHERE device_id = ?`, f.stamp(), deviceID)
	return err
}

func (f *fleetStore) ForgetAllFleetResources() error {
	_, err := f.b.exec(fleetResourcesForgotten+` WHERE NOT (status = 'applied' AND revision_applied = ?)`, f.stamp(), FleetEmptyRevision)
	return err
}

// ── Tasks ──────────────────────────────────────────────────────────────

const fleetTaskColumns = `id, org_id, name, type, targets, schedule_type, schedule_value, script, retries, timeout,
	status, created_by, updated_by, created_at, updated_at, last_run, next_run, batch, workflow_id, hold_alerts, hold_grace_min`

func scanFleetTask(scan func(dest ...any) error) (*FleetTask, error) {
	t := &FleetTask{}
	var retries, timeout, batch, hold, grace int64
	err := scan(&t.ID, &t.OrgID, &t.Name, &t.Type, &t.Targets, &t.ScheduleType, &t.ScheduleValue, &t.Script,
		&retries, &timeout, &t.Status, &t.CreatedBy, &t.UpdatedBy, &t.CreatedAt, &t.UpdatedAt, &t.LastRun, &t.NextRun, &batch, &t.WorkflowID,
		&hold, &grace)
	t.Retries, t.Timeout, t.Batch, t.HoldAlerts = int(retries), int(timeout), int(batch), hold != 0
	if t.HoldAlerts && grace >= 0 {
		g := int(grace)
		t.HoldGraceMin = &g
	}
	return t, err
}

// holdColumns are the hold_alerts and hold_grace_min values of a task.
func (t *FleetTask) holdColumns() (hold, grace int64) {
	grace = -1
	if !t.HoldAlerts {
		return 0, grace
	}
	if t.HoldGraceMin != nil {
		grace = int64(*t.HoldGraceMin)
	}
	return 1, grace
}

func (f *fleetStore) CreateFleetTask(t *FleetTask) error {
	now := f.stamp()
	t.CreatedAt, t.UpdatedAt = httpx.StoredTime(now), httpx.StoredTime(now)
	if t.Status == "" {
		t.Status = FleetRunPending
	}
	hold, grace := t.holdColumns()
	id, err := f.b.insert(`INSERT INTO fleet_tasks (org_id, name, type, targets, schedule_type, schedule_value, script, retries, timeout,
			status, created_by, updated_by, created_at, updated_at, last_run, next_run, batch, workflow_id, hold_alerts, hold_grace_min)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, 0, ?, ?, ?) RETURNING id`,
		t.OrgID, t.Name, t.Type, t.Targets, t.ScheduleType, t.ScheduleValue, t.Script, int64(t.Retries), int64(t.Timeout),
		t.Status, t.CreatedBy, t.UpdatedBy, now, now, t.NextRun, t.WorkflowID, hold, grace)
	t.ID = id
	return err
}

func (f *fleetStore) UpdateFleetTask(t *FleetTask) error {
	t.UpdatedAt = httpx.StoredTime(f.stamp())
	hold, grace := t.holdColumns()
	n, err := f.b.exec(`UPDATE fleet_tasks SET org_id = ?, name = ?, type = ?, targets = ?, schedule_type = ?, schedule_value = ?, script = ?,
			retries = ?, timeout = ?, next_run = ?, updated_by = ?, updated_at = ?, hold_alerts = ?, hold_grace_min = ? WHERE id = ?`,
		t.OrgID, t.Name, t.Type, t.Targets, t.ScheduleType, t.ScheduleValue, t.Script, int64(t.Retries), int64(t.Timeout),
		t.NextRun, t.UpdatedBy, rfc3339Text(t.UpdatedAt), hold, grace, t.ID)
	if err == nil && n == 0 {
		err = ErrFleetNotFound
	}
	return err
}

func (f *fleetStore) GetFleetTask(id int64) (*FleetTask, error) {
	var found *FleetTask
	err := f.b.each(`SELECT `+fleetTaskColumns+` FROM fleet_tasks WHERE id = ?`, []any{id},
		func(scan func(dest ...any) error) error {
			t, err := scanFleetTask(scan)
			found = t
			return err
		})
	if err == nil && found == nil {
		err = ErrFleetNotFound
	}
	return found, err
}

func (f *fleetStore) ListFleetTasks(filter FleetTaskFilter) ([]*FleetTask, error) {
	query := `SELECT ` + fleetTaskColumns + ` FROM fleet_tasks WHERE 1 = 1`
	var args []any
	if filter.OrgID != "" {
		query += ` AND org_id = ?`
		args = append(args, filter.OrgID)
	}
	if filter.Status != "" {
		query += ` AND status = ?`
		args = append(args, filter.Status)
	}
	if filter.DeviceID != "" {
		query += ` AND EXISTS (SELECT 1 FROM fleet_task_runs r WHERE r.task_id = fleet_tasks.id AND r.device_id = ?)`
		args = append(args, filter.DeviceID)
	}
	query += ` ORDER BY id DESC`
	out := []*FleetTask{}
	byID := map[int64]*FleetTask{}
	err := f.b.each(query, args, func(scan func(dest ...any) error) error {
		t, err := scanFleetTask(scan)
		if err == nil {
			t.Counts = map[string]int{}
			out = append(out, t)
			byID[t.ID] = t
		}
		return err
	})
	if err != nil || len(out) == 0 {
		return out, err
	}
	err = f.b.each(`SELECT r.task_id, r.status, COUNT(*) FROM fleet_task_runs r
		JOIN fleet_tasks t ON t.id = r.task_id
		WHERE r.batch = t.batch OR r.status IN ('pending', 'running')
		GROUP BY r.task_id, r.status`, nil, func(scan func(dest ...any) error) error {
		var id, n int64
		var status string
		if err := scan(&id, &status, &n); err != nil {
			return err
		}
		if t := byID[id]; t != nil {
			t.Counts[status] = int(n)
		}
		return nil
	})
	return out, err
}

func (f *fleetStore) DeleteFleetTask(id int64) error {
	// The commands no device has picked up yet go with the task.
	if _, err := f.b.exec(`UPDATE device_telemetry_commands SET status = 'cancelled', completed_at = `+f.b.nowSQL()+`
		WHERE status = 'pending' AND id IN (SELECT command_id FROM fleet_task_runs WHERE task_id = ? AND status = 'pending')`, id); err != nil {
		return err
	}
	if _, err := f.b.exec(`DELETE FROM fleet_task_runs WHERE task_id = ?`, id); err != nil {
		return err
	}
	n, err := f.b.exec(`DELETE FROM fleet_tasks WHERE id = ?`, id)
	if err == nil && n == 0 {
		err = ErrFleetNotFound
	}
	return err
}

func (f *fleetStore) ListDueFleetTasks(now time.Time) ([]*FleetTask, error) {
	out := []*FleetTask{}
	err := f.b.each(`SELECT `+fleetTaskColumns+` FROM fleet_tasks WHERE next_run <> '' AND next_run <= ? ORDER BY next_run, id`,
		[]any{now.UTC().Format(time.RFC3339)}, func(scan func(dest ...any) error) error {
			t, err := scanFleetTask(scan)
			if err == nil {
				out = append(out, t)
			}
			return err
		})
	return out, err
}

// FleetTaskStatus is a task's status from the states of its last run:
// pending while no device has started or finished, running while some
// device has not finished, cancelled when the run was cancelled, failed
// when a device failed, timed out or could not run it, success when all
// succeeded. A task that has not run yet is pending.
func FleetTaskStatus(counts map[string]int) string {
	total, open := 0, 0
	for status, n := range counts {
		total += n
		if status == FleetRunPending || status == FleetRunRunning {
			open += n
		}
	}
	switch {
	case total == 0:
		return FleetRunPending
	case open > 0 && counts[FleetRunPending] == total:
		return FleetRunPending
	case open > 0:
		return FleetRunRunning
	case counts[FleetRunCancelled] > 0:
		return FleetRunCancelled
	case counts[FleetRunFailed]+counts[FleetRunTimeout]+counts[FleetRunUnsupported]+counts[FleetRunSkipped] > 0:
		return FleetRunFailed
	default:
		return FleetRunSuccess
	}
}

func (f *fleetStore) RefreshFleetTaskStatus(id int64) (string, error) {
	counts := map[string]int{}
	err := f.b.each(`SELECT r.status, COUNT(*) FROM fleet_task_runs r JOIN fleet_tasks t ON t.id = r.task_id
		WHERE r.task_id = ? AND (r.batch = t.batch OR r.status IN ('pending', 'running')) GROUP BY r.status`, []any{id}, func(scan func(dest ...any) error) error {
		var status string
		var n int64
		if err := scan(&status, &n); err != nil {
			return err
		}
		counts[status] = int(n)
		return nil
	})
	if err != nil {
		return "", err
	}
	status := FleetTaskStatus(counts)
	_, err = f.b.exec(`UPDATE fleet_tasks SET status = ? WHERE id = ?`, status, id)
	return status, err
}

const fleetRunColumns = `id, task_id, batch, device_id, command_id, attempt, status, exit_code, output, started_at, finished_at, created_at, updated_at,
	task_type, script_sha256`

func scanFleetRun(scan func(dest ...any) error) (*FleetRun, error) {
	r := &FleetRun{}
	var batch, attempt int64
	var exit sql.NullInt64
	err := scan(&r.ID, &r.TaskID, &batch, &r.DeviceID, &r.CommandID, &attempt, &r.Status, &exit, &r.Output,
		&r.StartedAt, &r.FinishedAt, &r.CreatedAt, &r.UpdatedAt, &r.TaskType, &r.ScriptSHA256)
	r.Batch, r.Attempt = int(batch), int(attempt)
	if exit.Valid {
		code := exit.Int64
		r.ExitCode = &code
	}
	return r, err
}

// cutOutput keeps the last FleetRunOutputMax bytes of output, on a rune
// boundary.
func cutOutput(output string) string {
	if len(output) <= FleetRunOutputMax {
		return output
	}
	cut := output[len(output)-FleetRunOutputMax:]
	for i := 0; i < 4 && i < len(cut); i++ {
		if b := cut[i]; b < 0x80 || b >= 0xC0 {
			return cut[i:]
		}
	}
	return cut
}

// FleetEvent is what the integrations hear of a fleet task's runs: a
// batch started (events.EventFleetTaskStarted), an attempt ended
// (events.EventFleetRunFinished), with the bus event's data. It is stored
// in fleet_run_events in the transaction that changes the runs, so none is
// lost when the server stops and none is told that didn't happen; the
// integrations' feed deletes it as it queues it. Its id orders a batch's
// start before its ends.
type FleetEvent struct {
	Type string
	Data map[string]string
}

func (f *fleetStore) addEvent(b fleetBackend, e *FleetEvent) error {
	if e == nil {
		return nil
	}
	data, err := json.Marshal(e.Data)
	if err != nil {
		return err
	}
	_, err = b.exec(`INSERT INTO fleet_run_events (type, data, created_at) VALUES (?, ?, ?)`, e.Type, string(data), f.now().UTC().Format(time.RFC3339Nano))
	return err
}

func (f *fleetStore) DeleteFleetEvents(before time.Time) (int64, error) {
	return f.b.exec(`DELETE FROM fleet_run_events WHERE created_at < ?`, before.UTC().Format(time.RFC3339Nano))
}

func (f *fleetStore) AdvanceFleetTaskNextRun(taskID int64, batch int, nextRun string) error {
	n, err := f.b.exec(`UPDATE fleet_tasks SET next_run = ? WHERE id = ? AND batch = ?`, nextRun, taskID, int64(batch))
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrFleetTaskStarted
	}
	return nil
}

func (f *fleetStore) StartFleetRuns(taskID int64, batch int, nextRun string, runs []*FleetRun, started *FleetEvent) error {
	return f.b.tx(func(b fleetBackend) error {
		now := f.stamp()
		n, err := b.exec(`UPDATE fleet_tasks SET batch = ?, last_run = ?, next_run = ?, status = 'pending', updated_at = ? WHERE id = ? AND batch = ?`,
			int64(batch), now, nextRun, now, taskID, int64(batch-1))
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrFleetTaskStarted
		}
		if err := f.addEvent(b, started); err != nil {
			return err
		}
		for _, r := range runs {
			if err := f.createRun(b, r); err != nil {
				return err
			}
		}
		return nil
	})
}

func (f *fleetStore) createRun(b fleetBackend, r *FleetRun) error {
	now := f.stamp()
	r.CreatedAt, r.UpdatedAt = httpx.StoredTime(now), httpx.StoredTime(now)
	if r.Status == "" {
		r.Status = FleetRunPending
	}
	if r.Attempt == 0 {
		r.Attempt = 1
	}
	r.Output = cutOutput(r.Output)
	id, err := b.insert(`INSERT INTO fleet_task_runs (task_id, batch, device_id, command_id, attempt, status, exit_code, output,
			started_at, finished_at, created_at, updated_at, task_type, script_sha256)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		r.TaskID, int64(r.Batch), r.DeviceID, r.CommandID, int64(r.Attempt), r.Status, r.ExitCode, r.Output,
		rfc3339Text(r.StartedAt), rfc3339Text(r.FinishedAt), now, now, r.TaskType, r.ScriptSHA256)
	r.ID = id
	return err
}

func (f *fleetStore) QueueFleetAttempt(r *FleetRun, command, args string, expires time.Time) error {
	return f.b.tx(func(b fleetBackend) error {
		// A retry gives way to a later run of the task on the device: a
		// start between the failure and its retry has sent it already
		want, condition := r.Attempt-1, `status IN ('failed', 'timeout') AND NOT EXISTS (
			SELECT 1 FROM fleet_task_runs later WHERE later.task_id = fleet_task_runs.task_id
			AND later.device_id = fleet_task_runs.device_id AND later.batch > fleet_task_runs.batch AND later.status <> 'skipped')`
		if r.Attempt == 1 {
			want, condition = 1, "status = 'pending' AND command_id = 0"
		}
		n, err := b.exec(`UPDATE fleet_task_runs SET status = 'pending', attempt = ?
			WHERE id = ? AND attempt = ? AND `+condition, int64(r.Attempt), r.ID, int64(want))
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrFleetRunExists
		}
		query := `INSERT INTO device_telemetry_commands (device_id, command, args, status, expires_at)
			VALUES (?, ?, ?::jsonb, 'pending', ?) RETURNING id`
		var until any = expires.UTC()
		if _, ok := b.(sqliteFleetTx); ok {
			query = `INSERT INTO device_telemetry_commands (device_id, command, args, status, expires_at)
				VALUES (?, ?, ?, 'pending', ?) RETURNING id`
			until = expires.UTC().Format("2006-01-02 15:04:05")
		}
		id, err := b.insert(query, r.DeviceID, command, args, until)
		if err != nil {
			return err
		}
		r.CommandID = id
		return f.updateRun(b, r)
	})
}

func (f *fleetStore) UpdateFleetRun(r *FleetRun) error { return f.updateRun(f.b, r) }

func (f *fleetStore) FailFleetRun(r *FleetRun, ended *FleetEvent) error {
	return f.b.tx(func(b fleetBackend) error {
		if err := f.updateRun(b, r); err != nil {
			return err
		}
		return f.addEvent(b, ended)
	})
}

func (f *fleetStore) updateRun(b fleetBackend, r *FleetRun) error {
	r.UpdatedAt = httpx.StoredTime(f.stamp())
	r.Output = cutOutput(r.Output)
	n, err := b.exec(`UPDATE fleet_task_runs SET command_id = ?, attempt = ?, status = ?, exit_code = ?, output = ?,
			started_at = ?, finished_at = ?, updated_at = ?, task_type = ?, script_sha256 = ? WHERE id = ?`,
		r.CommandID, int64(r.Attempt), r.Status, r.ExitCode, r.Output, rfc3339Text(r.StartedAt), rfc3339Text(r.FinishedAt),
		rfc3339Text(r.UpdatedAt), r.TaskType, r.ScriptSHA256, r.ID)
	if err == nil && n == 0 {
		err = ErrFleetNotFound
	}
	return err
}

// ProgressFleetRun writes a "running" answer only while the run is open
// (pending or running) and still on the command and attempt the answer
// is about: a late or repeated answer never reopens a run that ended.
func (f *fleetStore) ProgressFleetRun(r *FleetRun) (bool, error) {
	r.UpdatedAt = httpx.StoredTime(f.stamp())
	r.Output = cutOutput(r.Output)
	n, err := f.b.exec(`UPDATE fleet_task_runs SET status = ?, output = ?, started_at = ?, updated_at = ?
		WHERE id = ? AND command_id = ? AND attempt = ? AND status IN (?, ?)`,
		FleetRunRunning, r.Output, rfc3339Text(r.StartedAt), rfc3339Text(r.UpdatedAt),
		r.ID, r.CommandID, int64(r.Attempt), FleetRunPending, FleetRunRunning)
	return n > 0, err
}

// FinishFleetRun writes a run's end only while the run is open (pending or
// running) and reports whether it did: of an answer, a timeout and a
// cancel that race, one ends the run and stores its event, and the others
// change nothing.
func (f *fleetStore) FinishFleetRun(r *FleetRun, ended *FleetEvent) (done bool, err error) {
	r.UpdatedAt = httpx.StoredTime(f.stamp())
	r.Output = cutOutput(r.Output)
	err = f.b.tx(func(b fleetBackend) error {
		if done, err = f.finishRun(b, r); err != nil || !done {
			return err
		}
		return f.addEvent(b, ended)
	})
	return done && err == nil, err
}

func (f *fleetStore) finishRun(b fleetBackend, r *FleetRun) (bool, error) {
	n, err := b.exec(`UPDATE fleet_task_runs SET status = ?, exit_code = ?, output = ?, started_at = ?, finished_at = ?, updated_at = ?
		WHERE id = ? AND command_id = ? AND attempt = ? AND status IN (?, ?)`,
		r.Status, r.ExitCode, r.Output, rfc3339Text(r.StartedAt), rfc3339Text(r.FinishedAt), rfc3339Text(r.UpdatedAt),
		r.ID, r.CommandID, int64(r.Attempt), FleetRunPending, FleetRunRunning)
	return n > 0, err
}

func (f *fleetStore) ExpireFleetRun(r *FleetRun, ended *FleetEvent) (done bool, err error) {
	r.UpdatedAt = httpx.StoredTime(f.stamp())
	r.Output = cutOutput(r.Output)
	err = f.b.tx(func(b fleetBackend) error {
		n, err := b.exec(`UPDATE fleet_task_runs SET status = ?, exit_code = ?, output = ?, started_at = ?, finished_at = ?, updated_at = ?
			WHERE id = ? AND command_id = ? AND attempt = ? AND status IN (?, ?)
			AND NOT EXISTS (
				SELECT 1 FROM device_telemetry_commands c
				WHERE c.id = fleet_task_runs.command_id AND c.device_id = fleet_task_runs.device_id
				AND (`+f.b.openCommand()+` OR c.status NOT IN ('pending', 'running', 'cancelled'))
			)`,
			r.Status, r.ExitCode, r.Output, rfc3339Text(r.StartedAt), rfc3339Text(r.FinishedAt), rfc3339Text(r.UpdatedAt),
			r.ID, r.CommandID, int64(r.Attempt), FleetRunPending, FleetRunRunning)
		if err != nil || n == 0 {
			return err
		}
		done = true
		return f.addEvent(b, ended)
	})
	return done && err == nil, err
}

func (f *fleetStore) FleetResult(device string, id int64) (status, result string, err error) {
	if id <= 0 {
		return "", "", nil
	}
	err = f.b.each(`SELECT status, COALESCE(CAST(result AS TEXT), '{}')
		FROM device_telemetry_commands WHERE device_id = ? AND id = ?
		AND status NOT IN ('pending', 'running', 'cancelled')`, []any{device, id},
		func(scan func(dest ...any) error) error { return scan(&status, &result) })
	return status, result, err
}

func (f *fleetStore) GetFleetRunByCommand(deviceID string, commandID int64) (*FleetRun, error) {
	var found *FleetRun
	err := f.b.each(`SELECT `+fleetRunColumns+` FROM fleet_task_runs WHERE device_id = ? AND command_id = ?`,
		[]any{deviceID, commandID}, func(scan func(dest ...any) error) error {
			r, err := scanFleetRun(scan)
			found = r
			return err
		})
	return found, err
}

func (f *fleetStore) ListFleetRuns(taskID int64, batch int) ([]*FleetRun, error) {
	query := `SELECT ` + fleetRunColumns + ` FROM fleet_task_runs WHERE task_id = ? AND batch = ? ORDER BY device_id, id`
	args := []any{taskID, int64(batch)}
	if batch <= 0 {
		query = `SELECT ` + fleetRunColumns + ` FROM fleet_task_runs
			WHERE task_id = ? AND batch = (SELECT batch FROM fleet_tasks WHERE id = ?) ORDER BY device_id, id`
		args = []any{taskID, taskID}
	}
	out := []*FleetRun{}
	err := f.b.each(query, args, func(scan func(dest ...any) error) error {
		r, err := scanFleetRun(scan)
		if err == nil {
			out = append(out, r)
		}
		return err
	})
	return out, err
}

func (f *fleetStore) ListOpenFleetRuns(taskID int64) ([]*FleetRun, error) {
	out := []*FleetRun{}
	err := f.b.each(`SELECT `+fleetRunColumns+` FROM fleet_task_runs WHERE task_id = ? AND status IN ('pending', 'running') ORDER BY id`,
		[]any{taskID}, func(scan func(dest ...any) error) error {
			r, err := scanFleetRun(scan)
			if err == nil {
				out = append(out, r)
			}
			return err
		})
	return out, err
}

func (f *fleetStore) LatestFleetRunFinished(taskID int64) (string, error) {
	var last string
	err := f.b.each(`SELECT COALESCE(MAX(CASE WHEN finished_at <> '' THEN finished_at ELSE updated_at END), '')
		FROM fleet_task_runs WHERE task_id = ? AND status NOT IN ('pending', 'running')`,
		[]any{taskID}, func(scan func(dest ...any) error) error { return scan(&last) })
	return last, err
}

func (f *fleetStore) ListStaleFleetRuns() ([]*FleetRun, error) {
	out := []*FleetRun{}
	cutoff := f.now().UTC().Add(-10 * time.Minute).Format(time.RFC3339)
	err := f.b.each(`SELECT `+prefixed("r.", fleetRunColumns)+` FROM fleet_task_runs r
		WHERE r.status IN ('pending', 'running') AND (r.command_id <> 0 OR r.created_at < ?) AND NOT EXISTS (
			SELECT 1 FROM device_telemetry_commands c WHERE c.id = r.command_id AND c.device_id = r.device_id AND `+f.b.openCommand()+`)
		ORDER BY r.id`, []any{cutoff}, func(scan func(dest ...any) error) error {
		r, err := scanFleetRun(scan)
		if err == nil {
			out = append(out, r)
		}
		return err
	})
	return out, err
}

// prefixed puts prefix before every column of a column list.
func prefixed(prefix, columns string) string {
	parts := strings.Split(columns, ",")
	for i, p := range parts {
		parts[i] = prefix + strings.TrimSpace(p)
	}
	return strings.Join(parts, ", ")
}

// ── Workflows ──────────────────────────────────────────────────────────

const fleetWorkflowColumns = `id, org_id, name, nodes, connections, created_by, updated_by, created_at, updated_at`

func scanFleetWorkflow(scan func(dest ...any) error) (*FleetWorkflow, error) {
	w := &FleetWorkflow{}
	err := scan(&w.ID, &w.OrgID, &w.Name, &w.Nodes, &w.Connections, &w.CreatedBy, &w.UpdatedBy, &w.CreatedAt, &w.UpdatedAt)
	return w, err
}

func (f *fleetStore) CreateFleetWorkflow(w *FleetWorkflow) error {
	now := f.stamp()
	w.CreatedAt, w.UpdatedAt = httpx.StoredTime(now), httpx.StoredTime(now)
	id, err := f.b.insert(`INSERT INTO fleet_workflows (org_id, name, nodes, connections, created_by, updated_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, w.OrgID, w.Name, w.Nodes, w.Connections, w.CreatedBy, w.UpdatedBy, now, now)
	w.ID = id
	return err
}

func (f *fleetStore) UpdateFleetWorkflow(w *FleetWorkflow) error {
	w.UpdatedAt = httpx.StoredTime(f.stamp())
	n, err := f.b.exec(`UPDATE fleet_workflows SET name = ?, nodes = ?, connections = ?, updated_by = ?, updated_at = ? WHERE id = ?`,
		w.Name, w.Nodes, w.Connections, w.UpdatedBy, rfc3339Text(w.UpdatedAt), w.ID)
	if err == nil && n == 0 {
		err = ErrFleetNotFound
	}
	return err
}

func (f *fleetStore) GetFleetWorkflow(id int64) (*FleetWorkflow, error) {
	var found *FleetWorkflow
	err := f.b.each(`SELECT `+fleetWorkflowColumns+` FROM fleet_workflows WHERE id = ?`, []any{id},
		func(scan func(dest ...any) error) error {
			w, err := scanFleetWorkflow(scan)
			found = w
			return err
		})
	if err == nil && found == nil {
		err = ErrFleetNotFound
	}
	return found, err
}

func (f *fleetStore) ListFleetWorkflows(orgID string) ([]*FleetWorkflow, error) {
	query := `SELECT ` + fleetWorkflowColumns + ` FROM fleet_workflows`
	var args []any
	if orgID != "" {
		query += ` WHERE org_id = ?`
		args = append(args, orgID)
	}
	out := []*FleetWorkflow{}
	err := f.b.each(query+` ORDER BY name, id`, args, func(scan func(dest ...any) error) error {
		w, err := scanFleetWorkflow(scan)
		if err == nil {
			out = append(out, w)
		}
		return err
	})
	return out, err
}

func (f *fleetStore) DeleteFleetWorkflow(id int64) error {
	if _, err := f.b.exec(`DELETE FROM fleet_workflow_runs WHERE workflow_id = ?`, id); err != nil {
		return err
	}
	n, err := f.b.exec(`DELETE FROM fleet_workflows WHERE id = ?`, id)
	if err == nil && n == 0 {
		err = ErrFleetNotFound
	}
	return err
}

func (f *fleetStore) AddFleetWorkflowRun(r *FleetWorkflowRun) error {
	r.CreatedAt = httpx.StoredTime(f.stamp())
	if r.TaskIDs == "" {
		r.TaskIDs = "[]"
	}
	id, err := f.b.insert(`INSERT INTO fleet_workflow_runs (workflow_id, dry_run, status, output, task_ids, started_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		r.WorkflowID, boolInt(r.DryRun), r.Status, cutOutput(r.Output), r.TaskIDs, r.StartedBy, rfc3339Text(r.CreatedAt))
	r.ID = id
	return err
}

// ClaimFleetEventRun stores an event run before it runs. The unique
// index on workflow, trigger and event makes a second claim of the same
// event fail, also from another instance of a cluster.
func (f *fleetStore) ClaimFleetEventRun(r *FleetWorkflowRun, since time.Time, over func(device, all int) string) error {
	if r.EventID == "" || r.TriggerID == "" {
		return errors.New("an event run names its trigger and event")
	}
	r.CreatedAt = httpx.StoredTime(f.stamp())
	if r.TaskIDs == "" {
		r.TaskIDs = "[]"
	}
	r.Status = "running"
	return f.b.tx(func(b fleetBackend) error {
		// The row's lock makes the claims wait for each other
		if _, err := b.exec(`UPDATE fleet_workflows SET id = id WHERE id = ?`, r.WorkflowID); err != nil {
			return err
		}
		id, err := b.insert(`INSERT INTO fleet_workflow_runs (workflow_id, dry_run, status, output, task_ids, started_by, created_at,
			trigger_id, device_id, event_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING RETURNING id`,
			r.WorkflowID, boolInt(r.DryRun), r.Status, cutOutput(r.Output), r.TaskIDs, r.StartedBy, rfc3339Text(r.CreatedAt),
			r.TriggerID, r.DeviceID, r.EventID)
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, pgx.ErrNoRows) {
			return ErrFleetRunExists
		}
		if err != nil {
			return err
		}
		r.ID = id
		const count = `SELECT COUNT(*) FROM fleet_workflow_runs WHERE workflow_id = ? AND trigger_id = ? AND event_id <> ''
			AND status <> 'limited' AND created_at >= ?`
		from := since.UTC().Format(time.RFC3339)
		device, err := b.insert(count+` AND device_id = ?`, r.WorkflowID, r.TriggerID, from, r.DeviceID)
		if err != nil {
			return err
		}
		all, err := b.insert(count, r.WorkflowID, r.TriggerID, from)
		if err != nil {
			return err
		}
		if why := over(int(device), int(all)); why != "" {
			r.Status, r.Output = "limited", why
			return f.finishEventRun(b, r)
		}
		return nil
	})
}

func (f *fleetStore) FinishFleetEventRun(r *FleetWorkflowRun) error { return f.finishEventRun(f.b, r) }

func (f *fleetStore) finishEventRun(b fleetBackend, r *FleetWorkflowRun) error {
	if r.TaskIDs == "" {
		r.TaskIDs = "[]"
	}
	_, err := b.exec(`UPDATE fleet_workflow_runs SET status = ?, output = ?, task_ids = ? WHERE id = ?`,
		r.Status, cutOutput(r.Output), r.TaskIDs, r.ID)
	return err
}

func (f *fleetStore) DeleteLimitedFleetRuns(before time.Time) (int64, error) {
	return f.b.exec(`DELETE FROM fleet_workflow_runs WHERE status = 'limited' AND event_id <> '' AND created_at < ?`,
		before.UTC().Format(time.RFC3339))
}

func (f *fleetStore) ListFleetWorkflowRuns(workflowID int64, limit int) ([]*FleetWorkflowRun, error) {
	limit = limitOr(limit, 50, 200)
	out := []*FleetWorkflowRun{}
	err := f.b.each(`SELECT id, workflow_id, dry_run, status, output, task_ids, started_by, created_at, trigger_id, device_id, event_id
		FROM fleet_workflow_runs WHERE workflow_id = ? ORDER BY id DESC LIMIT ?`, []any{workflowID, int64(limit)},
		func(scan func(dest ...any) error) error {
			r := &FleetWorkflowRun{}
			var dry int64
			if err := scan(&r.ID, &r.WorkflowID, &dry, &r.Status, &r.Output, &r.TaskIDs, &r.StartedBy, &r.CreatedAt,
				&r.TriggerID, &r.DeviceID, &r.EventID); err != nil {
				return err
			}
			r.DryRun = dry != 0
			out = append(out, r)
			return nil
		})
	return out, err
}

// ── Compliance ─────────────────────────────────────────────────────────

const fleetComplianceColumns = `device_id, score, issues, checks, software, last_scan, command_id, requested_at, remediate, status`

func scanFleetCompliance(scan func(dest ...any) error) (*FleetCompliance, error) {
	c := &FleetCompliance{}
	var score, issues, remediate int64
	err := scan(&c.DeviceID, &score, &issues, &c.Checks, &c.Software, &c.LastScan, &c.CommandID, &c.RequestedAt, &remediate, &c.Status)
	c.Score, c.Issues, c.Remediate = int(score), int(issues), remediate != 0
	return c, err
}

func (f *fleetStore) GetFleetCompliance(deviceID string) (*FleetCompliance, error) {
	var found *FleetCompliance
	err := f.b.each(`SELECT `+fleetComplianceColumns+` FROM fleet_compliance WHERE device_id = ?`, []any{deviceID},
		func(scan func(dest ...any) error) error {
			c, err := scanFleetCompliance(scan)
			found = c
			return err
		})
	return found, err
}

func (f *fleetStore) ListFleetCompliance(deviceIDs []string) (map[string]*FleetCompliance, error) {
	out := map[string]*FleetCompliance{}
	if len(deviceIDs) == 0 {
		return out, nil
	}
	err := f.b.each(`SELECT `+fleetComplianceColumns+` FROM fleet_compliance WHERE device_id IN (`+inList(len(deviceIDs))+`)`,
		stringArgs(deviceIDs), func(scan func(dest ...any) error) error {
			c, err := scanFleetCompliance(scan)
			if err == nil {
				out[c.DeviceID] = c
			}
			return err
		})
	return out, err
}

func (f *fleetStore) SaveFleetComplianceRequest(deviceID string, commandID int64, remediate bool) error {
	_, err := f.b.exec(`INSERT INTO fleet_compliance (device_id, command_id, requested_at, remediate, status)
		VALUES (?, ?, ?, ?, 'pending')
		ON CONFLICT (device_id) DO UPDATE SET command_id = excluded.command_id, requested_at = excluded.requested_at,
			remediate = excluded.remediate, status = 'pending'`,
		deviceID, commandID, f.stamp(), boolInt(remediate))
	return err
}

func (f *fleetStore) SaveFleetSoftware(deviceID, software string) error {
	_, err := f.b.exec(`INSERT INTO fleet_compliance (device_id, software) VALUES (?, ?)
		ON CONFLICT (device_id) DO UPDATE SET software = excluded.software`, deviceID, software)
	return err
}

func (f *fleetStore) SaveFleetComplianceResult(c *FleetCompliance) error {
	if c.LastScan == "" {
		c.LastScan = f.stamp()
	}
	if c.Checks == "" {
		c.Checks = "[]"
	}
	if c.Software == "" {
		c.Software = "[]"
	}
	if c.Status == "error" {
		_, err := f.b.exec(`UPDATE fleet_compliance SET status = 'error' WHERE device_id = ? AND command_id = ?`, c.DeviceID, c.CommandID)
		return err
	}
	n, err := f.b.exec(`UPDATE fleet_compliance SET score = ?, issues = ?, checks = ?, software = ?, last_scan = ?, status = 'ok'
		WHERE device_id = ? AND command_id = ?`,
		int64(c.Score), int64(c.Issues), c.Checks, c.Software, c.LastScan, c.DeviceID, c.CommandID)
	if err == nil && n == 0 {
		err = fmt.Errorf("fleet: compliance answer for command %d of %s: %w", c.CommandID, c.DeviceID, ErrFleetNotFound)
	}
	return err
}

// SplitFleetTargets splits a target text: at commas, semicolons and line
// breaks when it has any (so a group name may have spaces), else at
// spaces.
func SplitFleetTargets(text string) []string {
	sep := func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' }
	if !strings.ContainsAny(text, ",;\n\r") {
		sep = func(r rune) bool { return r == ' ' || r == '\t' }
	}
	var out []string
	for _, part := range strings.FieldsFunc(text, sep) {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// Device groups may have spaces. A whole group name takes precedence over
// the space-separated list, as in resolveFleetTargets.
const fleetRenameQuery = `SELECT 'task', id, targets FROM fleet_tasks WHERE targets LIKE ?
	UNION ALL SELECT 'resource', id, scope_value FROM fleet_resources WHERE scope = 'device' AND scope_value LIKE ?
	UNION ALL SELECT 'group', id, name FROM device_groups`

func fleetRenameTargets(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}, oldID, newID string) ([]peerIDStatement, error) {
	type target struct {
		kind, text string
		id         int64
	}
	var targets []target
	var groups []string
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.kind, &t.id, &t.text); err != nil {
			return nil, err
		}
		if t.kind == "group" {
			groups = append(groups, t.text)
		} else {
			targets = append(targets, t)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var edits []peerIDStatement
	for _, t := range targets {
		parts := SplitFleetTargets(t.text)
		if t.kind == "task" && len(parts) > 1 && !strings.ContainsAny(t.text, ",;\r\n") {
			name := strings.TrimSpace(t.text)
			if k, v, ok := strings.Cut(name, ":"); ok && strings.EqualFold(k, "group") {
				name = strings.TrimSpace(v)
			}
			if slices.ContainsFunc(groups, func(g string) bool { return strings.EqualFold(name, g) }) {
				continue
			}
		}
		changed := false
		for i, part := range parts {
			if part == oldID {
				parts[i], changed = newID, true
			}
		}
		if changed {
			query := `UPDATE fleet_tasks SET targets = ? WHERE id = ? AND targets = ?`
			if t.kind == "resource" {
				query = `UPDATE fleet_resources SET scope_value = ? WHERE id = ? AND scope_value = ? AND scope = 'device'`
			}
			edits = append(edits, peerIDStatement{query, []any{strings.Join(parts, ", "), t.id, t.text}})
		}
	}
	return edits, nil
}
