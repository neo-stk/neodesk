package automation_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// Changing a rule and acknowledging an alert write an audit entry, as
// creating and deleting a rule do. An acknowledgement that changes nothing
// (the alert was acknowledged already) writes none, and neither does a
// refused change.
func TestRuleChangeAndAcknowledgementAreAudited(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		seedOne(t, db)
		w := replay.NewWorld(t, db, nil)
		const audit = "SELECT action, details FROM audit_log WHERE action LIKE 'alert%' ORDER BY id"

		if got := w.Do(replay.Request{Role: "admin", Method: "PATCH", Path: "/api/automation/rules/1", Body: replay.Text(`{"severity":"loud"}`)}); got.Status != 400 {
			t.Fatalf("a refused change: %d %s", got.Status, got.Body)
		}
		if got := w.Rows(audit, nil); got != "[]" {
			t.Errorf("audit after a refused change: %s", got)
		}
		if got := w.Do(replay.Request{Role: "admin", Method: "PATCH", Path: "/api/automation/rules/1", Body: replay.Text(`{"name":"renamed","enabled":false,"cooldown_seconds":600}`)}); got.Status != 200 {
			t.Fatalf("change: %d %s", got.Status, got.Body)
		}
		want := `[{"action":"alert_rule_changed","details":"Rule #1: renamed, changed name, cooldown_seconds, enabled"}]`
		if got := w.Rows(audit, nil); got != want {
			t.Errorf("audit after the change: %s, want %s", got, want)
		}

		// The rule sheet sends every field on each save: only what changed is named
		if got := w.Do(replay.Request{Role: "admin", Method: "PATCH", Path: "/api/automation/rules/1", Body: replay.Text(`{"name":"renamed","enabled":false,"cooldown_seconds":600,"severity":"critical"}`)}); got.Status != 200 {
			t.Fatalf("second change: %d %s", got.Status, got.Body)
		}
		if got := w.Do(replay.Request{Role: "admin", Method: "PATCH", Path: "/api/automation/rules/1", Body: replay.Text(`{"name":"renamed","enabled":false}`)}); got.Status != 200 {
			t.Fatalf("a save without a change: %d %s", got.Status, got.Body)
		}
		want = `[{"action":"alert_rule_changed","details":"Rule #1: renamed, changed name, cooldown_seconds, enabled"},` +
			`{"action":"alert_rule_changed","details":"Rule #1: renamed, changed severity"}]`
		if got := w.Rows(audit, nil); got != want {
			t.Errorf("audit after saving again: %s, want %s", got, want)
		}

		for i := 0; i < 2; i++ {
			if got := w.Do(replay.Request{Role: "admin", Method: "POST", Path: "/api/automation/alerts/1/ack", Body: replay.Text(`{}`)}); got.Status != 200 {
				t.Fatalf("acknowledge: %d %s", got.Status, got.Body)
			}
		}
		want = `[{"action":"alert_rule_changed","details":"Rule #1: renamed, changed name, cooldown_seconds, enabled"},` +
			`{"action":"alert_rule_changed","details":"Rule #1: renamed, changed severity"},` +
			`{"action":"alert_acknowledged","details":"Alert #1 of rule renamed, device D1"}]`
		if got := w.Rows(audit, nil); got != want {
			t.Errorf("audit after acknowledging twice: %s, want %s", got, want)
		}
	})
}

// Acknowledging an alert raised from Wazuh keeps its source: the audit
// entry (audit_refs.source) and the alert.acknowledged event carry wazuh,
// so the Wazuh event target never gets them back. An alert of NeoDesk's
// own is acknowledged without a source.
func TestAcknowledgingAWazuhAlertKeepsItsSource(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		seedOne(t, db)
		if _, err := db.Exec(context.Background(), `INSERT INTO alert_history (rule_id, device_id, message, triggered_at, source, external_id)
			VALUES (1, 'D1', 'from wazuh', '2019-03-04T08:00:00.000Z', 'wazuh', 'wazuh|c|001|m|1')`); err != nil {
			t.Fatal(err)
		}
		w := replay.NewWorld(t, db, nil)
		for _, id := range []string{"1", "2"} {
			if got := w.Do(replay.Request{Role: "admin", Method: "POST", Path: "/api/automation/alerts/" + id + "/ack", Body: replay.Text(`{}`)}); got.Status != 200 {
				t.Fatalf("acknowledge %s: %d %s", id, got.Status, got.Body)
			}
		}
		want := `[{"details":"Alert #1 of rule first, device D1","source":""},{"details":"Alert #2 of rule first, device D1","source":"wazuh"}]`
		if got := w.Rows(`SELECT l.details, COALESCE(r.source, '') AS source FROM audit_log l LEFT JOIN audit_refs r ON r.seq = l.chain_seq
			WHERE l.action = 'alert_acknowledged' ORDER BY l.id`, nil); got != want {
			t.Errorf("audit entries %s, want %s", got, want)
		}
		rows, err := db.Query(context.Background(), `SELECT body FROM integration_events WHERE type = 'alert.acknowledged'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		sources := map[string]string{}
		for rows.Next() {
			var body string
			_ = rows.Scan(&body)
			var ev struct {
				Source string         `json:"source"`
				Data   map[string]any `json:"data"`
			}
			_ = json.Unmarshal([]byte(body), &ev)
			sources[fmt.Sprint(ev.Data["alert_id"])] = ev.Source
		}
		if len(sources) != 2 || sources["1"] != "" || sources["2"] != "wazuh" {
			t.Errorf("events' sources %v", sources)
		}
	})
}
