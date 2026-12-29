package alerts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/neodeskapp/neodesk/neodesk-server/console/alertreading"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A rule of the type wazuh_alert raises a NeoDesk alert for the alerts
// NeoDesk imports from Wazuh (package console/wazuh, B4, W67). What it
// matches is in alert_rule_wazuh: the lowest Wazuh level, Wazuh rule
// groups (any of them), Wazuh rule ids, MITRE technique ids (a technique
// matches its sub-techniques too), the devices as a scope like a
// maintenance window's (empty for all), optionally one connection, and
// switches:
//
//   - unlinked: alerts of agents linked to no device match too. Such an
//     alert has no device: no maintenance window holds it and no mute of
//     a device drops it (a pause of the rule does), and its cooldown runs
//     per rule and Wazuh agent instead of per rule and device. A rule
//     whose devices name a scope never matches such an alert.
//   - neodesk_events: alerts about events another NeoDesk installation
//     sent to Wazuh match too. An alert about an event this installation
//     sent never reaches the rules at all, whatever a rule says: the
//     reader keeps it and never hands it over.
//   - open_ticket: an alert the rule sends opens a ticket on its device;
//     an alert without a device opens none.
//   - brake_per_hour_count (60): a rule that raises more than that many
//     alerts within an hour pauses itself with no end, writes an audit
//     entry and raises one NeoDesk alert about it, in one transaction
//     (brake). A person resumes it. This is what stops a loop through a
//     system NeoDesk can't see.
//
// A match goes through the Gate like every other alert (pause, mute,
// maintenance, quiet hours) and the rule's cooldown, is written to
// alert_history with source "wazuh", the Wazuh alert's external id (the
// feed it was read in, the manager and the alert's id: unique per rule,
// so an alert is raised once by a rule however often it is handed over)
// and the organization. What it has to send (alert.raised and the ticket)
// is queued in the same transaction (alert_work, wazuh_work.go) and done
// by a job of its own, each step once. The mail goes once, after the
// transaction. Everything that follows carries the source wazuh
// (auditlog.WithSource): the event, the ticket's event and audit entry;
// the Wazuh event target never sends any of them.

// RuleTypeWazuh is the condition type of the rules on Wazuh alerts.
const RuleTypeWazuh = "wazuh_alert"

// SourceWazuh is alert_history.source of an alert raised from Wazuh.
const SourceWazuh = "wazuh"

// DefaultBrakePerHour is how many alerts a Wazuh alert rule may raise
// within an hour before it pauses itself.
const DefaultBrakePerHour = 60

// WazuhRule is a row of alert_rule_wazuh.
type WazuhRule struct {
	MinLevel     int      `json:"min_level"`
	Groups       []string `json:"groups"`
	RuleIDs      []string `json:"rule_ids"`
	MITRE        []string `json:"mitre_ids"`
	Devices      string   `json:"devices"`
	ConnectionID string   `json:"connection_id"`
	Unlinked     bool     `json:"unlinked"`
	// NeoDeskEvents lets alerts about other NeoDesk installations' events
	// match; alerts about this installation's own events never raise.
	NeoDeskEvents bool `json:"neodesk_events"`
	// OpenTicket opens a ticket on the alert's device; an alert without a
	// device opens nothing.
	OpenTicket bool `json:"open_ticket"`
	// BrakePerHour is how many alerts the rule may raise within an hour
	// before it pauses itself (DefaultBrakePerHour).
	BrakePerHour int `json:"brake_per_hour_count"`
	// Actions are the response actions the rule takes on the alert's
	// device when it raises, as the account that saved them last
	// (ActionsBy), with that account's permissions at each raise.
	Actions   []RuleAction `json:"actions,omitempty"`
	ActionsBy string       `json:"actions_by,omitempty"`
}

// RuleAction is a response action of a "Wazuh alert" rule.
type RuleAction struct {
	// Action is end_sessions, block_sessions, lock_screen or isolate
	Action string `json:"action"`
	// DryRun records what the action would do and sends nothing
	DryRun bool `json:"dry_run,omitempty"`
	// UntilHours ends an isolation or a block (1 to 24, 4 when 0)
	UntilHours int `json:"until_hours,omitempty"`
}

// RuleActionNames are the actions a rule takes, with the permission
// each needs.
var RuleActionNames = map[string]string{
	"end_sessions":   "device.respond",
	"block_sessions": "device.respond",
	"lock_screen":    "device.respond",
	"isolate":        "device.isolate",
}

// maxRuleActions is how many actions a rule takes at most.
const maxRuleActions = 4

// What a rule's lists hold, at most.
var (
	wazuhGroupPattern  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	wazuhRuleIDPattern = regexp.MustCompile(`^[0-9]{1,9}$`)
	wazuhMITREPattern  = regexp.MustCompile(`^T[0-9]{4}(\.[0-9]{3})?$`)
	wazuhConnPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
)

const (
	maxWazuhList    = 50
	maxWazuhDevices = 4000
	maxBrakePerHour = 10_000
)

// CheckWazuhRule says what is wrong with a rule's Wazuh part, "" when
// nothing is. The message names the field.
func CheckWazuhRule(r WazuhRule) string {
	if r.MinLevel < 0 || r.MinLevel > 16 {
		return "Invalid wazuh.min_level: a Wazuh level from 0 to 16"
	}
	for _, l := range []struct {
		name    string
		list    []string
		pattern *regexp.Regexp
	}{{"groups", r.Groups, wazuhGroupPattern}, {"rule_ids", r.RuleIDs, wazuhRuleIDPattern}, {"mitre_ids", r.MITRE, wazuhMITREPattern}} {
		if len(l.list) > maxWazuhList {
			return "Invalid wazuh." + l.name + ": at most 50"
		}
		for _, v := range l.list {
			if !l.pattern.MatchString(v) {
				return "Invalid wazuh." + l.name + ": " + strconv.Quote(v)
			}
		}
	}
	if len(r.Devices) > maxWazuhDevices || strings.ContainsRune(r.Devices, 0) {
		return "Invalid wazuh.devices"
	}
	if r.ConnectionID != "" && !wazuhConnPattern.MatchString(r.ConnectionID) {
		return "Invalid wazuh.connection_id"
	}
	if r.BrakePerHour < 1 || r.BrakePerHour > maxBrakePerHour {
		return "Invalid wazuh.brake_per_hour_count: alerts an hour from 1 to 10000"
	}
	if len(r.Actions) > maxRuleActions {
		return "Invalid wazuh.actions: at most 4"
	}
	seen := map[string]bool{}
	for _, a := range r.Actions {
		if RuleActionNames[a.Action] == "" {
			return "Invalid wazuh.actions: " + strconv.Quote(a.Action) + " is not end_sessions, block_sessions, lock_screen or isolate"
		}
		if seen[a.Action] {
			return "Invalid wazuh.actions: " + a.Action + " twice"
		}
		seen[a.Action] = true
		if a.UntilHours != 0 && ((a.Action != "isolate" && a.Action != "block_sessions") || a.UntilHours < 1 || a.UntilHours > 24) {
			return "Invalid wazuh.actions: until_hours is 1 to 24, for isolate and block_sessions only"
		}
	}
	return ""
}

func joinNames(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return "," + strings.Join(list, ",") + ","
}

func splitNames(s string) []string {
	out := []string{}
	for _, v := range strings.Split(strings.Trim(s, ","), ",") {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// SetWazuhRule writes the Wazuh part of a rule.
func SetWazuhRule(ctx context.Context, q store.Querier, ruleID int64, r WazuhRule) error {
	if r.BrakePerHour == 0 {
		r.BrakePerHour = DefaultBrakePerHour
	}
	actions := []byte("[]")
	if len(r.Actions) > 0 {
		actions, _ = json.Marshal(r.Actions)
	} else {
		r.ActionsBy = ""
	}
	_, err := q.Exec(ctx, `INSERT INTO alert_rule_wazuh (rule_id, min_level, rule_groups, rule_ids, mitre, devices, connection_id, unlinked,
		neodesk_events, open_ticket, brake_per_hour, actions, actions_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (rule_id) DO UPDATE SET min_level = excluded.min_level, rule_groups = excluded.rule_groups, rule_ids = excluded.rule_ids,
		mitre = excluded.mitre, devices = excluded.devices, connection_id = excluded.connection_id, unlinked = excluded.unlinked,
		neodesk_events = excluded.neodesk_events, open_ticket = excluded.open_ticket, brake_per_hour = excluded.brake_per_hour,
		actions = excluded.actions, actions_by = excluded.actions_by`,
		ruleID, r.MinLevel, joinNames(r.Groups), joinNames(r.RuleIDs), joinNames(r.MITRE), r.Devices, r.ConnectionID,
		b2i(r.Unlinked), b2i(r.NeoDeskEvents), b2i(r.OpenTicket), r.BrakePerHour, string(actions), r.ActionsBy)
	if err != nil {
		return fmt.Errorf("set the Wazuh part of alert rule %d: %w", ruleID, err)
	}
	return nil
}

// ClearWazuhRule removes the Wazuh part of a rule.
func ClearWazuhRule(ctx context.Context, q store.Querier, ruleID int64) error {
	if _, err := q.Exec(ctx, `DELETE FROM alert_rule_wazuh WHERE rule_id = ?`, ruleID); err != nil {
		return fmt.Errorf("clear the Wazuh part of alert rule %d: %w", ruleID, err)
	}
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// WazuhRules reads the Wazuh part of every rule, by rule id as text.
func WazuhRules(ctx context.Context, q store.Querier) (map[string]*WazuhRule, error) {
	rows, err := q.Query(ctx, `SELECT rule_id, min_level, rule_groups, rule_ids, mitre, devices, connection_id, unlinked, neodesk_events,
		open_ticket, brake_per_hour, actions, actions_by FROM alert_rule_wazuh`)
	if err != nil {
		return nil, fmt.Errorf("read the Wazuh alert rules: %w", err)
	}
	defer rows.Close()
	out := map[string]*WazuhRule{}
	for rows.Next() {
		var id int64
		var r WazuhRule
		var groups, ids, mitre, actions string
		var unlinked, neodesk, ticket int
		if err := rows.Scan(&id, &r.MinLevel, &groups, &ids, &mitre, &r.Devices, &r.ConnectionID, &unlinked, &neodesk, &ticket,
			&r.BrakePerHour, &actions, &r.ActionsBy); err != nil {
			return nil, fmt.Errorf("read the Wazuh alert rules: %w", err)
		}
		if actions != "" && actions != "[]" {
			if err := json.Unmarshal([]byte(actions), &r.Actions); err != nil {
				return nil, fmt.Errorf("read the actions of alert rule %d: %w", id, err)
			}
		}
		r.Groups, r.RuleIDs, r.MITRE = splitNames(groups), splitNames(ids), splitNames(mitre)
		r.Unlinked, r.NeoDeskEvents, r.OpenTicket = unlinked != 0, neodesk != 0, ticket != 0
		out[strconv.FormatInt(id, 10)] = &r
	}
	return out, rows.Err()
}

// WazuhAlert is an imported alert as the rules see it: the first alert of
// a row of wazuh_alerts, never one about an event this installation sent
// (the reader keeps those back).
type WazuhAlert struct {
	// RowID is the row of wazuh_alerts; Feed the connection's feed
	// (generation) it was read in
	RowID          int64
	Feed           int64
	ConnectionID   string
	ConnectionName string
	// ServerConnection is an alert of a connection of the server
	ServerConnection bool
	Manager          string
	AlertID          string
	TimeMS           int64
	AgentID          string
	AgentName        string
	// DeviceID is the device the agent is linked to, checked just before
	// the alert was handed over; "" for an agent linked to none.
	DeviceID string
	// DeviceName is the device's name at that time ("" when it has none)
	DeviceName   string
	OrgID        string
	Level        int
	RuleID       string
	Description  string
	Groups       []string
	MITRE        []string
	AboutNeoDesk bool
	// Late is an alert a sweep found: the indexer took it in after the
	// reader had passed its time
	Late bool
}

// where names where the alert happened: the device by its name with its
// id in brackets, or for an agent linked to none the agent by its name
// ("agent 001" without one in English, "" in the reading).
func (a WazuhAlert) where() string {
	switch {
	case a.DeviceID != "" && a.DeviceName != "" && a.DeviceName != a.DeviceID:
		return a.DeviceName + " (" + a.DeviceID + ")"
	case a.DeviceID != "":
		return a.DeviceID
	}
	return a.AgentName
}

// Reading is what the rule saw, for the alert history, the mails and the
// channels to write in their reader's language.
func (a WazuhAlert) Reading() *alertreading.WazuhReading {
	return &alertreading.WazuhReading{Rule: a.RuleID, Level: a.Level, Device: a.where(), Description: a.Description}
}

// ExternalID names the alert in alert_history: the connection, the
// agent, the Wazuh rule, the feed, the manager and Wazuh's alert id. The
// feed makes an alert of a new feed with an old feed's manager and id a
// new alert; the agent and the rule come first, so the cooldown of an
// unlinked agent finds its alerts by the prefix.
func (a WazuhAlert) ExternalID() string {
	return a.ruleKey() + strconv.FormatInt(a.Feed, 10) + "|" + a.Manager + "|" + a.AlertID
}

func (a WazuhAlert) agentKey() string { return "wazuh|" + a.ConnectionID + "|" + a.AgentID + "|" }

// ruleKey adds the Wazuh rule to the agent: the cooldown counts per
// NeoDesk rule, device (or agent) and Wazuh rule, so the brute-force
// alert that follows a failed login's alert still raises (W81). The rule
// part starts with "#", which no connection id, agent id or manager name
// holds, so the cooldown's pattern can't match another part.
func (a WazuhAlert) ruleKey() string { return a.agentKey() + ruleMark + a.RuleID + "|" }

// ruleMark starts the Wazuh rule's part of the key.
const ruleMark = "#"

// WazuhHeld says which rule's cooldown held an imported alert back, and
// how long after that rule's last alert for the same device (or agent)
// and Wazuh rule.
// RaisedBy names the first rule that raised an alert from it: then no
// cooldown held it back, whatever another rule's cooldown did.
type WazuhHeld struct {
	RuleName string
	AfterMS  int64
	RaisedBy string
}

// WazuhTicket is the ticket a rule opens for an alert it sent: AlertID is
// the alert's row in alert_history (with the rule, its key), WazuhRow the
// imported alert's row, whose device the ticket takes when it is opened.
type WazuhTicket struct {
	AlertID  int64  `json:"alert_id"`
	WazuhRow int64  `json:"wazuh_row"`
	RuleID   string `json:"rule_id"`
	RuleName string `json:"rule_name"`
	Title    string `json:"title"`
	// Description is the English text; the console writes the ticket from
	// the parts below in the server's default language when it can
	Description string `json:"description"`
	Priority    string `json:"priority"`
	WazuhRule   string `json:"wazuh_rule,omitempty"`
	Level       int    `json:"level,omitempty"`
	Where       string `json:"where,omitempty"`
	WazuhText   string `json:"wazuh_text,omitempty"`
	TimeMS      int64  `json:"time_ms,omitempty"`
}

// Matches reports whether the rule's Wazuh part takes the alert, before
// its devices are looked at.
func (r *WazuhRule) Matches(a WazuhAlert) bool {
	if r.ConnectionID != "" && r.ConnectionID != a.ConnectionID {
		return false
	}
	if a.Level < r.MinLevel {
		return false
	}
	if a.AboutNeoDesk && !r.NeoDeskEvents {
		return false
	}
	if a.DeviceID == "" && !r.Unlinked {
		return false
	}
	if len(r.RuleIDs) > 0 && !contains(r.RuleIDs, a.RuleID) {
		return false
	}
	if len(r.Groups) > 0 {
		hit := false
		for _, g := range a.Groups {
			hit = hit || contains(r.Groups, g)
		}
		if !hit {
			return false
		}
	}
	if len(r.MITRE) > 0 {
		hit := false
		for _, m := range a.MITRE {
			for _, want := range r.MITRE {
				hit = hit || m == want || strings.HasPrefix(m, want+".")
			}
		}
		if !hit {
			return false
		}
	}
	return true
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// allDevices is the scope of every device.
func allDevices(scope string) bool {
	s := strings.TrimSpace(scope)
	return s == "" || strings.EqualFold(s, "all")
}

// RaiseWazuh decides on imported alerts: every enabled rule of the type
// wazuh_alert that matches one raises an alert for it, through the Gate,
// the cooldown and the brake. It answers how many alerts it raised. An
// error, also a failed read of the rules, leaves the rest to the
// caller's next try; an alert a rule raised already is refused by its
// external id. What the raised alerts have to send is queued with them
// (alert_work) and sent by RunWazuhWorkOnce.
func (e *Engine) RaiseWazuh(ctx context.Context, list []WazuhAlert) (int, error) {
	n, _, err := e.RaiseWazuhHeld(ctx, list)
	return n, err
}

// RaiseWazuhHeld is RaiseWazuh that also answers, by the alerts' RowID,
// the first rule that raised an alert from one, or else the first rule
// whose cooldown held it back.
func (e *Engine) RaiseWazuhHeld(ctx context.Context, list []WazuhAlert) (int, map[int64]WazuhHeld, error) {
	held := map[int64]WazuhHeld{}
	n, err := e.raiseWazuhList(ctx, list, held)
	for row, h := range held {
		if h.RaisedBy != "" {
			held[row] = WazuhHeld{RaisedBy: h.RaisedBy}
		}
	}
	return n, held, err
}

func (e *Engine) raiseWazuhList(ctx context.Context, list []WazuhAlert, held map[int64]WazuhHeld) (int, error) {
	ctx = auditlog.WithSource(ctx, SourceWazuh)
	if len(list) == 0 {
		return 0, nil
	}
	rules, err := e.store.enabledRules(ctx, RuleTypeWazuh)
	if err != nil {
		return 0, err
	}
	if len(rules) == 0 {
		return 0, nil
	}
	parts, err := WazuhRules(ctx, e.opts.DB)
	if err != nil {
		return 0, err
	}
	scopes := map[string]map[string]bool{}
	raised := 0
	// The parts the brake paused, by rule and brakeKey
	braked, err := brakedParts(ctx, e.opts.DB)
	if err != nil {
		return 0, err
	}
	for _, a := range list {
		for _, rule := range rules {
			if err := ctx.Err(); err != nil {
				return raised, err
			}
			id := rule.ID.ToString()
			wr := parts[id]
			if wr == nil || braked[id+" "+a.brakeKey()] || !wr.Matches(a) {
				continue
			}
			if rule.ScopeDeviceID.Truthy() && rule.ScopeDeviceID.ToString() != a.DeviceID {
				continue
			}
			if !allDevices(wr.Devices) {
				if a.DeviceID == "" {
					continue
				}
				in, ok := scopes[wr.Devices]
				if !ok {
					in, err = e.resolveScope(ctx, wr.Devices)
					if err != nil {
						return raised, err
					}
					scopes[wr.Devices] = in
				}
				if !in[a.DeviceID] {
					continue
				}
			}
			ok, after, err := e.raiseWazuh(ctx, rule, wr, a)
			if err != nil {
				return raised, err
			}
			if after >= 0 {
				if _, seen := held[a.RowID]; !seen {
					var t texts
					held[a.RowID] = WazuhHeld{RuleName: t.of(rule.Name), AfterMS: after}
				}
			}
			if !ok {
				continue
			}
			if h := held[a.RowID]; h.RaisedBy == "" {
				var t texts
				h.RaisedBy = t.of(rule.Name)
				held[a.RowID] = h
			}
			raised++
			if stop, err := e.brake(ctx, rule, wr, a); err != nil {
				return raised, err
			} else if stop {
				braked[id+" "+a.brakeKey()] = true
			}
		}
	}
	return raised, nil
}

// resolveScope names the devices of a rule's scope.
func (e *Engine) resolveScope(ctx context.Context, scope string) (map[string]bool, error) {
	if e.opts.Resolve == nil {
		return nil, errors.New("the devices of a Wazuh alert rule can't be resolved here")
	}
	ids, err := e.opts.Resolve(ctx, scope)
	if err != nil {
		// A scope that names nothing known any more matches nothing; the
		// rule stays quiet instead of holding up every other rule
		e.log.Error("Devices of a Wazuh alert rule not resolved: " + err.Error())
		return map[string]bool{}, nil
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// WazuhMessage is the stored text of an alert raised from Wazuh.
// It is English, as for every rule; readers get Reading in their language.
func WazuhMessage(rule string, a WazuhAlert) string {
	where := a.where()
	if where == "" {
		where = "agent " + a.AgentID
	}
	return rule + ": Wazuh rule " + a.RuleID + ", level " + strconv.Itoa(a.Level) + ", on " + where + ": " + a.Description
}

// raiseWazuh raises one alert of a rule. ok is false when it raised
// none: the Gate dropped it, the cooldown held it, or the rule raised it
// before. heldAfter is how long after the rule's last alert the cooldown
// held this one back, -1 when it didn't. A sent alert's event and ticket
// are queued in the transaction that writes it.
func (e *Engine) raiseWazuh(ctx context.Context, rule Rule, wr *WazuhRule, a WazuhAlert) (ok bool, heldAfter int64, err error) {
	heldAfter = -1
	var t texts
	name := t.of(rule.Name)
	if t.err != nil {
		return false, -1, t.err
	}
	cooldown, err := ruleCooldown(rule.CooldownSecs)
	if err != nil {
		return false, -1, err
	}
	severity := rule.Severity.Or(jsbind.String("warning"))
	sev, _ := jsString(severity)
	ruleID := int64(rule.ID.ToNumber())
	var decision Decision
	if e.opts.Gate != nil {
		decision = e.opts.Gate.Decide(ctx, Due{RuleID: rule.ID.ToString(), DeviceID: a.DeviceID, Severity: sev, At: e.now()})
	}
	if decision.Drop {
		return false, -1, nil
	}
	message := WazuhMessage(name, a)
	sent := decision.Hold == nil && !decision.Quiet
	db := e.opts.DB
	// A recent alert for the same rule, device (or agent) and Wazuh rule is
	// found on a read connection first so an alert in its cooldown leaves
	// the console's write lock alone (#1128). The transaction below checks
	// again so concurrent writers still serialize.
	if recent, err := e.recentWazuh(ctx, db, db.Pick, rule, a, cooldown, decision.Hold != nil); err == nil && recent != "" {
		var nowAt string
		if err := db.QueryRow(ctx, db.Pick(`SELECT strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
			`SELECT to_char(NOW() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')`)).Scan(&nowAt); err == nil {
			return false, max(msBetween(recent, nowAt), 0), nil
		}
	}
	var triggeredAt string
	err = db.InTx(ctx, func(tx *store.Tx) error {
		lockOn := a.DeviceID
		if lockOn == "" {
			lockOn = a.agentKey()
		}
		if tx.Dialect() == store.Postgres {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(?)", cooldownLockKey(rule.ID, jsbind.String(lockOn))); err != nil {
				return fmt.Errorf("lock the alert cooldown: %w", err)
			}
		}
		if err := tx.QueryRow(ctx, tx.Pick(`SELECT strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
			`SELECT to_char(NOW() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')`)).Scan(&triggeredAt); err != nil {
			return fmt.Errorf("read the database's time: %w", err)
		}
		recent, err := e.recentWazuh(ctx, tx, tx.Pick, rule, a, cooldown, decision.Hold != nil)
		if err != nil {
			return err
		}
		if recent != "" {
			heldAfter = max(msBetween(recent, triggeredAt), 0)
			return nil
		}
		var device, org any
		if a.DeviceID != "" {
			device = a.DeviceID
		}
		if a.OrgID != "" {
			org = a.OrgID
		}
		var id int64
		// The cooldown of a late find counts from when it happened, so it
		// holds back no alert that just arrived
		var occurred any
		if a.Late {
			occurred = time.UnixMilli(a.TimeMS).UTC().Format("2006-01-02T15:04:05.000Z")
		}
		err = tx.QueryRow(ctx, `INSERT INTO alert_history (rule_id, device_id, severity, message, triggered_at, source, external_id, org_id, reading,
			occurred_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (rule_id, external_id) WHERE external_id IS NOT NULL DO NOTHING RETURNING id`,
			ruleID, device, sev, message, triggeredAt, SourceWazuh, a.ExternalID(), org, a.Reading().Store(), occurred).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("write the alert: %w", err)
		}
		ok = true
		if sent {
			// What has to be sent goes with the row: done by
			// RunWazuhWorkOnce, each step once, also after a crash
			if err := enqueueWork(ctx, tx, id, a.ConnectionID, workEvent, workEventBody{Event: e.wazuhEvent(id, rule, name, sev, message, triggeredAt, a),
				Source: SourceWazuh}); err != nil {
				return err
			}
			if wr.OpenTicket && a.DeviceID != "" {
				if err := enqueueWork(ctx, tx, id, a.ConnectionID, workTicket, wazuhTicket(id, rule.ID.ToString(), name, sev, a)); err != nil {
					return err
				}
			}
			// The rule's response actions, on the alert's device
			if a.DeviceID != "" {
				alert := "alert #" + strconv.FormatInt(id, 10) + " of rule " + strconv.Quote(name) + ": Wazuh rule " + a.RuleID +
					", level " + strconv.Itoa(a.Level)
				for _, act := range wr.Actions {
					if err := enqueueWork(ctx, tx, id, a.ConnectionID, workResponse, RuleResponse{RuleID: rule.ID.ToString(), RuleName: name,
						Action: act.Action, DryRun: act.DryRun, UntilHours: act.UntilHours, Account: wr.ActionsBy, WazuhRow: a.RowID,
						Alert: alert, RuleConnection: wr.ConnectionID}); err != nil {
						return err
					}
				}
			}
			return nil
		}
		kind, windowID, windowName := "quiet", "", ""
		if decision.Hold != nil {
			kind, windowID, windowName = "window", decision.Hold.WindowID, decision.Hold.WindowName
		}
		_, err = tx.Exec(ctx, `INSERT INTO maintenance_alert_marks (alert_id, kind, rule_id, device_id, window_id, window_name, created_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, id, kind, ruleID, a.DeviceID, windowID, windowName, time.Now().UnixMilli())
		return err
	})
	if err != nil || !ok {
		return false, heldAfter, err
	}
	switch {
	case decision.Hold != nil:
		e.log.Info("ALERT held by maintenance window " + decision.Hold.WindowName + ": " + message + " for " + a.DeviceID)
		return true, -1, nil
	case decision.Quiet:
		e.log.Info("ALERT recorded in quiet hours: " + message)
		return true, -1, nil
	}
	e.log.Info("ALERT fired: " + message)
	// The mail goes once, after the row is written: at most once
	if rule.NotifyEmails.Truthy() && e.opts.Mail != nil {
		device := jsbind.Null
		if a.DeviceID != "" {
			device = jsbind.String(a.DeviceID)
		}
		e.mailOrDrop(
			mail.Alert{Severity: severity, DeviceID: device, Message: jsbind.String(message), TriggeredAt: jsbind.String(triggeredAt), WazuhReading: a.Reading()},
			mail.AlertRule{
				Name: rule.Name, Description: rule.Description, ConditionType: rule.ConditionType,
				ConditionOp: rule.ConditionOp, ConditionValue: rule.ConditionValue, NotifyEmails: rule.NotifyEmails,
			})
	}
	return true, -1, nil
}

// msBetween is the time from one stored alert time to another in
// milliseconds, 0 when either can't be read.
func msBetween(from, to string) int64 {
	a, errA := parseStoredTime(from)
	b, errB := parseStoredTime(to)
	if errA != nil || errB != nil {
		return 0
	}
	return b.Sub(a).Milliseconds()
}

// parseStoredTime reads alert_history.triggered_at as the two databases
// write it.
func parseStoredTime(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unreadable alert time %q", s)
}

// wazuhEvent is the alert.raised of an alert raised from Wazuh: the
// source wazuh, the organization, and a key that makes it one event in
// the queue however often it is handed in.
func (e *Engine) wazuhEvent(id int64, rule Rule, name, sev, message, triggeredAt string, a WazuhAlert) *integrations.Event {
	ev := &integrations.Event{
		Type: integrations.AlertRaised, Subject: name, Source: integrations.SourceWazuh, OrganizationID: a.OrgID,
		Link: integrations.AlertsLink(), Key: "alert.raised:" + strconv.FormatInt(id, 10),
		Data: map[string]any{
			"alert_id": strconv.FormatInt(id, 10), "rule_id": rule.ID.ToString(), "rule_name": name, "severity": sev, "message": message,
			"metric": RuleTypeWazuh, "triggered_at": triggeredAt, "source": SourceWazuh,
			"wazuh": map[string]any{
				"connection_id": a.ConnectionID, "connection_name": a.ConnectionName, "manager": a.Manager, "alert_id": a.AlertID,
				"agent_id": a.AgentID, "agent_name": a.AgentName, "level": a.Level, "rule_id": a.RuleID,
				"description": a.Description, "groups": a.Groups, "mitre_ids": a.MITRE, "about_neodesk": a.AboutNeoDesk,
				"time": time.UnixMilli(a.TimeMS).UTC().Format(time.RFC3339Nano),
			},
		},
	}
	if a.DeviceID != "" {
		ev.Device, ev.Link = &integrations.Device{ID: a.DeviceID, Name: a.DeviceName}, integrations.DeviceLink(a.DeviceID)
	}
	// An organization's alert of a server connection doesn't name that
	// connection: the organization may not see it (W94)
	if a.ServerConnection && a.OrgID != "" {
		w := ev.Data["wazuh"].(map[string]any)
		delete(w, "connection_id")
		delete(w, "connection_name")
		delete(w, "manager")
	}
	return ev
}

func wazuhTicket(alertID int64, ruleID, ruleName, sev string, a WazuhAlert) *WazuhTicket {
	priority := map[string]string{"critical": "high", "warning": "medium", "info": "low"}[sev]
	if priority == "" {
		priority = "medium"
	}
	where := a.where()
	if where == "" {
		where = a.AgentID
	}
	desc := "Wazuh raised rule " + a.RuleID + " (level " + strconv.Itoa(a.Level) + ") on " + where + " at " +
		time.UnixMilli(a.TimeMS).UTC().Format("2006-01-02 15:04:05 UTC") + ":\n" + a.Description + "\n\nNeoDesk alert rule: " + ruleName + "."
	return &WazuhTicket{AlertID: alertID, WazuhRow: a.RowID, RuleID: ruleID, RuleName: ruleName,
		Title: "Wazuh: " + clipText(a.Description, 120), Description: desc, Priority: priority,
		WazuhRule: a.RuleID, Level: a.Level, Where: where, WazuhText: a.Description, TimeMS: a.TimeMS}
}

func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// brakeKey names the part of a rule the brake counts and pauses on its
// own: the alerts of one connection about the devices of one organization,
// or about its agents linked to no device. It stands in device_id of the
// pause's row, where no device has it: a console that doesn't know it reads
// a mute of an unknown device.
func (a WazuhAlert) brakeKey() string {
	if a.DeviceID == "" {
		return brakePrefix + a.ConnectionID + "|" + brakeAgents + a.OrgID
	}
	return brakePrefix + a.ConnectionID + "|" + brakeDevices + a.OrgID
}

const (
	brakePrefix  = "wazuh|"
	brakeDevices = "devices|"
	brakeAgents  = "agents|"
)

// BrakedPart reads the connection and the organization ("" for none) of a
// pause's device_id. ok is false for a device or a pause of the whole rule.
func BrakedPart(deviceID string) (connectionID, orgID string, ok bool) {
	rest, ok := strings.CutPrefix(deviceID, brakePrefix)
	if !ok {
		return "", "", false
	}
	part := strings.SplitN(rest, "|", 3)
	if len(part) != 3 {
		return "", "", false
	}
	return part[0], part[2], true
}

// brakedParts are the parts of rules the brake paused, as "<rule> <key>".
func brakedParts(ctx context.Context, db *store.DB) (map[string]bool, error) {
	rows, err := db.Query(ctx, `SELECT rule_id, device_id FROM maintenance_snoozes WHERE until_ms = 0 AND device_id <> '' AND created_by = ?`, brakeBy)
	if err != nil {
		return nil, fmt.Errorf("read the paused parts of the rules: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var rule int64
		var key string
		if err := rows.Scan(&rule, &key); err != nil {
			return nil, fmt.Errorf("read a paused part of a rule: %w", err)
		}
		out[strconv.FormatInt(rule, 10)+" "+key] = true
	}
	return out, rows.Err()
}

// resumedKey in settings holds when a person last resumed a rule: the brake
// counts the alerts since.
func resumedKey(ruleID int64) string { return "wazuh_brake_resumed_" + strconv.FormatInt(ruleID, 10) }

// ResumeWazuhRule ends the brake's pauses of a rule's parts and has the
// brake count from now on. It reports whether there was one.
func ResumeWazuhRule(ctx context.Context, db *store.DB, ruleID int64) (bool, error) {
	var ended int64
	err := db.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE alert_rule_wazuh SET brake_per_hour = brake_per_hour WHERE rule_id = ?`, ruleID); err != nil {
			return fmt.Errorf("hold the rule: %w", err)
		}
		res, err := tx.Exec(ctx, `DELETE FROM maintenance_snoozes WHERE rule_id = ? AND device_id <> '' AND until_ms = 0 AND created_by = ?`, ruleID, brakeBy)
		if err != nil {
			return fmt.Errorf("resume the rule: %w", err)
		}
		ended, _ = res.RowsAffected()
		var now string
		if err := tx.QueryRow(ctx, tx.Pick(`SELECT strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
			`SELECT to_char(NOW() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')`)).Scan(&now); err != nil {
			return fmt.Errorf("read the database's time: %w", err)
		}
		_, err = tx.Exec(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, resumedKey(ruleID), now)
		return err
	})
	return ended > 0, err
}

// ForgetWazuhRule removes what the brake keeps of a rule that is gone.
func ForgetWazuhRule(ctx context.Context, db *store.DB, ruleID int64) error {
	_, err := db.Exec(ctx, `DELETE FROM settings WHERE key = ?`, resumedKey(ruleID))
	return err
}

// brake pauses the part of a rule (brakeKey) that raised more than its
// brake_per_hour_count alerts within the last hour, or since a person last
// resumed the rule, in one transaction per rule that holds the rule's row:
// the count, the pause (with no end, by "brake", until a person resumes the
// rule), the notice (one NeoDesk alert about it, NeoDesk's own, without the
// source wazuh) and its event and audit entry queued as work. The rule goes
// on for the other connections and organizations. Two polls that brake at
// once pause and announce once; a crash after the pause still sends the
// notice. stop is true when that part is paused.
func (e *Engine) brake(ctx context.Context, rule Rule, wr *WazuhRule, a WazuhAlert) (stop bool, err error) {
	key := a.brakeKey()
	connection := brakePrefix + a.ConnectionID + "|"
	part := a.ConnectionName
	if part == "" {
		part = a.ConnectionID
	}
	if a.ServerConnection && a.OrgID != "" {
		part += ", organization " + a.OrgID
	}
	if a.DeviceID == "" {
		part += ", agents without a device"
	}
	limit := wr.BrakePerHour
	if limit < 1 {
		limit = DefaultBrakePerHour
	}
	var t texts
	name := t.of(rule.Name)
	ruleID := int64(rule.ID.ToNumber())
	var message string
	paused := false
	err = e.opts.DB.InTx(ctx, func(tx *store.Tx) error {
		// The rule's row: the brake of one rule runs one at a time
		if _, err := tx.Exec(ctx, `UPDATE alert_rule_wazuh SET brake_per_hour = brake_per_hour WHERE rule_id = ?`, ruleID); err != nil {
			return fmt.Errorf("hold the rule: %w", err)
		}
		var braked int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM maintenance_snoozes WHERE rule_id = ? AND device_id = ? AND until_ms = 0 AND created_by = ?`,
			ruleID, key, brakeBy).Scan(&braked); err != nil {
			return fmt.Errorf("read the rule's pause: %w", err)
		}
		if braked > 0 {
			stop = true
			return nil
		}
		resumed := "1970-01-01T00:00:00.000Z"
		if err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key = ?`, resumedKey(ruleID)).Scan(&resumed); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read when the rule was resumed: %w", err)
		}
		linked := "IS NOT NULL"
		if a.DeviceID == "" {
			linked = "IS NULL"
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM alert_history WHERE rule_id = ? AND source = 'wazuh' AND device_id `+linked+`
			AND substr(external_id, 1, ?) = ? AND COALESCE(org_id, '') = ? AND `+tx.Pick(
			`datetime(triggered_at) > datetime('now', '-1 hours') AND julianday(triggered_at) > julianday(?)`,
			`triggered_at > NOW() - INTERVAL '1 hour' AND triggered_at > CAST(CAST(? AS TEXT) AS TIMESTAMPTZ)`),
			ruleID, len(connection), connection, a.OrgID, resumed).Scan(&n); err != nil {
			return fmt.Errorf("count the rule's alerts: %w", err)
		}
		if n <= limit {
			return nil
		}
		// The pause, with no end
		now := time.Now().UnixMilli()
		if _, err := tx.Exec(ctx, `DELETE FROM maintenance_snoozes WHERE rule_id = ? AND device_id = ?`, ruleID, key); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO maintenance_snoozes (id, rule_id, device_id, until_ms, created_by, created_by_id, created_ms)
			VALUES (?, ?, ?, 0, ?, 0, ?)`, "sz_brake_"+uuid.NewString(), ruleID, key, brakeBy, now); err != nil {
			return fmt.Errorf("pause the rule: %w", err)
		}
		// The notice and what it sends
		message = name + ": paused itself for " + part + " after " + strconv.Itoa(n) + " alerts from Wazuh within an hour (brake " + strconv.Itoa(limit) +
			"). Resume it once the cause is found."
		var triggeredAt string
		if err := tx.QueryRow(ctx, tx.Pick(`SELECT strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
			`SELECT to_char(NOW() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')`)).Scan(&triggeredAt); err != nil {
			return fmt.Errorf("read the database's time: %w", err)
		}
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO alert_history (rule_id, severity, message, triggered_at) VALUES (?, 'critical', ?, ?) RETURNING id`,
			ruleID, message, triggeredAt).Scan(&id); err != nil {
			return fmt.Errorf("write the notice: %w", err)
		}
		ev := &integrations.Event{Type: integrations.AlertRaised, Subject: name, Link: integrations.AlertsLink(),
			Key: "alert.raised:" + strconv.FormatInt(id, 10),
			Data: map[string]any{"alert_id": strconv.FormatInt(id, 10), "rule_id": rule.ID.ToString(), "rule_name": name, "severity": "critical",
				"message": message, "metric": "wazuh_alert_brake", "triggered_at": triggeredAt}}
		if err := enqueueWork(ctx, tx, id, wr.ConnectionID, workEvent, workEventBody{Event: ev}); err != nil {
			return err
		}
		// The notice's number tells this pause's entry from an earlier one's
		// (auditOnce)
		details := "Rule #" + rule.ID.ToString() + ": " + name + ", paused by the brake for " + part + ": it raised " + strconv.Itoa(n) +
			" alerts from Wazuh within an hour, more than its brake of " + strconv.Itoa(limit) + " (alert #" + strconv.FormatInt(id, 10) + ")"
		if err := enqueueWork(ctx, tx, id, wr.ConnectionID, workAudit, workAuditBody{Action: "alert_rule_paused", Details: details}); err != nil {
			return err
		}
		stop, paused = true, true
		return nil
	})
	if err != nil || !paused {
		return stop, err
	}
	e.log.Error("ALERT fired: " + message)
	if e.opts.Paused != nil {
		e.opts.Paused(ctx, ruleID)
	}
	if rule.NotifyEmails.Truthy() && e.opts.Mail != nil {
		e.mailOrDrop(mail.Alert{Severity: jsbind.String("critical"), DeviceID: jsbind.Null, Message: jsbind.String(message), TriggeredAt: jsbind.Null},
			mail.AlertRule{Name: rule.Name, Description: rule.Description, ConditionType: rule.ConditionType,
				ConditionOp: rule.ConditionOp, ConditionValue: rule.ConditionValue, NotifyEmails: rule.NotifyEmails})
	}
	return true, nil
}

// brakeBy is created_by of the brake's pause.
const brakeBy = "brake"

// recentWazuh is the cooldown: an alert of the rule for the same Wazuh
// rule on the device (or, without one, on the agent) within cooldown
// seconds, by the database's clock. Alerts a window held count only for
// alerts a window holds. An alert that was found late counts from when it
// happened, except for another late find: a sweep raises one of them per
// cooldown. It answers the latest such alert's time, "" when there is
// none.
func (e *Engine) recentWazuh(ctx context.Context, q store.Querier, pick func(sqlite, postgres string) string, rule Rule, a WazuhAlert, cooldown float64, held bool) (string, error) {
	since := `COALESCE(occurred_at, triggered_at)`
	if a.Late {
		since = `triggered_at`
	}
	recent := pick(`datetime(`+since+`) > datetime('now', '-' || ? || ' seconds')`, since+` > NOW() - INTERVAL '1 second' * ?`)
	ruleID := int64(rule.ID.ToNumber())
	var query string
	var args []any
	if a.DeviceID != "" {
		marks := ""
		if !held {
			marks = ` AND id NOT IN (SELECT alert_id FROM maintenance_alert_marks WHERE kind = 'window')`
		}
		// The connection and agent may differ for one device; the Wazuh
		// rule sits between two bars that nothing else in the key has
		query = `SELECT ` + since + ` FROM alert_history WHERE rule_id = ? AND device_id = ? AND source = 'wazuh'
			AND external_id LIKE ? AND ` + recent + marks + ` ORDER BY 1 DESC LIMIT 1`
		args = []any{ruleID, a.DeviceID, "wazuh|%|" + ruleMark + a.RuleID + "|%", int64(cooldown)}
	} else {
		prefix := a.ruleKey()
		query = `SELECT ` + since + ` FROM alert_history WHERE rule_id = ? AND device_id IS NULL AND source = 'wazuh'
			AND substr(external_id, 1, ?) = ? AND ` + recent + ` ORDER BY 1 DESC LIMIT 1`
		args = []any{ruleID, len(prefix), prefix, int64(cooldown)}
	}
	var at any
	err := q.QueryRow(ctx, query, args...).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("look for a recent alert: %w", err)
	}
	switch v := at.(type) {
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano), nil
	case []byte:
		return string(v), nil
	case string:
		return v, nil
	}
	return fmt.Sprint(at), nil
}

// DefaultWazuhRuleName is the rule made with the first import, and
// DefaultWazuhRuleDescription its description. The console shows both in
// the reader's language while the rule keeps them (web-ui
// integrations/wazuh/alerts.ts); changing them leaves rules made before
// with the old text, so keep the old one there too.
const (
	DefaultWazuhRuleName        = "Wazuh alert of level 12 or higher"
	DefaultWazuhRuleDescription = "Made when the first Wazuh connection started reading alerts."
)

// DefaultWazuhCooldownSecs is the default rule's cooldown: 15 minutes per
// device, or per agent for an agent linked to none.
const DefaultWazuhCooldownSecs = 15 * 60

// defaultWazuhRuleKey in settings records that the rule was made once: an
// admin who deletes it doesn't get it back.
const defaultWazuhRuleKey = "wazuh_default_alert_rule"

// EnsureDefaultWazuhRule makes the rule "Wazuh alert of level 12 or
// higher" the first time an import runs, on any connection: critical,
// for every device and for agents linked to none, without alerts about
// other installations' events, no recipients, a cooldown of 15 minutes.
// It answers the new rule's id, 0 when it was made before. A failure
// leaves nothing behind, so the next poll tries again.
func EnsureDefaultWazuhRule(ctx context.Context, db *store.DB) (int64, error) {
	var id int64
	err := db.InTx(ctx, func(tx *store.Tx) error {
		res, err := tx.Exec(ctx, `INSERT INTO settings (key, value) VALUES (?, 'made') ON CONFLICT (key) DO NOTHING`, defaultWazuhRuleKey)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		if err := tx.QueryRow(ctx, `INSERT INTO alert_rules (name, description, enabled, condition_type, condition_op, condition_value,
			severity, scope_device_id, cooldown_secs, notify_emails, created_by)
			VALUES (?, ?, `+tx.Pick("1", "TRUE")+`, ?, 'gte', 12, 'critical', NULL, ?, '', 'system') RETURNING id`,
			DefaultWazuhRuleName, DefaultWazuhRuleDescription, RuleTypeWazuh, DefaultWazuhCooldownSecs).Scan(&id); err != nil {
			return err
		}
		if err := SetWazuhRule(ctx, tx, id, WazuhRule{MinLevel: 12, Unlinked: true, BrakePerHour: DefaultBrakePerHour}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE settings SET value = ? WHERE key = ?`, strconv.FormatInt(id, 10), defaultWazuhRuleKey)
		return err
	})
	return id, err
}
