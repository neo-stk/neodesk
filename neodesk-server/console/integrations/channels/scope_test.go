package channels

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// scopeRig is a rule "1" that names two channels, one limited to
// organization A and one to the device group g1 (dev-b-00), beside a channel
// limited to A that takes alerts, summaries and workflow messages by itself.
func scopeRig(t *testing.T, db *store.DB) (r *collectRig, named, group, takes *hook) {
	r = newCollectRig(t, db)
	r.s.AddRouter(Router(db))
	ctx := context.Background()
	if err := Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO device_groups (guid, name) VALUES ('g1', 'Till')`); err != nil {
		t.Fatal(err)
	}
	var till string
	if err := db.QueryRow(ctx, `SELECT CAST(id AS TEXT) FROM device_groups WHERE guid = 'g1'`).Scan(&till); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'dev-b-00' FROM device_groups WHERE guid = 'g1'`); err != nil {
		t.Fatal(err)
	}
	named, group, takes = newHook(t, 200), newHook(t, 200), newHook(t, 200)
	make := func(h *hook, name, scope, id string, events ...integrations.Type) string {
		if events == nil {
			events = []integrations.Type{}
		}
		tg, _, err := r.s.Create(ctx, integrations.Input{Kind: KindSlack, Name: &name, Events: &events, ScopeType: &scope, ScopeID: &id,
			Settings: &map[string]any{"language": "en"}, Secrets: &map[string]string{"webhook_url": h.srv.URL + "/services/T0/B0/x"}}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		return tg.ID
	}
	ids := []string{make(named, "A named", "organization", "orga"), make(group, "Till", "device_group", till)}
	make(takes, "A takes", "organization", "orga", integrations.AlertRaised, integrations.AlertSummary, integrations.WorkflowMessage)
	if _, err := SetRuleChannels(ctx, r.s, "1", ids); err != nil {
		t.Fatal(err)
	}
	return r, named, group, takes
}

// A channel limited to an organization or a device group gets what is about
// its devices only, also when a rule or a workflow step names it: single
// alerts, its part of a quiet hours summary, and a step's message with its
// own devices.
func TestALimitedChannelGetsItsDevicesOnly(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		r, named, group, takes := scopeRig(t, db)
		ctx := context.Background()
		check := func(what string, wantNamed, wantGroup, wantTakes []string, never ...string) {
			t.Helper()
			r.settle()
			for name, x := range map[string]struct {
				h    *hook
				want []string
			}{"named": {named, wantNamed}, "group": {group, wantGroup}, "takes": {takes, wantTakes}} {
				x.h.mu.Lock()
				got := x.h.bodies
				x.h.bodies = nil
				x.h.mu.Unlock()
				if x.want == nil {
					if len(got) != 0 {
						t.Errorf("%s: %s got %q, want nothing", what, name, got)
					}
					continue
				}
				if len(got) != 1 {
					t.Errorf("%s: %s got %d messages, want one", what, name, len(got))
					continue
				}
				for i, text := range []string{"MA", "MB", "MC"} {
					if strings.Contains(got[0], text) != (len(x.want) > i && x.want[i] != "") {
						t.Errorf("%s: %s with %s is wrong in %s", what, name, text, got[0])
					}
				}
				for _, n := range never {
					if name != "group" && strings.Contains(got[0], n) {
						t.Errorf("%s: %s reads %s: %s", what, name, n, got[0])
					}
				}
			}
		}
		alert := func(device, text string) {
			r.s.Emit(ctx, integrations.Event{Type: integrations.AlertRaised, Subject: "R", Device: &integrations.Device{ID: device},
				Data: map[string]any{"rule_id": "1", "severity": "warning", "message": text}})
		}
		alert("dev-a-00", "MA")
		check("A's alert", []string{"MA"}, nil, []string{"MA"})
		alert("dev-b-00", "MB")
		check("the group's alert", nil, []string{"", "MB"}, nil)
		alert("dev-b-01", "MC")
		check("B's alert", nil, nil, nil)
		summary := func(devices ...string) {
			var items []any
			text := map[string]string{"dev-a-00": "MA", "dev-b-00": "MB", "dev-b-01": "MC"}
			for _, d := range devices {
				items = append(items, map[string]any{"device_id": d, "message": text[d], "severity": "warning"})
			}
			r.s.Emit(ctx, integrations.Event{Type: integrations.AlertSummary, Subject: "R",
				Data: map[string]any{"rule_id": "1", "rule_name": "R", "count": len(items), "alerts": items, "text": "MA\nMB\nMC"}})
		}
		summary("dev-a-00", "dev-b-00", "dev-b-01")
		check("a summary of all", []string{"MA"}, []string{"", "MB"}, []string{"MA"}, "dev-b")
		summary("dev-b-01")
		check("a summary of B's", nil, nil, nil)
		ids, _ := RuleChannels(ctx, db, "1")
		step := func(devices string) {
			r.s.Emit(ctx, integrations.Event{Type: integrations.WorkflowMessage, Subject: "W",
				Data: map[string]any{"message": "MA", "devices": devices, "channels": strings.Join(ids, ",")}})
		}
		step("dev-a-00, dev-b-01")
		check("a step's message", []string{"MA"}, nil, []string{"MA"}, "dev-b-01")
		step("dev-b-01")
		check("a step's message for B", nil, nil, nil)
		step("")
		check("a step's message without devices", nil, nil, nil)

		// dev-a-00 is in both organizations, the workflow is B's or A's
		if _, err := db.Exec(ctx, `INSERT INTO org_devices (org_id, device_id) VALUES ('orgb', 'dev-a-00')`); err != nil {
			t.Fatal(err)
		}
		for _, tt := range []struct {
			org, devices string
			want         []string
			unfit        int
		}{{"orgb", "dev-a-00", nil, 2}, {"orga", "dev-a-00", []string{"MA"}, 1}, {"orga", "", []string{"MA"}, 1}, {"", "dev-a-00", []string{"MA"}, 1}, {"", "", nil, 2}} {
			r.s.Emit(ctx, integrations.Event{Type: integrations.WorkflowMessage, Subject: "W", OrganizationID: tt.org,
				Data: map[string]any{"message": "MA", "devices": tt.devices, "channels": strings.Join(ids, ",")}})
			check("a step of "+tt.org+" about "+tt.devices, tt.want, nil, tt.want, "orgb")
			if unfit, err := Unfit(ctx, r.s, ids, tt.org, strings.Split(tt.devices, ",")); err != nil || len(unfit) != tt.unfit {
				t.Errorf("a step of %q about %q: %d channels get nothing (%v), want %d", tt.org, tt.devices, len(unfit), err, tt.unfit)
			}
		}
	})
}

// A limit that can't be read holds back its own channel only. That one gets
// its alert once the limit can be read again.
func TestAnUnreadableLimitHoldsBackItsOwnChannelOnly(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		r, _, group, _ := scopeRig(t, db)
		ctx := context.Background()
		open := newHook(t, 200)
		r.channel(open, KindSlack, "")
		rename := func(from, to string) {
			t.Helper()
			if _, err := db.Exec(ctx, `ALTER TABLE `+from+` RENAME TO `+to); err != nil {
				t.Fatal(err)
			}
		}
		rename("device_group_members", "away")
		r.s.Emit(ctx, integrations.Event{Type: integrations.AlertRaised, Subject: "R", Device: &integrations.Device{ID: "dev-b-00"},
			Data: map[string]any{"rule_id": "1", "severity": "warning", "message": "MB"}})
		r.settle()
		if n, m := len(open.all()), len(group.all()); n != 1 || m != 0 {
			t.Errorf("while the group can't be read: %d without a limit and %d for the group, want 1 and 0", n, m)
		}
		var attempts, failures int
		if err := db.QueryRow(ctx, `SELECT SUM(d.attempts), SUM(t.failures) FROM integration_deliveries d JOIN integration_targets t ON t.id = d.target_id
			WHERE t.name = 'Till'`).Scan(&attempts, &failures); err != nil || attempts != 1 || failures != 0 {
			t.Errorf("the group's channel: %d attempts and %d failures (%v), want one attempt that doesn't count against it", attempts, failures, err)
		}
		rename("away", "device_group_members")
		r.pass(time.Hour)
		r.settle()
		if n, m := len(open.all()), len(group.all()); n != 1 || m != 1 {
			t.Errorf("once it can: %d without a limit and %d for the group, want 1 each", n, m)
		}
	})
}

// The delivery log shows an alert as its channel would get it now, and one
// that no longer fits isn't sent again.
func TestTheDeliveryLogKeepsToTheLimit(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		r := newCollectRig(t, db)
		ctx := context.Background()
		h := newHook(t, 200)
		tg := r.channel(h, KindSlack, "")
		r.s.Emit(ctx, integrations.Event{Type: integrations.AlertRaised, Subject: "R", Device: &integrations.Device{ID: "dev-b-00"},
			Data: map[string]any{"rule_id": "1", "severity": "warning", "message": "MB"}})
		r.settle()
		var id string
		if err := db.QueryRow(ctx, `SELECT id FROM integration_deliveries WHERE target_id = ?`, tg.ID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, ev, err := r.s.Delivery(ctx, id); err != nil || ev.Device == nil || ev.Data["message"] != "MB" {
			t.Fatalf("without a limit the log shows %+v (%v)", ev, err)
		}
		scope, org := "organization", "orga"
		if _, _, err := r.s.Update(ctx, tg.ID, integrations.Input{ScopeType: &scope, ScopeID: &org}); err != nil {
			t.Fatal(err)
		}
		if _, ev, err := r.s.Delivery(ctx, id); err != nil || ev.Device != nil || len(ev.Data) != 0 || ev.Subject != "" {
			t.Errorf("limited to A the log still shows %+v (%v)", ev, err)
		}
		if _, err := r.s.Redeliver(ctx, id); err != nil {
			t.Fatal(err)
		}
		r.settle()
		if n := len(h.all()); n != 1 {
			t.Errorf("%d messages after sending it again, want the first one only", n)
		}
	})
}

// A limit set while alerts wait counts for them: a single one the service
// refused at first, and the ones that wait for a list.
func TestALimitSetMeanwhileCountsForWhatWaits(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		r := newCollectRig(t, db)
		ctx := context.Background()
		h := newHook(t, 503)
		tg := r.channel(h, KindSlack, "")
		// more than one list names: what isn't named has to be counted right
		for i := 0; i < 50; i++ {
			r.raise("1", fmt.Sprintf("dev-%c-%02d", "ab"[i%2], i/2))
		}
		r.settle()
		scope, id := "organization", "orga"
		if _, _, err := r.s.Update(ctx, tg.ID, integrations.Input{ScopeType: &scope, ScopeID: &id}); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		h.status, h.bodies = 200, nil
		h.mu.Unlock()
		r.pass(time.Hour)
		r.settle()
		got := h.all()
		lists := 0
		for _, body := range got {
			if strings.Contains(body, "dev-b-") {
				t.Errorf("the channel, limited to A now, still gets %s", body)
			}
			if strings.Contains(body, "More alerts of Rule 1: 20") && strings.Count(body, `\ndev-a-`) == 20 {
				lists++
			}
		}
		if len(got) != 6 || lists != 1 {
			t.Errorf("%d messages with %d lists, want A's five single alerts and one list of its other twenty", len(got), lists)
		}
	})
}
