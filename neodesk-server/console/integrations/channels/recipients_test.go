package channels

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// channel makes a Slack channel that posts to h and subscribes to events.
func channel(t *testing.T, s *integrations.Service, h *hook, name string, events ...integrations.Type) *integrations.Target {
	t.Helper()
	if events == nil {
		events = []integrations.Type{}
	}
	tg, _, err := s.Create(context.Background(), integrations.Input{
		Kind: KindSlack, Name: new(name), Events: &events, Secrets: &map[string]string{"webhook_url": h.srv.URL + "/" + name},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	return tg
}

func (h *hook) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.bodies)
}

func alertOf(rule string) integrations.Event {
	return integrations.Event{Type: integrations.AlertRaised, Subject: "CPU", Device: &integrations.Device{ID: "1"},
		Data: map[string]any{"rule_id": rule, "severity": "warning", "message": "CPU is high"}}
}

// TestAlertGoesToItsRulesChannelsOnce: an alert reaches the channels its
// rule names, also one that subscribes to nothing, and a channel that both
// subscribes to alerts and is named by the rule gets it once. A rule
// without channels reaches only the subscribers; a channel that is
// switched off gets nothing.
func TestAlertGoesToItsRulesChannelsOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := service(t, db)
		if err := Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		s.AddRouter(Router(db))
		all, named, other := newHook(t, http.StatusOK), newHook(t, http.StatusOK), newHook(t, http.StatusOK)
		everyAlert := channel(t, s, all, "every-alert", integrations.AlertRaised)
		onlyNamed := channel(t, s, named, "only-named") // subscribes to nothing
		channel(t, s, other, "tickets", integrations.TicketCreated)

		got, err := SetRuleChannels(ctx, s, "4", []string{onlyNamed.ID, everyAlert.ID, onlyNamed.ID, " "})
		if err != nil || len(got) != 2 {
			t.Fatalf("set: %v %v", got, err)
		}
		s.Emit(ctx, alertOf("4"))
		s.Step(ctx, nil, nil)
		if all.count() != 1 || named.count() != 1 || other.count() != 0 {
			t.Fatalf("rule 4: subscriber %d, named %d, other %d; want 1, 1, 0", all.count(), named.count(), other.count())
		}
		if !strings.Contains(named.bodies[0], "CPU is high") {
			t.Errorf("message: %s", named.bodies[0])
		}

		// another rule names nothing: only the subscriber
		s.Emit(ctx, alertOf("5"))
		s.Step(ctx, nil, nil)
		if all.count() != 2 || named.count() != 1 {
			t.Fatalf("rule 5: subscriber %d, named %d; want 2, 1", all.count(), named.count())
		}

		// switched off: nothing, though the rule still names it
		off := false
		if _, _, err := s.Update(ctx, onlyNamed.ID, integrations.Input{Enabled: &off}); err != nil {
			t.Fatal(err)
		}
		s.Emit(ctx, alertOf("4"))
		s.Step(ctx, nil, nil)
		if named.count() != 1 || all.count() != 3 {
			t.Fatalf("switched off: named %d, subscriber %d; want 1, 3", named.count(), all.count())
		}

		// a deleted channel leaves the rule's list; a deleted rule leaves nothing
		if _, err := s.Delete(ctx, onlyNamed.ID); err != nil {
			t.Fatal(err)
		}
		if ids, _ := RuleChannels(ctx, db, "4"); len(ids) != 1 || ids[0] != everyAlert.ID {
			t.Errorf("after deleting a channel: %v", ids)
		}
		ForgetRule(ctx, db, "4")
		if m, _ := AllRuleChannels(ctx, db); len(m) != 0 {
			t.Errorf("after deleting the rule: %v", m)
		}
	})
}

// An alert waits while the channels of its rule can't be read. Sent without
// them, it would reach the subscribers only and nobody would notice.
func TestAnAlertWaitsForItsRulesChannels(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := service(t, db)
		if err := Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		s.AddRouter(Router(db))
		named := newHook(t, http.StatusOK)
		ch := channel(t, s, named, "only-named")
		if _, err := SetRuleChannels(ctx, s, "4", []string{ch.ID}); err != nil {
			t.Fatal(err)
		}
		rename := func(from, to string) {
			t.Helper()
			if _, err := db.Exec(ctx, "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
				t.Fatal(err)
			}
		}
		rename("channel_rule_targets", "away")
		s.Emit(ctx, alertOf("4"))
		s.Step(ctx, nil, nil)
		if n := named.count(); n != 0 {
			t.Fatalf("%d messages while the channels can't be read", n)
		}
		rename("away", "channel_rule_targets")
		// The event is taken up again once its claim is old
		if _, err := db.Exec(ctx, `UPDATE integration_events SET claimed_ms = 0`); err != nil {
			t.Fatal(err)
		}
		s.Step(ctx, nil, nil)
		if n := named.count(); n != 1 {
			t.Errorf("%d messages once the channels can be read, want 1", n)
		}
	})
}

// TestRuleChannelsAreChannelsThatExist: a rule names neither a webhook nor
// an id that isn't there, and a refused change leaves the stored list
// alone.
func TestRuleChannelsAreChannelsThatExist(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := service(t, db)
		if err := Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		h := newHook(t, http.StatusOK)
		ch := channel(t, s, h, "ops")
		events := []integrations.Type{integrations.AlertRaised}
		wh, _, err := s.Create(ctx, integrations.Input{Kind: integrations.KindWebhook, Name: new("Hook"), URL: new(h.srv.URL), Events: &events}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := SetRuleChannels(ctx, s, "1", []string{ch.ID}); err != nil {
			t.Fatal(err)
		}
		for name, ids := range map[string][]string{"a webhook": {wh.ID}, "an unknown id": {ch.ID, "nope"}} {
			_, err := SetRuleChannels(ctx, s, "1", ids)
			if bad, ok := integrations.IsInvalid(err); !ok || bad.Field != "channels" {
				t.Errorf("%s: %v", name, err)
			}
		}
		if ids, _ := RuleChannels(ctx, db, "1"); len(ids) != 1 || ids[0] != ch.ID {
			t.Errorf("a refused change altered the list: %v", ids)
		}
		if ids, err := SetRuleChannels(ctx, s, "1", nil); err != nil || len(ids) != 0 {
			t.Errorf("emptying: %v %v", ids, err)
		}
	})
}

// TestWorkflowStepGoesToTheChannelsItNames: a workflow alert reaches the
// channels the step picked and the channels that subscribe to workflow
// alerts, each once.
func TestWorkflowStepGoesToTheChannelsItNames(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := service(t, db)
		s.AddRouter(Router(db))
		picked, subscribed, neither := newHook(t, http.StatusOK), newHook(t, http.StatusOK), newHook(t, http.StatusOK)
		a := channel(t, s, picked, "picked")
		b := channel(t, s, subscribed, "subscribed", integrations.WorkflowAlert)
		channel(t, s, neither, "neither", integrations.AlertRaised)
		s.Emit(ctx, integrations.Event{Type: integrations.WorkflowAlert, Subject: "Patch day",
			Data: map[string]any{"message": "Disk nearly full", "severity": "critical", "devices": "A, B", "channels": []string{a.ID, b.ID}}})
		s.Step(ctx, nil, nil)
		if picked.count() != 1 || subscribed.count() != 1 || neither.count() != 0 {
			t.Fatalf("picked %d, subscribed %d, neither %d; want 1, 1, 0", picked.count(), subscribed.count(), neither.count())
		}
		if body := picked.bodies[0]; !strings.Contains(body, "Workflow alert: Patch day") || !strings.Contains(body, "Disk nearly full") || !strings.Contains(body, "A, B") {
			t.Errorf("message: %s", body)
		}
		// a message without a pick: only the channels that take workflow messages
		s.Emit(ctx, integrations.Event{Type: integrations.WorkflowMessage, Subject: "Patch day", Data: map[string]any{"message": "Done", "channels": []string{}}})
		s.Step(ctx, nil, nil)
		if picked.count() != 1 || subscribed.count() != 1 {
			t.Errorf("a message nobody takes was delivered: picked %d, subscribed %d", picked.count(), subscribed.count())
		}
	})
}

// TestChannelMayHaveNoEvents: a channel that only alert rules or workflow
// steps name subscribes to nothing; a webhook still needs an event.
func TestChannelMayHaveNoEvents(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := service(t, db)
		h := newHook(t, http.StatusOK)
		if tg := channel(t, s, h, "quiet"); len(tg.Events) != 0 {
			t.Errorf("events: %v", tg.Events)
		}
		none := []integrations.Type{}
		_, _, err := s.Create(ctx, integrations.Input{Kind: integrations.KindWebhook, Name: new("Hook"), URL: new(h.srv.URL), Events: &none}, "admin")
		if bad, ok := integrations.IsInvalid(err); !ok || bad.Field != "events" {
			t.Errorf("a webhook without events: %v", err)
		}
	})
}
