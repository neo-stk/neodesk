package encode

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/maintenance"
	"github.com/neodeskapp/neodesk/neodesk-server/console/onboard"
)

// The events below are copies of what their producers build (the file
// named on each), with the device's name and organization and the
// absolute link that Emit adds. Values follow the catalogue's samples so
// the two can be compared field by field.
//
// The audit entries, sign-ins, the bridge's events (devices, join and
// help requests, workflow steps, what devices report of sessions, refused
// sessions, fleet runs) and the session feed's (session.started,
// session.ended) are also built by the producers' own code in
// TestProducersMatchTheFixtures, which fails when the copy and the
// producer differ. The others stay copies only, because their producers
// need a running console to call: the alert engine and the date field
// alerts (alert.raised), alert.acknowledged, alert.summary,
// maintenance.*, the ticket routes, quick support feedback, chat.waiting
// and webhook.test (it needs a target). Check them against the producer when
// it changes.

var at = httpx.TimeOf(time.Date(2026, 12, 5, 10, 15, 0, 123_000_000, time.UTC))

const (
	base       = "https://desk.example.com"
	deviceLink = base + "/devices?open=123456789"
)

func dev() *integrations.Device { return &integrations.Device{ID: "123456789", Name: "pc-01"} }

func ptr[T any](v T) *T { return &v }

// input is what the wiring knows for the sample's server, organization
// and device.
func input() Input {
	return Input{
		Server:  Server{Name: "NeoDesk", URL: base, Version: "4.0.0", Instance: "nd-1"},
		OrgName: "Acme",
		Device:  Device{Known: true, OS: "windows"},
	}
}

// inputFor is input for an event of the type: the device of a deleted
// device or of a join request is not one the server has.
func inputFor(ty integrations.Type) Input {
	in := input()
	if ty == integrations.DeviceDeleted || ty == integrations.JoinRequested {
		in.Device = Device{}
	}
	return in
}

// auditEvent is an audit entry as Service.AuditEvent builds it.
func auditEvent(ty integrations.Type, action string, user, target bool, signin *integrations.SignIn) integrations.Event {
	d := integrations.AuditData{ID: 9001, Seq: 4711, Hash: "abababababababababababababababababababababababababababababababab",
		PrevHash: "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd", Action: action,
		Details: ptr("Role changed from viewer to admin"), IP: ptr("198.51.100.7"), CreatedAt: "2026-12-05T10:15:00.123000Z"}
	if user {
		d.UserID, d.Username = ptr(int64(7)), "olga"
	}
	if target {
		d.TargetUserID, d.TargetUsername = ptr(int64(12)), "kbviewer"
	}
	ev := integrations.Event{ID: "evt_0193a5b0-7e1c-7000-8000-000000004711", Type: ty, OccurredAt: at, Subject: action,
		Link: base + "/security-audit", Data: map[string]any{"audit": d}}
	if signin != nil {
		ev.Data["signin"] = *signin
	}
	return ev
}

// producerEvents has one event per type, as its producer emits it.
func producerEvents() map[integrations.Type]integrations.Event {
	id := "evt_0193a5b0-7e1c-7000-8000-000000000001"
	ev := func(ty integrations.Type) integrations.Event {
		return integrations.Event{ID: id, Type: ty, OccurredAt: at}
	}
	out := map[integrations.Type]integrations.Event{}

	// alerts/engine.go
	e := ev(integrations.AlertRaised)
	e.Device, e.OrganizationID, e.Subject, e.Link = dev(), "3", "CPU above 90 %", deviceLink
	e.Data = map[string]any{"rule_id": "3", "rule_name": "CPU above 90 %", "severity": "warning", "message": "CPU at 97 % for 10 minutes",
		"metric": "cpu", "value": 97.2, "op": ">", "threshold": 90, "triggered_at": "2026-12-05T10:15:00Z"}
	out[e.Type] = e

	// routes/automation/alerts.go
	e = ev(integrations.AlertAcknowledged)
	e.Device, e.OrganizationID, e.Subject, e.Link = dev(), "3", "CPU above 90 %", deviceLink
	e.Data = map[string]any{"alert_id": "42", "rule_id": "3", "rule_name": "CPU above 90 %", "severity": "warning",
		"message": "CPU at 97 % for 10 minutes", "acknowledged_by": "olga"}
	out[e.Type] = e

	// maintenance_start.go
	e = ev(integrations.AlertSummary)
	e.Subject, e.Link = "Disk almost full", base+"/automation"
	e.Data = map[string]any{"rule_id": "5", "rule_name": "Disk almost full", "count": 2,
		"alerts": []maintenance.SummaryItem{{AlertID: 1, DeviceID: "123456789", Severity: "info", Message: "Disk C: at 95 %"},
			{AlertID: 2, DeviceID: "123456789", Severity: "info", Message: "Disk D: at 97 %"}},
		"text": "Disk C: at 95 %\nDisk D: at 97 %"}
	out[e.Type] = e

	// maintenance/service.go
	for _, ty := range []integrations.Type{integrations.MaintenanceStarted, integrations.MaintenanceEnded} {
		e = ev(ty)
		e.Subject, e.Link = "Patch night", base+"/automation?tab=maintenance"
		e.Data = map[string]any{"window_id": "mw1", "window_name": "Patch night", "note": "", "scope": []string{"all"},
			"schedule": "once", "start": "2026-12-05T10:15:00Z", "end": nil, "grace_minutes": 0}
		if ty == integrations.MaintenanceEnded {
			e.Data["held_alerts"] = 3
		}
		out[ty] = e
	}

	// integrations/bridge.go
	for _, ty := range []integrations.Type{integrations.DeviceOnline, integrations.DeviceOffline} {
		e = ev(ty)
		e.Device, e.OrganizationID, e.Link = dev(), "3", deviceLink
		out[ty] = e
	}
	e = ev(integrations.DeviceDeleted)
	e.Device, e.Data = &integrations.Device{ID: "123456789"}, map[string]any{"hard": true}
	out[e.Type] = e
	e = ev(integrations.DeviceIDChanged)
	e.Device, e.OrganizationID, e.Link = &integrations.Device{ID: "123456790", Name: "pc-01"}, "3", base+"/devices?open=123456790"
	e.Data = map[string]any{"old_id": "123456789", "new_id": "123456790", "source": "console"}
	out[e.Type] = e
	e = ev(integrations.JoinRequested)
	e.Device, e.Link, e.Subject = &integrations.Device{ID: "123456789"}, base+"/registrations", "123456789"
	e.Data = map[string]any{"ip": "203.0.113.20"}
	out[e.Type] = e
	e = ev(integrations.HelpRequestOpened)
	e.Device, e.OrganizationID, e.Link, e.Subject = dev(), "3", base+"/help-requests", "Printer does not print"
	e.Data = map[string]any{"id": "hr1", "message": "Printer does not print", "hostname": "pc-01"}
	out[e.Type] = e
	e = ev(integrations.HelpRequestClosed)
	e.Device, e.OrganizationID, e.Link = dev(), "3", base+"/help-requests"
	e.Data = map[string]any{"id": "hr1", "status": "resolved", "handled_by": "olga"}
	out[e.Type] = e

	// routes/tickets/events.go and its callers
	ticket := func(ty integrations.Type, extra map[string]any) integrations.Event {
		e := ev(ty)
		e.Device, e.OrganizationID, e.Subject, e.Link = dev(), "3", "Printer broken", base+"/tickets?ticket=118"
		e.Data = map[string]any{"id": "118", "title": "Printer broken", "description": "It prints nothing since Monday.",
			"status": "open", "priority": "medium", "category": "hardware", "assigned_to": "olga", "created_by": "olga",
			"source": "staff", "reporter": "Kim", "origin": "console"}
		for k, v := range extra {
			e.Data[k] = v
		}
		return e
	}
	out[integrations.TicketCreated] = ticket(integrations.TicketCreated, nil)
	out[integrations.TicketChanged] = ticket(integrations.TicketChanged, map[string]any{"status": "in_progress",
		"changed": []string{"status"}, "previous_status": "open"})
	out[integrations.TicketCommented] = ticket(integrations.TicketCommented, map[string]any{
		"comment": map[string]any{"id": "77", "author": "olga", "body": "The toner is on its way.", "internal": false}})
	out[integrations.TicketClosed] = ticket(integrations.TicketClosed, map[string]any{"status": "resolved",
		"changed": []string{"status"}, "previous_status": "in_progress"})

	// integrations/sessions.go: the session feed (sessionData)
	session := func() map[string]any {
		return map[string]any{"session_id": "5501", "from_id": "987654321", "from_name": "OPS-PC", "from_ip": "198.51.100.7",
			"username": "olga", "transport": "request_relay", "kind": "remote", "relay": "central", "unattended": "no",
			"recording_id": "rec-0193a5b0"}
	}
	e = ev(integrations.SessionStarted)
	e.Device, e.OrganizationID, e.Link = dev(), "3", deviceLink
	e.Data = session()
	out[e.Type] = e
	e = ev(integrations.SessionEnded)
	e.Device, e.OrganizationID, e.Link = dev(), "3", deviceLink
	e.Data = session()
	e.Data["duration_seconds"], e.Data["reason"] = int64(1260), "closed"
	out[e.Type] = e

	// integrations/bridge.go: what devices report about sessions
	e = ev(integrations.SessionFileTransfer)
	e.Device, e.OrganizationID, e.Link = dev(), "3", deviceLink
	e.Data = map[string]any{"from_id": "987654321", "from_name": "OPS-PC", "from_ip": "198.51.100.7", "direction": "download",
		"path": `C:\Users\olga\Documents`, "file_name": "report.xlsx", "file_count": int64(3), "size_bytes": int64(5120), "reported_by": "device"}
	out[e.Type] = e
	e = ev(integrations.SessionAlarm)
	e.Device, e.OrganizationID, e.Link, e.Subject = dev(), "3", deviceLink, "ip_not_allowed"
	e.Data = map[string]any{"alarm": "ip_not_allowed", "from_id": "987654321", "from_ip": "203.0.113.9", "details": `{"ip":"203.0.113.9"}`,
		"reported_by": "device"}
	out[e.Type] = e
	// integrations/bridge.go: what the signal server refused
	e = ev(integrations.SessionRefused)
	e.Device, e.OrganizationID, e.Link, e.Subject = dev(), "3", deviceLink, "initiator_feature_off"
	e.Data = map[string]any{"from_id": "987654321", "from_ip": "198.51.100.7", "reason": "initiator_feature_off", "feature": "file_transfer",
		"suppressed": int64(0)}
	out[e.Type] = e
	// api/fleet_queue.go through integrations/bridge.go
	e = ev(integrations.FleetTaskStarted)
	e.OrganizationID, e.Subject, e.Link = "3", "Disk check", base+"/fleet"
	e.Data = map[string]any{"task_id": "7", "task": "Disk check", "type": "script", "batch": "2", "started_by": "olga", "started_by_id": int64(7),
		"script_sha256": strings.Repeat("ef", 32), "device_count": int64(12), "skipped_count": int64(1)}
	out[e.Type] = e
	e = ev(integrations.FleetRunFinished)
	e.Device, e.OrganizationID, e.Subject, e.Link = dev(), "3", "Disk check", base+"/fleet"
	e.Data = map[string]any{"task_id": "7", "task": "Disk check", "type": "script", "batch": "2", "run_id": "41", "status": "failed",
		"script_sha256": strings.Repeat("ef", 32), "attempt": int64(1), "exit_code": int64(2)}
	out[e.Type] = e

	// integrations/security.go (securityEventOf): refusals name where they
	// came from and the ID the request named, never a device
	refusal := func(ty integrations.Type, reason string, data map[string]any) {
		e := ev(ty)
		e.Subject, e.Link = reason, base+"/security-audit"
		e.Data = map[string]any{"from_ip": "203.0.113.9", "reason": reason, "claimed_id": "123456789"}
		for k, v := range data {
			e.Data[k] = v
		}
		out[ty] = e
	}
	refusal(integrations.SecurityAddressBlocked, "ip_blocked", nil)
	refusal(integrations.SecurityBannedDevice, "banned", nil)
	refusal(integrations.SecurityKeyMismatch, "uuid_mismatch", nil)
	// a summary of what the cap left out of one address
	refusal(integrations.SecurityRateLimited, "registration", map[string]any{"claimed_id": "", "summary": "yes", "suppressed": int64(37)})
	// a relay node's own count, without an address
	refusal(integrations.SecurityRelayRefused, "node_no_ticket", map[string]any{"from_ip": "", "claimed_id": "", "node_id": "node-fra-1",
		"reported_by": "node", "count": int64(4)})
	refusal(integrations.SecurityDeviceTokenRefused, "limit_reached", map[string]any{"claimed_id": "", "count": int64(10)})
	e = ev(integrations.SecurityNewDevice)
	e.Device, e.OrganizationID, e.Link, e.Subject = dev(), "3", deviceLink, "pc-01"
	e.Data = map[string]any{"from_ip": "", "reason": "new_device", "claimed_id": ""}
	out[e.Type] = e
	e = ev(integrations.SecurityJoinRequestWaiting)
	e.Link, e.Subject = base+"/security-audit", "pc-02"
	e.Data = map[string]any{"from_ip": "", "reason": "join_request", "claimed_id": "123456790", "waiting_seconds": int64(3720)}
	out[e.Type] = e

	// integrations/security.go (detectionEventOf): what NeoDesk detected
	// itself names the account it is about
	detected := func(typ integrations.Type, link, reason string, data map[string]any) {
		e := ev(typ)
		e.Link, e.Subject = link, "olga"
		e.Data = map[string]any{"reason": reason, "user_id": int64(12), "username": "olga"}
		for k, v := range data {
			e.Data[k] = v
		}
		out[typ] = e
	}
	detected(integrations.SecurityRaisedRoleUsed, base+"/security-audit", "server.config", map[string]any{"from_role": "viewer", "to_role": "admin"})
	detected(integrations.SecuritySessionSweep, base+"/security-audit", "many_devices", map[string]any{"device_count": int64(20), "minutes": int64(15)})
	detected(integrations.SecurityFirstFleetTask, base+"/fleet", "first_task", map[string]any{"device_count": int64(40), "task_id": "7", "task": "Disk check"})
	e = ev(integrations.SecurityAuditChainBroken)
	e.Link, e.Subject = base+"/security-audit", "changed"
	e.Data = map[string]any{"reason": "changed", "seq": int64(4711)}
	out[e.Type] = e

	// routes/onboard/feedback.go: a quick support session has no device
	e = ev(integrations.QuickSupportFeedback)
	e.Subject = "Olga Operator"
	e.Data = map[string]any{"session_id": "qs-0193a5b0", "helper": "olga", "helper_name": "Olga Operator", "name": "Kim",
		"started_at": "2026-12-05T10:00:00.000Z", "ended_at": "2026-12-05T10:14:00.000Z", "answered_at": "2026-12-05T10:15:00.000Z",
		"answers": []onboard.Answer{{ID: "q1", Kind: onboard.QuestionRating, Label: "How did we do?", Value: 5},
			{ID: "q2", Kind: "text", Label: "Anything else?", Value: "Fast and friendly"}}}
	out[e.Type] = e

	// routes/chat/mail.go
	e = ev(integrations.ChatWaiting)
	e.Device, e.OrganizationID, e.Subject, e.Link = dev(), "3", "Is anyone there?", base+"/chat?c=123456789"
	e.Data = map[string]any{"conversation_id": "123456789", "waiting_since": "2026-12-05T10:10:00Z", "message": "Is anyone there?", "assignee_id": ""}
	out[e.Type] = e

	// integrations/bridge.go
	for _, ty := range []integrations.Type{integrations.WorkflowAlert, integrations.WorkflowMessage} {
		e = ev(ty)
		e.Subject, e.OrganizationID, e.Link = "Nightly checks", "3", base+"/fleet?tab=builder"
		e.Data = map[string]any{"workflow_id": "wf1", "workflow": "Nightly checks", "step": "s3", "message": "Disk check failed on 2 devices",
			"devices": "123456789,123456790", "started_by": "olga", "channels": []string{}}
		if ty == integrations.WorkflowAlert {
			e.Data["severity"] = "warning"
		}
		out[ty] = e
	}

	// integrations/audit.go
	out[integrations.AuditEntry] = auditEvent(integrations.AuditEntry, "role_changed", true, true, nil)
	out[integrations.SignInSucceeded] = auditEvent(integrations.SignInSucceeded, "login", true, false,
		&integrations.SignIn{Method: "password", Channel: "console"})
	out[integrations.SignInFailed] = auditEvent(integrations.SignInFailed, "login_failed", false, false,
		&integrations.SignIn{Method: "password", Channel: "console"})
	out[integrations.SignInBlocked] = auditEvent(integrations.SignInBlocked, "api_login_blocked", false, false,
		&integrations.SignIn{Method: "password", Channel: "client"})
	out[integrations.SignInLockedOut] = auditEvent(integrations.SignInLockedOut, "login_locked_out", false, false,
		&integrations.SignIn{Method: "password", Channel: "console"})
	out[integrations.SignInSecondFactorRequired] = auditEvent(integrations.SignInSecondFactorRequired, "login_second_factor", true, false,
		&integrations.SignIn{Method: "password", Channel: "console"})
	out[integrations.SignInSecondFactorFailed] = auditEvent(integrations.SignInSecondFactorFailed, "totp_failed", true, false,
		&integrations.SignIn{Method: "password", SecondFactor: "totp", Channel: "console"})

	// integrations/webhook.go
	e = ev(integrations.WebhookTest)
	e.Subject, e.Link = "Test from NeoDesk", base+"/settings?tab=integrations"
	e.Data = map[string]any{"message": "This is a test delivery of the integration Wazuh.", "sent_by": "olga"}
	out[e.Type] = e
	e = ev(integrations.IntegrationHeartbeat)
	e.Data = map[string]any{"nonce": "d70305f2023746e6b7b96af265a8c94e"}
	out[e.Type] = e

	return out
}

// queued is ev as a sink gets it from the queue: stored as JSON and read
// back.
func queued(t *testing.T, ev integrations.Event) integrations.Event {
	t.Helper()
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var out integrations.Event
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// allTypes is integrations.Types and the test event.
func allTypes() []integrations.Type {
	return append(append([]integrations.Type(nil), integrations.Types...), integrations.WebhookTest, integrations.IntegrationHeartbeat)
}
