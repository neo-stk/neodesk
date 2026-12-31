// Package automation holds the automation routes at /api/automation: alert
// rules, the alert history, the commands sent to devices, and the SMTP
// settings. All of them need the permission server.config. The commands
// go to their devices as fleet tasks (commands.go), so they also need what
// the fleet asks for a task: device.connect, org.manage_devices, the fleet
// section of the account's panel access, and a device in the account's
// device scope.
//
// The fields of a rule that hold text or a number take only their type
// (rulecheck.go). Other values go to the database as the request gives
// them, bound by package jsbind as the old console's drivers bound them,
// so a command's device that is a number is stored as "5.0" on SQLite and
// as "5" on PostgreSQL. A new rule or command is answered with the row as
// it is stored. The SMTP settings routes hand their work to package mail.
package automation

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations/channels"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/renamed"
)

var (
	conditionTypes = []string{"cpu_usage", "memory_usage", "disk_usage", "offline_duration", "idle_duration", "custom"}
	operators      = []string{"gt", "gte", "lt", "lte", "eq", "neq"}
	severities     = []string{"info", "warning", "critical"}
	commandTypes   = []string{"shell", "reboot"}
)

type handlers struct {
	d   *kit.Deps
	db  *store.DB
	log *kit.Logger
}

// Register adds the group's routes below the mount.
func Register(d *kit.Deps) {
	h := &handlers{d: d, db: d.Store, log: d.Log.Child("Automation")}
	r := d.Router
	// id is the pattern :id(\d+) of the old routes. It goes first, because
	// a pattern decides before any check of a route runs.
	id := kit.Digits("id")
	canConfigure, canConnect := d.RequirePermission("server.config"), d.RequirePermission("device.connect")

	// Automatic responses: the fence of automatic isolation and the log
	r.Get("/response", h.responseLog, d.RequireAuth, canConfigure)
	r.Put("/response/fence", h.setFence, d.RequireAuth, canConfigure)
	r.Get("/rules", h.rules, d.RequireAuth, canConfigure)
	r.Post("/rules", h.createRule, d.RequireAuth, canConfigure)
	r.Get("/rules/{id}", h.rule, id, d.RequireAuth, canConfigure)
	r.Patch("/rules/{id}", h.updateRule, id, d.RequireAuth, canConfigure)
	r.Delete("/rules/{id}", h.deleteRule, id, d.RequireAuth, canConfigure)

	r.Post("/rules/{id}/pause", h.pauseRule, id, d.RequireAuth, canConfigure)
	r.Delete("/rules/{id}/pause", h.resumeRule, id, d.RequireAuth, canConfigure)
	r.Post("/rules/{id}/mute", h.muteRule, id, d.RequireAuth, canConfigure)
	r.Delete("/rules/{id}/mute", h.unmuteRule, id, d.RequireAuth, canConfigure)
	r.Get("/snoozes", h.snoozes, d.RequireAuth, canConfigure)
	r.Get("/rules/{id}/quiet-hours", h.quietHours, id, d.RequireAuth, canConfigure)
	r.Put("/rules/{id}/quiet-hours", h.setQuietHours, id, d.RequireAuth, canConfigure)
	r.Delete("/rules/{id}/quiet-hours", h.clearQuietHours, id, d.RequireAuth, canConfigure)

	r.Get("/alerts", h.alerts, d.RequireAuth, canConfigure)
	r.Post("/alerts/{id}/ack", h.acknowledge, id, d.RequireAuth, canConfigure)

	// A command is a fleet task: what the fleet page asks for one, besides
	// this group's permission
	commands := []kit.Middleware{d.RequireAuth, canConfigure, canConnect, d.RequirePermission("org.manage_devices"), h.inFleetSection}
	r.Post("/commands", h.sendCommand, commands...)
	r.Get("/commands", h.commands, commands...)
	r.Get("/commands/{id}", h.command, append([]kit.Middleware{id}, commands...)...)

	r.Get("/smtp", h.smtp, d.RequireAuth, canConfigure)
	r.Put("/smtp", h.saveSMTP, d.RequireAuth, canConfigure, kit.RequireSuperAdmin)
	r.Post("/smtp/test", h.testSMTP, d.RequireAuth, canConfigure)
}

// failure is the group's error answer: {"error":"..."}.
type failure struct {
	Error string `json:"error"`
}

func fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	kit.JSON(w, r, status, failure{Error: message})
}

// serverError answers what every route's catch block answered.
func (h *handlers) serverError(w http.ResponseWriter, r *http.Request, what string, err error) {
	h.log.Error(what+":", err)
	fail(w, r, http.StatusInternalServerError, "Internal server error")
}

type done struct {
	Success bool `json:"success"`
}

// maxID is the largest id an id column holds: SERIAL on PostgreSQL.
const maxID = 2147483647

// idOf reads the id of the address, which kit.Digits let through as
// digits. ok is false for an id beyond maxID, which names nothing on
// either database.
func idOf(r *http.Request) (id jsbind.Value, ok bool) {
	n, err := strconv.Atoi("0" + strings.TrimLeft(r.PathValue("id"), "0"))
	if err != nil || n > maxID {
		return jsbind.Undefined, false
	}
	return jsbind.Number(float64(n)), true
}

// oneOf is list.includes(v): v is a text and one of the list.
func oneOf(list []string, v jsbind.Value) bool {
	return v.IsString() && slices.Contains(list, v.Str())
}

type ruleList struct {
	Rules []record `json:"rules"`
	Total int      `json:"total"`
}

// rules answers GET rules: every alert rule, the newest first. A paused
// rule carries pause_ends_at and paused_by, and paused_for when it is
// paused for some Wazuh connections only, a rule muted for devices
// muted_devices, a rule with quiet hours quiet_hours.
func (h *handlers) rules(w http.ResponseWriter, r *http.Request) {
	rules, err := listRules(r.Context(), h.db)
	if err == nil {
		rules, err = h.withSnoozes(r, rules)
	}
	if err == nil {
		rules, err = withQuietHours(r.Context(), h.db, rules)
	}
	if err == nil {
		rules, err = withFieldKeys(r.Context(), h, rules)
	}
	if err == nil {
		rules, err = withWazuh(r.Context(), h, rules)
	}
	if err != nil {
		h.serverError(w, r, "Rules list error", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, ruleList{Rules: rules, Total: len(rules)})
}

type ruleCreated struct {
	Success bool    `json:"success"`
	Rule    *record `json:"rule"`
}

// createRule answers POST rules with the body {name, condition_type,
// description?, condition_op?, condition_value?, severity?,
// scope_device_id?, cooldown_seconds?, notify_emails?, enabled?} and the
// rule as it is stored.
//
// The name has to be a text that is not blank, the type one of seven and
// the comparison, when given, one of six, and the fields of wrongType
// have their type. A severity that is none of the three is "warning". A
// rule is on unless enabled is false, 0, "0" or "false". A rule of the
// type date_field_within also takes condition_field (datefield.go).
func (h *handlers) createRule(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	if refused := renamed.Refusal(renamed.AlertRule, body.Has); refused != "" {
		fail(w, r, http.StatusBadRequest, refused)
		return
	}
	get := func(key string) jsbind.Value { return jsbind.Of(body.Get(key)) }
	name := get("name")
	if !name.IsString() || jsbind.Trim(name.Str()) == "" {
		fail(w, r, http.StatusBadRequest, "Rule name is required")
		return
	}
	conditionType := get("condition_type")
	dateRule := conditionType.IsString() && conditionType.Str() == alerts.RuleTypeDateField
	wazuhRule := conditionType.IsString() && conditionType.Str() == alerts.RuleTypeWazuh
	if !oneOf(conditionTypes, conditionType) && !dateRule && !wazuhRule {
		fail(w, r, http.StatusBadRequest, "Invalid condition_type. Valid: cpu_usage, memory_usage, disk_usage, offline_duration, idle_duration, date_field_within, wazuh_alert, custom")
		return
	}
	op := get("condition_op")
	if op.Truthy() && !oneOf(operators, op) {
		fail(w, r, http.StatusBadRequest, "Invalid condition_op. Valid: gt, gte, lt, lte, eq, neq")
		return
	}
	if refused := wrongType(body); refused != "" {
		fail(w, r, http.StatusBadRequest, refused)
		return
	}
	var fieldKey string
	if dateRule {
		key, ok := fieldKeyOf(body)
		if !ok {
			failDate(w, r, refuseField)
			return
		}
		if ref := h.checkDateField(r, key, true); ref != nil {
			failDate(w, r, ref)
			return
		}
		if days := get("condition_value"); !days.IsUndefined() && !days.IsNull() && !validDays(days) {
			failDate(w, r, refuseDays)
			return
		}
		fieldKey, op = key, jsbind.String("lte")
	} else if field := get("condition_field"); !field.IsUndefined() && !field.IsNull() {
		fail(w, r, http.StatusBadRequest, "Invalid condition_field")
		return
	}
	var wazuhPart alerts.WazuhRule
	if wazuhRule {
		var refused string
		if wazuhPart, refused = wazuhOf(body, defaultWazuhPart); refused == "" && h.refuseWazuhConnection(w, r, wazuhPart) {
			return
		}
		if refused != "" {
			fail(w, r, http.StatusBadRequest, refused)
			return
		}
		if !actionsAllowed(w, r, &wazuhPart) {
			return
		}
		op = jsbind.String("gte")
	} else if part := get("wazuh"); !part.IsUndefined() && !part.IsNull() {
		fail(w, r, http.StatusBadRequest, "Invalid wazuh: only a rule of the type wazuh_alert takes it")
		return
	}

	severity := get("severity")
	if !oneOf(severities, severity) {
		severity = jsbind.String("warning")
	}
	// condition_value ?? 0
	value := get("condition_value")
	if value.IsUndefined() || value.IsNull() {
		value = jsbind.Number(0)
	}
	if wazuhRule {
		value = jsbind.Number(float64(wazuhPart.MinLevel))
	}
	if conditionType.Str() == alerts.RuleTypeIdle && !alerts.IdleRuleRuns(op.Or(jsbind.String("gt")), value) {
		fail(w, r, http.StatusBadRequest, idleLimits)
		return
	}
	rule, err := createRule(r.Context(), h.db, newRule{
		Name:           jsbind.String(jsbind.Trim(name.Str())),
		Description:    get("description").Or(jsbind.String("")),
		ConditionType:  conditionType,
		ConditionOp:    op.Or(jsbind.String("gt")),
		ConditionValue: value,
		Severity:       severity,
		ScopeDeviceID:  get("scope_device_id").Or(jsbind.Null),
		CooldownSecs:   get("cooldown_seconds").Or(jsbind.Number(alerts.DefaultCooldownSecs)),
		NotifyEmails:   get("notify_emails").Or(jsbind.String("")),
		Enabled:        !turnedOff(get("enabled")),
		CreatedBy:      kit.User(r).Username,
	})
	if err == nil && dateRule {
		id := int64(rule.number("id").ToNumber())
		if err = alerts.SetRuleField(r.Context(), h.db, id, fieldKey); err != nil {
			_ = deleteRule(r.Context(), h.db, rule.number("id"))
		} else {
			var rules []record
			if rules, err = withFieldKeys(r.Context(), h, []record{*rule}); err == nil {
				rule = &rules[0]
			}
		}
	}
	if err == nil && wazuhRule {
		id := int64(rule.number("id").ToNumber())
		if err = alerts.SetWazuhRule(r.Context(), h.db, id, wazuhPart); err != nil {
			_ = deleteRule(r.Context(), h.db, rule.number("id"))
		} else {
			var rules []record
			if rules, err = withWazuh(r.Context(), h, []record{*rule}); err == nil {
				rule = &rules[0]
			}
		}
	}
	if err != nil {
		h.serverError(w, r, "Rule create error", err)
		return
	}
	if dateRule {
		h.checkSoon(rule.text("id"))
	}
	_ = h.d.LogAction(r, "alert_rule_created", "Rule: "+name.Str())
	h.log.Info("Alert rule created: " + name.Str())
	kit.JSON(w, r, http.StatusCreated, ruleCreated{Success: true, Rule: rule})
}

// rule answers GET rules/{id}.
func (h *handlers) rule(w http.ResponseWriter, r *http.Request) {
	id, ok := idOf(r)
	if !ok {
		fail(w, r, http.StatusNotFound, "Rule not found")
		return
	}
	rule, err := ruleByID(r.Context(), h.db, id)
	if err != nil {
		h.serverError(w, r, "Rule get error", err)
		return
	}
	if rule == nil {
		fail(w, r, http.StatusNotFound, "Rule not found")
		return
	}
	rules, err := withFieldKeys(r.Context(), h, []record{*rule})
	if err == nil {
		rules, err = withWazuh(r.Context(), h, rules)
	}
	if err != nil {
		h.serverError(w, r, "Rule get error", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, rules[0])
}

// updateRule answers PATCH rules/{id}: every member of the body that
// names a field of a rule is written, null included, with the checks of
// the create. A cooldown_seconds of 0 or null is stored as the default of
// 300 seconds, as on a new rule. The name has to be a text that is not blank, the type, the
// comparison and the severity one of theirs, the fields of wrongType have
// their type, and condition_value is not null. enabled is read as on a
// new rule: off for false, 0, "0" and "false". A rule that is or becomes
// of the type date_field_within is checked as datefield.go says.
func (h *handlers) updateRule(w http.ResponseWriter, r *http.Request) {
	id, ok := idOf(r)
	if !ok {
		fail(w, r, http.StatusNotFound, "Rule not found")
		return
	}
	rule, err := ruleByID(r.Context(), h.db, id)
	if err != nil {
		h.serverError(w, r, "Rule update error", err)
		return
	}
	if rule == nil {
		fail(w, r, http.StatusNotFound, "Rule not found")
		return
	}
	body := kit.Body(r)
	if refused := renamed.Refusal(renamed.AlertRule, body.Has); refused != "" {
		fail(w, r, http.StatusBadRequest, refused)
		return
	}
	var changes []change
	if body.Has("name") {
		name := jsbind.Of(body.Get("name"))
		if !name.IsString() || jsbind.Trim(name.Str()) == "" {
			fail(w, r, http.StatusBadRequest, "Rule name is required")
			return
		}
		changes = append(changes, change{"name", jsbind.String(jsbind.Trim(name.Str()))})
	}
	if body.Has("description") {
		changes = append(changes, change{"description", jsbind.Of(body.Get("description"))})
	}
	if body.Has("condition_type") {
		conditionType := jsbind.Of(body.Get("condition_type"))
		if !oneOf(conditionTypes, conditionType) && !(conditionType.IsString() &&
			(conditionType.Str() == alerts.RuleTypeDateField || conditionType.Str() == alerts.RuleTypeWazuh)) {
			fail(w, r, http.StatusBadRequest, "Invalid condition_type")
			return
		}
		changes = append(changes, change{"condition_type", conditionType})
	}
	if body.Has("condition_op") {
		op := jsbind.Of(body.Get("condition_op"))
		if !oneOf(operators, op) {
			fail(w, r, http.StatusBadRequest, "Invalid condition_op")
			return
		}
		changes = append(changes, change{"condition_op", op})
	}
	if refused := wrongType(body); refused != "" {
		fail(w, r, http.StatusBadRequest, refused)
		return
	}
	if body.Has("severity") && !oneOf(severities, jsbind.Of(body.Get("severity"))) {
		fail(w, r, http.StatusBadRequest, "Invalid severity")
		return
	}
	// The column takes no NULL
	if body.Has("condition_value") && jsbind.Of(body.Get("condition_value")).IsNull() {
		fail(w, r, http.StatusBadRequest, "Invalid condition_value")
		return
	}
	date, ok := h.dateChange(w, r, rule, body)
	if !ok {
		return
	}
	wz, ok := h.wazuhChange(w, r, rule, body)
	if !ok {
		return
	}
	if wz.isWazuh && (wz.changed || body.Has("condition_op") || body.Has("condition_value") || rule.text("condition_op") != "gte") {
		// The comparison of a Wazuh alert rule is gte its lowest level
		kept := changes[:0]
		for _, c := range changes {
			if c.column != "condition_op" && c.column != "condition_value" {
				kept = append(kept, c)
			}
		}
		changes = append(kept, change{"condition_op", jsbind.String("gte")}, change{"condition_value", jsbind.Number(float64(wz.part.MinLevel))})
	}
	if date.isDate && (body.Has("condition_op") || rule.text("condition_op") != "lte") {
		// The comparison of a date field rule is always lte
		kept := changes[:0]
		for _, c := range changes {
			if c.column != "condition_op" {
				kept = append(kept, c)
			}
		}
		changes = append(kept, change{"condition_op", jsbind.String("lte")})
	}
	for _, field := range []string{"condition_value", "severity", "scope_device_id", "cooldown_seconds", "notify_emails"} {
		if field == "condition_value" && wz.isWazuh {
			continue
		}
		if body.Has(field) {
			column := columnOf(field)
			value := jsbind.Of(body.Get(field))
			if column == "cooldown_secs" {
				// 0 and null are the default, as on a new rule
				value = value.Or(jsbind.Number(alerts.DefaultCooldownSecs))
			}
			changes = append(changes, change{column, value})
		}
	}
	if refusesIdle(rule, changes) {
		fail(w, r, http.StatusBadRequest, idleLimits)
		return
	}
	if body.Has("enabled") {
		changes = append(changes, change{"enabled", flag(h.db, !turnedOff(jsbind.Of(body.Get("enabled"))))})
	}
	err = updateRule(r.Context(), h.db, rule.number("id"), changes)
	if err == nil && body.Has("enabled") && turnedOff(jsbind.Of(body.Get("enabled"))) {
		err = alerts.ForgetStretches(r.Context(), h.db, int64(rule.number("id").ToNumber()))
	}
	if err == nil {
		err = date.store(r.Context(), h)
	}
	if err == nil {
		err = wz.store(r.Context(), h)
	}
	if err != nil {
		h.serverError(w, r, "Rule update error", err)
		return
	}
	if date.isDate {
		h.checkSoon(rule.text("id"))
	}
	h.auditChange(r, rule, changes, date.key != date.storedKey, wz.changed && wz.wasWazuh)
	h.log.Info("Rule #" + rule.text("id") + " updated")
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}

// idleLimits is the answer to a rule on idle time that would not run.
const idleLimits = "A rule on idle time (idle_duration) takes condition_op gt and a condition_value of 600 seconds or more"

// refusesIdle reports whether changes make the condition of a rule on idle
// time one that doesn't run. A rule that has such a condition already keeps
// it while something else is changed.
func refusesIdle(rule *record, changes []change) bool {
	condition := map[string]jsbind.Value{"condition_type": rule.number("condition_type"),
		"condition_op": rule.number("condition_op"), "condition_value": rule.limit()}
	changed := false
	for _, c := range changes {
		was, part := condition[c.column]
		if !part {
			continue
		}
		same := was.ToString() == c.value.ToString()
		if c.column == "condition_value" {
			same = was.ToNumber() == c.value.ToNumber()
		}
		if !same {
			condition[c.column], changed = c.value, true
		}
	}
	return changed && condition["condition_type"].ToString() == alerts.RuleTypeIdle &&
		!alerts.IdleRuleRuns(condition["condition_op"], condition["condition_value"])
}

// auditChange writes the audit entry of a rule's change: its id, its name
// after the change and the fields whose value changed (the rule sheet
// sends every field on each save). A change that changed nothing writes
// no entry.
func (h *handlers) auditChange(r *http.Request, rule *record, changes []change, field, wazuh bool) {
	name := rule.text("name")
	var columns []string
	for _, c := range changes {
		if c.column == "name" {
			name = c.value.Str()
		}
		if was := rule.number(c.column); was.IsNull() == c.value.IsNull() && was.ToString() == c.value.ToString() {
			continue
		}
		columns = append(columns, apiNameOf(c.column))
	}
	if field {
		columns = append(columns, "condition_field")
	}
	if wazuh {
		columns = append(columns, "wazuh")
	}
	if len(columns) == 0 {
		return
	}
	_ = h.d.LogAction(r, "alert_rule_changed", "Rule #"+rule.text("id")+": "+name+", changed "+strings.Join(columns, ", "))
}

// deleteRule answers DELETE rules/{id}. The alerts of the rule go with it.
func (h *handlers) deleteRule(w http.ResponseWriter, r *http.Request) {
	id, ok := idOf(r)
	if !ok {
		fail(w, r, http.StatusNotFound, "Rule not found")
		return
	}
	rule, err := ruleByID(r.Context(), h.db, id)
	if err == nil && rule != nil {
		err = deleteRule(r.Context(), h.db, rule.number("id"))
	}
	if err != nil {
		h.serverError(w, r, "Rule delete error", err)
		return
	}
	if rule == nil {
		fail(w, r, http.StatusNotFound, "Rule not found")
		return
	}
	// its Wazuh part too, where the database doesn't remove it with the
	// rule (SQLite without foreign keys)
	_ = alerts.ClearWazuhRule(r.Context(), h.db, int64(rule.number("id").ToNumber()))
	// the rule's notification channels go with it
	channels.ForgetRule(r.Context(), h.db, rule.text("id"))
	_ = h.d.LogAction(r, "alert_rule_deleted", "Rule #"+rule.text("id")+": "+rule.text("name"))
	h.log.Info("Rule #" + rule.text("id") + " deleted")
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}
