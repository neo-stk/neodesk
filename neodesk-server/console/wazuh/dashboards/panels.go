package dashboards

import (
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

const (
	timestamp       = "timestamp"
	ruleGroup       = "rule.groups"
	ruleID          = "rule.id"
	ruleLevel       = "rule.level"
	ruleDescription = "rule.description"

	eventType    = "neodesk.event.type"
	eventID      = "neodesk.event.id"
	alertID      = "id"
	agentName    = "agent.name"
	reason       = "neodesk.event.reason"
	summary      = "neodesk.event.summary"
	address      = "neodesk.actor.ip"
	category     = "neodesk.event.category"
	action       = "neodesk.audit.action"
	actor        = "neodesk.actor.name"
	device       = "neodesk.device.name"
	deviceID     = "neodesk.device.id"
	installation = "neodesk.server.instance"
	link         = "neodesk.link"
)

type panel struct {
	id, title, description string
	count                  string
	buckets                []bucket
	latest                 column
	filters                []condition
	columns                []column
	// rowKey is the field a table of columns has one row per: the
	// NeoDesk event id unless set (alertID for tables of alerts that
	// don't all carry a NeoDesk event)
	rowKey      string
	pageSize    int
	colors      map[string]string
	hours, wide bool
}

type board struct {
	id, title, description string
	panels                 []panel
}

type column struct {
	field, label string
	width        int
}

func col(field, label string) column { return column{field: field, label: label} }

type bucket struct {
	kind, field, label string
	size               int
	series             []seriesLabel
	other              string
}

type seriesLabel struct {
	value, label string
}

func namedSeries(field string, labels ...seriesLabel) bucket {
	return bucket{kind: "filters", field: field, series: labels}
}

func terms(field, label string, size int) bucket {
	return bucket{kind: "terms", field: field, label: label, size: size}
}
func overTime() bucket { return bucket{kind: "date_histogram", field: timestamp, label: "Alert time"} }

func alertTime(context string) bucket {
	b := overTime()
	b.label += " · " + context
	return b
}

type condition struct {
	kind, field string
	values      []string
	minimum     int
	children    []condition
}

func oneOf(field string, values ...string) condition {
	return condition{kind: "terms", field: field, values: values}
}

func has(field string) condition { return condition{kind: "exists", field: field} }

func missing(field string) condition { return condition{kind: "missing", field: field} }

func auditActions(prefixes ...string) condition {
	var actions []string
	for _, row := range catalogue.Rows() {
		if row.Kind == catalogue.AuditAction && slices.ContainsFunc(prefixes, func(prefix string) bool {
			return strings.HasPrefix(row.Key, prefix)
		}) {
			actions = append(actions, row.Key)
		}
	}
	return oneOf(action, actions...)
}

// Palette colors have at least 3:1 contrast on white and OpenSearch's
// dark panel background. Category colors stay fixed across dashboards.
var chartPalette = [...]string{
	"#2f7b72", "#426fa8", "#a05591", "#b65865", "#8b6828",
	"#805ca6", "#4e793f", "#a66142", "#537381", "#787545",
	// for charts with more series than ten, such as the correlations and
	// the security reports: lighter, to tell them from the first ten
	"#4d94cb", "#c17a3f", "#c4709f", "#5b9c55", "#9f80cc",
	"#379b93", "#d06d6d", "#8f933c", "#8b8b96", "#b0894f",
}

var categoryColors = map[string]string{
	string(catalogue.Session): chartPalette[0], string(catalogue.SignIn): chartPalette[1],
	string(catalogue.Admin): chartPalette[4], string(catalogue.Fleet): chartPalette[7],
	string(catalogue.Device): chartPalette[8], string(catalogue.Security): chartPalette[3],
	string(catalogue.Response): chartPalette[9], string(catalogue.Alert): chartPalette[2],
	string(catalogue.Support): chartPalette[6], string(catalogue.Integration): chartPalette[5],
}

// Short legend labels fit the space OpenSearch gives each series. Site
// rules that keep the group can have descriptions of their own.
func correlationSeries(category catalogue.Category) (bucket, condition) {
	labels := map[string]string{
		"signin.failures_from_one_address":    "Repeated failures",
		"signin.success_after_failures":       "Sign-in after failures",
		"device.mass_removal":                 "Mass removals",
		"session.outside_work_hours":          "After-hours session",
		"session.on_weekend":                  "Weekend session",
		"session.critical_device":             "Critical device",
		"audit.sequence_reused":               "Audit seq. reused",
		"session.direct":                      "Direct session",
		"session.direct_past_the_servers":     "Direct, past servers",
		"session.unknown_id_server":           "Unknown ID server",
		"session.unknown_relay":               "Unknown relay",
		"device.admin_after_session":          "Admin after session",
		"device.sudo_after_session":           "sudo after session",
		"device.log_cleared_after_session":    "Log cleared",
		"device.protection_off_after_session": "Defender off",
		"device.firewall_off_after_session":   "Firewall off",
		"device.gpasswd_after_session":        "gpasswd after session",
	}
	var series []seriesLabel
	var descriptions []string
	for _, rule := range catalogue.Correlations() {
		if rule.Active() && (category == "" || rule.Category == category) {
			description := "NeoDesk: " + rule.Description
			series = append(series, seriesLabel{description, labels[rule.Key]})
			descriptions = append(descriptions, description)
		}
	}
	b := namedSeries(ruleDescription, series...)
	b.other = "Other alerts"
	group := oneOf(ruleGroup, catalogue.CorrelationGroup)
	if category == catalogue.SignIn {
		group = condition{kind: "and", children: []condition{group, oneOf(ruleGroup, "neodesk_signin")}}
	}
	// Alerts already in the index still have their original descriptions.
	return b, condition{kind: "or", children: []condition{group, oneOf(ruleDescription, descriptions...)}}
}

func boards() []board {
	starts := oneOf(eventType, "session.started")
	sessions := oneOf(eventType, "session.started", "session.ended")
	failures := oneOf(eventType, "signin.failed", "signin.second_factor_failed")
	refused := oneOf(eventType, "session.refused")
	transfers := oneOf(eventType, "session.file_transfer")
	alarms := oneOf(eventType, "session.alarm")
	taskStarts := oneOf(eventType, "fleet.task_started")
	runEnds := oneOf(eventType, "fleet.run_finished")
	securityTypes := oneOf(eventType,
		"security.address_blocked", "security.banned_device", "security.key_mismatch", "security.rate_limited",
		"security.relay_refused", "security.new_device", "security.join_request_waiting", "security.device_token_refused",
		"security.raised_role_used", "security.session_sweep", "security.first_fleet_task", "security.audit_chain_broken",
	)
	securityReports := []condition{securityTypes, missing(summary)}
	correlationBuckets, correlations := correlationSeries("")
	bruteForceBuckets, bruteForce := correlationSeries(catalogue.SignIn)
	correlationColumns := []column{
		{field: ruleDescription, label: "Rule", width: 532},
		{field: device, label: "Device", width: 130},
		{field: actor, label: "Account", width: 92},
	}
	console := column{field: link, label: "Console", width: 132}
	// The endpoint alerts add the agent's column: Rule and Device keep
	// about the share of the table they had without it
	latestCorrelations := append([]column{
		{field: ruleDescription, label: "Rule", width: 620},
		{field: device, label: "Device", width: 150},
		{field: actor, label: "Account", width: 92},
	},
		column{field: address, label: "Address", width: 100},
		column{field: "neodesk.session.from_ip", label: "Session IP", width: 100},
		column{field: agentName, label: "Agent", width: 100},
		console)
	latestBruteForce := append(correlationColumns, col(address, "Address"), console)

	const startDescription = "Counts session starts as NeoDesk reports them."
	// Named series instead of a terms split: the status field is missing
	// from the index pattern until Wazuh indexes the first finished run.
	runStatus := namedSeries("neodesk.task.status",
		seriesLabel{"success", "success"}, seriesLabel{"failed", "failed"}, seriesLabel{"timed_out", "timed_out"},
		seriesLabel{"unsupported", "unsupported"}, seriesLabel{"cancelled", "cancelled"})
	runStatus.other = "other"

	return []board{
		{"overview", "NeoDesk overview", "Event volume, correlation alerts and recent activity across NeoDesk.", []panel{
			{id: "correlation-alerts", wide: true, title: "Correlation alerts", description: "Correlation alert counts by rule and Wazuh alert time.", buckets: []bucket{overTime(), correlationBuckets}, filters: []condition{correlations}},
			{id: "latest-correlation-alerts", title: "Latest correlation alerts", columns: latestCorrelations, pageSize: 5, filters: []condition{correlations},
				rowKey: alertID, description: "Most recent correlation and endpoint alerts, ordered by Wazuh alert time; the endpoint rules on Windows and Linux events carry no NeoDesk event."},
			{id: "events-over-time", wide: true, title: "Events over time", count: "Events", description: "Counts NeoDesk events by category and Wazuh alert time.", buckets: []bucket{overTime(), terms(category, "Category", 15)}},
			{id: "alert-levels", title: "Alerts by level", buckets: []bucket{terms(ruleLevel, "Level", 16)}, pageSize: 7},
			{id: "alerts-by-installation", title: "Alerts by installation", description: "The installation ID NeoDesk sends with each event. Filter by ID to narrow the overview.", buckets: []bucket{terms(installation, "Installation ID", 20)}, pageSize: 2},
			{id: "top-rules", wide: true, title: "Top rules", description: "The ten rule IDs with the most alerts, with the description from each rule's latest alert.", buckets: []bucket{terms(ruleID, "Rule ID", 10)}, pageSize: 7, latest: col(ruleDescription, "Rule")},
			{id: "top-devices", title: "Top devices", buckets: []bucket{terms(deviceID, "Device ID", 10)}, latest: col(device, "Device"), pageSize: 5},
			{id: "top-actors", title: "Top accounts", buckets: []bucket{terms(actor, "Account", 10)}, pageSize: 5},
			{id: "latest-events", title: "Latest events", columns: []column{
				{field: eventType, label: "Event", width: 210}, {field: ruleDescription, label: "Rule", width: 532},
				{field: device, label: "Device", width: 130}, {field: actor, label: "Account", width: 92}, console,
			}, pageSize: 6},
		}},
		{"remote-sessions", "NeoDesk remote sessions", "Session starts, connection details, duration, refusals, file transfers and alarms.", []panel{
			{id: "session-starts", count: "Session starts", title: "Session starts over time", description: startDescription, buckets: []bucket{overTime()}, filters: []condition{starts}},
			{id: "session-refusals", count: "Refusals", title: "Unattended session refusals", description: "Counts audit entries for denied unattended callers.", buckets: []bucket{alertTime("Unattended callers in the audit log")}, filters: []condition{oneOf(action, "unattended_caller_refused")}},
			{id: "session-kind", count: "Sessions", pageSize: 5, title: "Sessions by kind", description: startDescription, buckets: []bucket{terms("neodesk.session.kind", "Kind", 10)}, filters: []condition{starts}},
			{id: "session-transport", count: "Sessions", pageSize: 2, title: "Sessions by transport", description: startDescription, buckets: []bucket{terms("neodesk.session.transport", "Transport", 5)}, filters: []condition{starts}},
			{id: "session-attendance", count: "Sessions", pageSize: 3, title: "Attended and unattended sessions", description: startDescription + " Yes means unattended. Unknown means the device and server could not tell how the session was accepted.", buckets: []bucket{terms("neodesk.session.unattended", "Unattended", 3)}, filters: []condition{starts}},
			{id: "session-operators", count: "Sessions", pageSize: 5, title: "Top session operators", description: startDescription, buckets: []bucket{terms("neodesk.session.from_name", "Operator", 10)}, filters: []condition{starts}},
			{id: "session-devices", count: "Sessions", pageSize: 5, title: "Top session devices", description: startDescription, buckets: []bucket{terms(deviceID, "Device ID", 10)}, latest: col(device, "Device"), filters: []condition{starts}},
			{
				id: "session-refused-reasons", count: "Refusals", pageSize: 4, title: "Refused sessions by reason",
				buckets: []bucket{terms(reason, "Reason", 10)}, filters: []condition{refused},
			},
			{id: "session-hours", title: "Session starts by hour (UTC)", description: startDescription + " Groups them by the UTC hour when Wazuh processed the alert.", hours: true, filters: []condition{starts}},
			{id: "latest-sessions", title: "Latest session events", columns: []column{col(eventType, "Event"), col(device, "Device"), col("neodesk.session.from_name", "Operator"), col("neodesk.session.transport", "Transport"), col("neodesk.session.duration_s", "Duration (s)"), col(link, "Console")}, pageSize: 5, filters: []condition{sessions}},
			{
				id: "session-refused-over-time", count: "Refusals", title: "Refused sessions over time",
				description: "Counts session and relay refusal reports.",
				buckets:     []bucket{alertTime("Session and relay refusal reports")}, filters: []condition{refused},
			},
			{
				id: "session-transfers-over-time", count: "Transfer reports", title: "File transfers over time",
				description: "Counts transfer reports from devices by Wazuh alert time.",
				buckets:     []bucket{overTime()}, filters: []condition{transfers},
			},
			{
				id: "session-transfer-directions", count: "Transfer reports", pageSize: 2, title: "File transfers by direction",
				buckets: []bucket{terms("neodesk.file.direction", "Direction", 2)}, filters: []condition{transfers},
			},
			{
				id: "session-alarm-kinds", count: "Alarms", pageSize: 2, title: "Session alarms by kind",
				buckets: []bucket{terms("neodesk.session.alarm", "Alarm kind", 10)}, filters: []condition{alarms},
			},
			{
				id: "latest-session-refusals", title: "Latest refused sessions",
				columns: []column{col(reason, "Reason"), col("neodesk.session.feature", "Feature"), col(device, "Device"), col("neodesk.session.from_id", "Operator ID"), col("neodesk.session.from_ip", "Address"), col(link, "Console")}, pageSize: 5,
				filters: []condition{refused},
			},
			{
				id: "latest-session-transfers", title: "Latest file transfers",
				columns: []column{col("neodesk.file.direction", "Direction"), col("neodesk.file.count", "Files"), col("neodesk.file.size", "Size (bytes)"), col(device, "Device"), col("neodesk.session.from_name", "Operator"), col(link, "Console")}, pageSize: 5,
				filters: []condition{transfers},
			},
			{
				id: "latest-session-alarms", title: "Latest session alarms",
				columns: []column{col("neodesk.session.alarm", "Alarm"), col(device, "Device"), col("neodesk.session.from_id", "Operator ID"), col("neodesk.session.from_ip", "Address"), col(link, "Console")}, pageSize: 5,
				filters: []condition{alarms},
			},
		}},
		{"sign-ins-and-accounts", "NeoDesk sign-ins and accounts", "Sign-in outcomes, second-factor checks, and changes to accounts and roles.", []panel{
			{id: "signin-outcomes", count: "Sign-ins", colors: map[string]string{"Successful": chartPalette[0], "Failed": chartPalette[3]}, wide: true, title: "Successful and failed sign-ins", buckets: []bucket{overTime(), namedSeries(eventType, seriesLabel{"signin.succeeded", "Successful"}, seriesLabel{"signin.failed", "Failed"})}, filters: []condition{oneOf(eventType, "signin.succeeded", "signin.failed")}},
			{id: "brute-force-alerts", wide: true, title: "Brute-force alerts", description: "Repeated sign-in failures and sign-ins after failures, by Wazuh alert time.", buckets: []bucket{overTime(), bruteForceBuckets}, filters: []condition{bruteForce}},
			{id: "latest-brute-force-alerts", title: "Latest brute-force alerts", columns: latestBruteForce, pageSize: 5, filters: []condition{bruteForce}},
			{id: "signin-failure-addresses", count: "Failures", pageSize: 5, title: "Sign-in failures by address", buckets: []bucket{terms(address, "Address", 10)}, filters: []condition{failures}},
			{id: "signin-failure-accounts", count: "Failures", pageSize: 5, title: "Sign-in failures by account", description: "Shows failures with a recorded acting account, including failures at the second factor.", buckets: []bucket{terms(actor, "Account", 10)}, filters: []condition{failures, has(actor)}},
			{id: "signin-lockouts", count: "Events", title: "Lockouts and blocked sign-ins", buckets: []bucket{overTime(), namedSeries(eventType, seriesLabel{"signin.locked_out", "Locked out"}, seriesLabel{"signin.blocked", "Blocked"})}, filters: []condition{oneOf(eventType, "signin.locked_out", "signin.blocked")}},
			{id: "signin-second-factor", count: "Events", colors: map[string]string{"Required": chartPalette[1], "Failed": chartPalette[3]}, title: "Second-factor events", buckets: []bucket{overTime(), namedSeries(eventType, seriesLabel{"signin.second_factor_required", "Required"}, seriesLabel{"signin.second_factor_failed", "Failed"})}, filters: []condition{oneOf(eventType, "signin.second_factor_required", "signin.second_factor_failed")}},
			{id: "account-role-changes", title: "Account and role changes", columns: []column{col(action, "Action"), col(actor, "Account"), col("neodesk.target_user.name", "Target account"), col(link, "Console")}, pageSize: 5, filters: []condition{auditActions("role_", "scim_user_", "org_account_", "user_create", "user_delete", "user_enabled", "user_disabled", "user_renamed", "user_role_", "user_unlocked")}},
		}},
		{"administration-and-fleet", "NeoDesk administration and fleet", "Audit records, access changes, backups, recordings and fleet activity.", []panel{
			{id: "audit-volume", count: "Audit entries", wide: true, title: "Audit entries over time", buckets: []bucket{overTime(), terms(category, "Category", 15)}, filters: []condition{has(action)}},
			{id: "high-level-audit", title: "Audit entries at level 7 or higher", columns: []column{col(ruleLevel, "Level"), col(action, "Action"), col(actor, "Account"), col(link, "Console")}, pageSize: 5, filters: []condition{has(action), {kind: "range", field: ruleLevel, minimum: 7}}},
			{id: "access-changes", title: "Access changes", columns: []column{col(action, "Action"), col(actor, "Account"), col("neodesk.target_user.name", "Target account"), col(link, "Console")}, pageSize: 5, filters: []condition{auditActions("role_", "user_role_", "api_token_create", "api_token_delete", "api_token_revoke", "api_token_expire", "2fa_", "totp_enable", "totp_disable", "totp_recovery_codes", "access_policy_", "user_access_policy_", "user_group_access_policy_", "org_policy_", "passkey_policy_", "console_sessions_policy_")}},
			{id: "backups", count: "Audit entries", pageSize: 6, title: "Backup activity", buckets: []bucket{terms(action, "Action", 12)}, filters: []condition{auditActions("backup_")}},
			{id: "recordings", count: "Audit entries", pageSize: 5, title: "Recording activity", buckets: []bucket{terms(action, "Action", 15)}, filters: []condition{auditActions("recording_")}},
			{
				id: "fleet-task-starts-by-kind", count: "Tasks", pageSize: 5, title: "Fleet tasks started by type",
				buckets: []bucket{terms("neodesk.task.kind", "Task type", 10)}, filters: []condition{taskStarts},
			},
			{
				id: "fleet-task-starts-by-actor", count: "Tasks", pageSize: 5, title: "Fleet tasks started by account",
				buckets: []bucket{terms(actor, "Started by", 10)}, filters: []condition{taskStarts, has(actor)},
			},
			{
				id: "fleet-run-status", count: "Runs", title: "Fleet runs by status over time", wide: true,
				buckets: []bucket{overTime(), runStatus}, filters: []condition{runEnds},
				colors: map[string]string{
					"success": chartPalette[6], "failed": chartPalette[3], "timed_out": chartPalette[7],
					"unsupported": "#3e806e", "cancelled": "#5279ad", "other": chartPalette[9],
				},
			},
			{
				id: "latest-failed-fleet-runs", title: "Latest failed fleet runs",
				description: "Includes runs recorded as failed, timed out, unsupported or cancelled.",
				columns:     []column{col("neodesk.task.name", "Task"), col("neodesk.task.run_id", "Run ID"), col(device, "Device"), col("neodesk.task.status", "Status"), col("neodesk.task.exit_code", "Exit code"), col(link, "Console")}, pageSize: 5,
				filters: []condition{runEnds, oneOf("neodesk.event.outcome", "failure")},
			},
		}},
		{"security-events", "NeoDesk security events", "Registration and connection refusals, device trust events, and summaries from event limits.", []panel{
			{
				id: "security-events-over-time", count: "Reports", title: "Security reports over time by type", wide: true,
				description: "Counts security reports by Wazuh alert time. Each report can describe several occurrences.",
				buckets: []bucket{overTime(), namedSeries(eventType,
					seriesLabel{"security.address_blocked", "Address blocked"},
					seriesLabel{"security.banned_device", "Banned device"},
					seriesLabel{"security.key_mismatch", "Key mismatch"},
					seriesLabel{"security.rate_limited", "Rate limited"},
					seriesLabel{"security.relay_refused", "Relay refused"},
					seriesLabel{"security.new_device", "New device"},
					seriesLabel{"security.join_request_waiting", "Waiting join"},
					seriesLabel{"security.device_token_refused", "Token refused"},
					seriesLabel{"security.raised_role_used", "Raised role used"},
					seriesLabel{"security.session_sweep", "Session sweep"},
					seriesLabel{"security.first_fleet_task", "First fleet task"},
					seriesLabel{"security.audit_chain_broken", "Audit chain broken"},
				)}, filters: securityReports,
			},
			{
				id: "security-event-reasons", count: "Reports", pageSize: 6, title: "Security reports by reason",
				buckets: []bucket{terms(reason, "Reason", 12)}, filters: securityReports,
			},
			{
				id: "security-top-addresses", count: "Reports", pageSize: 6, title: "Top addresses in security reports",
				buckets: []bucket{terms(address, "Address", 10)}, filters: []condition{securityTypes, missing(summary), has(address)},
			},
			{
				id: "security-relay-node-reports", title: "Relay node refusal reports",
				columns: []column{col("neodesk.security.node_id", "Relay node"), col(reason, "Reason"), col("neodesk.security.count", "Occurrences"), col(link, "Console")}, pageSize: 5,
				filters: []condition{oneOf(eventType, "security.relay_refused"), missing(summary), has("neodesk.security.node_id")},
			},
			{
				id: "security-device-token-refusals", title: "Device token refusal reports",
				columns: []column{col(address, "Address"), col(reason, "Reason"), col("neodesk.security.count", "Occurrences"), col(link, "Console")}, pageSize: 5,
				filters: []condition{oneOf(eventType, "security.device_token_refused"), missing(summary)},
			},
			{
				id: "security-waiting-join-requests", title: "Waiting join requests",
				columns: []column{col("neodesk.event.subject", "Device"), col("neodesk.security.claimed_id", "Claimed ID"), col("neodesk.security.waiting_s", "Wait (s)"), col(link, "Console")}, pageSize: 5,
				filters: []condition{oneOf(eventType, "security.join_request_waiting"), missing(summary)},
			},
			{
				id: "security-suppression-summaries", title: "Security event suppression summaries",
				description: "Each row summarizes reports omitted by a cap. The suppressed value gives the number omitted.",
				columns:     []column{col(eventType, "Event"), col(address, "Address"), col(reason, "Reason"), col("neodesk.event.suppressed", "Suppressed"), col(link, "Console")}, pageSize: 5,
				filters: []condition{securityTypes, oneOf(summary, "yes")},
			},
		}},
	}
}
