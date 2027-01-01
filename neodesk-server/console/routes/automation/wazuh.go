package automation

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	wazuhroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/wazuh"
)

// A rule of the type wazuh_alert (package alerts) raises NeoDesk alerts
// for the alerts NeoDesk imports from Wazuh. What it matches comes in the
// member wazuh of the body: {min_level, groups, rule_ids, mitre_ids,
// devices, connection_id, unlinked, neodesk_events, open_ticket,
// brake_per_hour_count}, kept in alert_rule_wazuh, and the rule's answers carry
// it. min_level is also the rule's condition_value (the comparison gte),
// so the rules list shows it.
// A member left out keeps its stored value (7, 60 and empty on a new
// rule).
// Rules of the other types take no wazuh member.

// wazuhInput is the member wazuh of a body; nil members are not given.
type wazuhInput struct {
	MinLevel      *int      `json:"min_level"`
	Groups        *[]string `json:"groups"`
	RuleIDs       *[]string `json:"rule_ids"`
	MITRE         *[]string `json:"mitre_ids"`
	Devices       *string   `json:"devices"`
	ConnectionID  *string   `json:"connection_id"`
	Unlinked      *bool     `json:"unlinked"`
	NeoDeskEvents *bool     `json:"neodesk_events"`
	OpenTicket    *bool     `json:"open_ticket"`
	BrakePerHour  *int      `json:"brake_per_hour_count"`
	// Actions are the response actions the rule takes; actions_by is set
	// by the server, never taken from the body
	Actions *[]alerts.RuleAction `json:"actions"`
}

// defaultWazuhPart is a new rule's part before its member is applied.
var defaultWazuhPart = alerts.WazuhRule{MinLevel: 7, BrakePerHour: alerts.DefaultBrakePerHour}

// wazuhOf applies the body's member wazuh to a rule's part; the text is
// the refusal, "" when there is none.
func wazuhOf(body middleware.JSONObject, part alerts.WazuhRule) (alerts.WazuhRule, string) {
	if !body.Has("wazuh") {
		return part, ""
	}
	raw := bytes.TrimSpace(body.Raw("wazuh"))
	if len(raw) == 0 {
		return part, "Invalid wazuh"
	}
	var in wazuhInput
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if raw[0] != '{' || dec.Decode(&in) != nil {
		return part, "Invalid wazuh: an object with min_level, groups, rule_ids, mitre_ids, devices, connection_id, unlinked, neodesk_events, open_ticket, brake_per_hour_count and actions"
	}
	if in.MinLevel != nil {
		part.MinLevel = *in.MinLevel
	}
	if in.BrakePerHour != nil {
		part.BrakePerHour = *in.BrakePerHour
	}
	if in.Actions != nil {
		part.Actions = *in.Actions
	}
	for _, l := range []struct {
		dst *[]string
		src *[]string
	}{{&part.Groups, in.Groups}, {&part.RuleIDs, in.RuleIDs}, {&part.MITRE, in.MITRE}} {
		if l.src != nil {
			*l.dst = dedupe(*l.src)
		}
	}
	if in.Devices != nil {
		part.Devices = *in.Devices
	}
	if in.ConnectionID != nil {
		part.ConnectionID = *in.ConnectionID
	}
	for _, f := range []struct {
		dst *bool
		src *bool
	}{{&part.Unlinked, in.Unlinked}, {&part.NeoDeskEvents, in.NeoDeskEvents}, {&part.OpenTicket, in.OpenTicket}} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
	return part, alerts.CheckWazuhRule(part)
}

func dedupe(list []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range list {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// withWazuh adds the member wazuh to the rules of the type wazuh_alert.
func withWazuh(ctx context.Context, h *handlers, rules []record) ([]record, error) {
	var parts map[string]*alerts.WazuhRule
	for i, rule := range rules {
		if rule.text("condition_type") != alerts.RuleTypeWazuh {
			continue
		}
		if parts == nil {
			var err error
			if parts, err = alerts.WazuhRules(ctx, h.db); err != nil {
				return nil, err
			}
		}
		part := defaultWazuhPart
		if p := parts[rule.text("id")]; p != nil {
			part = *p
		}
		for _, l := range []*[]string{&part.Groups, &part.RuleIDs, &part.MITRE} {
			if *l == nil {
				*l = []string{}
			}
		}
		rules[i] = record{
			columns: append(append([]string{}, rule.columns...), "wazuh"),
			values:  append(append([]any{}, rule.values...), jsonValue{part}),
		}
	}
	return rules, nil
}

// wazuhUpdate is what a change does to a rule's Wazuh part.
type wazuhUpdate struct {
	isWazuh, wasWazuh, changed bool
	id                         int64
	part                       alerts.WazuhRule
}

// wazuhChange checks what a change does to a rule's Wazuh part and
// answers the refusal itself; ok is false when it did.
func (h *handlers) wazuhChange(w http.ResponseWriter, r *http.Request, rule *record, body middleware.JSONObject) (u wazuhUpdate, ok bool) {
	u.id = int64(rule.number("id").ToNumber())
	newType := rule.text("condition_type")
	u.wasWazuh = newType == alerts.RuleTypeWazuh
	if body.Has("condition_type") {
		newType = jsbind.Of(body.Get("condition_type")).ToString()
	}
	u.isWazuh = newType == alerts.RuleTypeWazuh
	if !u.isWazuh {
		if body.Has("wazuh") && !jsbind.Of(body.Get("wazuh")).IsNull() {
			kit.FailText(w, r, http.StatusBadRequest, "Invalid wazuh: only a rule of the type wazuh_alert takes it")
			return u, false
		}
		return u, true
	}
	part := defaultWazuhPart
	if u.wasWazuh {
		parts, err := alerts.WazuhRules(r.Context(), h.db)
		if err != nil {
			kit.InternalError(w, r, h.log, "Rule update error", err)
			return u, false
		}
		if p := parts[strconv.FormatInt(u.id, 10)]; p != nil {
			part = *p
		}
	}
	before := part
	part, refused := wazuhOf(body, part)
	if refused == "" && h.refuseWazuhConnection(w, r, part) {
		return u, false
	}
	if refused != "" {
		kit.FailText(w, r, http.StatusBadRequest, refused)
		return u, false
	}
	// Who changes anything of a rule with actions (what it matches, its
	// level, its cooldown, its actions) or switches it on must hold its
	// actions' permissions and becomes their account; switching it off,
	// renaming it or changing its description needs neither
	if !u.wasWazuh || !onlyHarmless(body) {
		if !actionsAllowed(w, r, &part) {
			return u, false
		}
	}
	u.part = part
	b1, _ := json.Marshal(before)
	b2, _ := json.Marshal(part)
	u.changed = !u.wasWazuh || !bytes.Equal(b1, b2)
	return u, true
}

// store writes the rule's Wazuh part after the change, or removes it when
// the rule is of another type now.
func (u wazuhUpdate) store(ctx context.Context, h *handlers) error {
	switch {
	case u.isWazuh:
		return alerts.SetWazuhRule(ctx, h.db, u.id, u.part)
	case u.wasWazuh:
		return alerts.ClearWazuhRule(ctx, h.db, u.id)
	}
	return nil
}

// actionsAllowed checks that whoever saves a rule may take every response
// action the rule carries after the save (the request's own permissions,
// a narrow API token's included), and makes that account the one the
// actions run as. It answers the refusal itself; ok is false when it did.
func actionsAllowed(w http.ResponseWriter, r *http.Request, part *alerts.WazuhRule) bool {
	if len(part.Actions) == 0 {
		part.ActionsBy = ""
		return true
	}
	if refused := actionsRefusal(r, part.Actions); refused != "" {
		kit.FailText(w, r, http.StatusForbidden, refused)
		return false
	}
	part.ActionsBy = kit.User(r).Username
	return true
}

// actionsRefusal says, in the request's language, which action of a rule
// the request may not take; "" when it may take them all.
func actionsRefusal(r *http.Request, actions []alerts.RuleAction) string {
	for _, a := range actions {
		perm := alerts.RuleActionNames[a.Action]
		if !kit.HasPermission(r, perm) {
			return kit.T(r, "api_errors.response_action_permission", kit.Vars("action", a.Action, "permission", perm))
		}
	}
	return ""
}

// onlyHarmless is whether a change only renames a rule, changes its
// description or switches it off.
func onlyHarmless(body middleware.JSONObject) bool {
	for _, key := range body.Keys() {
		switch key {
		case "name", "description":
		case "enabled":
			if !turnedOff(jsbind.Of(body.Get("enabled"))) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// refuseWazuhConnection holds a "Wazuh alert" rule to the connections its
// author reaches (routes/wazuh Reach): an account that doesn't act on the
// whole server names one of its organizations' connections, since a rule
// on every connection would raise alerts of the others. It answers the
// refusal, in the request's language with its code, and reports whether
// it did.
func (h *handlers) refuseWazuhConnection(w http.ResponseWriter, r *http.Request, part alerts.WazuhRule) bool {
	if h.d.Wazuh == nil {
		return false
	}
	x, err := wazuhroutes.ReachOf(h.d, r)
	if err != nil {
		kit.InternalError(w, r, h.log, "Wazuh rule reach", err)
		return true
	}
	if x.ServerWide() {
		return false
	}
	if part.ConnectionID == "" {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.wazuh_rule_connection_required", nil), "invalid_wazuh_connection_id")
		return true
	}
	c, err := h.d.Wazuh.Connection(r.Context(), part.ConnectionID)
	if err != nil || !x.Connection(r.Context(), c, wazuhroutes.Permission) {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.wazuh_rule_connection_unknown", nil), "invalid_wazuh_connection_id")
		return true
	}
	return false
}
