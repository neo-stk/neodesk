package channels

import (
	"encoding/json"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alertreading"
	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
)

// Severities of a message. Alerts carry theirs; a test and everything else
// have none.
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// Fact is one labelled value of a message ("Device", "PC-7 (123456789)").
type Fact struct {
	Label string
	Value string
}

// Message is an event as a person reads it in a channel.
type Message struct {
	// Title says what happened in one line.
	Title string
	// Text is what the event carries in words: the alert's message, what
	// the person wrote. Often empty.
	Text  string
	Facts []Fact
	// Link leads to the alert, device or ticket in the console, "" when
	// the console's address isn't known. LinkLabel is the button's text.
	Link      string
	LinkLabel string
	// Severity is info, warning or critical for alerts, "" otherwise.
	Severity string
	// When is the event's time in the channel's zone and language.
	When string
	// Server is the server's name.
	Server string
}

// Footer is the line under a message: the server and the time.
func (m Message) Footer() string {
	if m.Server == "" {
		return m.When
	}
	return m.Server + ", " + m.When
}

// english are the texts of the messages in English, for a console without
// language files and for a key a language file lacks. The language files
// hold the same keys.
var english = map[string]string{
	"channels.msg.alert_raised":                  "Alert: {subject}",
	"channels.msg.alert_acknowledged":            "Alert acknowledged: {subject}",
	"channels.msg.alert_summary":                 "Quiet hours over: {subject}",
	"channels.msg.maintenance_started":           "Maintenance started: {subject}",
	"channels.msg.maintenance_ended":             "Maintenance ended: {subject}",
	"maintenance.collected.title":                "More alerts of {rule}: {count}",
	"maintenance.summary_mail.more":              "And {count} more. The console lists them all.",
	"maintenance.channel_held":                   "Alerts held",
	"channels.msg.device_online":                 "{device} is online",
	"channels.msg.device_offline":                "{device} is offline",
	"channels.msg.device_deleted":                "{device} was deleted",
	"channels.msg.device_id_changed":             "Device ID changed from {old} to {new}",
	"channels.msg.device_join_requested":         "{device} asks to join",
	"channels.msg.help_request_opened":           "Help request from {device}",
	"channels.msg.help_request_closed":           "Help request from {device} closed",
	"channels.msg.ticket_created":                "New ticket #{id}: {subject}",
	"channels.msg.ticket_changed":                "Ticket #{id} changed: {subject}",
	"channels.msg.ticket_commented":              "New comment on ticket #{id}: {subject}",
	"channels.msg.ticket_closed":                 "Ticket #{id} closed: {subject}",
	"channels.msg.session_started":               "Remote session to {device} started",
	"channels.msg.session_ended":                 "Remote session to {device} ended",
	"channels.msg.session_file_transfer":         "File transfer with {device}",
	"channels.msg.session_alarm":                 "Security alarm on {device}: {subject}",
	"channels.msg.session_refused":               "Remote session to {device} refused",
	"channels.msg.fleet_task_started":            "Task started: {subject}",
	"channels.msg.fleet_run_finished":            "Task {subject} finished on {device}",
	"channels.msg.security_address_blocked":      "{device} tried to register and is blocked",
	"channels.msg.security_banned_device":        "Banned device {device} tried to register",
	"channels.msg.security_key_mismatch":         "The key of {device} doesn't match",
	"channels.msg.security_rate_limited":         "Registrations of {device} rate-limited",
	"channels.msg.security_relay_refused":        "The relay refused a connection",
	"channels.msg.security_new_device":           "New device: {device}",
	"channels.msg.security_join_request_waiting": "{device} waits under Devices, Waiting to join",
	"channels.msg.security_device_token_refused": "Device tokens refused repeatedly",
	"channels.msg.security_raised_role_used":     "{subject} used a newly raised role",
	"channels.msg.security_session_sweep":        "{subject} opened sessions to many devices",
	"channels.msg.security_first_fleet_task":     "The first task of {subject} went to many devices",
	"channels.msg.security_audit_chain_broken":   "The audit log's hash chain is broken",
	"channels.msg.quick_support_feedback":        "Quick support feedback for {subject}",
	"channels.msg.chat_waiting":                  "Someone is waiting in the chat",
	"channels.msg.workflow_alert":                "Workflow alert: {subject}",
	"channels.msg.workflow_message":              "Message from the workflow {subject}",
	"channels.msg.test":                          "Test from {server}",
	"channels.msg.test_text":                     "This is a test message for the channel {name}. Alerts and other events arrive here.",
	"channels.msg.open":                          "Open in {server}",
	"channels.msg.unknown_device":                "An unknown device",
	"channels.msg.label_by":                      "By",
	"channels.msg.label_from":                    "From",
	// labels the console has already
	"automation.device":            "Device",
	"automation.severity":          "Severity",
	"automation.severity_info":     "Info",
	"automation.severity_warning":  "Warning",
	"automation.severity_critical": "Critical",
	"tickets.status":               "Status",
	"tickets.priority":             "Priority",
	"devices.ip_address":           "IP address",
	"nav.devices":                  "Devices",
}

// labels are the keys of the facts' labels. Most are words the console
// has already.
var labels = map[string]string{
	"device": "automation.device", "severity": "automation.severity", "status": "tickets.status",
	"priority": "tickets.priority", "address": "devices.ip_address", "devices": "nav.devices",
	"by": "channels.msg.label_by", "from": "channels.msg.label_from",
	"held": "maintenance.channel_held",
}

// words say the texts in one language.
type words struct {
	lang string
	b    *i18n.Bundle
}

func (o Options) words(lang string) words {
	var b *i18n.Bundle
	if o.Texts != nil {
		b = o.Texts()
	}
	if b == nil {
		return words{lang: "en"}
	}
	if lang == "" || !b.Has(lang) {
		lang = b.DefaultLang
	}
	return words{lang: lang, b: b}
}

// word is a stored value in the channel's words (prefix + value, like
// "tickets.status_open"), the value itself when the language has none.
func (w words) word(prefix, value string) string {
	if value == "" {
		return ""
	}
	if text := w.say(prefix + value); text != "" {
		return text
	}
	return value
}

// say is the text of key with each {name} of pairs filled in.
func (w words) say(key string, pairs ...string) string {
	if w.b != nil {
		vars := make([]any, len(pairs))
		for i, p := range pairs {
			vars[i] = p
		}
		if out := w.b.Translate(w.lang, key, i18n.V(vars...)); out != key {
			return out
		}
	}
	out := english[key]
	for i := 0; i+1 < len(pairs); i += 2 {
		out = strings.ReplaceAll(out, "{"+pairs[i]+"}", pairs[i+1])
	}
	return out
}

// titles are the title keys of the events.
var titles = map[integrations.Type]string{
	integrations.AlertRaised:          "alert_raised",
	integrations.AlertAcknowledged:    "alert_acknowledged",
	integrations.AlertSummary:         "alert_summary",
	integrations.MaintenanceStarted:   "maintenance_started",
	integrations.MaintenanceEnded:     "maintenance_ended",
	integrations.DeviceOnline:         "device_online",
	integrations.DeviceOffline:        "device_offline",
	integrations.DeviceDeleted:        "device_deleted",
	integrations.DeviceIDChanged:      "device_id_changed",
	integrations.JoinRequested:        "device_join_requested",
	integrations.HelpRequestOpened:    "help_request_opened",
	integrations.HelpRequestClosed:    "help_request_closed",
	integrations.TicketCreated:        "ticket_created",
	integrations.TicketChanged:        "ticket_changed",
	integrations.TicketCommented:      "ticket_commented",
	integrations.TicketClosed:         "ticket_closed",
	integrations.SessionStarted:       "session_started",
	integrations.SessionEnded:         "session_ended",
	integrations.SessionFileTransfer:  "session_file_transfer",
	integrations.SessionAlarm:         "session_alarm",
	integrations.SessionRefused:       "session_refused",
	integrations.FleetTaskStarted:     "fleet_task_started",
	integrations.FleetRunFinished:     "fleet_run_finished",
	integrations.QuickSupportFeedback: "quick_support_feedback",
	integrations.ChatWaiting:          "chat_waiting",
	integrations.WebhookTest:          "test",
	integrations.WorkflowAlert:        "workflow_alert",
	integrations.WorkflowMessage:      "workflow_message",
	integrations.AuditEntry:           "audit_entry",
	integrations.SignInSucceeded:      "signin_succeeded",
	integrations.SignInFailed:         "signin_failed",
	integrations.SignInBlocked:        "signin_blocked",
	integrations.SignInLockedOut:      "signin_locked_out",
	// the two step names don't fit the column above
	integrations.SignInSecondFactorRequired: "signin_second_factor_required",
	integrations.SignInSecondFactorFailed:   "signin_second_factor_failed",
	integrations.SecurityAddressBlocked:     "security_address_blocked",
	integrations.SecurityBannedDevice:       "security_banned_device",
	integrations.SecurityKeyMismatch:        "security_key_mismatch",
	integrations.SecurityRateLimited:        "security_rate_limited",
	integrations.SecurityRelayRefused:       "security_relay_refused",
	integrations.SecurityNewDevice:          "security_new_device",
	integrations.SecurityJoinRequestWaiting: "security_join_request_waiting",
	integrations.SecurityDeviceTokenRefused: "security_device_token_refused",
	integrations.SecurityRaisedRoleUsed:     "security_raised_role_used",
	integrations.SecuritySessionSweep:       "security_session_sweep",
	integrations.SecurityFirstFleetTask:     "security_first_fleet_task",
	integrations.SecurityAuditChainBroken:   "security_audit_chain_broken",
}

// HasTitle reports whether an event type has a message of its own.
func HasTitle(ty integrations.Type) bool {
	_, ok := titles[ty]
	return ok
}

// str is a value of an event's data as text.
func str(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		// formatscan:ok IDs and codes as the event carries them; counts go through count
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return ""
	}
	return ""
}

// count is a number of an event's data as the reader writes numbers:
// "1,234" in English, "1.234" in German.
func count(reader humanize.Reader, v any) string {
	if n, ok := v.(float64); ok {
		return reader.Number(n, 0)
	}
	return str(v)
}

// oneLine is s on one line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Compose writes the message of a delivery for a channel, in the
// channel's language and time zone.
func (o Options) Compose(t *integrations.Target, p integrations.Payload) Message {
	w := o.words(strings.TrimSpace(text(t.Settings["language"])))
	loc := o.Local
	if zone := strings.TrimSpace(text(t.Settings["time_zone"])); zone != "" {
		loc = brandmail.Zone(zone)
	} else if loc == nil {
		loc = brandmail.Zone("")
	}
	ev := p.Event
	data := ev.Data
	if data == nil {
		data = map[string]any{}
	}
	server := p.Server.Name
	if server == "" {
		server = "NeoDesk"
	}
	reader := humanize.ForAccount(humanize.Account{Language: w.lang, Zone: loc})
	m := Message{Server: server, Link: ev.Link, When: reader.DateTimeZone(ev.OccurredAt.Time)}
	if m.Link != "" {
		m.LinkLabel = w.say("channels.msg.open", "server", server)
	}

	device, hasDevice := "", false
	if ev.Device != nil && ev.Device.ID != "" && ev.Type != integrations.ChatWaiting {
		hasDevice = true
		name := ev.Device.Name
		if name == "" {
			name = str(data["hostname"])
		}
		device = ev.Device.ID
		if name != "" && name != ev.Device.ID {
			device = name + " (" + ev.Device.ID + ")"
		}
	} else if host := str(data["hostname"]); host != "" {
		device = host
	} else if claimed := str(data["claimed_id"]); claimed != "" {
		// a security event names the ID a request claimed, not a device
		device = claimed
	}
	titleDevice := device
	if titleDevice == "" {
		titleDevice = w.say("channels.msg.unknown_device")
	}
	subject := oneLine(ev.Subject)
	vars := []string{
		"device", titleDevice, "subject", subject, "server", server, "name", t.Name, "event", string(ev.Type),
		"id", str(data["id"]), "old", str(data["old_id"]), "new", str(data["new_id"]),
	}
	fact := func(label, value string) {
		if value != "" {
			m.Facts = append(m.Facts, Fact{Label: w.say(labels[label]), Value: value})
		}
	}
	deviceFact := func() {
		if hasDevice {
			fact("device", device)
		}
	}
	severity := func() {
		switch s := strings.ToLower(str(data["severity"])); s {
		case SeverityInfo, SeverityWarning, SeverityCritical:
			m.Severity = s
			fact("severity", w.say("automation.severity_"+s))
		case "":
		default:
			fact("severity", str(data["severity"]))
		}
	}

	key, known := titles[ev.Type]
	switch ev.Type {
	case integrations.AlertRaised:
		m.Text = str(data["message"])
		if r, ok := readingOf(data); ok {
			if text, ok := r.Text(w.say, func(v float64) string { return reader.Number(v, 2) }); ok {
				m.Text = text
			}
		} else if r, ok := dateReadingOf(data); ok {
			if text, ok := r.Text(w.say, reader); ok {
				m.Text = text
			}
		} else if r, ok := wazuhReadingOf(data, device); ok {
			if text, ok := r.Text(w.say, reader); ok {
				m.Text = text
			}
		}
		deviceFact()
		severity()
	case integrations.AlertSummary:
		if collected, _ := data["collected"].(bool); collected {
			// Many alerts of a rule at once (integrations/collect.go)
			m.Title = oneLine(w.say("maintenance.collected.title", "rule", subject, "count", count(reader, data["count"])))
			m.Text = strings.Join(collectedLines(data, w.say, reader), "\n")
			severity()
			return m
		}
		m.Text = str(data["text"])
		if lines := summaryLines(data["alerts"], w.say, reader); len(lines) > 0 {
			m.Text = strings.Join(lines, "\n")
		}
	case integrations.MaintenanceStarted, integrations.MaintenanceEnded:
		m.Text = str(data["note"])
		fact("devices", strings.Join(stringList(data["scope"]), ", "))
		if ev.Type == integrations.MaintenanceEnded {
			fact("held", count(reader, data["held_alerts"]))
		}
	case integrations.AlertAcknowledged:
		m.Text = str(data["message"])
		deviceFact()
		severity()
		fact("by", str(data["acknowledged_by"]))
	case integrations.DeviceDeleted, integrations.DeviceOnline, integrations.DeviceOffline:
	case integrations.DeviceIDChanged:
	case integrations.JoinRequested:
		fact("address", str(data["ip"]))
	case integrations.HelpRequestOpened:
		m.Text = str(data["message"])
	case integrations.HelpRequestClosed:
		fact("status", str(data["status"]))
		fact("by", str(data["handled_by"]))
	case integrations.TicketCreated, integrations.TicketChanged, integrations.TicketClosed, integrations.TicketCommented:
		if ev.Type == integrations.TicketCommented {
			if c, ok := data["comment"].(map[string]any); ok {
				m.Text = str(c["body"])
				fact("by", str(c["author"]))
			}
		} else if ev.Type == integrations.TicketCreated {
			m.Text = str(data["description"])
		}
		fact("status", w.word("tickets.status_", str(data["status"])))
		fact("priority", w.word("tickets.priority_", str(data["priority"])))
		deviceFact()
	case integrations.SessionStarted, integrations.SessionEnded:
		from := str(data["from_name"])
		if id := str(data["from_id"]); id != "" {
			if from != "" && from != id {
				from += " (" + id + ")"
			} else {
				from = id
			}
		}
		fact("from", from)
		fact("address", str(data["from_ip"]))
		fact("by", str(data["username"]))
	case integrations.SessionFileTransfer, integrations.SessionAlarm, integrations.SessionRefused:
		from := str(data["from_name"])
		if id := str(data["from_id"]); id != "" {
			if from != "" && from != id {
				from += " (" + id + ")"
			} else {
				from = id
			}
		}
		fact("from", from)
		fact("address", str(data["from_ip"]))
		switch ev.Type {
		case integrations.SessionAlarm:
			m.Text = str(data["details"])
		case integrations.SessionRefused:
			m.Text = str(data["reason"])
		}
	case integrations.FleetTaskStarted:
		fact("devices", count(reader, data["device_count"]))
		fact("by", str(data["started_by"]))
	case integrations.FleetRunFinished:
		deviceFact()
		fact("status", str(data["status"]))
	case integrations.SecurityAddressBlocked, integrations.SecurityBannedDevice, integrations.SecurityKeyMismatch, integrations.SecurityRateLimited, integrations.SecurityRelayRefused, integrations.SecurityNewDevice, integrations.SecurityJoinRequestWaiting, integrations.SecurityDeviceTokenRefused:
		deviceFact()
		fact("address", str(data["from_ip"]))
		m.Text = str(data["reason"])
	case integrations.SecuritySessionSweep, integrations.SecurityFirstFleetTask:
		fact("devices", count(reader, data["device_count"]))
	case integrations.SecurityRaisedRoleUsed, integrations.SecurityAuditChainBroken:
		m.Text = str(data["reason"])
	case integrations.QuickSupportFeedback:
		fact("from", str(data["name"]))
		deviceFact()
	case integrations.ChatWaiting:
		m.Text = str(data["message"])
	case integrations.WebhookTest:
		m.Text = w.say("channels.msg.test_text", vars...)
	case integrations.WorkflowAlert, integrations.WorkflowMessage:
		m.Text = str(data["message"])
		severity()
		fact("devices", str(data["devices"]))
	}
	if !known {
		// an event a newer core knows and this package doesn't yet
		m.Text = str(data["message"])
		deviceFact()
		m.Title = string(ev.Type)
		if subject != "" {
			m.Title += ": " + subject
		}
		return m
	}
	m.Title = oneLine(w.say("channels.msg."+key, vars...))
	if subject == "" {
		// "Alert: " without a rule name reads broken
		m.Title = strings.TrimRight(strings.TrimSpace(m.Title), ":：")
	}
	return m
}

// readingOf is what the rule of an alert.raised event saw, from the
// event's metric (measure, when that says more precisely what was
// measured), value, op and threshold; ok is false for an event
// without them (one queued before they were sent, a date field alert).
func readingOf(data map[string]any) (alertreading.Reading, bool) {
	metric, _ := data["metric"].(string)
	if measure, _ := data["measure"].(string); measure != "" {
		metric = measure
	}
	op, _ := data["op"].(string)
	value, isNumber := data["value"].(float64)
	threshold, isLimit := data["threshold"].(float64)
	if metric == "" || op == "" || !isNumber || !isLimit {
		return alertreading.Reading{}, false
	}
	return alertreading.Reading{Metric: metric, Op: op, Value: value, Threshold: threshold}, true
}

// wazuhReadingOf is the Wazuh alert an alert.raised event came from (its
// member "wazuh"), on the device as the message names it; ok is false
// for another event.
func wazuhReadingOf(data map[string]any, device string) (alertreading.WazuhReading, bool) {
	if data["metric"] != "wazuh_alert" {
		return alertreading.WazuhReading{}, false
	}
	w, ok := data["wazuh"].(map[string]any)
	if !ok {
		return alertreading.WazuhReading{}, false
	}
	rule := str(w["rule_id"])
	var level int
	switch v := w["level"].(type) {
	case int:
		level = v
	case float64:
		level = int(v)
	default:
		return alertreading.WazuhReading{}, false
	}
	if rule == "" {
		return alertreading.WazuhReading{}, false
	}
	if device == "" {
		device = str(w["agent_name"])
	}
	return alertreading.WazuhReading{Rule: rule, Level: level, Device: device, Description: str(w["description"])}, true
}

// maxSummaryLines is how many alerts of a quiet-hours summary a channel
// message lists, as the server's own text does (Server.sendQuietSummary).
const maxSummaryLines = 20

// summaryLines are the alerts of a quiet-hours summary (the event's
// "alerts", maintenance.SummaryItem in process or its JSON after the
// queue stored it), one line each: what the rule saw in the channel's
// language (alertreading.TextOf), else the stored message. After 20 a
// line "…" ends the list. nil when the event lists none.
func summaryLines(alerts any, say func(key string, pairs ...string) string, reader humanize.Reader) []string {
	raw, err := json.Marshal(alerts)
	if err != nil {
		return nil
	}
	var items []struct {
		Message string `json:"message"`
		Reading string `json:"reading"`
	}
	if json.Unmarshal(raw, &items) != nil || len(items) == 0 {
		return nil
	}
	lines := make([]string, 0, min(len(items), maxSummaryLines+1))
	for i, it := range items {
		if i == maxSummaryLines {
			lines = append(lines, "…")
			break
		}
		line := it.Message
		if text, ok := alertreading.TextOf(it.Reading, say, reader); ok {
			line = text
		}
		lines = append(lines, line)
	}
	return lines
}

// dateReadingOf is what the rule of a date field alert saw, from the
// event's field, date, days_left and days (a restricted field's event
// has no date); ok is false for an event without them.
func dateReadingOf(data map[string]any) (alertreading.DateReading, bool) {
	if metric, _ := data["metric"].(string); metric != "date_field_within" {
		return alertreading.DateReading{}, false
	}
	whole := func(v any) (int64, bool) {
		switch n := v.(type) {
		case int64:
			return n, true
		case int:
			return int64(n), true
		case float64:
			return int64(n), n == float64(int64(n))
		}
		return 0, false
	}
	label, _ := data["field_label"].(string)
	if label == "" {
		label, _ = data["field"].(string)
	}
	days, okDays := whole(data["days"])
	if label == "" || !okDays {
		return alertreading.DateReading{}, false
	}
	r := alertreading.DateReading{Field: label, Days: days}
	if date, _ := data["date"].(string); date != "" {
		left, ok := whole(data["days_left"])
		if !ok {
			return alertreading.DateReading{}, false
		}
		r.Date, r.Left = date, left
	}
	return r, true
}

// collectedLines are the alerts of a list, one line each with the device,
// and how many more there are.
func collectedLines(data map[string]any, say func(key string, pairs ...string) string, reader humanize.Reader) []string {
	raw, err := json.Marshal(data["alerts"])
	if err != nil {
		return nil
	}
	var items []struct {
		DeviceID   string         `json:"device_id"`
		DeviceName string         `json:"device_name"`
		Message    string         `json:"message"`
		Data       map[string]any `json:"data"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	lines := make([]string, 0, len(items)+1)
	for _, it := range items {
		line := it.Message
		if r, ok := readingOf(it.Data); ok {
			if text, ok := r.Text(say, func(v float64) string { return reader.Number(v, 2) }); ok {
				line = text
			}
		} else if r, ok := dateReadingOf(it.Data); ok {
			if text, ok := r.Text(say, reader); ok {
				line = text
			}
		}
		device := it.DeviceID
		if it.DeviceName != "" && it.DeviceName != it.DeviceID {
			device = it.DeviceName + " (" + it.DeviceID + ")"
		}
		if device != "" {
			line = device + ": " + line
		}
		lines = append(lines, oneLine(line))
	}
	total := 0.0
	switch n := data["count"].(type) {
	case float64:
		total = n
	case int:
		total = float64(n)
	}
	if more := total - float64(len(items)); more > 0 {
		lines = append(lines, say("maintenance.summary_mail.more", "count", reader.Number(more, 0)))
	}
	return lines
}
