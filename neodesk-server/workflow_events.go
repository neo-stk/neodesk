package main

import (
	"context"
	"fmt"
	"strconv"

	"github.com/neo-stk/neodesk/neodesk-server/api"
	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
)

// workflowSinkName is the sink that hands raised alerts to the
// workflows' event triggers. Its one target is workflowSinkTarget.
const (
	workflowSinkName   = "workflows"
	workflowSinkTarget = "workflows"
)

// eventWorkflows is what the sink needs of the API server.
type eventWorkflows interface {
	EventWorkflowsWanted() bool
	StartEventWorkflows(api.WorkflowEvent) (api.WorkflowEventResult, error)
}

// workflowSink is the console queue's sink for the workflows' event
// triggers: every alert.raised about a device goes to the API server
// once, claimed in the database like every delivery, and is retried
// when the server can't start its runs (each trigger runs once per
// event, so a retry starts nothing twice).
type workflowSink struct{ api eventWorkflows }

func (workflowSink) Name() string { return workflowSinkName }

func (k workflowSink) Targets(_ context.Context, ev integrations.Event) ([]string, error) {
	if ev.Type != integrations.AlertRaised || ev.Device == nil || ev.Device.ID == "" || k.api == nil || !k.api.EventWorkflowsWanted() {
		return nil, nil
	}
	return []string{workflowSinkTarget}, nil
}

func (k workflowSink) Deliver(_ context.Context, _ *integrations.Delivery, ev integrations.Event) integrations.Attempt {
	res, err := k.api.StartEventWorkflows(workflowEventOf(ev))
	if err != nil {
		return integrations.Attempt{Err: err.Error()}
	}
	return integrations.Attempt{OK: true, Excerpt: fmt.Sprintf("%d runs started, %d over their limit", res.Started, res.Limited)}
}

func (workflowSink) Gone(context.Context, string, string) {}

// workflowEventOf reads an alert.raised as the triggers see it.
func workflowEventOf(ev integrations.Event) api.WorkflowEvent {
	text := func(m map[string]any, key string) string {
		switch v := m[key].(type) {
		case string:
			return v
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		case int:
			return strconv.Itoa(v)
		}
		return ""
	}
	out := api.WorkflowEvent{ID: ev.ID, Source: ev.Source, OrgID: ev.OrganizationID,
		Kind: text(ev.Data, "metric"), RuleID: text(ev.Data, "rule_id"), RuleName: text(ev.Data, "rule_name"),
		Severity: text(ev.Data, "severity")}
	if ev.Device != nil {
		out.DeviceID = ev.Device.ID
	}
	if wz, ok := ev.Data["wazuh"].(map[string]any); ok {
		out.WazuhRuleID = text(wz, "rule_id")
		if level, err := strconv.Atoi(text(wz, "level")); err == nil {
			out.WazuhLevel = level
		}
	}
	return out
}
