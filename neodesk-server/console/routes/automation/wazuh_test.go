package automation_test

import (
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// A Wazuh alert rule takes its member wazuh: answered with the rule,
// min_level kept as condition_value with gte, a member left out kept on
// a change, refused when malformed or on a rule of another type; turning
// it into another type drops the member. An alert raised from Wazuh is
// listed with source, external_id and org_id; the others keep their old
// answer.
func TestWazuhRuleRoutes(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorldWithAPI(t, db, nil, nil, fieldDevices)
		do := func(method, path, body string) replay.Answer {
			req := replay.Request{Role: "admin", Method: method, Path: path}
			if body != "" {
				req.Body = replay.Text(body)
			}
			return w.Do(req)
		}
		got := do("POST", "/api/automation/rules", `{"name":"SSH","condition_type":"wazuh_alert","condition_value":3,"severity":"critical",
			"wazuh":{"min_level":10,"groups":["sshd","sshd"],"mitre_ids":["T1110"],"unlinked":true,"open_ticket":true}}`)
		if got.Status != 201 || !strings.Contains(got.Body, `"condition_op":"gte"`) || !strings.Contains(got.Body, `"condition_value":10`) ||
			!strings.Contains(got.Body, `"wazuh":{"min_level":10,"groups":["sshd"],"rule_ids":[],"mitre_ids":["T1110"],"devices":"","connection_id":"","unlinked":true,"neodesk_events":false,"open_ticket":true,"brake_per_hour_count":60}`) {
			t.Fatalf("new rule: %d %s", got.Status, got.Body)
		}
		got = do("PATCH", "/api/automation/rules/1", `{"wazuh":{"min_level":12,"rule_ids":["5763"],"brake_per_hour_count":20}}`)
		if got.Status != 200 {
			t.Fatalf("change: %d %s", got.Status, got.Body)
		}
		got = do("GET", "/api/automation/rules/1", "")
		if !strings.Contains(got.Body, `"condition_value":12`) || !strings.Contains(got.Body, `"min_level":12,"groups":["sshd"],"rule_ids":["5763"]`) ||
			!strings.Contains(got.Body, `"open_ticket":true,"brake_per_hour_count":20`) {
			t.Fatalf("after the change: %s", got.Body)
		}
		if list := do("GET", "/api/automation/rules", ""); !strings.Contains(list.Body, `"rule_ids":["5763"]`) {
			t.Errorf("list: %s", list.Body)
		}
		for _, c := range []struct{ method, path, body string }{
			{"POST", "/api/automation/rules", `{"name":"R","condition_type":"wazuh_alert","wazuh":{"min_level":17}}`},
			{"POST", "/api/automation/rules", `{"name":"R","condition_type":"wazuh_alert","wazuh":{"groups":["has space"]}}`},
			{"POST", "/api/automation/rules", `{"name":"R","condition_type":"wazuh_alert","wazuh":{"mitre_ids":["X1"]}}`},
			{"POST", "/api/automation/rules", `{"name":"R","condition_type":"wazuh_alert","wazuh":{"unknown":1}}`},
			{"POST", "/api/automation/rules", `{"name":"R","condition_type":"wazuh_alert","wazuh":[1]}`},
			{"POST", "/api/automation/rules", `{"name":"R","condition_type":"cpu_usage","wazuh":{}}`},
			{"PATCH", "/api/automation/rules/1", `{"wazuh":{"rule_ids":["abc"]}}`},
			{"PATCH", "/api/automation/rules/1", `{"wazuh":{"brake_per_hour_count":0}}`},
			{"POST", "/api/automation/rules", `{"name":"R","condition_type":"wazuh_alert","wazuh":{"brake_per_hour_count":10001}}`},
		} {
			if got := do(c.method, c.path, c.body); got.Status != 400 || !strings.Contains(got.Body, "Invalid wazuh") {
				t.Errorf("%s: %d %s", c.body, got.Status, got.Body)
			}
		}
		if rows := w.Rows("SELECT COUNT(*) AS n FROM alert_rules", nil); rows != `[{"n":1}]` {
			t.Errorf("refused rules were stored: %s", rows)
		}

		// alert_history: one alert of NeoDesk's own rule, one from Wazuh
		for _, q := range []string{
			`INSERT INTO alert_history (rule_id, device_id, severity, message, triggered_at) VALUES (1, 'D1', 'warning', 'own', '2026-12-01T00:00:00.000Z')`,
			`INSERT INTO alert_history (rule_id, device_id, severity, message, triggered_at, source, external_id, org_id) VALUES (1, 'D2', 'critical', 'wazuh', '2026-12-01T00:00:01.000Z', 'wazuh', 'wazuh|c|001|m|1.1', 'acme')`,
		} {
			if _, err := db.Exec(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
		got = do("GET", "/api/automation/alerts", "")
		if !strings.Contains(got.Body, `"source":"wazuh","external_id":"wazuh|c|001|m|1.1","org_id":"acme"`) || strings.Count(got.Body, `"source"`) != 1 {
			t.Errorf("alerts: %s", got.Body)
		}

		// Another type: the member goes
		if got := do("PATCH", "/api/automation/rules/1", `{"condition_type":"custom"}`); got.Status != 200 {
			t.Fatalf("to custom: %d %s", got.Status, got.Body)
		}
		if rows := w.Rows("SELECT COUNT(*) AS n FROM alert_rule_wazuh", nil); rows != `[{"n":0}]` {
			t.Errorf("the Wazuh part stayed: %s", rows)
		}
		if got := do("GET", "/api/automation/rules/1", ""); strings.Contains(got.Body, `"wazuh"`) {
			t.Errorf("a custom rule answers wazuh: %s", got.Body)
		}
	})
}

// A rule the brake paused has a pause with no end: the rules list says
// paused_by brake with pause_ends_at null, and the paused rules list it
// with ends_at null, until a person resumes it.
func TestBrakePauseShowsWithoutAnEnd(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorldWithAPI(t, db, nil, nil, fieldDevices)
		do := func(method, path string) replay.Answer {
			return w.Do(replay.Request{Role: "admin", Method: method, Path: path})
		}
		if got := w.Do(replay.Request{Role: "admin", Method: "POST", Path: "/api/automation/rules",
			Body: replay.Text(`{"name":"SSH","condition_type":"wazuh_alert","wazuh":{"min_level":10}}`)}); got.Status != 201 {
			t.Fatalf("rule: %d %s", got.Status, got.Body)
		}
		if _, err := db.Exec(t.Context(), `INSERT INTO maintenance_snoozes (id, rule_id, device_id, until_ms, created_by, created_by_id, created_ms)
			VALUES ('sz_brake_1', 1, '', 0, 'brake', 0, 1)`); err != nil {
			t.Fatal(err)
		}
		if got := do("GET", "/api/automation/rules"); !strings.Contains(got.Body, `"pause_ends_at":null,"paused_by":"brake"`) {
			t.Fatalf("rules: %s", got.Body)
		}
		if got := do("GET", "/api/automation/snoozes"); !strings.Contains(got.Body, `"ends_at":null`) || !strings.Contains(got.Body, `"created_by":"brake"`) {
			t.Fatalf("snoozes: %s", got.Body)
		}
		if got := do("DELETE", "/api/automation/rules/1/pause"); got.Status != 200 {
			t.Fatalf("resume: %d %s", got.Status, got.Body)
		}
		if got := do("GET", "/api/automation/rules"); strings.Contains(got.Body, `"paused_by"`) {
			t.Fatalf("after the resume: %s", got.Body)
		}
		// Paused for one connection: the lists name it, the rule stays on for
		// the others, and the same resume ends it
		if _, err := db.Exec(t.Context(), `INSERT INTO maintenance_snoozes (id, rule_id, device_id, until_ms, created_by, created_by_id, created_ms)
			VALUES ('sz_brake_2', 1, 'wazuh|wzc_gone|devices|acme', 0, 'brake', 0, 1)`); err != nil {
			t.Fatal(err)
		}
		if got := do("GET", "/api/automation/rules"); !strings.Contains(got.Body, `"pause_ends_at":null,"paused_by":"brake","paused_for":["wzc_gone (acme)"]`) ||
			strings.Contains(got.Body, "muted_devices") {
			t.Fatalf("rules with a part paused: %s", got.Body)
		}
		if got := do("GET", "/api/automation/snoozes"); !strings.Contains(got.Body, `"device_id":""`) || !strings.Contains(got.Body, `"paused_for":"wzc_gone (acme)"`) {
			t.Fatalf("snoozes with a part paused: %s", got.Body)
		}
		if got := do("DELETE", "/api/automation/rules/1/pause"); got.Status != 200 {
			t.Fatalf("resume of a part: %d %s", got.Status, got.Body)
		}
		if got := do("GET", "/api/automation/rules"); strings.Contains(got.Body, `"paused_by"`) {
			t.Fatalf("after the resume of a part: %s", got.Body)
		}
	})
}
