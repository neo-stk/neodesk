package main

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/api"
	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

type fakeEventWorkflows struct {
	mu     sync.Mutex
	got    []api.WorkflowEvent
	failed int // the first calls that fail
}

func (f *fakeEventWorkflows) EventWorkflowsWanted() bool { return true }

func (f *fakeEventWorkflows) StartEventWorkflows(ev api.WorkflowEvent) (api.WorkflowEventResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed > 0 {
		f.failed--
		return api.WorkflowEventResult{}, errors.New("the console has not started yet")
	}
	f.got = append(f.got, ev)
	return api.WorkflowEventResult{Started: 1}, nil
}

// The queue hands each alert raised about a device to the workflows once,
// with what the triggers match on; a workflow's own alert and message
// events and an alert without a device go nowhere.
func TestRaisedAlertReachesTheWorkflowsOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if err := integrations.Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		q := integrations.New(integrations.Options{DB: db})
		fake := &fakeEventWorkflows{}
		q.AddSink(workflowSink{api: fake})
		q.Emit(ctx, integrations.Event{Type: integrations.AlertRaised, Device: &integrations.Device{ID: "PEERAAA1"}, Source: integrations.SourceWazuh,
			OrganizationID: "org-a", Key: "alert.raised:1",
			Data: map[string]any{"rule_id": "7", "rule_name": "Brute force", "severity": "critical", "metric": "wazuh_alert",
				"wazuh": map[string]any{"level": 12, "rule_id": "5712"}}})
		// the same alert handed in again is the same event
		q.Emit(ctx, integrations.Event{Type: integrations.AlertRaised, Device: &integrations.Device{ID: "PEERAAA1"}, Key: "alert.raised:1"})
		q.Emit(ctx, integrations.Event{Type: integrations.WorkflowAlert, Device: &integrations.Device{ID: "PEERAAA1"},
			Data: map[string]any{"severity": "critical"}})
		q.Emit(ctx, integrations.Event{Type: integrations.AlertRaised, Data: map[string]any{"metric": "wazuh_alert_brake", "severity": "critical"}})
		q.Step(ctx, nil, nil)
		q.Step(ctx, nil, nil)
		if len(fake.got) != 1 {
			t.Fatalf("the workflows got %d events, want 1: %+v", len(fake.got), fake.got)
		}
		ev := fake.got[0]
		want := api.WorkflowEvent{ID: ev.ID, Source: "wazuh", Kind: "wazuh_alert", RuleID: "7", RuleName: "Brute force",
			Severity: "critical", DeviceID: "PEERAAA1", OrgID: "org-a", WazuhLevel: 12, WazuhRuleID: "5712"}
		if ev.ID == "" || ev != want {
			t.Fatalf("event %+v, want %+v", ev, want)
		}
	})
}

// A workflow server that can't start its runs yet gets the alert again.
func TestWorkflowSinkRetries(t *testing.T) {
	fake := &fakeEventWorkflows{failed: 1}
	k := workflowSink{api: fake}
	ev := integrations.Event{ID: "evt_1", Type: integrations.AlertRaised, Device: &integrations.Device{ID: "PEERAAA1"}}
	if a := k.Deliver(context.Background(), nil, ev); a.OK || a.Final {
		t.Fatalf("a failed start: %+v, want a retry", a)
	}
	if a := k.Deliver(context.Background(), nil, ev); !a.OK {
		t.Fatalf("the retry: %+v", a)
	}
}
