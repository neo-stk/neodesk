package automation

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A command of this tab goes to its device as a fleet task (#856): the
// fleet queues it in the sealed heartbeat answer, which NeoDesk clients
// read, and keeps its run's state and output. The command's row names
// the task and takes the run's state each time the commands are read.

// fleetTypes are the fleet task types the command types run as: a script
// in the device's own shell (PowerShell on Windows, sh elsewhere), and a
// restart of the computer.
var fleetTypes = map[string]string{"shell": "script", "reboot": "restart"}

// deviceScope is the device scope of the request's account, nil when it
// sees every device: whether there is a limit is decided first, and only
// for an account that has one is the scope read over every device of the
// device layer, deleted ones included, which knows their folders and tags.
func (h *handlers) deviceScope(r *http.Request) (*access.DeviceScope, error) {
	ctx := r.Context()
	return h.d.DeviceGroups.LimitedScope(ctx, kit.User(r), func() []*goapi.Object {
		return h.d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{IncludeDeleted: true})
	})
}

// inFleetSection lets a request on when the account's panel access
// reaches the fleet section at the level the method needs there, as the
// fleet page's own routes ask: a command is a fleet task, so a policy or
// an API token that keeps the account out of the fleet keeps it out of
// the commands too.
func (h *handlers) inFleetSection(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := kit.Access(r)
		section := c.Section
		verdict := c.GuardRoute(r.Method, "/api/panel/fleet/tasks", nil)
		c.Section = section
		if !verdict.Decision.Passed() {
			h.d.Refuse(w, r, verdict.Decision)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// deviceKnown lets a device on that the API server knows. Otherwise it
// answered: 400 for one it doesn't know, and the API server's failure
// when the call failed.
func (h *handlers) deviceKnown(w http.ResponseWriter, r *http.Request, device string) bool {
	peer, err := h.d.GoAPI.FindPeer(r.Context(), device)
	if err != nil {
		status, data := goapipath.FailureOf(err, "Go server unreachable")
		goapipath.WriteJSON(w, r, status, data)
		return false
	}
	if peer == nil {
		kit.FailText(w, r, http.StatusBadRequest, "Unknown device")
		return false
	}
	return true
}

type commandSent struct {
	Success bool    `json:"success"`
	Command *record `json:"command"`
}

// fleetCreated is what the API server answers a new fleet task with.
type fleetCreated struct {
	ID int64 `json:"id"`
}

// sendCommand answers POST commands with the body {device_id,
// command_type?, payload} and the command as it is stored, once its fleet
// task is queued for the device.
//
// The device has to be the id, as text, of a device the API server knows
// and the account's device scope holds (403 otherwise), the type, when
// given, shell or reboot, and the payload, for shell, a script that is
// not blank; reboot takes none. The fleet then decides as for a task of
// the fleet page: a device whose app takes no fleet work is refused with
// the fleet's answer, and so is any other refusal of the fleet.
func (h *handlers) sendCommand(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	device := jsbind.Of(body.Get("device_id"))
	if !device.Truthy() {
		kit.FailText(w, r, http.StatusBadRequest, "device_id is required")
		return
	}
	if !device.IsString() {
		kit.FailText(w, r, http.StatusBadRequest, "Invalid device_id")
		return
	}
	commandType := jsbind.Of(body.Get("command_type"))
	if commandType.Truthy() && !oneOf(commandTypes, commandType) {
		kit.FailText(w, r, http.StatusBadRequest, "Invalid command_type. Valid: shell, reboot")
		return
	}
	commandType = commandType.Or(jsbind.String("shell"))
	payload := jsbind.Of(body.Get("payload"))
	script := ""
	if commandType.Str() == "shell" {
		if !payload.IsString() || jsbind.Trim(payload.Str()) == "" {
			kit.FailText(w, r, http.StatusBadRequest, "payload is required")
			return
		}
		script = jsbind.Trim(payload.Str())
	}
	if !h.deviceKnown(w, r, device.Str()) {
		return
	}
	scope, err := h.deviceScope(r)
	if err != nil {
		kit.InternalError(w, r, h.log, "Command create error", err)
		return
	}
	if !scope.Has(device.Str()) {
		kit.FailText(w, r, http.StatusForbidden, "Device is outside your device scope")
		return
	}

	creator := kit.User(r).Username
	// The command is stored before its task is made: one that can't be
	// stored never runs. Until its task is known it reads not_delivered
	command, err := createCommand(r.Context(), h.db, newCommand{
		DeviceID:    device,
		CommandType: commandType.Str(),
		Payload:     script,
		CreatedBy:   creator,
	})
	if err != nil {
		kit.InternalError(w, r, h.log, "Command create error", err)
		return
	}
	id := command.number("id")
	// What follows is finished also for a client that is gone
	ctx := context.WithoutCancel(r.Context())
	refused := func() {
		if err := deleteCommand(ctx, h.db, id); err != nil {
			h.log.Error("Refused command delete error:", err)
		}
	}
	task := goapi.NewObject(
		"name", "Remote command: "+commandType.Str()+" on "+device.Str(),
		"type", fleetTypes[commandType.Str()],
		"targets", device.Str(),
		"script", script,
		"created_by", creator,
	)
	// The API server's route the fleet page creates its tasks with
	resp, err := h.d.GoAPI.Post(ctx, "/fleet/tasks", goapipath.Body(task))
	if err != nil {
		refused()
		status, data := goapipath.FailureOf(err, "Go server unreachable")
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	var created fleetCreated
	if err := resp.Decode(&created); err != nil || created.ID <= 0 {
		refused()
		kit.InternalError(w, r, h.log, "Command create error", errNoTask)
		return
	}
	if command, err = sendWithTask(ctx, h.db, id, created.ID); err != nil {
		// The answer is a failure, so the device must not run it
		if _, cerr := h.d.GoAPI.Post(ctx, "/fleet/tasks/"+strconv.FormatInt(created.ID, 10)+"/cancel"); cerr != nil {
			h.log.Error("Fleet task "+strconv.FormatInt(created.ID, 10)+" of a failed command can't be cancelled:", cerr)
		}
		kit.InternalError(w, r, h.log, "Command create error", err)
		return
	}
	h.log.Info("Command sent to " + device.Str() + " as fleet task " + strconv.FormatInt(created.ID, 10) + ": " + commandType.Str())
	kit.JSON(w, r, http.StatusCreated, commandSent{Success: true, Command: command})
}

// errNoTask is an answer of the API server to a new task without its id.
var errNoTask = errors.New("the fleet answered without a task id")

type commandList struct {
	Commands []record `json:"commands"`
	Total    int      `json:"total"`
}

// commands answers GET commands?device_id=&status=&limit=: the commands
// of the devices in the account's device scope, the one created last
// first, each without its result (see listCommands). The open ones of
// the answer first take the state of their fleet runs, and with a status
// filter all the open ones do, since any of them may have come to that
// status meanwhile. Each filter is one
// text, and an empty one does not filter; the limit is limitOf's.
// Anything else is refused with 400.
func (h *handlers) commands(w http.ResponseWriter, r *http.Request) {
	var filter commandFilter
	if !readFilters(w, r, filterInto{"device_id", &filter.DeviceID}, filterInto{"status", &filter.Status}) {
		return
	}
	limit, ok := limitOf(r)
	if !ok {
		kit.FailText(w, r, http.StatusBadRequest, "Invalid limit")
		return
	}
	filter.Limit = limit
	scope, err := h.deviceScope(r)
	if err != nil {
		kit.InternalError(w, r, h.log, "Commands list error", err)
		return
	}
	if !scope.Unlimited() {
		filter.Devices = scope.IDs()
		filter.Limited = true
	}
	if filter.Status != "" {
		open := filter
		open.Status, open.Open, open.Limit = "", true, maxRows
		waiting, err := listCommands(r.Context(), h.db, open)
		if err != nil {
			kit.InternalError(w, r, h.log, "Commands list error", err)
			return
		}
		h.settle(r.Context(), waiting)
	}
	commands, err := listCommands(r.Context(), h.db, filter)
	if err == nil && filter.Status == "" && h.settle(r.Context(), commands) {
		// What the answer shows took a new state: read it again
		commands, err = listCommands(r.Context(), h.db, filter)
	}
	if err != nil {
		kit.InternalError(w, r, h.log, "Commands list error", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, commandList{Commands: commands, Total: len(commands)})
}

// command answers GET commands/{id}: the command with its result, after
// it took the state of its fleet run. A command for a device outside the
// account's device scope is not found.
func (h *handlers) command(w http.ResponseWriter, r *http.Request) {
	id, ok := idOf(r)
	if !ok {
		kit.FailText(w, r, http.StatusNotFound, "Command not found")
		return
	}
	command, err := commandByID(r.Context(), h.db, id)
	if err != nil {
		kit.InternalError(w, r, h.log, "Command get error", err)
		return
	}
	if command != nil {
		scope, err := h.deviceScope(r)
		if err != nil {
			kit.InternalError(w, r, h.log, "Command get error", err)
			return
		}
		if !scope.Has(command.text("device_id")) {
			command = nil
		}
	}
	if command == nil {
		kit.FailText(w, r, http.StatusNotFound, "Command not found")
		return
	}
	if h.settle(r.Context(), []record{*command}) {
		if command, err = commandByID(r.Context(), h.db, id); err != nil || command == nil {
			kit.InternalError(w, r, h.log, "Command get error", err)
			return
		}
	}
	kit.JSON(w, r, http.StatusOK, command)
}

// fleetTaskRuns is what the API server answers for one fleet task.
type fleetTaskRuns struct {
	Runs []fleetRun `json:"runs"`
}

// fleetRun is one device's part of a run of a fleet task.
type fleetRun struct {
	ID         int64  `json:"id"`
	Batch      int    `json:"batch"`
	DeviceID   string `json:"device_id"`
	Status     string `json:"status"`
	Output     string `json:"output"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
}

// commandStatus is the command's state for a fleet run's: the fleet's own
// names, with success as completed, the name the commands always had.
func commandStatus(run string) string {
	if run == "success" {
		return "completed"
	}
	return run
}

// undeliverableAfter is how long a command may stay open. The fleet gives
// a device seven days to take a task and a task at most an hour to run,
// with ten minutes to spare (api fleetDeliveryWait, fleetTimeout,
// fleetRunSlack); a command still open after eight days will not finish.
const undeliverableAfter = 8 * 24 * time.Hour

// notDelivered is the run of a command that can never finish: its fleet
// task is gone, its device is gone, or it is older than undeliverableAfter.
var notDelivered = fleetRun{Status: "not_delivered"}

// settle gives the open commands among rows, the ones a reader is about
// to see, the state, output and times of their fleet task's latest run,
// and ends the ones that can never finish as not_delivered. A command the
// API server cannot answer for now stays as it is. It reports whether a
// command changed.
func (h *handlers) settle(ctx context.Context, rows []record) bool {
	cutoff := time.Now().Add(-undeliverableAfter)
	changed := false
	for _, command := range rows {
		status, task := command.text("status"), command.number("fleet_task_id")
		if status != "pending" && status != "running" || !task.Truthy() {
			continue
		}
		at, dated := command.instant("created_at")
		run, ok := h.fleetRunOf(ctx, command.text("device_id"), task.ToString(), dated && at.Before(cutoff))
		if !ok {
			continue
		}
		done, err := settleCommand(ctx, h.db, command.number("id"), run)
		if err != nil {
			h.log.Error("Command settle error:", err)
			continue
		}
		changed = changed || done
	}
	return changed
}

// fleetRunOf is the latest run of a command's fleet task on its device,
// or notDelivered. ok is false when there is nothing to tell yet.
func (h *handlers) fleetRunOf(ctx context.Context, device, task string, tooOld bool) (run fleetRun, ok bool) {
	if tooOld {
		return notDelivered, true
	}
	resp, err := h.d.GoAPI.Get(ctx, "/fleet/tasks/"+goapi.EncodeURIComponent(task)+"?batch=1")
	if err != nil {
		if goapi.AsError(err).Status() == http.StatusNotFound {
			return notDelivered, true
		}
		return run, false
	}
	var answer fleetTaskRuns
	if resp.Decode(&answer) != nil {
		return run, false
	}
	var latest *fleetRun
	for i := range answer.Runs {
		r := &answer.Runs[i]
		if r.DeviceID != "" && r.DeviceID != device {
			continue
		}
		if latest == nil || r.Batch > latest.Batch || r.Batch == latest.Batch && r.ID > latest.ID {
			latest = r
		}
	}
	if latest == nil {
		return run, false
	}
	if latest.Status == "pending" || latest.Status == "running" {
		// A device that was deleted for good takes nothing any more
		if _, err := h.d.GoAPI.Get(ctx, "/peers/"+goapi.EncodeURIComponent(device)); err != nil && goapi.AsError(err).Status() == http.StatusNotFound {
			return notDelivered, true
		}
	}
	return *latest, true
}

// settleCommand writes a fleet run's state onto an open command. It
// reports whether the row changed.
func settleCommand(ctx context.Context, db *store.DB, id jsbind.Value, run fleetRun) (bool, error) {
	status := commandStatus(run.Status)
	if status == "pending" {
		return false, nil
	}
	result := any(nil)
	if run.Output != "" {
		result = run.Output
	}
	at := func(text string) any {
		t, err := time.Parse(time.RFC3339Nano, text)
		if err != nil || t.IsZero() {
			return nil
		}
		return db.TimeArg(t)
	}
	started, finished := at(run.StartedAt), at(run.FinishedAt)
	if status != "running" && finished == nil {
		finished = at(time.Now().UTC().Format(time.RFC3339))
	}
	if status == "running" {
		finished = nil
	}
	n, err := db.Exec(ctx, `UPDATE remote_commands SET status = ?, result = ?,
		executed_at = COALESCE(?, executed_at), completed_at = ?
		WHERE id = ? AND status IN ('pending', 'running') AND (status <> ? OR COALESCE(result, '') <> COALESCE(?, ''))`,
		status, result, started, finished, int64(id.ToNumber()), status, result)
	if err != nil {
		return false, err
	}
	rows, _ := n.RowsAffected()
	return rows > 0, nil
}
