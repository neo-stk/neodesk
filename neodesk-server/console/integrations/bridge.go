package integrations

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// bridgeBuffer is how many server events may wait for the queue. The
// server's bus drops events for a subscriber that falls behind; the
// bridge only writes a row per event, so a large buffer covers a burst
// (a restart that brings thousands of devices online).
const bridgeBuffer = 8192

// Bridge puts the events of the server's bus (devices online and offline,
// join requests, help requests) into the queue until ctx
// ends. Only events this instance published are taken: in a cluster each
// instance queues its own. A nil bus does nothing.
func (s *Service) Bridge(ctx context.Context, bus *events.Bus) {
	if s == nil || bus == nil {
		return
	}
	sub := bus.SubscribeBuffered("", bridgeBuffer)
	defer bus.Unsubscribe(sub)
	// the security events left out by the cap: their summaries now and
	// then, and all of them before the instance stops
	flush := time.NewTicker(securityFlushEvery)
	defer flush.Stop()
	defer s.FlushSecurity(context.WithoutCancel(ctx), true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-flush.C:
			s.FlushSecurity(ctx, false)
		case ev, ok := <-sub.Ch:
			if !ok {
				return
			}
			if ev.Remote {
				continue
			}
			switch ev.Type {
			case events.EventFleetTaskStarted, events.EventFleetRunFinished:
				// the server stored it with the run's change: the feed
				// takes it from there (fleet.go)
				s.PokeSessions()
				continue
			}
			if out, ok := s.translate(ctx, ev); ok {
				s.Emit(ctx, out)
			}
		}
	}
}

// FromBus queues an event of the kind the server's bus carries, as the
// bridge would: for a listener of the console that has no bus but makes
// the same event as the server's API (a device's file and alarm reports).
func (s *Service) FromBus(ctx context.Context, ev events.Event) {
	if s == nil {
		return
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = httpx.TimeOf(s.o.Now())
	}
	if out, ok := s.translate(ctx, ev); ok {
		s.Emit(ctx, out)
	}
}

// reportedTime is when a device's report says it happened, for one the app held
// back (clientaudit), else at.
func reportedTime(d map[string]string, at httpx.Time) httpx.Time {
	if t, err := time.Parse(time.RFC3339, d["occurred_at"]); err == nil {
		return httpx.TimeOf(t)
	}
	return at
}

// translate makes an integrations event of a bus event; false for the
// events integrations don't take.
func (s *Service) translate(ctx context.Context, ev events.Event) (Event, bool) {
	d := ev.Data
	device := func(id string) *Device {
		if id == "" {
			return nil
		}
		return &Device{ID: id}
	}
	out := Event{OccurredAt: ev.Timestamp}
	switch ev.Type {
	case events.EventPeerOnline:
		out.Type, out.Device, out.Link = DeviceOnline, device(d["id"]), DeviceLink(d["id"])
	case events.EventPeerOffline:
		out.Type, out.Device, out.Link = DeviceOffline, device(d["id"]), DeviceLink(d["id"])
	case events.EventPeerDeleted:
		out.Type, out.Device = DeviceDeleted, device(d["id"])
		out.Data = map[string]any{"hard": d["hard"] == "true"}
	case events.EventPeerIDChanged:
		out.Type, out.Device, out.Link = DeviceIDChanged, device(d["new_id"]), DeviceLink(d["new_id"])
		out.Data = map[string]any{"old_id": d["old_id"], "new_id": d["new_id"], "source": d["source"]}
	case events.EventEnrollmentPending:
		out.Type, out.Device, out.Link = JoinRequested, device(d["device_id"]), RegistrationsLink()
		out.Data = map[string]any{"ip": d["ip"]}
		out.Subject = d["device_id"]
	case "help_request":
		switch d["status"] {
		case "pending":
			out.Type = HelpRequestOpened
			out.Subject = d["message"]
			out.OrganizationID = d["org_id"]
			out.Data = map[string]any{"id": d["id"], "message": d["message"], "hostname": d["hostname"]}
		case "resolved", "closed", "cancelled":
			out.Type = HelpRequestClosed
			out.Data = map[string]any{"id": d["id"], "status": d["status"], "handled_by": d["handled_by"]}
		default:
			return out, false
		}
		out.Device, out.Link = device(d["device_id"]), HelpRequestsLink()
		out.Key = string(out.Type) + ":" + d["id"]
	case events.EventConnectionStarted, events.EventConnectionEnded:
		// the session feed reads the session's row (sessions.go)
		s.PokeSessions()
		return out, false
	case events.EventFileTransfer:
		out.OccurredAt = reportedTime(d, out.OccurredAt)
		// what the device says: its address is one the device named, the
		// count and size only when the report gives them
		out.Type, out.Device, out.Link = SessionFileTransfer, device(d["host_id"]), DeviceLink(d["host_id"])
		data := map[string]any{"from_id": d["peer_id"], "from_name": d["peer_name"], "from_ip": d["ip"],
			"direction": d["direction"], "path": d["path"], "file_name": d["file_name"], "reported_by": "device"}
		setNumber(data, "file_count", d["file_count"])
		setNumber(data, "size_bytes", d["size"])
		out.Data = data
	case events.EventSessionAlarm:
		out.OccurredAt = reportedTime(d, out.OccurredAt)
		out.Type, out.Device, out.Link = SessionAlarm, device(d["host_id"]), DeviceLink(d["host_id"])
		out.Subject = d["alarm"]
		out.Data = map[string]any{"alarm": d["alarm"], "from_id": d["peer_id"], "from_ip": d["ip"], "details": d["details"],
			"reported_by": "device"}
	case events.EventSessionRefused:
		out.Type, out.Device = SessionRefused, device(d["target_id"])
		if out.Device != nil {
			out.Link = DeviceLink(d["target_id"])
		}
		out.Subject = d["reason"]
		data := map[string]any{"from_id": d["initiator_id"], "from_ip": d["ip"], "reason": d["reason"], "feature": d["feature"]}
		setNumber(data, "suppressed", d["suppressed"])
		out.Data = data
		return out, true
	case events.EventFleetTaskStarted:
		out.Type, out.Subject, out.OrganizationID, out.Link = FleetTaskStarted, d["task"], d["org_id"], FleetLink()
		data := map[string]any{"task_id": d["task_id"], "task": d["task"], "type": d["type"], "batch": d["batch"],
			"started_by": d["started_by"], "script_sha256": d["script_sha256"]}
		setNumber(data, "device_count", d["device_count"])
		setNumber(data, "skipped_count", d["skipped_count"])
		// The account that started it by its id: a name can change hands.
		// A schedule's run names its owner and is started by nobody
		if id, ok := AccountNamed(ctx, s.o.DB, d["started_by"]); ok {
			data["started_by_id"] = id
		}
		if s.o.OnFleetTask != nil {
			devices, _ := data["device_count"].(int64)
			s.o.OnFleetTask(ctx, d["started_by"], d["task_id"], d["task"], devices)
		}
		out.Data = data
		out.Key = "fleet.task_started:" + d["task_id"] + ":" + d["batch"]
		return out, true
	case events.EventFleetRunFinished:
		out.Type, out.Device, out.Subject, out.OrganizationID, out.Link = FleetRunFinished, device(d["device_id"]), d["task"], d["org_id"], FleetLink()
		data := map[string]any{"task_id": d["task_id"], "task": d["task"], "type": d["type"], "batch": d["batch"],
			"run_id": d["run_id"], "status": d["status"], "script_sha256": d["script_sha256"]}
		setNumber(data, "attempt", d["attempt"])
		setNumber(data, "exit_code", d["exit_code"])
		out.Data = data
		out.Key = "fleet.run_finished:" + d["run_id"] + ":" + d["attempt"]
	case events.EventSecurity:
		ty, known := securityKinds[d["kind"]]
		if !known {
			return out, false
		}
		// the signal server's IDs are what a registration named: claimed
		sec := Security{Type: ty, Address: d["ip"], ClaimedID: d["device_id"], NodeID: d["node_id"], ReportedBy: d["reported_by"], Reason: d["reason"], At: ev.Timestamp.Time}
		sec.Count = busNumber(d["count"])
		ev, ok := s.securityEvent(sec)
		return ev, ok
	case events.EventWorkflowAlert, events.EventWorkflowMessage:
		out.Type = WorkflowMessage
		if ev.Type == events.EventWorkflowAlert {
			out.Type = WorkflowAlert
		}
		out.Subject, out.OrganizationID, out.Link = d["workflow"], d["org_id"], WorkflowsLink()
		data := map[string]any{"workflow_id": d["workflow_id"], "workflow": d["workflow"], "step": d["step"],
			"message": d["message"], "devices": d["devices"], "started_by": d["started_by"], "channels": []string{}}
		if out.Type == WorkflowAlert {
			data["severity"] = d["severity"]
		}
		if d["channels"] != "" {
			data["channels"] = strings.Split(d["channels"], ",")
		}
		out.Data = data
		return out, true
	default:
		return out, false
	}
	if out.Device == nil && out.Type != HelpRequestOpened && out.Type != HelpRequestClosed {
		return out, false
	}
	return out, true
}

// setNumber puts a number the bus carries as text into data under key;
// text that is no number (a number nobody knows) leaves key out.
//
// Every number of an event goes through it: a number the bus left out or
// sent as text that is none is left out of the event, never sent as 0; a
// zero the bus sent stays (an exit code of 0, no devices skipped).
func setNumber(data map[string]any, key, text string) {
	if n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64); err == nil {
		data[key] = n
	}
}

// busNumber is a count or code the bus carries as text, as a number; 0 for
// text that is none.
func busNumber(text string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	return n
}
