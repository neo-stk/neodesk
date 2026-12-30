package encode

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

// mapper writes the blocks of one event type from the event's data, as
// its producer fills it. The common fields (event, server, org, device)
// are written by Encode.
type mapper func(e *event) error

// mappers has an entry for every type of integrations.Types and for
// webhook.test. A new event type needs a line here; TestEveryTypeHasAMapping
// fails until it has one.
var mappers = map[integrations.Type]mapper{
	integrations.AlertRaised:        alertRaised,
	integrations.AlertAcknowledged:  alertAcknowledged,
	integrations.AlertSummary:       alertSummary,
	integrations.MaintenanceStarted: func(*event) error { return nil },
	integrations.MaintenanceEnded:   func(*event) error { return nil },

	integrations.DeviceOnline:    func(*event) error { return nil },
	integrations.DeviceOffline:   func(*event) error { return nil },
	integrations.DeviceDeleted:   func(*event) error { return nil },
	integrations.DeviceIDChanged: deviceIDChanged,
	integrations.JoinRequested:   joinRequested,

	integrations.HelpRequestOpened: helpRequestOpened,
	integrations.HelpRequestClosed: helpRequestClosed,

	integrations.TicketCreated:   ticket,
	integrations.TicketChanged:   ticket,
	integrations.TicketCommented: ticket,
	integrations.TicketClosed:    ticket,

	integrations.SessionStarted:      session,
	integrations.SessionEnded:        session,
	integrations.SessionFileTransfer: fileTransfer,
	integrations.SessionAlarm:        sessionAlarm,
	integrations.SessionRefused:      sessionRefused,

	integrations.FleetTaskStarted: fleetTask,
	integrations.FleetRunFinished: fleetTask,

	integrations.SecurityAddressBlocked:     security,
	integrations.SecurityBannedDevice:       security,
	integrations.SecurityKeyMismatch:        security,
	integrations.SecurityRateLimited:        security,
	integrations.SecurityRelayRefused:       security,
	integrations.SecurityNewDevice:          security,
	integrations.SecurityJoinRequestWaiting: security,
	integrations.SecurityDeviceTokenRefused: security,
	integrations.SecurityRaisedRoleUsed:     detection,
	integrations.SecuritySessionSweep:       detection,
	integrations.SecurityFirstFleetTask:     detection,
	integrations.SecurityAuditChainBroken:   detection,

	integrations.QuickSupportFeedback: quickSupportFeedback,
	integrations.ChatWaiting:          chatWaiting,

	integrations.WorkflowAlert:   workflow,
	integrations.WorkflowMessage: workflow,

	integrations.AuditEntry:                 audit,
	integrations.SignInSucceeded:            audit,
	integrations.SignInFailed:               audit,
	integrations.SignInBlocked:              audit,
	integrations.SignInLockedOut:            audit,
	integrations.SignInSecondFactorRequired: audit,
	integrations.SignInSecondFactorFailed:   audit,

	integrations.WebhookTest:          webhookTest,
	integrations.IntegrationHeartbeat: heartbeat,
}

// schedulePrefix starts the actor of what a fleet schedule did, with the
// schedule's owner after it (api/fleet_workflow.go).
const schedulePrefix = "schedule:"

// systemActors are names producers write where no account acted: the
// console's Web Remote viewer as a session's user (signal/handler.go).
var systemActors = map[string]bool{"web_remote": true}

// actor writes who acted, known by a name only: a fleet schedule
// ("schedule:<owner>") is kind schedule with its owner as name, a name of
// the server's own is kind system, anything else names an account.
func (e *event) actor(name string) {
	name = strings.TrimSpace(name)
	kind := "account"
	switch {
	case name == "":
		return
	case strings.HasPrefix(name, schedulePrefix):
		kind, name = "schedule", strings.TrimPrefix(name, schedulePrefix)
	case systemActors[name]:
		kind = "system"
	}
	e.l.str("neodesk.actor.name", name)
	e.l.str("neodesk.actor.kind", kind)
}

// count reads a number field of the data. A value that is no number is
// unknown and left out; a number that isn't a whole number Wazuh holds,
// or is below min, is refused: written it would say something else.
func (e *event) count(path string, min int64, key ...string) error {
	n, ok, err := number(e.get(key...))
	switch {
	case !ok:
		return nil
	case err != nil:
		return &FinalError{Path: path, Reason: fmt.Sprintf("%s: %v", strings.Join(key, "."), err)}
	case n < min:
		return &FinalError{Path: path, Reason: fmt.Sprintf("%s is %d, below %d", strings.Join(key, "."), n, min)}
	}
	e.l.num(path, n)
	return nil
}

// id reads an id the data has as a number, as its digits; a number that
// isn't whole is refused.
func (e *event) id(path string, key ...string) (bool, error) {
	v := e.get(key...)
	switch v := v.(type) {
	case json.Number:
		if !wholeDigits(v.String()) {
			return false, &FinalError{Path: path, Reason: strings.Join(key, ".") + " is not a whole number: " + clip(v.String())}
		}
		e.l.str(path, v.String())
		return true, nil
	case string:
		e.l.str(path, v)
		return !empty(v), nil
	}
	return false, nil
}

// ownSeverity takes the event's own severity when it is one of NeoDesk's
// three (the alert rules' info, warning and critical).
func (e *event) ownSeverity(s string) {
	switch s = strings.ToLower(strings.TrimSpace(s)); s {
	case "info", "warning", "critical":
		e.severity = s
	}
}

// alertSeverity writes alert.severity: one of the three in lower case,
// anything else as it came.
func (e *event) alertSeverity(s string) {
	switch t := strings.ToLower(strings.TrimSpace(s)); t {
	case "info", "warning", "critical":
		s = t
	}
	e.l.str("neodesk.alert.severity", s)
}

// alertRaised: the engine's rule, severity and message (alerts/engine.go,
// alerts/datefield.go). The event's severity is the alert's.
func alertRaised(e *event) error {
	e.l.str("neodesk.alert.rule_id", e.text("rule_id"))
	e.l.str("neodesk.alert.rule_name", e.text("rule_name"))
	e.alertSeverity(e.text("severity"))
	e.l.str("neodesk.alert.message", e.text("message"))
	e.ownSeverity(e.text("severity"))
	return nil
}

// alertAcknowledged: the alert, its rule and who acknowledged it
// (routes/automation/alerts.go). The event stays at its rule's level and
// carries the alert's severity as a field, so a rule that pages on
// critical alerts doesn't page again.
func alertAcknowledged(e *event) error {
	e.l.str("neodesk.alert.id", e.text("alert_id"))
	e.l.str("neodesk.alert.rule_id", e.text("rule_id"))
	e.l.str("neodesk.alert.rule_name", e.text("rule_name"))
	e.alertSeverity(e.text("severity"))
	e.l.str("neodesk.alert.message", e.text("message"))
	e.actor(e.text("acknowledged_by"))
	return nil
}

// alertSummary: the rule and the messages of what it recorded in its
// quiet hours (maintenance_start.go). The event's severity is the highest
// of its alerts'.
func alertSummary(e *event) error {
	e.l.str("neodesk.alert.rule_id", e.text("rule_id"))
	e.l.str("neodesk.alert.rule_name", e.text("rule_name"))
	e.l.str("neodesk.alert.message", e.text("text"))
	rank := map[string]int{"info": 1, "warning": 2, "critical": 3}
	best := ""
	if items, ok := e.get("alerts").([]any); ok {
		for _, it := range items {
			m, _ := it.(map[string]any)
			s, _ := m["severity"].(string)
			s = strings.ToLower(strings.TrimSpace(s))
			if rank[s] > rank[best] {
				best = s
			}
		}
	}
	e.ownSeverity(best)
	return nil
}

// deviceIDChanged: the device under its new id, the id it had, and what
// changed it as the reason (integrations/bridge.go).
func deviceIDChanged(e *event) error {
	e.l.str("neodesk.device.previous_id", e.text("old_id"))
	e.l.str("neodesk.event.reason", e.text("source"))
	return nil
}

// joinRequested: the device that asks names itself; the address is the
// requester's, not one of a device the server knows (bridge.go).
func joinRequested(e *event) error {
	if ip := e.text("ip"); !empty(ip) {
		e.l.str("neodesk.actor.kind", "device")
		e.l.str("neodesk.actor.ip", ip)
	}
	return nil
}

// helpRequestOpened: the person's message (bridge.go). The host name the
// app sends is the device's word for itself and stays out; the device's
// name comes from the inventory.
func helpRequestOpened(e *event) error {
	e.l.str("neodesk.event.message", e.text("message"))
	return nil
}

// helpRequestClosed: how it was closed and who handled it (bridge.go).
func helpRequestClosed(e *event) error {
	e.l.str("neodesk.event.reason", e.text("status"))
	e.actor(e.text("handled_by"))
	return nil
}

// ticket: the ticket as it is now and what changed (routes/tickets). A
// comment's text goes out as the event's message unless the comment is
// internal; the ticket's description stays in NeoDesk.
func ticket(e *event) error {
	e.l.str("neodesk.ticket.id", e.text("id"))
	e.l.str("neodesk.ticket.title", e.text("title"))
	e.l.str("neodesk.ticket.status", e.text("status"))
	e.l.str("neodesk.ticket.previous_status", e.text("previous_status"))
	e.l.str("neodesk.ticket.priority", e.text("priority"))
	e.l.str("neodesk.ticket.origin", e.text("origin"))
	if list, ok := e.get("changed").([]any); ok {
		var parts []string
		for _, x := range list {
			if s, ok := x.(string); ok && !empty(s) {
				parts = append(parts, s)
			}
		}
		e.l.str("neodesk.ticket.changed", strings.Join(parts, ","))
	}
	if e.ev.Type == integrations.TicketCommented {
		// a new comment is what changed; the producer doesn't say it
		e.l.str("neodesk.ticket.changed", "comments")
	}
	if internal, _ := e.get("comment", "internal").(bool); !internal {
		e.l.str("neodesk.event.message", e.text("comment", "body"))
	}
	return nil
}

// session: the remote session's ids, where it came from and how it ran
// (bridge.go, and the session feed's fields: kind, relay, unattended,
// from_ip, recording_id, duration_seconds, reason).
func session(e *event) error {
	l := e.l
	l.str("neodesk.session.id", e.text("session_id"))
	l.str("neodesk.session.kind", e.text("kind"))
	l.str("neodesk.session.transport", e.text("transport"))
	l.str("neodesk.session.relay", e.text("relay"))
	switch v := e.get("unattended").(type) {
	case bool:
		l.str("neodesk.session.unattended", yesNo(v))
	case string:
		// "unknown" says nothing and is left out
		if v == "yes" || v == "no" {
			l.str("neodesk.session.unattended", v)
		}
	}
	l.str("neodesk.session.from_id", e.text("from_id"))
	l.str("neodesk.session.from_name", e.text("from_name"))
	l.str("neodesk.session.from_ip", e.text("from_ip"))
	if err := e.count("neodesk.session.duration_s", 0, "duration_seconds"); err != nil {
		return err
	}
	l.str("neodesk.session.target", e.text("target"))
	if err := e.count("neodesk.session.connections", 0, "connections"); err != nil {
		return err
	}
	l.str("neodesk.session.recording_id", e.text("recording_id"))
	l.str("neodesk.event.reason", e.text("reason"))
	e.actor(e.text("username"))
	return nil
}

// fileTransfer: what the device reported of a session's files
// (integrations/bridge.go): the operator's device as the device named it,
// the direction, the folder and the largest file (empty unless the target
// sends file names), the count and size only when the report knows them.
func fileTransfer(e *event) error {
	l := e.l
	l.str("neodesk.session.from_id", e.text("from_id"))
	l.str("neodesk.session.from_name", e.text("from_name"))
	l.str("neodesk.session.from_ip", e.text("from_ip"))
	l.str("neodesk.file.direction", e.text("direction"))
	l.str("neodesk.file.path", e.text("path"))
	l.str("neodesk.file.name", e.text("file_name"))
	if err := e.count("neodesk.file.count", 0, "file_count"); err != nil {
		return err
	}
	if err := e.count("neodesk.file.size", 0, "size_bytes"); err != nil {
		return err
	}
	l.str("neodesk.event.reported_by", e.text("reported_by"))
	return nil
}

// sessionAlarm: an alarm the device reported (integrations/bridge.go):
// which, the operator's device and address as the device named them, and
// what the device added.
func sessionAlarm(e *event) error {
	l := e.l
	l.str("neodesk.session.alarm", e.text("alarm"))
	l.str("neodesk.session.from_id", e.text("from_id"))
	l.str("neodesk.session.from_ip", e.text("from_ip"))
	l.str("neodesk.event.message", e.text("details"))
	l.str("neodesk.event.reported_by", e.text("reported_by"))
	return nil
}

// sessionRefused: a session request the signal server refused
// (integrations/bridge.go): who asked from where, why, the feature a
// policy switched off, and how many of the address and reason the cap
// left out.
func sessionRefused(e *event) error {
	l := e.l
	l.str("neodesk.session.from_id", e.text("from_id"))
	l.str("neodesk.session.from_ip", e.text("from_ip"))
	l.str("neodesk.session.feature", e.text("feature"))
	l.str("neodesk.event.reason", e.text("reason"))
	return e.count("neodesk.event.suppressed", 0, "suppressed")
}

// fleetTask: a fleet task's run that started, or its end on one device
// (api/fleet_queue.go through integrations/bridge.go): the task, its run,
// the script's hash, the counts of the start, the attempt, status and
// exit code of the end, and who started it.
func fleetTask(e *event) error {
	l := e.l
	l.str("neodesk.task.id", e.text("task_id"))
	l.str("neodesk.task.kind", e.text("type"))
	l.str("neodesk.task.name", e.text("task"))
	l.str("neodesk.task.batch", e.text("batch"))
	l.str("neodesk.task.run_id", e.text("run_id"))
	switch status := e.text("status"); status {
	case "":
	case "success":
		e.outcome = "success"
	default:
		e.outcome = "failure" // failed, timeout, unsupported, cancelled
	}
	l.str("neodesk.task.status", e.text("status"))
	l.str("neodesk.task.script_sha256", e.text("script_sha256"))
	for _, c := range []struct {
		path, key string
		min       int64
	}{
		{"neodesk.task.device_count", "device_count", 0},
		{"neodesk.task.skipped_count", "skipped_count", 0},
		{"neodesk.task.attempt", "attempt", 1},
		{"neodesk.task.exit_code", "exit_code", -(1 << 53)},
	} {
		if err := e.count(c.path, c.min, c.key); err != nil {
			return err
		}
	}
	e.actor(e.text("started_by"))
	return e.accountID("started_by_id")
}

// accountID writes the id of the account that acted.
func (e *event) accountID(key string) error {
	n, ok, err := number(e.get(key))
	if err != nil || !ok || n < 1 {
		return err
	}
	e.l.str("neodesk.actor.id", strconv.FormatInt(n, 10))
	return nil
}

// detection: what NeoDesk detected itself (integrations/security.go,
// detectionEventOf): the account it is about as the actor, the permission
// used or the kind of break, how many devices, the first fleet task, and
// where the audit log's chain is broken.
func detection(e *event) error {
	e.actor(e.text("username"))
	if err := e.accountID("user_id"); err != nil {
		return err
	}
	e.l.str("neodesk.event.reason", e.text("reason"))
	e.l.str("neodesk.task.id", e.text("task_id"))
	e.l.str("neodesk.task.name", e.text("task"))
	devices := "neodesk.security.count"
	if e.text("task_id") != "" {
		devices = "neodesk.task.device_count"
	}
	if err := e.count(devices, 0, "device_count"); err != nil {
		return err
	}
	return e.count("neodesk.audit.seq", 0, "seq")
}

// security: what the server refused or noticed (integrations/security.go,
// securityEventOf): the address it came from as the actor's, why, the
// device ID a request only named, a relay node and who counted, the
// counts, how long a join request waited, and whether it is a summary of
// what the cap left out. A refusal failed; a new device and a waiting
// join request are no failure.
func security(e *event) error {
	l := e.l
	if ip := e.text("from_ip"); ip != "" {
		l.str("neodesk.actor.ip", ip)
	}
	l.str("neodesk.event.reason", e.text("reason"))
	l.str("neodesk.security.claimed_id", e.text("claimed_id"))
	l.str("neodesk.security.node_id", e.text("node_id"))
	l.str("neodesk.event.reported_by", e.text("reported_by"))
	l.str("neodesk.event.summary", e.text("summary"))
	for _, c := range []struct{ path, key string }{
		{"neodesk.security.count", "count"},
		{"neodesk.event.suppressed", "suppressed"},
		{"neodesk.security.waiting_s", "waiting_seconds"},
	} {
		if err := e.count(c.path, 0, c.key); err != nil {
			return err
		}
	}
	switch e.ev.Type {
	case integrations.SecurityNewDevice, integrations.SecurityJoinRequestWaiting:
	default:
		e.outcome = "failure"
	}
	return nil
}

// quickSupportFeedback: the session, the helper and the first rating
// (routes/onboard/feedback.go). The person's name and mail address stay
// in NeoDesk.
func quickSupportFeedback(e *event) error {
	// the device name in this event is the app's own host name
	e.nameNotFromInventory = true
	e.l.str("neodesk.session.id", e.text("session_id"))
	e.l.str("neodesk.session.from_name", e.text("helper_name"))
	if answers, ok := e.get("answers").([]any); ok {
		for _, a := range answers {
			m, _ := a.(map[string]any)
			if m["kind"] != "rating" {
				continue
			}
			if n, ok, err := number(m["value"]); ok && err == nil {
				e.l.str("neodesk.session.rating", itoa(n))
			}
			break
		}
	}
	return nil
}

// chatWaiting: the message that waits (routes/chat/mail.go).
func chatWaiting(e *event) error {
	e.l.str("neodesk.event.message", e.text("message"))
	return nil
}

// workflow: the step's text and who started the run; a "Send alert"
// step's severity is the event's (bridge.go).
func workflow(e *event) error {
	e.l.str("neodesk.event.message", e.text("message"))
	e.actor(e.text("started_by"))
	if e.ev.Type == integrations.WorkflowAlert {
		e.alertSeverity(e.text("severity"))
		e.l.str("neodesk.alert.message", e.text("message"))
		e.ownSeverity(e.text("severity"))
	}
	return nil
}

// webhookTest: the test text and who sent it (integrations/webhook.go).
func webhookTest(e *event) error {
	e.l.str("neodesk.event.message", e.text("message"))
	e.actor(e.text("sent_by"))
	return nil
}

func heartbeat(e *event) error {
	nonce := e.text("nonce")
	if nonce == "" {
		return final("", "neodesk.event.nonce", "heartbeat has no nonce")
	}
	e.l.str("neodesk.event.nonce", nonce)
	return nil
}

// audit: an audit entry or sign-in step as the audit feed sends it
// (integrations/audit.go): the action, its place in the hash chain, the
// accounts and the sign-in. The action's own row gives the category and
// level; an action the catalogue doesn't know keeps its type's, so a
// newer server's actions still reach the type's rule.
func audit(e *event) error {
	action := clean(e.text("audit", "action"))
	if empty(action) {
		return errors.New("audit entry without its action")
	}
	e.action = action
	// A sign-in the server events feed sorted by its reason has a type its
	// action's row doesn't name, and keeps the type's own words and level
	if row, ok := catalogue.Lookup(catalogue.AuditAction, action); ok && (row.Type == "" || row.Type == string(e.ev.Type)) {
		// the event's own subject is the action or the sign-in type's
		// fixed text; the row's description says it in words
		e.category, e.level, e.subject = string(row.Category), row.Level, row.Description
	}
	if action == "device_response_finished" {
		e.outcome = responseOutcome(e.text("audit", "details"))
	}
	l := e.l
	if v := e.get("audit", "seq"); v != nil {
		n, ok, err := number(v)
		if !ok || err != nil || n < 1 {
			return &FinalError{Path: "neodesk.audit.seq", Reason: "the audit entry's place in the chain is not a positive whole number: " + clip(fmt.Sprint(v))}
		}
		l.num("neodesk.audit.seq", n)
	}
	l.str("neodesk.audit.hash", e.text("audit", "hash"))
	l.str("neodesk.audit.prev_hash", e.text("audit", "prev_hash"))
	l.str("neodesk.audit.action", action)
	l.str("neodesk.audit.details", e.text("audit", "details"))

	if ok, err := e.id("neodesk.actor.id", "audit", "user_id"); err != nil {
		return err
	} else if ok {
		l.str("neodesk.actor.name", e.text("audit", "username"))
		l.str("neodesk.actor.kind", "account")
	}
	l.str("neodesk.actor.ip", e.text("audit", "ip_address"))
	if ok, err := e.id("neodesk.target_user.id", "audit", "target_user_id"); err != nil {
		return err
	} else if ok {
		l.str("neodesk.target_user.name", e.text("audit", "target_username"))
	}
	if strings.HasPrefix(string(e.ev.Type), "signin.") {
		l.str("neodesk.signin.method", e.text("signin", "method"))
		l.str("neodesk.signin.second_factor", e.text("signin", "second_factor"))
		l.str("neodesk.signin.channel", e.text("signin", "channel"))
	}
	return nil
}

// responseOutcome is the outcome of a response action that ended, by the
// status in its entry's details (api auditResponseEnded): "" where the
// status says nothing against the action's own outcome.
func responseOutcome(details string) string {
	for _, part := range strings.Split(details, "; ") {
		status, ok := strings.CutPrefix(part, "status=")
		if !ok {
			continue
		}
		switch status {
		case "not_known":
			return "unknown"
		case "failed", "refused", "expired":
			return "failure"
		}
		return ""
	}
	return ""
}

// wholeDigits reports a whole number written with digits only, of any
// size.
func wholeDigits(s string) bool {
	s = strings.TrimPrefix(s, "-")
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
