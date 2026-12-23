package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The wazuh_agent fleet task (docs/wazuh-agent-job.md): the console's
// Wazuh service registers the agent and makes one task per device
// (QueueWazuhAgentTask); the fleet delivers it like any task, adds the
// enrolment while it seals the answer for the device (wazuhEnrolments),
// and tells the service of every answer (WazuhAgentJobs.RunAnswered).
// People can't create, change, run again or retry such a task through
// the fleet's own routes: what it needs (the registration, the key) is
// the Wazuh service's.

const (
	// FleetTypeWazuhAgent is the task type.
	FleetTypeWazuhAgent = "wazuh_agent"
	// WazuhAgentCapability is what a client lists in its identity when it
	// takes the task.
	WazuhAgentCapability = "wazuh_agent_v1"
	// WazuhAgentWait is how long a wazuh_agent task waits for its device:
	// as long as the enrolment key is kept (wazuh.EnrolmentWait).
	WazuhAgentWait = 24 * time.Hour
	// WazuhAgentTimeout is the device's time limit for the job.
	WazuhAgentTimeout = 900
)

// WazuhAgentRun is a wazuh_agent run as an answer of its device left it.
type WazuhAgentRun struct {
	RunID  int64
	TaskID int64
	// Status is the run's state after the answer (db.FleetRun*), Answer
	// the device's status ("running", "ok", "error", ...)
	Status string
	// NotPickedUp: the run timed out before the device ever started it
	NotPickedUp bool
	Answer      string
	Result      json.RawMessage
}

// WazuhAgentJobs is what the console's Wazuh service gives the fleet.
type WazuhAgentJobs interface {
	// Enrolment decides on the command of run runID of the device for a
	// sealed answer: send it (with the enrolment object when there is
	// one), hold it back for now, or withdraw the run. job is the run's
	// wazuh_agent object, deviceKey the signing key the server pinned for
	// the device, which verified its heartbeat.
	Enrolment(deviceID string, runID int64, job json.RawMessage, deviceKey []byte) (json.RawMessage, EnrolmentDecision)
	// RunAnswered is told of each answer of a wazuh_agent run and of its
	// end by a cancel or a timeout (Answer empty), after the
	// run was updated. It must not block: the heartbeat waits for it.
	RunAnswered(deviceID string, run WazuhAgentRun)
}

// EnrolmentDecision is what becomes of a wazuh_agent command in a sealed
// answer.
type EnrolmentDecision int

const (
	// EnrolmentSend sends the command.
	EnrolmentSend EnrolmentDecision = iota
	// EnrolmentHold leaves it queued for a later answer.
	EnrolmentHold
	// EnrolmentWithdraw ends its run: the command never goes out.
	EnrolmentWithdraw
)

type wazuhJobsHolder struct{ jobs WazuhAgentJobs }

// SetWazuhAgentJobs names the console's Wazuh service; nil for none
// (wazuh_agent tasks then go out without an enrolment).
func (s *Server) SetWazuhAgentJobs(jobs WazuhAgentJobs) {
	if jobs == nil {
		s.fleet.wazuh.Store(nil)
		return
	}
	s.fleet.wazuh.Store(&wazuhJobsHolder{jobs: jobs})
}

func (s *Server) wazuhJobs() WazuhAgentJobs {
	if h := s.fleet.wazuh.Load(); h != nil {
		return h.jobs
	}
	return nil
}

// DeviceCapable reports whether the device's last verified identity
// lists capability.
func (s *Server) DeviceCapable(deviceID, capability string) bool {
	return slices.Contains(s.verifiedIdentity(deviceID).Capabilities, capability)
}

// FleetRestriction is why the device takes no fleet task, "" when it
// takes them.
func (s *Server) FleetRestriction(deviceID string) string {
	return s.fleetRestriction(deviceID)
}

// WazuhFleetFact is what the Wazuh rollout reads of a device: the
// capabilities its client announced, why it takes no fleet task ("" when
// it takes them), the signing key the server pinned and its product.
type WazuhFleetFact struct {
	Capabilities []string
	Restriction  string
	Key          []byte
	// Product is the product SKU of the device's verified identity, ""
	// when it named none; Companion is its "companion": the installed
	// Companion (companion=Y from the MSI's install-time file)
	Product   string
	Companion bool
}

// WazuhFleetFacts reads the facts of many devices with a few reads of
// sets, not three reads a device. A device it can't read is missing.
func (s *Server) WazuhFleetFacts(deviceIDs []string) (map[string]WazuhFleetFact, error) {
	verified, err := s.db.GetTelemetrySnapshots(db.VerifiedIdentityKind, deviceIDs)
	if err != nil {
		return nil, err
	}
	identities := make(map[string]verifiedDeviceIdentity, len(deviceIDs))
	var legacy []string
	for _, id := range deviceIDs {
		var identity verifiedDeviceIdentity
		if snap := verified[id]; snap != nil && snap.Payload != "" {
			_ = json.Unmarshal([]byte(snap.Payload), &identity)
		}
		identities[id] = identity
		if identity.ProductSKU == "" {
			legacy = append(legacy, id)
		}
	}
	reported, err := s.db.GetTelemetrySnapshots("identity", legacy)
	if err != nil {
		return nil, err
	}
	peers := map[string]*db.Peer{}
	for start := 0; start < len(deviceIDs); start += 500 {
		set, err := s.db.GetPeersByIDs(deviceIDs[start:min(start+500, len(deviceIDs))])
		if err != nil {
			return nil, err
		}
		maps.Copy(peers, set)
	}
	out := make(map[string]WazuhFleetFact, len(deviceIDs))
	for _, id := range deviceIDs {
		identity := identities[id]
		product, companion := identity.ProductSKU, identity.Companion != nil && *identity.Companion
		if companion {
			product = companionSKU
		}
		f := WazuhFleetFact{Capabilities: identity.Capabilities, Product: product, Companion: companion,
			Restriction: restrictionOf(identity, func() *db.TelemetrySnapshot { return reported[id] })}
		if p := peers[id]; p != nil && len(p.PK) > 0 {
			f.Key = append([]byte(nil), p.PK...)
		}
		out[id] = f
	}
	return out, nil
}

// FleetAccountScope is the device scope of a console account for fleet
// tasks: the devices it reaches (nil for all). An account that no longer
// exists, is disabled or may not manage devices answers
// ErrFleetAccountGone, ErrFleetAccountDisabled or ErrFleetAccountNoFleet.
func (s *Server) FleetAccountScope(account string) (func(string) bool, error) {
	return s.fleetDeviceScope(account)
}

// ErrWazuhAgentBusy is a device with a wazuh_agent run still open.
var ErrWazuhAgentBusy = errors.New("a Wazuh agent task of this device is still open")

// QueueWazuhAgentTask makes a wazuh_agent task for one device and runs
// it: job is the task's wazuh_agent object without the enrolment.
// account is the console account it runs for (its device scope holds,
// as for every task). It answers the task's and the run's ids; a run
// that was left out (outside the account's scope) is an error.
func (s *Server) QueueWazuhAgentTask(account, orgID, deviceID, name string, job json.RawMessage) (taskID, runID int64, err error) {
	if !json.Valid(job) || len(job) > maxScriptBytes {
		return 0, 0, fmt.Errorf("fleet: the Wazuh agent job is not valid")
	}
	fleet := s.db.Fleet()
	task := &db.FleetTask{Name: name, Type: FleetTypeWazuhAgent, Targets: deviceID, ScheduleType: "immediate",
		Script: string(job), Timeout: WazuhAgentTimeout, CreatedBy: account, OrgID: orgID}
	if err := fleet.CreateFleetTask(task); err != nil {
		return 0, 0, err
	}
	queued, skipped, err := s.runFleetTask(account, task, "", &fleetTargets{Devices: []string{deviceID}})
	if err != nil {
		return task.ID, 0, err
	}
	if queued != 1 || len(skipped) > 0 {
		runs, _ := fleet.ListFleetRuns(task.ID, 0)
		reason := "the device was left out"
		for _, r := range runs {
			if r.DeviceID == deviceID && r.Output != "" {
				reason = r.Output
			}
		}
		return task.ID, 0, fmt.Errorf("fleet: %s", strings.TrimSuffix(reason, "."))
	}
	runs, err := fleet.ListFleetRuns(task.ID, 0)
	if err != nil {
		return task.ID, 0, err
	}
	for _, r := range runs {
		if r.DeviceID == deviceID {
			return task.ID, r.ID, nil
		}
	}
	return task.ID, 0, fmt.Errorf("fleet: the run was not made")
}

// fleetWazuhArgs are the arguments of fleet.run for a wazuh_agent task:
// the job instead of a script.
type fleetWazuhArgs struct {
	RunID   int64           `json:"run_id"`
	TaskID  int64           `json:"task_id"`
	Type    string          `json:"type"`
	Timeout int             `json:"timeout_seconds"`
	Job     json.RawMessage `json:"wazuh_agent"`
}

// fleetCommandArgs are the arguments of fleet.run for the task's type,
// and how long the command waits for its device.
func fleetCommandArgs(task *db.FleetTask, run *db.FleetRun, timeout int) (any, time.Duration) {
	if task.Type == FleetTypeWazuhAgent {
		job := json.RawMessage(task.Script)
		if !json.Valid(job) {
			job = json.RawMessage(`{}`)
		}
		// Delivered within the time the key is kept; a run that started
		// keeps its command open for its own time limit (fleetRunAnswer)
		return fleetWazuhArgs{RunID: run.ID, TaskID: task.ID, Type: task.Type, Timeout: timeout, Job: job}, WazuhAgentWait
	}
	return fleetRunArgs{RunID: run.ID, TaskID: task.ID, Type: task.Type, Script: task.Script, Shell: "auto", Timeout: timeout},
		fleetDeliveryWait + time.Duration(timeout)*time.Second
}

// wazuhEnrolments gives the wazuh_agent commands of a sealed answer
// their enrolment: a copy of commands with the enrolment in each job that
// has one. Only the sealed answer calls it, so the key is in no answer
// that goes out in clear, and never in the stored command.
//
// signer is the key that authenticated the heartbeat: the enrolment is
// sealed to the response key that signer signed, so it goes out only
// while the signer is still the device's pinned key. A device re-keyed
// between the heartbeat's check and this answer gets its command later.
func (s *Server) wazuhEnrolments(deviceID string, commands []queuedTelemetryCommand, signer []byte) []queuedTelemetryCommand {
	jobs := s.wazuhJobs()
	var deviceKey []byte
	out := make([]queuedTelemetryCommand, 0, len(commands))
	for _, c := range commands {
		args, runID, taskID, ok := wazuhCommand(c)
		if !ok {
			out = append(out, c)
			continue
		}
		// Without the Wazuh service, or without the device's pinned key,
		// the command waits
		if jobs == nil {
			continue
		}
		if deviceKey == nil {
			peer, err := s.db.GetPeer(deviceID)
			if err != nil || peer == nil || len(peer.PK) == 0 || len(signer) == 0 || !bytes.Equal(peer.PK, signer) {
				continue
			}
			deviceKey = peer.PK
		}
		enrolment, decision := jobs.Enrolment(deviceID, runID, args["wazuh_agent"], deviceKey)
		switch decision {
		case EnrolmentHold:
			continue
		case EnrolmentWithdraw:
			// A stale ensure must not reach the device at all
			s.WithdrawWazuhAgentRun(taskID, runID, "Withdrawn: the device, its organization or the connection changed since the task was made.")
			continue
		}
		if enrolment != nil {
			var job map[string]json.RawMessage
			if json.Unmarshal(args["wazuh_agent"], &job) != nil || job == nil {
				continue
			}
			job["enrolment"] = enrolment
			raw, err := json.Marshal(job)
			if err != nil {
				continue
			}
			args["wazuh_agent"] = raw
			if c.Args, err = json.Marshal(args); err != nil {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

// wazuhCommand reads a fleet.run command of a wazuh_agent task: its
// arguments, run and task; ok is false for any other command.
func wazuhCommand(c queuedTelemetryCommand) (args map[string]json.RawMessage, runID, taskID int64, ok bool) {
	if c.Command != fleetRunCommand || json.Unmarshal(c.Args, &args) != nil {
		return nil, 0, 0, false
	}
	var typ string
	if json.Unmarshal(args["type"], &typ) != nil || typ != FleetTypeWazuhAgent {
		return nil, 0, 0, false
	}
	if json.Unmarshal(args["run_id"], &runID) != nil || json.Unmarshal(args["task_id"], &taskID) != nil {
		return nil, 0, 0, false
	}
	return args, runID, taskID, true
}

// wazuhRunAnswered tells the Wazuh service of an answer to a run.
func (s *Server) wazuhRunAnswered(deviceID string, run *db.FleetRun, answer string, raw json.RawMessage) {
	jobs := s.wazuhJobs()
	if jobs == nil || run == nil || run.TaskType != FleetTypeWazuhAgent {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[fleet] the Wazuh service failed on run %d: %v", run.ID, r)
		}
	}()
	jobs.RunAnswered(deviceID, WazuhAgentRun{RunID: run.ID, TaskID: run.TaskID, Status: run.Status, Answer: answer,
		NotPickedUp: run.Status == db.FleetRunTimeout && run.StartedAt.IsZero(),
		Result:      append(json.RawMessage(nil), raw...)})
}

// wazuhAgentTaskRefusal is the answer to a change, a run or a retry of a
// wazuh_agent task through the fleet's routes.
const wazuhAgentTaskRefusal = "Tasks that install the Wazuh agent are made and started through the device's Wazuh agent action"

// refuseWazuhAgentTask refuses a run or retry of a wazuh_agent task:
// its enrolment belongs to the Wazuh service. It reports whether it did.
func refuseWazuhAgentTask(w http.ResponseWriter, task *db.FleetTask) bool {
	if task.Type != FleetTypeWazuhAgent {
		return false
	}
	writeJSON(w, http.StatusConflict, map[string]any{"error": wazuhAgentTaskRefusal, "code": "wazuh_agent_task"})
	return true
}

// DeviceSigningKey is the signing key the server pinned for the device,
// nil when it has none.
func (s *Server) DeviceSigningKey(deviceID string) []byte {
	peer, err := s.db.GetPeer(deviceID)
	if err != nil || peer == nil || len(peer.PK) == 0 {
		return nil
	}
	return append([]byte(nil), peer.PK...)
}

// WithdrawWazuhAgentRun ends an open run of a wazuh_agent task before its
// device ran it: the waiting command is completed as cancelled, so it
// never reaches the device, and the run ends cancelled with note. It
// reports whether it ended one.
func (s *Server) WithdrawWazuhAgentRun(taskID, runID int64, note string) bool {
	fleet := s.db.Fleet()
	task, err := fleet.GetFleetTask(taskID)
	if err != nil || task == nil || task.Type != FleetTypeWazuhAgent {
		return false
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	open, err := fleet.ListOpenFleetRuns(taskID)
	if err != nil {
		return false
	}
	for _, run := range open {
		if run.ID != runID {
			continue
		}
		if run.CommandID > 0 {
			_ = s.db.CompleteTelemetryCommand(run.DeviceID, run.CommandID, db.FleetRunCancelled, "")
		}
		run.Status, run.FinishedAt, run.Output = db.FleetRunCancelled, httpx.TimeOf(time.Now()), note
		if s.finishFleetRun(task, run) {
			_, _ = fleet.RefreshFleetTaskStatus(task.ID)
			return true
		}
	}
	return false
}
