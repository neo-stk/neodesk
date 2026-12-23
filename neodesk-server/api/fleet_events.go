package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A workflow's event trigger starts a run when an alert is raised about
// a device: "Alert raised" (trigger_event) for an alert of any alert
// rule, named by the rule or by its severity, and "Wazuh alert"
// (trigger_wazuh_alert) for an alert raised from Wazuh, by the Wazuh
// level. The run's target is the device the alert is about, held to the
// workflow's organization and the device scope of the account the
// workflow runs for. The console hands every raised alert to
// StartEventWorkflows once (its queue's sink "workflows").
//
// Loops: the trigger takes only alert.raised. A workflow's own steps
// never raise one ("Send alert" is workflow.alert, another event), the
// alerts NeoDesk raises about itself (a rule's brake, the caps of
// automatic responses) are skipped by their kind, and what a run does on
// a device goes to Wazuh as this installation's own event, whose alert
// never raises (W67). What is left, a device's reaction to a run raising
// a new alert, is bounded by the trigger's runs per device and hour.

// WorkflowEvent is a raised alert as the event triggers see it.
type WorkflowEvent struct {
	// ID is the event's id in the console's queue: a trigger starts once
	// per event, however often it is handed in.
	ID string
	// Source is "" for an alert of NeoDesk's rules, "wazuh" for one raised
	// from Wazuh.
	Source string
	// Kind is the alert's kind: the rule's metric ("cpu_usage",
	// "wazuh_alert", ...), or a notice NeoDesk raises about itself
	// (workflowNoticeKinds).
	Kind     string
	RuleID   string
	RuleName string
	Severity string
	DeviceID string
	OrgID    string
	// WazuhLevel and WazuhRuleID are the Wazuh alert's level and rule for
	// an alert raised from Wazuh.
	WazuhLevel  int
	WazuhRuleID string
}

// WorkflowEventResult is what StartEventWorkflows did: runs started,
// skipped by the limit, and the triggers that wanted the event.
type WorkflowEventResult struct {
	Started int
	Limited int
	Matched int
}

// The trigger types that wait for events.
const (
	triggerEvent      = "trigger_event"
	triggerWazuhAlert = "trigger_wazuh_alert"
)

// isEventTrigger reports whether a step is a trigger that waits for an
// event.
func isEventTrigger(t string) bool { return t == triggerEvent || t == triggerWazuhAlert }

// workflowNoticeKinds are the alerts NeoDesk raises about itself, which
// no trigger takes: a Wazuh rule's brake, the caps of automatic
// responses.
var workflowNoticeKinds = map[string]bool{
	"wazuh_alert_brake": true,
	"response_cap":      true,
}

// The runs per device and hour a trigger starts: 3 unless the trigger
// says otherwise, at most 20.
const (
	eventRunsPerHourDefault = 3
	eventRunsPerHourMax     = 20
	// A trigger starts at most this many runs an hour across all devices,
	// unless it says otherwise (per_hour_all), at most the max
	eventRunsAllPerHourDefault = 30
	eventRunsAllPerHourMax     = 500
	// The rows of events over a limit are kept a day
	limitedRunsKept = 24 * time.Hour
)

var severityRank = map[string]int{"info": 1, "warning": 2, "critical": 3}

// eventTriggerProblem checks an event trigger's settings; "" when they
// are fine.
func eventTriggerProblem(n *wfNode) string {
	if v := n.Config["per_hour"]; v != "" {
		if k, err := strconv.Atoi(v); err != nil || k < 1 || k > eventRunsPerHourMax {
			return fmt.Sprintf("runs per device and hour are 1 to %d", eventRunsPerHourMax)
		}
	}
	if v := n.Config["per_hour_all"]; v != "" {
		if k, err := strconv.Atoi(v); err != nil || k < 1 || k > eventRunsAllPerHourMax {
			return fmt.Sprintf("runs an hour for all devices are 1 to %d", eventRunsAllPerHourMax)
		}
	}
	switch n.Type {
	case triggerEvent:
		rule, sev := n.Config["rule_id"], strings.ToLower(n.Config["min_severity"])
		if rule == "" && sev == "" {
			return "choose the alert rule, or the lowest severity"
		}
		if rule != "" {
			if _, err := strconv.ParseInt(rule, 10, 64); err != nil {
				return "the alert rule is named by its ID"
			}
		}
		if sev != "" && severityRank[sev] == 0 {
			return "the severity is info, warning or critical"
		}
	case triggerWazuhAlert:
		if v := n.Config["min_level"]; v != "" {
			if k, err := strconv.Atoi(v); err != nil || k < 0 || k > 15 {
				return "the Wazuh level is 0 to 15"
			}
		}
		for _, id := range wfChannelIDs(n.Config["wazuh_rule_ids"]) {
			if _, err := strconv.Atoi(id); err != nil {
				return "Wazuh rules are named by their numbers"
			}
		}
	}
	return ""
}

// eventRunsPerHour is a trigger's limit of runs per device and hour.
func eventRunsPerHour(n *wfNode) int {
	if k, err := strconv.Atoi(n.Config["per_hour"]); err == nil && k >= 1 && k <= eventRunsPerHourMax {
		return k
	}
	return eventRunsPerHourDefault
}

// eventRunsAllPerHour is a trigger's limit of runs an hour across devices.
func eventRunsAllPerHour(n *wfNode) int {
	if k, err := strconv.Atoi(n.Config["per_hour_all"]); err == nil && k >= 1 && k <= eventRunsAllPerHourMax {
		return k
	}
	return eventRunsAllPerHourDefault
}

// eventMatches reports whether the trigger wants the event.
func eventMatches(n *wfNode, ev WorkflowEvent) bool {
	if eventTriggerProblem(n) != "" {
		return false
	}
	switch n.Type {
	case triggerEvent:
		if rule := n.Config["rule_id"]; rule != "" {
			return rule == ev.RuleID
		}
		return severityRank[strings.ToLower(ev.Severity)] >= severityRank[strings.ToLower(n.Config["min_severity"])]
	case triggerWazuhAlert:
		if ev.Source != "wazuh" {
			return false
		}
		if v := n.Config["min_level"]; v != "" {
			if k, _ := strconv.Atoi(v); ev.WazuhLevel < k {
				return false
			}
		}
		if ids := wfChannelIDs(n.Config["wazuh_rule_ids"]); len(ids) > 0 {
			for _, id := range ids {
				if id == ev.WazuhRuleID {
					return true
				}
			}
			return false
		}
		return true
	}
	return false
}

// EventWorkflowsWanted reports whether any workflow has an event trigger:
// the console hands raised alerts over only then.
func (s *Server) EventWorkflowsWanted() bool {
	list, err := s.db.Fleet().ListFleetWorkflows("")
	if err != nil {
		return true // let StartEventWorkflows say what is wrong
	}
	for _, wf := range list {
		if strings.Contains(wf.Nodes, triggerEvent) || strings.Contains(wf.Nodes, triggerWazuhAlert) {
			return true
		}
	}
	return false
}

// StartEventWorkflows starts the event triggers that want ev, each once
// per event, within each trigger's runs per device and hour. An error is
// one the console's queue retries: what was started stays started.
func (s *Server) StartEventWorkflows(ev WorkflowEvent) (WorkflowEventResult, error) {
	var res WorkflowEventResult
	if ev.ID == "" || ev.DeviceID == "" || workflowNoticeKinds[ev.Kind] {
		return res, nil
	}
	if s.fleetSchedulesWait() {
		return res, errors.New("the console has not started yet")
	}
	s.pruneLimitedRuns()
	list, err := s.db.Fleet().ListFleetWorkflows("")
	if err != nil {
		return res, err
	}
	orgs, err := s.db.DeviceOrgIDs(ev.DeviceID)
	if err != nil {
		return res, err
	}
	var failed error
	for _, wf := range list {
		if !strings.Contains(wf.Nodes, triggerEvent) && !strings.Contains(wf.Nodes, triggerWazuhAlert) {
			continue
		}
		// An organization's workflow starts on its own devices' alerts
		// only, also when the device is in others too; an alert from
		// another system (Source) stays with the organization it names
		if wf.OrgID != "" && ev.OrgID != wf.OrgID && (ev.Source != "" || ev.OrgID == "" || !slices.Contains(orgs, wf.OrgID)) {
			continue
		}
		g, err := parseWorkflow(json.RawMessage(wf.Nodes), json.RawMessage(wf.Connections))
		if err != nil {
			continue
		}
		for i := range g.nodes {
			n := &g.nodes[i]
			if !isEventTrigger(n.Type) || !eventMatches(n, ev) {
				continue
			}
			res.Matched++
			started, limited, err := s.startEventRun(wf, g, n, ev)
			if err != nil {
				failed = err
				continue
			}
			if started {
				res.Started++
			}
			if limited {
				res.Limited++
			}
		}
	}
	return res, failed
}

// startEventRun claims and runs one trigger for one event. The run is
// claimed first and counted after, against the runs claimed before it in
// the database: two deliveries at once, in one process or two, never pass
// a limit together.
func (s *Server) startEventRun(wf *db.FleetWorkflow, g *wfGraph, n *wfNode, ev WorkflowEvent) (started, limited bool, err error) {
	fleet := s.db.Fleet()
	actor := fleetSchedulePrefix + fleetAccount(wf.CreatedBy, wf.UpdatedBy)
	run := &db.FleetWorkflowRun{WorkflowID: wf.ID, StartedBy: actor, TriggerID: n.ID, DeviceID: ev.DeviceID, EventID: ev.ID}
	if err := fleet.ClaimFleetEventRun(run); err != nil {
		if errors.Is(err, db.ErrFleetRunExists) {
			return false, false, nil
		}
		return false, false, err
	}
	since := s.now().Add(-time.Hour)
	device, err := fleet.CountFleetEventRuns(wf.ID, n.ID, ev.DeviceID, since, run.ID)
	if err != nil {
		return false, false, err
	}
	all, err := fleet.CountFleetEventRuns(wf.ID, n.ID, "", since, run.ID)
	if err != nil {
		return false, false, err
	}
	why := ""
	switch {
	case device > eventRunsPerHour(n):
		why = fmt.Sprintf("this trigger started %d runs for %s in the last hour, its limit", device-1, ev.DeviceID)
	case all > eventRunsAllPerHour(n):
		why = fmt.Sprintf("this trigger started %d runs in the last hour, its limit for all devices", all-1)
	}
	if why != "" {
		run.Status, run.Output = "limited", fmt.Sprintf("%s: %s. Not started: %s.", stepName(n), eventWhat(ev), why)
		if err := fleet.FinishFleetEventRun(run); err != nil {
			return false, false, err
		}
		return false, true, nil
	}
	e := ev
	output, ids, problems := s.runWorkflowFor(nil, actor, wf, g, n.ID, false, &e)
	run.Status = "ok"
	if len(problems) > 0 {
		run.Status = "problems"
		log.Printf("[fleet] workflow %d started by an alert: %s", wf.ID, strings.Join(problems, "; "))
	}
	if ids == nil {
		ids = []int64{}
	}
	taskIDs, _ := json.Marshal(ids)
	run.Output, run.TaskIDs = output, string(taskIDs)
	if err := fleet.FinishFleetEventRun(run); err != nil {
		log.Printf("[fleet] workflow %d: the run of event %s is not stored: %v", wf.ID, ev.ID, err)
	}
	return true, false, nil
}

// eventWhat names the event in a run's lines.
func eventWhat(ev WorkflowEvent) string {
	what := "alert"
	if ev.RuleName != "" {
		what = "alert " + strconv.Quote(ev.RuleName)
	}
	if ev.Severity != "" {
		what += " (" + ev.Severity + ")"
	}
	if ev.Source == "wazuh" {
		what += fmt.Sprintf(" from Wazuh rule %s, level %d", ev.WazuhRuleID, ev.WazuhLevel)
	}
	return what + " on " + ev.DeviceID
}

// pruneLimitedRuns deletes the rows of events over a limit that are older
// than a day, at most once an hour.
func (s *Server) pruneLimitedRuns() {
	now := s.now()
	last := s.fleet.limitedPruned.Load()
	if last != 0 && now.Sub(time.Unix(0, last)) < time.Hour {
		return
	}
	if !s.fleet.limitedPruned.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	if _, err := s.db.Fleet().DeleteLimitedFleetRuns(now.Add(-limitedRunsKept)); err != nil {
		log.Printf("[fleet] pruning the rows of limited event runs: %v", err)
	}
}

// fleetEventsKept is how long a stored fleet event waits for a console:
// one that runs takes it within seconds.
const fleetEventsKept = 7 * 24 * time.Hour

// pruneFleetEvents deletes the fleet events nobody took, at most once an
// hour.
func (s *Server) pruneFleetEvents() {
	now := s.now()
	last := s.fleet.eventsPruned.Load()
	if last != 0 && now.Sub(time.Unix(0, last)) < time.Hour || !s.fleet.eventsPruned.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	if _, err := s.db.Fleet().DeleteFleetEvents(now.Add(-fleetEventsKept)); err != nil {
		log.Printf("[fleet] pruning the stored events: %v", err)
	}
}
