package api

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/audit"
	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

const (
	telemetryMaxPayloadBytes = 512_000
	telemetryCommandTTL      = 10 * time.Minute
)

var allowedTelemetryCommands = map[string]bool{
	"collect.hardware":  true,
	"collect.metrics":   true,
	"collect.services":  true,
	"collect.processes": true,
	"collect.events":    true,
	"collect.activity":  true,
	"files.browse":      true,
	"files.read":        true,
	"service.control":   true,
	"process.terminate": true,
	updateNowCommand:    true,
}

type clientTelemetryEnvelope struct {
	Schema      int             `json:"telemetry_schema"`
	SampleID    string          `json:"sample_id"`
	CollectedAt string          `json:"collected_at"`
	Metrics     json.RawMessage `json:"metrics"`
	// IdleSeconds is the time without input, from an app that may tell it.
	// It is beside the metrics because those are stored; Status says in
	// idle whether the app shares it.
	IdleSeconds *float64                       `json:"idle_seconds"`
	Status      map[string]string              `json:"status"`
	Snapshots   []clientTelemetrySnapshot      `json:"snapshots"`
	Results     []clientTelemetryCommandResult `json:"results"`
}

type clientTelemetrySnapshot struct {
	Kind        string          `json:"kind"`
	SampleID    string          `json:"sample_id"`
	Status      string          `json:"status"`
	CollectedAt string          `json:"collected_at"`
	Data        json.RawMessage `json:"data"`
}

type clientTelemetryCommandResult struct {
	ID     int64           `json:"id"`
	Status string          `json:"status"`
	Result json.RawMessage `json:"result"`
}

type queuedTelemetryCommand struct {
	ID      int64           `json:"id"`
	Command string          `json:"command"`
	Args    json.RawMessage `json:"args"`
	Expires string          `json:"expires_at"`
}

func telemetryStatus(status string) string {
	switch status {
	case "ok", "unsupported", "permission_denied", "unavailable", "error":
		return status
	default:
		return "error"
	}
}

func telemetryJSON(raw json.RawMessage, max int) (string, error) {
	if len(raw) == 0 {
		return "{}", nil
	}
	if len(raw) > max || !json.Valid(raw) {
		return "", fmt.Errorf("invalid telemetry JSON")
	}
	return string(raw), nil
}

func (s *Server) saveTelemetrySnapshot(deviceID, kind, sampleID, status, collectedAt string, data json.RawMessage) {
	if strings.TrimSpace(kind) == "" || len(kind) > 32 {
		return
	}
	payload, err := telemetryJSON(data, telemetryMaxPayloadBytes)
	if err != nil {
		return
	}
	if collectedAt == "" {
		collectedAt = httpx.ISOTime(time.Now())
	}
	if err := s.db.SaveTelemetrySnapshot(&db.TelemetrySnapshot{
		DeviceID:    deviceID,
		Kind:        kind,
		SampleID:    sampleID,
		Status:      telemetryStatus(status),
		Payload:     payload,
		CollectedAt: httpx.StoredTime(collectedAt),
	}); err != nil {
		s.auditLog.Log(audit.ActionTelemetrySnapshotError, deviceID, kind,
			map[string]string{"error": err.Error()})
	}
}

func (s *Server) saveClientTelemetry(deviceID string, raw json.RawMessage) {
	if len(raw) == 0 || len(raw) > telemetryMaxPayloadBytes {
		return
	}
	var envelope clientTelemetryEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return
	}
	if envelope.Schema != 0 && envelope.Schema != 1 {
		return
	}
	if len(envelope.Metrics) > 0 {
		s.saveTelemetrySnapshot(deviceID, "metrics", envelope.SampleID, envelope.Status["metrics"],
			envelope.CollectedAt, envelope.Metrics)
		s.savePeerUsage(deviceID, envelope)
	}
	for _, snapshot := range envelope.Snapshots {
		s.saveDeviceSnapshot(deviceID, snapshot)
	}
	// What a device's root service does, only that one answers
	whose := everyCommand
	if s.hasRootService(deviceID) {
		whose = s.appCommandsOf(deviceID)
	}
	s.saveCommandResults(deviceID, envelope.Results, whose)
}

// saveCommandResults stores what a device answered to its commands. whose
// says which commands the sender may answer.
func (s *Server) saveCommandResults(deviceID string, results []clientTelemetryCommandResult, whose commandFilter) {
	// Older clients batch by size only. Bound each lookup without losing
	// the remaining answers when many short jobs finish together.
	for batch := range slices.Chunk(results, 64) {
		s.saveCommandBatch(deviceID, batch, whose)
	}
}

func (s *Server) saveCommandBatch(deviceID string, results []clientTelemetryCommandResult, whose commandFilter) {
	open := s.openTelemetryCommands(deviceID, results)
	for _, result := range results {
		// A device completes only commands queued for it.
		command := open[result.ID].Command
		if result.ID <= 0 || command == "" || !whose(command, open[result.ID].Args) {
			continue
		}
		var resultObject struct {
			Snapshot *clientTelemetrySnapshot `json:"snapshot"`
		}
		if len(result.Result) > 0 && json.Unmarshal(result.Result, &resultObject) == nil &&
			resultObject.Snapshot != nil {
			s.saveDeviceSnapshot(deviceID, *resultObject.Snapshot)
		}
		resultJSON, err := telemetryJSON(result.Result, 256_000)
		if err != nil {
			resultJSON = `{"status":"error","code":"invalid_result"}`
		}
		status := result.Status
		if status == "running" {
			// The device started it and answers again when it is done: the
			// command stays open for that answer and is not handed out again.
			keep := s.fleetAnswer(deviceID, command, result.ID, status, result.Result)
			if err := s.db.MarkTelemetryCommandRunning(deviceID, result.ID, time.Now().Add(keep)); err != nil {
				s.auditLog.Log(audit.ActionTelemetryCommandResult, deviceID, fmt.Sprint(result.ID),
					map[string]string{"error": err.Error()})
			}
			continue
		}
		switch status {
		case "queued", "ok", "rejected", "unsupported", "permission_denied", "deferred", "error", "timeout":
		default:
			status = "error"
		}
		if err := s.db.CompleteTelemetryCommand(deviceID, result.ID, status, resultJSON); err != nil {
			s.auditLog.Log(audit.ActionTelemetryCommandResult, deviceID, fmt.Sprint(result.ID),
				map[string]string{"error": err.Error()})
			continue
		}
		if command == updateNowCommand {
			s.noteUpdateNowAnswer(deviceID, result.ID, status, result.Result)
		}
		s.fleetAnswer(deviceID, command, result.ID, status, result.Result)
	}
}

// telemetryMetrics is the metrics object of a NeoDesk client's telemetry.
type telemetryMetrics struct {
	CPU       *float64 `json:"cpu_percent"`
	CPUWindow *float64 `json:"cpu_window_seconds"`
	Memory    *float64 `json:"memory_percent"`
	// Disk is the used part of all disks together
	Disk *float64 `json:"disk_percent"`
	// FullestDisk is the used part of the fullest disk, without removable
	// disks and network mounts, which the alert rules on disk use watch.
	// An app that knows the member sends it always, null when it can't tell
	FullestDisk json.RawMessage `json:"fullest_disk_percent"`
	Network     *struct {
		// Bits per second
		Received    *float64 `json:"received_bps"`
		Transmitted *float64 `json:"transmitted_bps"`
	} `json:"network"`
}

// percent is a share between 0 and 100, or nil.
func percent(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return nil
	}
	p := math.Min(100, math.Max(0, *v))
	return &p
}

// rate is a value from 0 up (a rate in bits per second, as peer_metrics
// holds it, or a time), or nil.
func rate(bitsPerSecond *float64) *float64 {
	if bitsPerSecond == nil || math.IsNaN(*bitsPerSecond) || math.IsInf(*bitsPerSecond, 0) || *bitsPerSecond < 0 {
		return nil
	}
	return bitsPerSecond
}

// savePeerUsage adds the metrics of a telemetry heartbeat to the device's
// usage history (peer_metrics), which the device page draws. The CPU value
// counts only with the time it covers: clients up to 1.5.0-rc.7 sent the
// reading of a single refresh, 100 on Windows and 0 on Linux whatever the
// load (L480). A reading that is current goes to the alert rules too.
func (s *Server) savePeerUsage(deviceID string, envelope clientTelemetryEnvelope) {
	if status := envelope.Status["metrics"]; status != "" && status != "ok" {
		return
	}
	var m telemetryMetrics
	if json.Unmarshal(envelope.Metrics, &m) != nil {
		return
	}
	usage := db.PeerUsage{Memory: percent(m.Memory), Disk: percent(m.Disk)}
	if m.CPUWindow != nil && *m.CPUWindow > 0 {
		usage.CPU = percent(m.CPU)
	}
	if m.Network != nil {
		usage.NetRx, usage.NetTx = rate(m.Network.Received), rate(m.Network.Transmitted)
	}
	if current(envelope.CollectedAt, time.Now()) {
		report := UsageReport{DeviceID: deviceID, CPU: usage.CPU, Memory: usage.Memory, IdleSeconds: rate(envelope.IdleSeconds)}
		idle, told := envelope.Status["idle"]
		report.IdleEnded = told && idle != "ok"
		if len(m.FullestDisk) == 0 {
			report.AllDisks = usage.Disk
		} else {
			var fullest *float64
			if json.Unmarshal(m.FullestDisk, &fullest) == nil {
				report.FullestDisk = percent(fullest)
			}
		}
		s.reportUsage(report)
	}
	if usage.Empty() {
		return
	}
	if err := s.db.SavePeerUsage(deviceID, usage); err != nil {
		log.Printf("[api] Failed to save the usage sample of %s: %v", deviceID, err)
	}
}

// usageMaxAge is how far the time of a reading may be from the server's
// clock for the alert rules to look at it.
const usageMaxAge = 10 * time.Minute

// current reports whether a reading was taken just now. One that waited on
// the device, and one of a device whose clock is wrong, says nothing about
// the device's load at this moment.
func current(collectedAt string, now time.Time) bool {
	at, err := time.Parse(time.RFC3339, collectedAt)
	return err == nil && now.Sub(at).Abs() <= usageMaxAge
}

// UsageReport is the usage a device's verified heartbeat reports, for the
// console's alert rules. A value the device didn't send is nil.
type UsageReport struct {
	DeviceID string
	// CPU, Memory and FullestDisk are in percent
	CPU, Memory, FullestDisk *float64
	// AllDisks is the used part of all disks together, only from an app
	// that doesn't know FullestDisk
	AllDisks    *float64
	IdleSeconds *float64
	// IdleEnded says that the app has the switch for the idle time and
	// tells none now
	IdleEnded bool
}

// SetUsageReports names who gets the usage of each verified heartbeat (the
// console's alert rules); nil for nobody. fn must not block.
func (s *Server) SetUsageReports(fn func(UsageReport)) {
	if fn == nil {
		s.usageReports.Store(nil)
		return
	}
	s.usageReports.Store(&fn)
}

func (s *Server) reportUsage(u UsageReport) {
	if fn := s.usageReports.Load(); fn != nil {
		(*fn)(u)
	}
}

// saveDeviceSnapshot stores a snapshot a device sent about itself. The
// verified identity, the update of NeoDesk Headless and the request for one
// are the server's own record, so a device never writes them.
func (s *Server) saveDeviceSnapshot(deviceID string, snapshot clientTelemetrySnapshot) {
	switch snapshot.Kind {
	case "identity", db.VerifiedIdentityKind, headlessUpdateKind, headlessUpdateNowKind:
		return
	}
	s.saveTelemetrySnapshot(deviceID, snapshot.Kind, snapshot.SampleID,
		snapshot.Status, snapshot.CollectedAt, snapshot.Data)
}

// openTelemetryCommands are the commands of the results that wait for
// the device's answer, by id with what they are: queued for this device,
// pending or running, and not expired.
func (s *Server) openTelemetryCommands(deviceID string, results []clientTelemetryCommandResult) map[int64]db.OpenTelemetryCommand {
	ids := make([]int64, 0, len(results))
	for _, result := range results {
		if result.ID > 0 {
			ids = append(ids, result.ID)
		}
	}
	open, err := s.db.OpenTelemetryCommands(deviceID, ids)
	if err != nil {
		// Only failures: with many devices, one that works between two
		// that don't would say so each time
		s.failedReads.note("[api] read the commands a device answers, its results are dropped", err)
		return nil
	}
	return open
}

// telemetryCommandsAtOnce is how many commands an answer brings.
const telemetryCommandsAtOnce = 10

// telemetryCommandsForDevice are the oldest commands that wait for the device
// and are whose. Those of others don't count for the limit: ten scripts that
// wait for the app must not hide the work of the root service.
func (s *Server) telemetryCommandsForDevice(deviceID string, whose commandFilter) []queuedTelemetryCommand {
	const page = 50
	var commands []*db.TelemetryCommand
	for after := int64(0); len(commands) < telemetryCommandsAtOnce; {
		found, err := s.db.PendingTelemetryCommandsAfter(deviceID, after, page)
		if err != nil {
			s.failedReads.note("[api] read the commands that wait for a device", err)
			return nil
		}
		for _, command := range found {
			after = command.ID
			if len(commands) < telemetryCommandsAtOnce && whose(command.Command, command.Args) {
				commands = append(commands, command)
			}
		}
		if len(found) < page {
			break
		}
	}
	result := make([]queuedTelemetryCommand, 0, len(commands))
	for _, command := range commands {
		args := json.RawMessage(command.Args)
		if !json.Valid(args) {
			args = json.RawMessage(`{}`)
		}
		result = append(result, queuedTelemetryCommand{
			ID: command.ID, Command: command.Command, Args: args, Expires: command.ExpiresAt.String(),
		})
	}
	return result
}

// handleGetPeerTelemetry returns the latest bounded snapshots for a device.
func (s *Server) handleGetPeerTelemetry(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	peer, err := s.db.GetPeer(deviceID)
	if err != nil || peer == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "device_not_found"})
		return
	}

	kinds := []string{"identity", "metrics", "hardware", "services", "processes", "events", "activity", "files"}
	snapshots := make(map[string]any, len(kinds))
	for _, kind := range kinds {
		snapshot, err := s.db.GetTelemetrySnapshot(deviceID, kind)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "telemetry_read_failed"})
			return
		}
		if snapshot == nil {
			continue
		}
		var payload any
		if err := json.Unmarshal([]byte(snapshot.Payload), &payload); err != nil {
			payload = map[string]string{"status": "error"}
		}
		snapshots[kind] = map[string]any{
			"sample_id":    snapshot.SampleID,
			"status":       snapshot.Status,
			"collected_at": snapshot.CollectedAt,
			"received_at":  snapshot.ReceivedAt,
			"data":         payload,
		}
	}
	out := map[string]any{"device_id": deviceID, "schema": 1, "snapshots": snapshots}
	if reason := s.FleetRestriction(deviceID); reason != "" {
		out["fleet_restriction"] = reason
	}
	if !peerPaused(peer) {
		if stalled := s.reportsStalledOf(deviceID, time.Now()); stalled != nil {
			out["reports_stalled"] = stalled
		}
	}
	update, err := s.headlessUpdateStateOf(deviceID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "telemetry_read_failed"})
		return
	}
	if update != nil {
		out["headless_update"] = update
	}
	updateNow, err := s.updateNowViewOf(peer, update, time.Now())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "telemetry_read_failed"})
		return
	}
	if updateNow != nil {
		out["headless_update_now"] = updateNow
	}
	writeJSON(w, http.StatusOK, out)
}

// handleRefreshPeerHardware queues a bounded inventory refresh command.
func (s *Server) handleRefreshPeerHardware(w http.ResponseWriter, r *http.Request) {
	s.queueTelemetryCommand(w, r, "collect.hardware", json.RawMessage(`{}`))
}

// handleQueuePeerTelemetryCommand queues an allowlisted device command.
func (s *Server) handleQueuePeerTelemetryCommand(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Command string          `json:"command"`
		Args    json.RawMessage `json:"args"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_command"})
		return
	}
	s.queueTelemetryCommand(w, r, body.Command, body.Args)
}

// telemetryCommandNeeds is the permission a queued command needs on top
// of the route's: the files are the agent's file tool (L388), and an update
// changes the device.
var telemetryCommandNeeds = map[string]string{
	"files.browse":   auth.PermAgentFiles,
	"files.read":     auth.PermAgentFiles,
	updateNowCommand: auth.PermDeviceEdit,
}

func (s *Server) queueTelemetryCommand(w http.ResponseWriter, r *http.Request, command string, args json.RawMessage) {
	deviceID := r.PathValue("id")
	if !allowedTelemetryCommands[command] {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "command_not_allowed"})
		return
	}
	if perm := telemetryCommandNeeds[command]; perm != "" && !s.permitted(w, r, perm) {
		return
	}
	peer, err := s.db.GetPeer(deviceID)
	if err != nil || peer == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "device_not_found"})
		return
	}
	if command != "collect.metrics" {
		if reason := s.FleetRestriction(deviceID); reason != "" {
			writeFleetRestriction(w, reason)
			return
		}
	}
	// A blocked device's files aren't browsed or read, whoever asks; service
	// control and ending a process stay open, they are repair
	// (docs/device-response.md 5.1)
	if telemetryCommandNeeds[command] == auth.PermAgentFiles && s.refuseBlocked(w, deviceID) {
		return
	}
	if command == updateNowCommand && !s.DeviceCapable(deviceID, CapHeadlessUpdateNow) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "capability_missing", "capability": CapHeadlessUpdateNow})
		return
	}
	// One "Update now" at a time: while the last one still stands, the device
	// is already looking or updating, so a second would make it look again.
	if command == updateNowCommand {
		if prior, _ := s.updateNowOf(deviceID); prior != nil {
			update, _ := s.headlessUpdateStateOf(deviceID)
			switch prior.standsAt(peer.Version, s.headlessIsNewest(peer.Version), update, time.Now()) {
			case updateNowQueued, updateNowStarted, updateNowWaiting, updateNowUpdating:
				writeJSON(w, http.StatusConflict, map[string]any{"error": "update_in_progress"})
				return
			}
		}
	}
	if len(args) == 0 || command == updateNowCommand {
		args = json.RawMessage(`{}`)
	}
	argsJSON, err := telemetryJSON(args, 32_000)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_command_args"})
		return
	}
	commandID, err := s.db.QueueTelemetryCommand(&db.TelemetryCommand{
		DeviceID:  deviceID,
		Command:   command,
		Args:      argsJSON,
		ExpiresAt: httpx.TimeOf(time.Now().Add(telemetryCommandTTL)),
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "command_queue_failed"})
		return
	}
	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionTelemetryCommandQueued, s.eventActor(r), deviceID,
			map[string]string{"command": command, "command_id": fmt.Sprint(commandID)})
	}
	if command == updateNowCommand {
		s.saveUpdateNow(deviceID, updateNowRequest{CommandID: commandID, Version: peer.Version, RequestedAt: httpx.TimeOf(time.Now())})
		s.nudgeForResponse(deviceID)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted":   true,
		"command_id": commandID,
		"device_id":  deviceID,
	})
}
