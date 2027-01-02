package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/audit"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	eventsModule "github.com/neo-stk/neodesk/neodesk-server/events"
	"github.com/neo-stk/neodesk/neodesk-server/internal/cron"
	"github.com/neo-stk/neodesk/neodesk-server/serverzone"
)

// The fleet commands. They reach the device in the sealed heartbeat
// answer like every telemetry command; the contract with the client is
// in the fleet notes (fleet.run, fleet.resources, fleet.compliance).
const (
	fleetRunCommand        = "fleet.run"
	fleetResourcesCommand  = "fleet.resources"
	fleetComplianceCommand = "fleet.compliance"
)

const (
	// fleetDeliveryWait is how long a fleet command waits for an offline
	// device before it counts as timed out.
	fleetDeliveryWait = 7 * 24 * time.Hour
	// fleetRunSlack is added to a task's time limit once the device runs it.
	fleetRunSlack = 10 * time.Minute
	// fleetResourcesTTL and fleetComplianceTTL are how long a resource list
	// and a scan wait for their device.
	fleetResourcesTTL  = 24 * time.Hour
	fleetComplianceTTL = 24 * time.Hour
	// fleetComplianceEvery is how often each device of an organization is
	// scanned.
	fleetComplianceEvery = 24 * time.Hour
	// fleetSyncEvery is how often a heartbeat checks the device's resources.
	fleetSyncEvery = 5 * time.Minute
	// fleetTick is the scheduler's interval.
	fleetTick = 30 * time.Second
)

// fleetState is the scheduler's and the heartbeat check's memory.
type fleetState struct {
	// permission answers an account's permissions (SetFleetPermission)
	permission atomic.Pointer[FleetPermission]
	// channels knows which channels an account may send to (SetFleetChannels)
	channels atomic.Pointer[FleetChannels]
	unfit    atomic.Pointer[FleetChannelsUnfit]
	// limitedPruned is when the rows of limited event runs were last pruned
	limitedPruned atomic.Int64
	// eventsPruned is the same for the stored events nobody took
	eventsPruned atomic.Int64
	mu           sync.Mutex // one change of runs at a time
	// synced is when a heartbeat last checked a device's resources
	syncMu sync.Mutex
	synced map[string]time.Time
	// resent is the last list each device got again because it has another
	// one in place than the server noted (noteFleetRevision)
	resent map[string]fleetResent
	// complianceAt is when the scheduler last looked for devices to scan
	complianceAt time.Time
	// lease reports whether this instance runs the scheduler for the
	// installation (SetFleetLease); nil always does
	lease func() bool
	// scope gives the device scope a run keeps to (fleet_scope.go); nil
	// for a server without a console
	scope atomic.Pointer[fleetScopeState]
	// holds is told of each run of a task that holds the alerts of its
	// devices (SetFleetHolds); nil for a server without a console
	holds atomic.Pointer[func(FleetHold)]
	// wazuh is the console's Wazuh service for wazuh_agent tasks
	// (SetWazuhAgentJobs); nil for none
	wazuh atomic.Pointer[wazuhJobsHolder]

	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

func (f *fleetState) init() {
	f.synced = map[string]time.Time{}
	f.resent = map[string]fleetResent{}
	f.stop = make(chan struct{})
}

func dbTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

// queueFleetCommand queues one fleet command for a device, which takes it
// with its next verified heartbeat. It writes no audit entry: a fleet
// action can queue for thousands of devices, and the handlers audit the
// action itself once (auditFleet).
func (s *Server) queueFleetCommand(deviceID, command string, args any, ttl time.Duration) (int64, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return 0, err
	}
	argsJSON, err := telemetryJSON(raw, 48*1024)
	if err != nil {
		return 0, fmt.Errorf("fleet: the command is too large")
	}
	id, err := s.db.QueueTelemetryCommand(&db.TelemetryCommand{
		DeviceID: deviceID, Command: command, Args: argsJSON, ExpiresAt: httpx.StoredTime(dbTime(time.Now().Add(ttl))),
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// auditFleet records a fleet action someone asked for, once, with who
// asked.
func (s *Server) auditFleet(r *http.Request, action audit.Action, target string, details map[string]string) {
	if s.auditLog != nil {
		s.auditLog.Log(action, s.eventActor(r), target, details)
	}
}

// ── Tasks ──────────────────────────────────────────────────────────────

// fleetRunArgs are the arguments of fleet.run.
type fleetRunArgs struct {
	RunID   int64  `json:"run_id"`
	TaskID  int64  `json:"task_id"`
	Type    string `json:"type"`
	Script  string `json:"script"`
	Shell   string `json:"shell"`
	Timeout int    `json:"timeout_seconds"`
}

// fleetTimeout is the time limit the device gets: 10 to 3600 seconds.
func fleetTimeout(seconds int) int {
	return min(max(seconds, 10), 3600)
}

// queueFleetRun sends the run's command to its device and notes it on the
// run, with what this attempt sends (type and the script's hash). A
// command that cannot be queued fails the run; the caller says so on the
// bus (fleetQueueFailed), after the run's start.
func (s *Server) queueFleetRun(task *db.FleetTask, run *db.FleetRun) error {
	timeout := fleetTimeout(task.Timeout)
	args, wait := fleetCommandArgs(task, run, timeout)
	raw, err := json.Marshal(args)
	var body string
	if err == nil {
		body, err = telemetryJSON(raw, 48*1024)
		if err != nil {
			err = fmt.Errorf("fleet: the command is too large")
		}
	}
	run.ExitCode, run.StartedAt, run.FinishedAt = nil, httpx.Time{}, httpx.Time{}
	run.TaskType, run.ScriptSHA256 = task.Type, scriptSHA256(task.Script)
	if err != nil {
		if run.Attempt == 1 {
			run.Status, run.Output = db.FleetRunFailed, "The server could not queue the task: "+err.Error()
			run.FinishedAt = httpx.TimeOf(time.Now())
			if uerr := s.db.Fleet().FailFleetRun(run, fleetFinishedEvent(task, run)); uerr != nil {
				log.Printf("[fleet] run %d of %s: %v", run.ID, run.DeviceID, uerr)
			}
		}
		return err
	}
	run.Status, run.Output = db.FleetRunPending, ""
	return s.db.Fleet().QueueFleetAttempt(run, fleetRunCommand, body, time.Now().Add(wait))
}

// fleetQueueFailed says on the bus that a run whose command could not be
// queued ended.
func (s *Server) fleetQueueFailed(task *db.FleetTask, run *db.FleetRun) {
	if run.Status == db.FleetRunFailed {
		s.publishFleet(fleetFinishedEvent(task, run))
	}
}

// expireFleetRun ends a stale run as timed out only while its command still
// has no open lease or stored final answer.
func (s *Server) expireFleetRun(task *db.FleetTask, run *db.FleetRun) bool {
	ended, err := s.db.Fleet().ExpireFleetRun(run, fleetFinishedEvent(task, run))
	if err != nil {
		log.Printf("[fleet] run %d of %s: %v", run.ID, run.DeviceID, err)
		return false
	}
	if ended {
		s.publishFleet(fleetFinishedEvent(task, run))
	}
	return ended
}

// finishFleetRun ends an open run with what run holds now (status, exit
// code, output, times) and says so on the bus, once: an answer, a timeout
// and a cancel that race end it once, and the others report false.
func (s *Server) finishFleetRun(task *db.FleetTask, run *db.FleetRun) bool {
	ended, err := s.db.Fleet().FinishFleetRun(run, fleetFinishedEvent(task, run))
	if err != nil {
		log.Printf("[fleet] run %d of %s: %v", run.ID, run.DeviceID, err)
		return false
	}
	if ended {
		s.publishFleet(fleetFinishedEvent(task, run))
	}
	return ended
}

// fleetNextRun is when a task's schedule runs it next, after now: "" for
// one that runs right away or whose time has passed.
func fleetNextRun(scheduleType, value string, now time.Time) (string, error) {
	switch scheduleType {
	case "once":
		at, err := parseFleetTime(value)
		if err != nil {
			return "", err
		}
		if !at.After(now) {
			return "", nil
		}
		return at.UTC().Format(time.RFC3339), nil
	case "cron":
		sched, err := cron.Parse(value)
		if err != nil {
			return "", err
		}
		return sched.Next(now.In(serverzone.Location())).UTC().Format(time.RFC3339), nil
	}
	return "", nil
}

// parseFleetTime reads the time of a "once" task: RFC 3339, or a date and
// time without a zone (the server's time zone).
func parseFleetTime(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, value, serverzone.Location()); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is no date and time", value)
}

// runFleetTask starts a run of the task on its devices: one run row and
// one fleet.run command per device. A device that has not finished an
// earlier run of the task is left out, so a schedule does not pile up
// commands for an offline device. nextRun is the schedule's next time.
// targets are the devices a request resolved with what its caller sees;
// nil resolves the task's text again, held to the task's organization.
// Every run keeps to the device scope of the task's account
// (fleetAccount): a device outside it gets a skipped run that says why,
// and no command. A task that was started since the caller read it runs
// only once: the later start gets db.ErrFleetTaskStarted.
func (s *Server) runFleetTask(actor string, task *db.FleetTask, nextRun string, targets *fleetTargets) (queued int, skipped []string, err error) {
	fleet := s.db.Fleet()
	var holding []string
	// After the lock below: the console holds the alerts of the devices
	// the run queued, whatever started it (#618)
	defer func() { s.holdFleetRun(task, holding) }()
	account := fleetAccount(task.CreatedBy, task.UpdatedBy)
	allowed, reason, serr := s.fleetOutsideScope(account)
	if serr != nil {
		// Nothing runs; a schedule still moves on to its next time
		task.NextRun = nextRun
		_ = fleet.UpdateFleetTask(task)
		return 0, nil, serr
	}
	if targets == nil {
		var terr *fleetTargetError
		if targets, terr = s.resolveFleetTargets(nil, task.Targets, fleetTargetOptions{org: task.OrgID}); terr != nil {
			// Keep transient read failures due. Record a permanent failure
			// in Output before advancing a schedule, including one-time jobs.
			if terr.status != http.StatusInternalServerError {
				s.fleet.mu.Lock()
				task.Batch++
				run := &db.FleetRun{TaskID: task.ID, Batch: task.Batch, Status: db.FleetRunSkipped,
					Output: terr.message, FinishedAt: httpx.TimeOf(time.Now())}
				started := fleetStartedEvent(actor, task, 0, 1)
				err := fleet.StartFleetRuns(task.ID, task.Batch, nextRun, []*db.FleetRun{run}, started)
				if err != nil {
					task.Batch--
					s.fleet.mu.Unlock()
					return 0, nil, err
				}
				s.publishFleet(started)
				_, _ = fleet.RefreshFleetTaskStatus(task.ID)
				s.fleet.mu.Unlock()
			}
			return 0, nil, fmt.Errorf("%s", terr.message)
		}
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	open, err := fleet.ListOpenFleetRuns(task.ID)
	if err != nil {
		return 0, nil, err
	}
	task.Batch++
	batch := task.Batch
	busy := map[string]bool{}
	for _, r := range open {
		busy[r.DeviceID] = true
	}
	skipped = append(skipped, targets.Skipped...)
	devices, outside := splitByScope(targets.Devices, allowed)
	var failed []*db.FleetRun
	var rows []*db.FleetRun
	for _, device := range outside {
		skipped = append(skipped, device)
		rows = append(rows, &db.FleetRun{TaskID: task.ID, Batch: batch, DeviceID: device, Attempt: 1, Status: db.FleetRunSkipped,
			Output: "Not run: " + reason + ".", FinishedAt: httpx.TimeOf(time.Now())})
	}
	var planned []*db.FleetRun
	for _, device := range devices {
		if busy[device] {
			skipped = append(skipped, device)
			continue
		}
		run := &db.FleetRun{TaskID: task.ID, Batch: batch, DeviceID: device, Attempt: 1}
		planned, rows = append(planned, run), append(rows, run)
	}
	if len(rows) == 0 && len(open) > 0 {
		task.Batch--
		if err := fleet.AdvanceFleetTaskNextRun(task.ID, task.Batch, nextRun); err != nil {
			return 0, skipped, err
		}
		task.NextRun = nextRun
		return 0, skipped, nil
	}
	// the start is stored with the runs, before any device can see a
	// command of them, so no end comes before it
	started := fleetStartedEvent(actor, task, len(planned), len(skipped))
	if err := fleet.StartFleetRuns(task.ID, batch, nextRun, rows, started); err != nil {
		task.Batch--
		return queued, skipped, err
	}
	s.publishFleet(started)
	for _, run := range planned {
		if err := s.queueFleetRun(task, run); err == nil {
			queued++
			holding = append(holding, run.DeviceID)
		} else {
			failed = append(failed, run)
		}
	}
	_, err = fleet.RefreshFleetTaskStatus(task.ID)
	for _, run := range failed {
		s.fleetQueueFailed(task, run)
	}
	return queued, skipped, err
}

// scriptSHA256 is the hex SHA-256 of a task's script, "" for a task
// without one.
func scriptSHA256(script string) string {
	if script == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(script))
	return hex.EncodeToString(sum[:])
}

// publishFleet tells the bus of a stored fleet event: the integrations'
// feed then takes it from the table at once.
func (s *Server) publishFleet(e *db.FleetEvent) {
	if s.eventBus != nil && e != nil {
		s.eventBus.Publish(eventsModule.Event{Type: eventsModule.EventType(e.Type), Data: e.Data})
	}
}

// fleetStartedEvent says a run of the task started on queued devices,
// skipped left out.
func fleetStartedEvent(actor string, task *db.FleetTask, queued, skipped int) *db.FleetEvent {
	return &db.FleetEvent{Type: string(eventsModule.EventFleetTaskStarted), Data: map[string]string{
		"task_id": strconv.FormatInt(task.ID, 10), "task": task.Name, "type": task.Type, "org_id": task.OrgID,
		"batch": strconv.Itoa(task.Batch), "started_by": actor, "script_sha256": scriptSHA256(task.Script),
		"device_count": strconv.Itoa(queued), "skipped_count": strconv.Itoa(skipped),
	}}
}

// fleetFinishedEvent says an attempt of a run ended on its device. A nil
// task names no task.
func fleetFinishedEvent(task *db.FleetTask, run *db.FleetRun) *db.FleetEvent {
	data := map[string]string{
		"run_id": strconv.FormatInt(run.ID, 10), "device_id": run.DeviceID, "attempt": strconv.Itoa(run.Attempt),
		"status": run.Status, "batch": strconv.Itoa(run.Batch), "task_id": strconv.FormatInt(run.TaskID, 10), "exit_code": "",
	}
	if run.ExitCode != nil {
		data["exit_code"] = strconv.FormatInt(*run.ExitCode, 10)
	}
	// what this attempt sent, noted at its dispatch; the task's name and
	// organization as they are now
	data["type"], data["script_sha256"] = run.TaskType, run.ScriptSHA256
	if task != nil {
		data["task"], data["org_id"] = task.Name, task.OrgID
	}
	return &db.FleetEvent{Type: string(eventsModule.EventFleetRunFinished), Data: data}
}

// fleetRetryTargets resolves the task's current targets for retries,
// including dynamic group membership, without letting an unrelated
// deleted or restricted sibling target block retries on valid devices.
func (s *Server) fleetRetryTargets(task *db.FleetTask) (*fleetTargets, *fleetTargetError) {
	return s.resolveFleetTargets(nil, task.Targets, fleetTargetOptions{org: task.OrgID, ignoreUnavailable: true})
}

// errFleetTargetGone says that a task no longer names the device of a run.
var errFleetTargetGone = errors.New("the task no longer names the device")

// fleetActionChanged reports whether the task does something else now than
// what the run sent.
func fleetActionChanged(task *db.FleetTask, run *db.FleetRun) bool {
	return run.TaskType != "" && (run.TaskType != task.Type || run.ScriptSHA256 != scriptSHA256(task.Script))
}

// autoRetryFleetRun queues a failed run again when its task has retries
// left. It keeps to the device scope of the task's account, as a run does:
// a device that left the scope meanwhile keeps its failed run. So does one
// whose task was given another action: a retry repeats what failed, and
// nobody asked for the new action on this device yet.
func (s *Server) autoRetryFleetRun(task *db.FleetTask, run *db.FleetRun, targets *fleetTargets) {
	allowed, reason, err := s.fleetOutsideScope(fleetAccount(task.CreatedBy, task.UpdatedBy))
	switch {
	case err != nil:
		log.Printf("[fleet] run %d of %s is not tried again: %v", run.ID, run.DeviceID, err)
	case allowed != nil && !allowed(run.DeviceID):
		log.Printf("[fleet] run %d of %s is not tried again: %s", run.ID, run.DeviceID, reason)
	case fleetActionChanged(task, run):
		log.Printf("[fleet] run %d of %s is not tried again: the task was changed", run.ID, run.DeviceID)
	default:
		if err := s.retryFleetRun(task, run, targets); err != nil && !errors.Is(err, db.ErrFleetRunExists) {
			log.Printf("[fleet] run %d of %s is not tried again: %v", run.ID, run.DeviceID, err)
		}
	}
}

// retryFleetRun queues a failed run again as its next attempt. The caller
// checks the device scope and passes the task's current targets.
func (s *Server) retryFleetRun(task *db.FleetTask, run *db.FleetRun, targets *fleetTargets) error {
	if !slices.Contains(targets.Devices, run.DeviceID) {
		return errFleetTargetGone
	}
	next := *run
	next.Attempt++
	err := s.queueFleetRun(task, &next)
	if err != nil {
		return err
	}
	*run = next
	return nil
}

// fleetRunStatus is a run's state from the device's final answer.
func fleetRunStatus(status string, exitCode *int64) string {
	switch status {
	case "ok":
		if exitCode != nil && *exitCode != 0 {
			return db.FleetRunFailed
		}
		return db.FleetRunSuccess
	case "timeout":
		return db.FleetRunTimeout
	case "unsupported":
		return db.FleetRunUnsupported
	}
	return db.FleetRunFailed
}

// fleetRunResult is the result object of fleet.run.
type fleetRunResult struct {
	RunID      int64  `json:"run_id"`
	ExitCode   *int64 `json:"exit_code"`
	Output     string `json:"output"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
	Message    string `json:"message"`
	Code       string `json:"code"`
}

func rfc3339OrNow(value string) string {
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	return time.Now().UTC().Format(time.RFC3339)
}

// fleetRunAnswer applies a device's answer to a fleet.run command to its
// run. "running" leaves the run open; a final answer closes it, and a
// failed or timed out run goes again while the task has retries left.
// It reports how long the command should stay open for a "running"
// answer.
func (s *Server) fleetRunAnswer(deviceID string, commandID int64, status string, raw json.RawMessage) time.Duration {
	fleet := s.db.Fleet()
	// The Wazuh service hears of the answer after the lock is let go: it
	// may queue a task itself
	var answered *db.FleetRun
	defer func() {
		if answered != nil {
			s.wazuhRunAnswered(deviceID, answered, status, raw)
		}
	}()
	s.fleet.mu.Lock()
	run, err := fleet.GetFleetRunByCommand(deviceID, commandID)
	if err != nil || run == nil || !run.Open() {
		s.fleet.mu.Unlock()
		return telemetryCommandTTL
	}
	task, err := fleet.GetFleetTask(run.TaskID)
	if err != nil {
		s.fleet.mu.Unlock()
		return telemetryCommandTTL
	}
	var result fleetRunResult
	_ = json.Unmarshal(raw, &result)
	if status == "running" {
		run.Status = db.FleetRunRunning
		run.StartedAt = httpx.StoredTime(rfc3339OrNow(result.StartedAt))
		if result.Output != "" {
			run.Output = result.Output
		}
		if ok, err := fleet.ProgressFleetRun(run); err != nil || !ok {
			s.fleet.mu.Unlock()
			return telemetryCommandTTL // the run ended meanwhile
		}
		answered = run
		_, _ = fleet.RefreshFleetTaskStatus(task.ID)
		s.fleet.mu.Unlock()
		return time.Duration(fleetTimeout(task.Timeout))*time.Second + fleetRunSlack
	}
	run.Status = fleetRunStatus(status, result.ExitCode)
	run.ExitCode = result.ExitCode
	run.Output = result.Output
	if run.Output == "" && result.Message != "" {
		run.Output = result.Message
	}
	if run.Output == "" && status != "ok" && result.Code != "" {
		run.Output = result.Code
	}
	if run.StartedAt.IsZero() || result.StartedAt != "" {
		run.StartedAt = httpx.StoredTime(rfc3339OrNow(result.StartedAt))
	}
	run.FinishedAt = httpx.StoredTime(rfc3339OrNow(result.FinishedAt))
	if !s.finishFleetRun(task, run) {
		s.fleet.mu.Unlock()
		return 0
	}
	answered = run
	shouldRetry := (run.Status == db.FleetRunFailed || run.Status == db.FleetRunTimeout) && run.Attempt <= task.Retries
	_, _ = fleet.RefreshFleetTaskStatus(task.ID)
	s.fleet.mu.Unlock()
	if shouldRetry {
		targets, terr := s.fleetRetryTargets(task)
		if terr != nil {
			log.Printf("[fleet] run %d of %s is not tried again: %s", run.ID, run.DeviceID, terr.message)
			return 0
		}
		s.fleet.mu.Lock()
		s.autoRetryFleetRun(task, run, targets)
		_, _ = fleet.RefreshFleetTaskStatus(task.ID)
		s.fleet.mu.Unlock()
	}
	return 0
}

// sweepStaleFleetRuns closes the open runs whose command can no longer be
// answered (it expired, or the device was handed it and restarted), as
// timed out, and gives them their retries.
func (s *Server) sweepStaleFleetRuns() {
	fleet := s.db.Fleet()
	stale, err := fleet.ListStaleFleetRuns()
	if err != nil {
		log.Printf("[fleet] read the runs without an answer: %v", err)
		return
	}
	if len(stale) == 0 {
		return
	}
	expired := stale[:0]
	for _, run := range stale {
		status, result, err := fleet.FleetResult(run.DeviceID, run.CommandID)
		if err != nil {
			log.Printf("[fleet] read result %d: %v", run.CommandID, err)
			continue
		}
		if status != "" {
			s.fleetRunAnswer(run.DeviceID, run.CommandID, status, json.RawMessage(result))
			continue
		}
		expired = append(expired, run)
	}
	stale = expired
	if len(stale) == 0 {
		return
	}
	type pendingRetry struct {
		task *db.FleetTask
		run  *db.FleetRun
	}
	var retries []pendingRetry
	s.fleet.mu.Lock()
	tasks := map[int64]*db.FleetTask{}
	for _, run := range stale {
		task, ok := tasks[run.TaskID]
		if !ok {
			task, _ = fleet.GetFleetTask(run.TaskID)
			tasks[run.TaskID] = task
		}
		wasPending := run.Status == db.FleetRunPending
		run.Status = db.FleetRunTimeout
		run.FinishedAt = httpx.TimeOf(time.Now())
		if wasPending && run.Output == "" {
			run.Output = "The device did not pick the task up in time."
		}
		if !s.expireFleetRun(task, run) {
			continue // an answer came first or the lease was renewed
		}
		s.wazuhRunAnswered(run.DeviceID, run, "", nil)
		if task != nil && run.Attempt <= task.Retries && !wasPending {
			retries = append(retries, pendingRetry{task: task, run: run})
		}
	}
	for id := range tasks {
		_, _ = fleet.RefreshFleetTaskStatus(id)
	}
	s.fleet.mu.Unlock()
	if len(retries) == 0 {
		return
	}
	targetCache := map[int64]*fleetTargets{}
	for _, item := range retries {
		targets, ok := targetCache[item.task.ID]
		if !ok {
			var terr *fleetTargetError
			if targets, terr = s.fleetRetryTargets(item.task); terr != nil {
				log.Printf("[fleet] the runs of task %d are not tried again: %s", item.task.ID, terr.message)
			}
			targetCache[item.task.ID] = targets
		}
		if targets == nil {
			continue
		}
		s.fleet.mu.Lock()
		s.autoRetryFleetRun(item.task, item.run, targets)
		_, _ = fleet.RefreshFleetTaskStatus(item.task.ID)
		s.fleet.mu.Unlock()
	}
}

// ── Resources ──────────────────────────────────────────────────────────

// plainApostrophes writes the typographic apostrophes of a resource's name as
// the plain one, so a name has one spelling on every device.
var plainApostrophes = strings.NewReplacer("\u2018", "'", "\u2019", "'", "\u201a", "'", "\u201b", "'")

// fleetResourcesFor are the resources a device of orgID gets, of the
// organization's resources: the active ones whose scope takes in the
// device. The error is a group that can't be read.
func fleetResourcesFor(deviceID string, resources []*db.FleetResource, groups *fleetGroups) ([]db.FleetResourceItem, error) {
	items := []db.FleetResourceItem{}
	for _, r := range resources {
		if !r.Active {
			continue
		}
		takes, err := fleetScopeTakes(r, deviceID, groups)
		if err != nil {
			return nil, err
		}
		if takes {
			items = append(items, db.FleetResourceItem{ID: r.ID, Type: r.Type, Name: plainApostrophes.Replace(r.Name), Address: r.Address})
		}
	}
	return items, nil
}

func fleetScopeTakes(r *db.FleetResource, deviceID string, groups *fleetGroups) (bool, error) {
	switch r.Scope {
	case "", "org":
		return true, nil
	case "device":
		return slices.Contains(splitTargets(r.ScopeValue), deviceID), nil
	case "group":
		for _, ref := range splitTargets(r.ScopeValue) {
			group, err := groups.find(ref)
			if err != nil {
				return false, err
			}
			if group == nil {
				continue
			}
			ids, err := groups.members(group)
			if err != nil {
				return false, err
			}
			if slices.Contains(ids, deviceID) {
				return true, nil
			}
		}
	}
	return false, nil
}

// fleetDeferredEvery is how often a device gets a list again that waits
// for someone to sign in on it. A variable for the tests.
var fleetDeferredEvery = 15 * time.Minute

// fleetLeftEvery is how often a device gets its list again because it couldn't
// remove a resource: it tries again then.
var fleetLeftEvery = time.Hour

// fleetResourcesArgs are the arguments of fleet.resources.
type fleetResourcesArgs struct {
	Revision  string                 `json:"revision"`
	Resources []db.FleetResourceItem `json:"resources"`
}

// syncFleetResources queues the device's full resource list when the
// device has not applied its current revision and is not already being
// sent it. A list the device failed to apply goes again only once it
// changes, or after fleetLeftEvery when the device could not remove a
// resource. It reports whether it queued one.
func (s *Server) syncFleetResources(deviceID string, resources []*db.FleetResource, groups *fleetGroups) bool {
	fleet := s.db.Fleet()
	items, err := fleetResourcesFor(deviceID, resources, groups)
	if err != nil {
		// Not known is not none: the device keeps what it has
		log.Printf("[fleet] resources of %s: %v", deviceID, err)
		return false
	}
	want := db.FleetResourceRevision(items)
	state, err := fleet.GetFleetDeviceResources(deviceID)
	if err != nil {
		return false
	}
	applied := db.FleetEmptyRevision
	if state != nil && state.Applied != "" {
		applied = state.Applied
	}
	if want == applied && (state == nil || state.Status == "applied") {
		return false
	}
	if state != nil && state.Sent == want {
		if state.Status == "failed" && (len(fleetLeft(state)) == 0 || time.Since(state.UpdatedAt.Time) < fleetLeftEvery) ||
			state.Status == "deferred" && time.Since(state.UpdatedAt.Time) < fleetDeferredEvery {
			return false
		}
		if state.Status == "pending" {
			if open, _ := s.db.OpenTelemetryCommands(deviceID, []int64{state.CommandID}); open[state.CommandID].Command != "" {
				return false
			}
		}
	}
	if s.FleetRestriction(deviceID) != "" {
		return false
	}
	id, err := s.queueFleetCommand(deviceID, fleetResourcesCommand,
		fleetResourcesArgs{Revision: want, Resources: items}, fleetResourcesTTL)
	if err != nil {
		log.Printf("[fleet] resources of %s: %v", deviceID, err)
		return false
	}
	_ = fleet.SaveFleetResourcesSent(deviceID, want, id)
	known, left := items, []db.FleetResourceLeft{}
	if state != nil {
		known, left = mergeFleetItems(items, fleetKnown(state)), fleetLeft(state)
	}
	s.saveFleetLeft(deviceID, id, known, left)
	return true
}

// fleetResourcesOfDevice are the resources of every organization the device
// is in, by organization and id.
func (s *Server) fleetResourcesOfDevice(deviceID string) ([]*db.FleetResource, error) {
	orgIDs, err := s.db.DeviceOrgIDs(deviceID)
	if err != nil {
		return nil, err
	}
	var out []*db.FleetResource
	for _, orgID := range orgIDs {
		resources, err := s.db.Fleet().ListFleetResources(orgID)
		if err != nil {
			return nil, err
		}
		out = append(out, resources...)
	}
	return out, nil
}

// syncFleetOrg sends every device of the organization whose resource list
// changed its new list. It returns how many it queued.
func (s *Server) syncFleetOrg(orgID string) int {
	devices, err := s.db.ListOrgDevices(orgID)
	if err != nil {
		return 0
	}
	groups := &fleetGroups{s: s}
	queued := 0
	for _, d := range devices {
		resources, err := s.fleetResourcesOfDevice(d.DeviceID)
		if err != nil {
			continue
		}
		if s.syncFleetResources(d.DeviceID, resources, groups) {
			queued++
		}
	}
	return queued
}

// fleetHeartbeat checks, at most every few minutes per device, whether a
// device that sent a verified heartbeat has its current resources, and
// queues them if not, so they go out in the answer to this heartbeat.
func (s *Server) fleetHeartbeat(deviceID string) {
	s.fleet.syncMu.Lock()
	last, seen := s.fleet.synced[deviceID]
	if seen && time.Since(last) < fleetSyncEvery {
		s.fleet.syncMu.Unlock()
		return
	}
	s.fleet.synced[deviceID] = time.Now()
	s.fleet.syncMu.Unlock()

	resources, err := s.fleetResourcesOfDevice(deviceID)
	if err != nil {
		// Not known is not none: the device keeps what it has
		return
	}
	if len(resources) == 0 {
		// Nothing to get unless this device had resources sent to it before
		// that are not yet confirmed cleared
		state, err := s.db.Fleet().GetFleetDeviceResources(deviceID)
		if err != nil || state == nil || ((state.Applied == "" || state.Applied == db.FleetEmptyRevision) && state.Status == "applied") {
			return
		}
	}
	s.syncFleetResources(deviceID, resources, &fleetGroups{s: s})
}

// resendFleetResources sends the device its resources again with one of its
// next heartbeats. It is for a device that came back: an app takes away what
// a server set up when it leaves that server, and doesn't tell it.
func (s *Server) resendFleetResources(deviceID string) {
	if err := s.db.Fleet().ForgetFleetResources(deviceID); err != nil {
		log.Printf("[fleet] resources of %s: %v", deviceID, err)
		return
	}
	s.fleet.syncMu.Lock()
	delete(s.fleet.synced, deviceID)
	s.fleet.syncMu.Unlock()
}

// fleetResentEvery is how often a device gets one revision again because it
// says that it has another one.
const fleetResentEvery = time.Hour

type fleetResent struct {
	revision string
	at       time.Time
}

// noteFleetRevision compares the revision a device's root service has in place
// with the one the server sent last. Another one means that the record of
// one side is gone, as after a reinstall that kept the settings, so the device
// gets its current list again. A list on its way, or one that waits for
// somebody to sign in, is left to it.
func (s *Server) noteFleetRevision(deviceID, reported string, now time.Time) {
	fleet := s.db.Fleet()
	state, err := fleet.GetFleetDeviceResources(deviceID)
	if err != nil {
		return
	}
	if reported == "" {
		reported = db.FleetEmptyRevision
	}
	recorded := db.FleetEmptyRevision
	if state != nil && state.Sent != "" {
		recorded = state.Sent
	}
	if reported == recorded || state != nil && state.Status == "deferred" {
		return
	}
	if state != nil && state.Status == "pending" {
		open, err := s.db.OpenTelemetryCommands(deviceID, []int64{state.CommandID})
		if err != nil || open[state.CommandID].Command != "" {
			return
		}
	}
	s.fleet.syncMu.Lock()
	last := s.fleet.resent[deviceID]
	soon := last.revision == recorded && now.Sub(last.at) < fleetResentEvery
	if !soon {
		s.fleet.resent[deviceID] = fleetResent{revision: recorded, at: now}
	}
	s.fleet.syncMu.Unlock()
	if soon {
		return
	}
	if state == nil {
		// It has one the server knows nothing of: noted without a command, it
		// goes for the current list, an empty one too
		if err := fleet.SaveFleetResourcesSent(deviceID, reported, 0); err != nil {
			log.Printf("[fleet] resources of %s: %v", deviceID, err)
			return
		}
	}
	s.resendFleetResources(deviceID)
}

const (
	// fleetServerKeyConfig is the server_config key of the fleetServerKey
	fleetServerKeyConfig = "fleet_resources_server_key"
	// fleetOldKeyLasts is how long an app with the server's former key can
	// still seal heartbeats to this server: it keeps the telemetry key that
	// was signed with it for an hour. The rest is for the time it takes to
	// remove the resources.
	fleetOldKeyLasts = 90 * time.Minute
)

// fleetServerKey is the server's key the resources were sent under.
type fleetServerKey struct {
	Key string `json:"key"`
	// Again is when every device gets its resources once more after the key
	// changed, zero when that is done
	Again time.Time `json:"again,omitzero"`
}

// resendAfterKeyChange sends every device its resources again when the
// server has another key than before. Apps know a server by its key and take
// away what it set up under the old one, whenever they get the new one. Until
// the old one has run out an app can answer for a list it takes away after
// that, so they go a second time then.
func (s *Server) resendAfterKeyChange(now time.Time) {
	if s.keyPair == nil {
		return
	}
	stored, err := s.db.GetConfig(fleetServerKeyConfig)
	if err != nil {
		return
	}
	var known fleetServerKey
	if stored != "" {
		_ = json.Unmarshal([]byte(stored), &known)
	}
	next := fleetServerKey{Key: s.keyPair.PublicKeyBase64()}
	switch {
	case known.Key == "":
		// The first start that notes the key
	case known.Key != next.Key:
		next.Again = now.Add(fleetOldKeyLasts).UTC()
	case known.Again.IsZero() || now.Before(known.Again):
		return
	}
	if known.Key != "" {
		if err := s.db.Fleet().ForgetAllFleetResources(); err != nil {
			log.Printf("[fleet] resources after the server's key changed: %v", err)
			return
		}
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return
	}
	if err := s.db.SetConfig(fleetServerKeyConfig, string(raw)); err != nil {
		log.Printf("[fleet] note of the server's key: %v", err)
	}
}

type fleetResourceOutcome struct {
	ID      int64  `json:"id"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

// fleetResourcesDeferred reports whether a fleet.resources answer failed
// only because applying or removing a user-scoped resource could not run
// in the current session yet (for example while nobody is signed in).
func fleetResourcesDeferred(status string, itemsRaw, removedRaw json.RawMessage) bool {
	if status == "ok" {
		return false
	}
	if status == "deferred" {
		return true
	}
	if status != "error" {
		return false
	}
	var all []fleetResourceOutcome
	for _, raw := range []json.RawMessage{itemsRaw, removedRaw} {
		if len(raw) == 0 {
			continue
		}
		var list []fleetResourceOutcome
		if json.Unmarshal(raw, &list) != nil {
			return false
		}
		all = append(all, list...)
	}
	deferred := false
	for _, entry := range all {
		switch entry.Status {
		case "ok", "unsupported":
			continue
		case "deferred":
			deferred = true
		case "error":
			if !strings.Contains(strings.ToLower(entry.Message), "nobody is signed in") {
				return false
			}
			deferred = true
		default:
			return false
		}
	}
	return deferred
}

// fleetKnown and fleetLeft read FleetDeviceResources.Known and Left.
func fleetKnown(state *db.FleetDeviceResources) []db.FleetResourceItem {
	var out []db.FleetResourceItem
	_ = json.Unmarshal([]byte(state.Known), &out)
	return out
}

func fleetLeft(state *db.FleetDeviceResources) []db.FleetResourceLeft {
	var out []db.FleetResourceLeft
	_ = json.Unmarshal([]byte(state.Left), &out)
	return out
}

// mergeFleetItems are the items, and those of earlier whose id is not among
// them.
func mergeFleetItems(items, earlier []db.FleetResourceItem) []db.FleetResourceItem {
	out := slices.Clone(items)
	for _, item := range earlier {
		if !slices.ContainsFunc(items, func(i db.FleetResourceItem) bool { return i.ID == item.ID }) {
			out = append(out, item)
		}
	}
	return out
}

func (s *Server) saveFleetLeft(deviceID string, commandID int64, known []db.FleetResourceItem, left []db.FleetResourceLeft) {
	k, err := json.Marshal(append([]db.FleetResourceItem{}, known...))
	if err != nil {
		return
	}
	l, err := json.Marshal(append([]db.FleetResourceLeft{}, left...))
	if err != nil {
		return
	}
	if err := s.db.Fleet().SaveFleetResourcesLeft(deviceID, commandID, string(k), string(l)); err != nil {
		log.Printf("[fleet] resources %s could not remove: %v", deviceID, err)
	}
}

// maxFleetReason cuts the reason a device gives for a resource it keeps.
const maxFleetReason = 300

// fleetLeftAfter is what a device still has after an answer: the resources it
// may have in place, and those of them it couldn't remove. items and removed
// are the answer's outcomes; a removal of the DNS servers has the id 0 and
// stands for every DNS resource the list no longer has.
func fleetLeftAfter(known []db.FleetResourceItem, items, removed []fleetResourceOutcome) ([]db.FleetResourceItem, []db.FleetResourceLeft) {
	var kept []db.FleetResourceItem
	var left []db.FleetResourceLeft
	wanted := func(id int64) bool {
		return slices.ContainsFunc(items, func(i fleetResourceOutcome) bool { return i.ID == id })
	}
	for _, item := range known {
		if wanted(item.ID) {
			kept = append(kept, item)
		}
	}
	for _, r := range removed {
		if r.Status == "ok" {
			continue
		}
		message := []rune(strings.TrimSpace(r.Message))
		if len(message) > maxFleetReason {
			message = message[:maxFleetReason]
		}
		found := false
		for _, item := range known {
			if wanted(item.ID) || item.ID != r.ID && (r.ID != 0 || item.Type != "dns") {
				continue
			}
			found = true
			kept = append(kept, item)
			left = append(left, db.FleetResourceLeft{ID: item.ID, Type: item.Type, Name: item.Name, Message: string(message)})
		}
		if !found {
			// Sent before the server kept the names
			kind := ""
			if r.ID == 0 {
				kind = "dns"
			}
			left = append(left, db.FleetResourceLeft{ID: r.ID, Type: kind, Message: string(message)})
		}
	}
	return kept, left
}

// fleetResourcesAnswer stores a device's answer to fleet.resources.
func (s *Server) fleetResourcesAnswer(deviceID string, commandID int64, status string, raw json.RawMessage) {
	var result struct {
		Revision string          `json:"revision"`
		Items    json.RawMessage `json:"items"`
		Removed  json.RawMessage `json:"removed"`
	}
	_ = json.Unmarshal(raw, &result)
	fleet := s.db.Fleet()
	state, err := fleet.GetFleetDeviceResources(deviceID)
	if err != nil || state == nil || state.CommandID != commandID {
		return
	}
	items := "[]"
	if len(result.Items) > 0 && json.Valid(result.Items) && strings.HasPrefix(strings.TrimSpace(string(result.Items)), "[") {
		items = string(result.Items)
	}
	var outcomes, removed []fleetResourceOutcome
	_ = json.Unmarshal(result.Items, &outcomes)
	_ = json.Unmarshal(result.Removed, &removed)
	// An answer without a list (the command ran out, an error before the list
	// was read) changes nothing on the device
	if status == "ok" || len(outcomes) > 0 || len(removed) > 0 {
		known, left := fleetLeftAfter(fleetKnown(state), outcomes, removed)
		s.saveFleetLeft(deviceID, commandID, known, left)
	}
	if fleetResourcesDeferred(status, result.Items, result.Removed) {
		if err := fleet.SaveFleetResourcesDeferred(deviceID, commandID, items); err != nil {
			log.Printf("[fleet] resources answer of %s: %v", deviceID, err)
		}
		return
	}
	if err := fleet.SaveFleetResourcesResult(deviceID, commandID, status == "ok", state.Sent, items); err != nil {
		log.Printf("[fleet] resources answer of %s: %v", deviceID, err)
	}
}

// ── Compliance ─────────────────────────────────────────────────────────

// fleetCheck is one check of a compliance scan.
type fleetCheck struct {
	Key     string `json:"key"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail"`
	Fixable bool   `json:"fixable"`
}

// fleetSoftware is one installed program.
type fleetSoftware struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Publisher string `json:"publisher"`
}

// queueFleetScan asks the device for a compliance scan, first fixing what
// it can when remediate is set.
func (s *Server) queueFleetScan(deviceID string, remediate bool) (int64, error) {
	id, err := s.queueFleetCommand(deviceID, fleetComplianceCommand, map[string]bool{"remediate": remediate}, fleetComplianceTTL)
	if err != nil {
		return 0, err
	}
	return id, s.db.Fleet().SaveFleetComplianceRequest(deviceID, id, remediate)
}

// fleetComplianceScore is passed checks / all checks * 100 and the failed
// checks; a scan without checks found nothing wrong.
func fleetComplianceScore(checks []fleetCheck) (score, issues int) {
	if len(checks) == 0 {
		return 100, 0
	}
	passed := 0
	for _, c := range checks {
		if c.OK {
			passed++
		}
	}
	return passed * 100 / len(checks), len(checks) - passed
}

// fleetComplianceAnswer stores a device's scan.
func (s *Server) fleetComplianceAnswer(deviceID string, commandID int64, status string, raw json.RawMessage) {
	record := &db.FleetCompliance{DeviceID: deviceID, CommandID: commandID}
	if status != "ok" {
		record.Status = "error"
	} else {
		var result struct {
			Software []fleetSoftware `json:"software"`
			Checks   []fleetCheck    `json:"checks"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			record.Status = "error"
		} else {
			result.Software = nonNil(result.Software)
			result.Checks = nonNil(result.Checks)
			record.Score, record.Issues = fleetComplianceScore(result.Checks)
			checks, _ := json.Marshal(result.Checks)
			software, _ := json.Marshal(result.Software)
			record.Checks, record.Software = string(checks), string(software)
		}
	}
	if err := s.db.Fleet().SaveFleetComplianceResult(record); err != nil {
		log.Printf("[fleet] compliance answer of %s: %v", deviceID, err)
	}
}

// scheduleFleetScans queues a scan for each device of an organization
// whose last scan is a day old or that never had one, unless a scan asked
// for in the last day still waits for it. With onlyNew it queues one only
// for the devices that never had a scan asked for.
func (s *Server) scheduleFleetScans(now time.Time, onlyNew bool) int {
	devices, _, err := s.fleetOrgDevices("")
	if err != nil {
		log.Printf("[fleet] read the devices to scan: %v", err)
		return 0
	}
	if len(devices) == 0 {
		return 0
	}
	records, err := s.db.Fleet().ListFleetCompliance(devices)
	if err != nil {
		log.Printf("[fleet] read the last scans: %v", err)
		return 0
	}
	queued := 0
	for _, device := range devices {
		if c := records[device]; c != nil {
			if onlyNew && c.RequestedAt.String() != "" {
				continue
			}
			if last, err := time.Parse(time.RFC3339, c.LastScan); err == nil && now.Sub(last) < fleetComplianceEvery {
				continue
			}
			if asked, err := time.Parse(time.RFC3339, c.RequestedAt.String()); err == nil && now.Sub(asked) < fleetComplianceTTL {
				continue
			}
		}
		if s.FleetRestriction(device) != "" {
			continue
		}
		if _, err := s.queueFleetScan(device, false); err == nil {
			queued++
		}
	}
	return queued
}

// ── Answers and the scheduler ──────────────────────────────────────────

// fleetAnswer hands a device's answer to a fleet command to the fleet
// tables. For "running" it returns how long the command stays open.
func (s *Server) fleetAnswer(deviceID, command string, commandID int64, status string, raw json.RawMessage) time.Duration {
	switch command {
	case fleetRunCommand:
		return s.fleetRunAnswer(deviceID, commandID, status, raw)
	case fleetResourcesCommand:
		if status != "running" {
			s.fleetResourcesAnswer(deviceID, commandID, status, raw)
		}
		return fleetResourcesTTL
	case fleetComplianceCommand:
		if status != "running" {
			s.fleetComplianceAnswer(deviceID, commandID, status, raw)
		}
		return fleetComplianceTTL
	}
	if strings.HasPrefix(command, responseCommandPrefix) {
		return s.responseAnswer(deviceID, commandID, status, raw)
	}
	return telemetryCommandTTL
}

// startFleetScheduler runs the fleet scheduler until Stop.
func (s *Server) startFleetScheduler() {
	s.fleet.wg.Add(1)
	go func() {
		defer s.fleet.wg.Done()
		ticker := time.NewTicker(fleetTick)
		defer ticker.Stop()
		for {
			select {
			case <-s.fleet.stop:
				return
			case now := <-ticker.C:
				s.fleetTick(now)
			}
		}
	}()
}

// stopFleetScheduler ends the scheduler and waits for it.
func (s *Server) stopFleetScheduler() {
	s.fleet.stopOnce.Do(func() { close(s.fleet.stop) })
	s.fleet.wg.Wait()
}

// SetFleetLease makes the fleet scheduler run its rounds only while held
// reports true: with several instances on one database, only the one that
// holds the lease queues due tasks and scans. Call it before Start; nil
// runs every round, as a lone server does.
func (s *Server) SetFleetLease(held func() bool) {
	s.fleet.lease = held
}

// fleetTick is one round of the scheduler: due tasks, runs that can no
// longer be answered, scheduled workflows, and the daily scans. An
// instance that doesn't hold the scheduler's lease skips it.
func (s *Server) fleetTick(now time.Time) {
	if s.fleet.lease != nil && !s.fleet.lease() {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[fleet] scheduler: %v", r)
		}
	}()
	s.resendAfterKeyChange(now)
	// Until the console gives the device scopes, nothing scheduled runs:
	// due tasks stay due for the next round
	waits := s.fleetSchedulesWait()
	if !waits {
		s.runDueFleetTasks(now)
	}
	s.sweepStaleFleetRuns()
	s.pruneFleetEvents()
	s.sweepResponse(now)
	if !waits {
		s.runScheduledWorkflows(now)
	}
	// Every hour the scans that are due; in between the devices that
	// joined an organization since, so their first scan doesn't wait for
	// the hour
	if now.Sub(s.fleet.complianceAt) >= time.Hour {
		s.fleet.complianceAt = now
		s.scheduleFleetScans(now, false)
	} else {
		s.scheduleFleetScans(now, true)
	}
}

// runDueFleetTasks starts the tasks whose time has come and sets their
// next time.
func (s *Server) runDueFleetTasks(now time.Time) {
	due, err := s.db.Fleet().ListDueFleetTasks(now)
	if err != nil {
		log.Printf("[fleet] read the due tasks: %v", err)
		return
	}
	for _, task := range due {
		next := ""
		if task.ScheduleType == "cron" {
			next, _ = fleetNextRun("cron", task.ScheduleValue, now)
		}
		if _, _, err := s.runFleetTask(fleetSchedulePrefix+fleetAccount(task.CreatedBy, ""), task, next, nil); err != nil {
			log.Printf("[fleet] scheduled task %d: %v", task.ID, err)
		}
	}
}

// FleetHold is a run of a fleet task that holds the alerts of its devices
// (#618): the console opens a maintenance window for them that ends when
// the last one reported. GraceMin is the window's grace time, -1 for the
// console's default.
type FleetHold struct {
	TaskID    int64
	Name      string
	CreatedBy string
	Devices   []string
	GraceMin  int
}

// SetFleetHolds names who opens the maintenance windows of fleet runs
// that hold alerts (the console); nil for nobody.
func (s *Server) SetFleetHolds(fn func(FleetHold)) {
	if fn == nil {
		s.fleet.holds.Store(nil)
		return
	}
	s.fleet.holds.Store(&fn)
}

// holdFleetRun tells the console of a run of a task that holds alerts.
func (s *Server) holdFleetRun(task *db.FleetTask, devices []string) {
	fn := s.fleet.holds.Load()
	if fn == nil || !task.HoldAlerts || len(devices) == 0 {
		return
	}
	grace := -1
	if task.HoldGraceMin != nil {
		grace = *task.HoldGraceMin
	}
	(*fn)(FleetHold{TaskID: task.ID, Name: task.Name, CreatedBy: task.CreatedBy, Devices: devices, GraceMin: grace})
}
