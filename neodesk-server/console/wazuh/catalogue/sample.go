package catalogue

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// failed matches the audit actions and event types that describe
// something that did not go through.
var failed = regexp.MustCompile(`(^|_)(failed|refused|denied|rejected|blocked|banned_device|locked_out|ratelimited|error|unavailable|unproved|not_taken|interrupted)($|_)`)

// NewerAction is the audit action of the samples of the audit.entry and
// signin.* rows: an action this catalogue has no row for, as a newer
// server writes it, which their rules catch.
const NewerAction = "action_of_a_newer_server"

// serverEventsType is the event type of the samples of the server events'
// rows that nothing sends (Row.Type ""). Those rows make no vector.
const serverEventsType = "server_events"

// Sample is a row's event as its producer sends it, one line of JSON in
// the field table's form, filled with made-up values: an event type as
// the event queue builds it, an action of the audit log as the audit
// feed sends it (with its place in the hash chain), an action of the
// server events as their feed sends it, without that place; an event of the device
// audit file as the app's own sample line. The content pack's
// tests send it to Wazuh and expect the row's rule.
func Sample(r Row) []byte {
	if r.Device {
		// The app's own line, with an event id of the row's own: the
		// app's samples share one id, and the content job finds each
		// alert by its event's id
		if b := deviceSample(r.Key); b != nil {
			return with(b, map[string]any{"neodesk.event.id": fmt.Sprintf("0193a5b0-7e1c-7000-8000-%012d", r.Offset)})
		}
		panic("catalogue: no sample line in device-events.json for " + r.Key)
	}
	action := strings.ReplaceAll(r.Key, ".", "_")
	if r.Kind == AuditAction {
		action = r.Key
	}
	ev := map[string]any{
		"id":       fmt.Sprintf("0193a5b0-7e1c-7000-8000-%012d", r.Offset),
		"type":     r.Type,
		"category": string(r.Category),
		"action":   action,
		"outcome":  Outcome(r.Type, action),
		"severity": Severity(r.Level),
		"time":     "2026-12-05T10:15:00.123Z",
		"origin":   "server",
		"source":   "neodesk",
		"subject":  r.Description,
	}
	nd := map[string]any{
		"schema": 1,
		"event":  ev,
		"server": map[string]any{"name": "NeoDesk", "url": "https://desk.example.com", "version": "4.0.0", "instance": "nd-1"},
	}
	org := map[string]any{"id": "3", "name": "Acme"}
	device := map[string]any{"id": "123456789", "name": "pc-01", "os": "windows",
		"link": "https://desk.example.com/devices?open=123456789"}
	deviceLink := "https://desk.example.com/devices?open=123456789"
	// The audit feed sends an entry's account as user_id and username, and
	// its address (integrations.AuditData).
	account := map[string]any{"id": "7", "name": "olga", "kind": "account", "ip": "198.51.100.7"}
	nobody := map[string]any{"ip": "198.51.100.7"}
	chain := func(act string) map[string]any {
		return map[string]any{"seq": 4711, "hash": strings.Repeat("ab", 32), "prev_hash": strings.Repeat("cd", 32),
			"action": act, "details": r.Description}
	}

	switch {
	case r.Kind == AuditAction && r.Type == "":
		// A server event: who (an address, admin or the system), the action
		// and its details; no place in a hash chain.
		ev["type"] = serverEventsType
		nd["actor"] = map[string]any{"kind": "system", "ip": "198.51.100.7"}
		nd["audit"] = map[string]any{"action": r.Key, "details": "node_id=n1"}
		nd["link"] = "https://desk.example.com/security-audit?tab=events"
	case r.Kind == AuditAction && r.Feeds[0] == ServerEvents:
		nd["actor"] = map[string]any{"id": "7", "name": "olga", "kind": "account"}
		nd["audit"] = map[string]any{"action": r.Key, "details": "actor=olga; target=node-1"}
		nd["link"] = "https://desk.example.com/security-audit?tab=events"
	case r.Kind == AuditAction:
		// One shape of what the audit feed sends for the action: an acting
		// account unless no write names one, the account it is about when
		// every write names one.
		nd["actor"] = account
		if r.Anonymous {
			nd["actor"] = nobody
		}
		nd["audit"] = chain(r.Key)
		nd["link"] = "https://desk.example.com/security-audit"
		if r.About {
			nd["target_user"] = map[string]any{"id": "12", "name": "kbviewer"}
		}
		if strings.HasPrefix(r.Type, "signin.") {
			nd["signin"] = signInSample(r.Key)
		}
	case r.Key == auditEntry:
		ev["action"] = NewerAction
		nd["actor"] = account
		nd["audit"] = chain(NewerAction)
		nd["link"] = "https://desk.example.com/security-audit"
	case strings.HasPrefix(r.Key, "signin."):
		ev["action"] = NewerAction
		nd["actor"] = account
		if r.Key == "signin.failed" || r.Key == "signin.blocked" {
			nd["actor"] = nobody
		}
		nd["audit"] = chain(NewerAction)
		nd["link"] = "https://desk.example.com/security-audit"
		s := map[string]any{"method": "password", "channel": "console"}
		if r.Key == "signin.second_factor_failed" || r.Key == "signin.succeeded" {
			s["second_factor"] = "totp"
		}
		nd["signin"] = s
	default:
		eventSample(r, nd, ev, org, device, deviceLink, account)
	}
	b, err := json.Marshal(map[string]any{"integration": "neodesk", "neodesk": nd})
	if err != nil {
		panic(err)
	}
	return b
}

// signInSample is the signin block the audit feed sends with a sign-in
// step (integrations.signInOf).
func signInSample(action string) map[string]any {
	s := map[string]any{"method": "password", "channel": "console"}
	switch {
	case strings.HasPrefix(action, "api_login"), action == "api_tfa_failed":
		s["channel"] = "client"
	case action == "operator_login":
		s["channel"] = "operator"
	}
	if strings.HasPrefix(action, "totp_") || action == "api_tfa_failed" {
		s["second_factor"] = "totp"
	}
	return s
}

// eventSample fills the blocks an event type of the queue carries, as
// integrations builds it (bridge.go and the emitters).
func eventSample(r Row, nd, ev, org, device map[string]any, deviceLink string, account map[string]any) {
	switch r.Key {
	case "alert.raised", "alert.acknowledged":
		// The engine raises an alert with its rule, severity and message
		// and no id of its own; the acknowledgement names the alert and who
		// acknowledged it. Both link to the device.
		nd["org"], nd["device"], nd["link"] = org, device, deviceLink
		ev["subject"] = "CPU above 90 %"
		a := map[string]any{"rule_id": "3", "rule_name": "CPU above 90 %", "severity": "warning",
			"message": "CPU at 97 % for 10 minutes"}
		if r.Key == "alert.acknowledged" {
			a["id"] = "42"
			nd["actor"] = map[string]any{"name": "olga", "kind": "account"}
		} else {
			// a raised alert's severity is the event's
			ev["severity"] = "warning"
		}
		nd["alert"] = a
	case "alert.summary":
		// One event per rule when its quiet hours end, with the rule and
		// the messages of what it recorded, no device.
		ev["subject"] = "Disk almost full"
		nd["link"] = "https://desk.example.com/automation"
		nd["alert"] = map[string]any{"rule_id": "5", "rule_name": "Disk almost full",
			"message": "Disk C: at 95 %\nDisk D: at 97 %"}
	case "maintenance.started", "maintenance.ended":
		ev["subject"] = "Patch night"
		nd["link"] = "https://desk.example.com/automation?tab=maintenance"
	case "device.online", "device.offline":
		nd["org"], nd["device"], nd["link"] = org, device, deviceLink
	case "device.deleted":
		nd["device"] = map[string]any{"id": "123456789"}
	case "device.id_changed":
		// the device under its new id, which the server has
		moved := "https://desk.example.com/devices?open=123456790"
		nd["device"] = map[string]any{"id": "123456790", "name": "pc-01", "os": "windows", "link": moved, "previous_id": "123456789"}
		nd["link"], nd["org"] = moved, org
		ev["reason"] = "console"
	case "device.join_requested":
		ev["subject"] = "123456789"
		// the device asking names itself; its address is the requester's
		nd["device"] = map[string]any{"id": "123456789"}
		nd["actor"] = map[string]any{"kind": "device", "ip": "203.0.113.20"}
		nd["link"] = "https://desk.example.com/registrations"
	case "help_request.opened":
		ev["subject"] = "Printer does not print"
		ev["message"] = "Printer does not print"
		nd["org"], nd["device"], nd["link"] = org, device, "https://desk.example.com/help-requests"
	case "help_request.closed":
		ev["reason"] = "resolved"
		nd["actor"] = map[string]any{"name": "olga", "kind": "account"}
		nd["org"], nd["device"], nd["link"] = org, device, "https://desk.example.com/help-requests"
	case "ticket.created", "ticket.changed", "ticket.commented", "ticket.closed":
		ev["subject"] = "Printer broken"
		// Status and priority take the ticket routes' values
		// (validStatuses, validPriorities); the event names no account.
		t := map[string]any{"id": "118", "title": "Printer broken", "status": "open", "priority": "medium", "origin": "console"}
		switch r.Key {
		case "ticket.changed":
			t["status"], t["previous_status"], t["changed"] = "in_progress", "open", "status"
		case "ticket.commented":
			t["changed"] = "comments"
			ev["message"] = "The toner is on its way."
		case "ticket.closed":
			t["status"], t["previous_status"], t["changed"] = "resolved", "in_progress", "status"
		}
		nd["org"], nd["device"], nd["ticket"] = org, device, t
		nd["link"] = "https://desk.example.com/tickets?ticket=118"
	case "session.started", "session.ended":
		// integrations.sessionData: the operator, how the session was asked
		// for and relayed, how it was let in, its recording; the end adds
		// how long it ran and why it ended
		nd["org"], nd["device"], nd["link"] = org, device, deviceLink
		nd["actor"] = map[string]any{"name": "olga", "kind": "account"}
		sess := map[string]any{"id": "5501", "from_id": "987654321", "from_name": "OPS-PC", "from_ip": "198.51.100.7",
			"transport": "request_relay", "kind": "remote", "relay": "central", "unattended": "no", "recording_id": "rec-0193a5b0"}
		if r.Key == "session.ended" {
			sess["duration_s"] = 1260
			ev["reason"] = "closed"
		}
		nd["session"] = sess
	case "session.file_transfer":
		// what the device reported (integrations bridge): the operator's
		// device and address as the device named them, the largest file,
		// the folder, the count and size; the names only for a target that
		// sends them
		ev["reported_by"] = "device"
		nd["org"], nd["device"], nd["link"] = org, device, deviceLink
		nd["session"] = map[string]any{"from_id": "987654321", "from_name": "OPS-PC", "from_ip": "198.51.100.7"}
		nd["file"] = map[string]any{"direction": "download", "path": `C:\Users\olga\Documents`, "name": "report.xlsx",
			"count": 3, "size": 5120}
	case "session.alarm":
		ev["reported_by"] = "device"
		ev["subject"] = "ip_not_allowed"
		ev["message"] = `{"ip":"203.0.113.9"}`
		nd["org"], nd["device"], nd["link"] = org, device, deviceLink
		nd["session"] = map[string]any{"from_id": "987654321", "from_ip": "203.0.113.9", "alarm": "ip_not_allowed"}
	case "session.refused":
		ev["subject"] = "initiator_feature_off"
		ev["reason"] = "initiator_feature_off"
		ev["suppressed"] = 0
		nd["org"], nd["device"], nd["link"] = org, device, deviceLink
		nd["session"] = map[string]any{"from_id": "987654321", "from_ip": "198.51.100.7", "feature": "file_transfer"}
	case "fleet.task_started":
		ev["subject"] = "Disk check"
		nd["org"], nd["link"] = org, "https://desk.example.com/fleet"
		nd["actor"] = map[string]any{"id": "12", "name": "olga", "kind": "account"}
		nd["task"] = map[string]any{"id": "7", "kind": "script", "name": "Disk check", "batch": "2",
			"script_sha256": strings.Repeat("ef", 32), "device_count": 12, "skipped_count": 1}
	case "fleet.run_finished":
		ev["subject"] = "Disk check"
		ev["outcome"] = "failure"
		nd["org"], nd["device"], nd["link"] = org, device, "https://desk.example.com/fleet"
		nd["task"] = map[string]any{"id": "7", "kind": "script", "name": "Disk check", "batch": "2", "run_id": "41",
			"attempt": 1, "status": "failed", "exit_code": 2, "script_sha256": strings.Repeat("ef", 32)}
	case "security.address_blocked", "security.banned_device", "security.key_mismatch", "security.rate_limited",
		"security.relay_refused", "security.device_token_refused":
		// a refusal (integrations.securityEventOf): where it came from, why,
		// the ID it named, how often; no device, nobody proved it
		ev["outcome"] = "failure"
		reasons := map[string]string{"security.address_blocked": "ip_blocked", "security.banned_device": "banned",
			"security.key_mismatch": "uuid_mismatch", "security.rate_limited": "registration",
			"security.relay_refused": "unknown_session", "security.device_token_refused": "limit_reached"}
		ev["reason"] = reasons[r.Key]
		ev["subject"] = reasons[r.Key]
		nd["actor"] = map[string]any{"ip": "203.0.113.9"}
		nd["link"] = "https://desk.example.com/security-audit"
		sec := map[string]any{"claimed_id": "123456789"}
		switch r.Key {
		case "security.device_token_refused":
			sec = map[string]any{"count": 10}
		case "security.rate_limited":
			// the registration limit names no device; a summary of what the
			// cap left out of one address
			sec = map[string]any{}
			ev["suppressed"], ev["summary"] = 37, "yes"
		case "security.relay_refused":
			// a relay node's refusals: counted by the node, no address
			ev["reason"], ev["subject"] = "node_no_ticket", "node_no_ticket"
			delete(nd, "actor")
			sec = map[string]any{"node_id": "node-fra-1", "count": 4}
			ev["reported_by"] = "node"
		}
		if len(sec) > 0 {
			nd["security"] = sec
		}
	case "security.new_device":
		ev["reason"] = "new_device"
		ev["subject"] = "pc-01"
		nd["org"], nd["device"], nd["link"] = org, device, deviceLink
	case "security.join_request_waiting":
		ev["reason"] = "join_request"
		ev["subject"] = "pc-02"
		nd["link"] = "https://desk.example.com/security-audit"
		nd["security"] = map[string]any{"claimed_id": "123456790", "waiting_s": 3720}
	case "security.raised_role_used":
		ev["reason"], ev["subject"] = "server.config", "olga"
		nd["actor"] = map[string]any{"id": "12", "name": "olga", "kind": "account"}
		nd["link"] = "https://desk.example.com/security-audit"
	case "security.session_sweep":
		ev["reason"], ev["subject"] = "many_devices", "olga"
		nd["actor"] = map[string]any{"id": "12", "name": "olga", "kind": "account"}
		nd["security"] = map[string]any{"count": 20}
		nd["link"] = "https://desk.example.com/security-audit"
	case "security.first_fleet_task":
		ev["reason"], ev["subject"] = "first_task", "olga"
		nd["actor"] = map[string]any{"id": "12", "name": "olga", "kind": "account"}
		nd["task"] = map[string]any{"id": "7", "name": "Disk check", "device_count": 40}
		nd["link"] = "https://desk.example.com/fleet"
	case "security.audit_chain_broken":
		ev["reason"], ev["subject"] = "changed", "changed"
		nd["audit"] = map[string]any{"seq": 4711}
		nd["link"] = "https://desk.example.com/security-audit"
	case "quick_support.feedback":
		ev["subject"] = "Olga Operator"
		nd["session"] = map[string]any{"id": "qs-0193a5b0", "from_name": "Olga Operator", "rating": "5"}
	case "chat.waiting":
		ev["subject"] = "Is anyone there?"
		ev["message"] = "Is anyone there?"
		nd["org"], nd["device"], nd["link"] = org, device, "https://desk.example.com/chat?c=123456789"
	case "workflow.alert", "workflow.message":
		// The "Send alert" and "Send message" steps: the workflow's name,
		// the step's text and who started the run.
		ev["subject"] = "Nightly checks"
		ev["message"] = "Disk check failed on 2 devices"
		nd["org"], nd["link"] = org, "https://desk.example.com/fleet?tab=builder"
		nd["actor"] = map[string]any{"name": "olga", "kind": "account"}
		if r.Key == "workflow.alert" {
			nd["alert"] = map[string]any{"severity": "warning", "message": "Disk check failed on 2 devices"}
			ev["severity"] = "warning"
		}
	case "integration.heartbeat":
		ev["nonce"] = "d70305f2023746e6b7b96af265a8c94e"
	case "webhook.test":
		ev["message"] = "This is a test delivery of the integration Wazuh."
		// the test button names who pressed it, by user name
		nd["actor"] = map[string]any{"name": "olga", "kind": "account"}
		nd["link"] = "https://desk.example.com/settings?tab=integrations"
	}
}
