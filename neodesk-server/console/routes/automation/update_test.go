package automation_test

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// A change of a rule checks what the create checks (BUGS AU4): a name
// that is blank, a severity that is none of the three and a
// condition_value of null are refused with 400 and change nothing, and
// enabled is read as on a new rule, so "false" and "0" turn a rule off.
// The old route stored a severity as it came, failed on null with 500
// and turned a rule on for every value that is true in JavaScript.
func TestUpdateChecksLikeCreate(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		seedOne(t, db)
		w := replay.NewWorld(t, db, nil)
		const columns = "SELECT id, name, enabled, severity, condition_value FROM alert_rules ORDER BY id"
		before := w.Rows(columns, nil)
		for body, want := range map[string]string{
			`{"name":""}`:                                  "Rule name is required",
			`{"name":" \t  "}`:                             "Rule name is required",
			`{"severity":"anything goes"}`:                 "Invalid severity",
			`{"severity":"Critical"}`:                      "Invalid severity",
			`{"severity":""}`:                              "Invalid severity",
			`{"severity":null}`:                            "Invalid severity",
			`{"severity":5}`:                               "Invalid severity",
			`{"severity":["info"]}`:                        "Invalid severity",
			`{"condition_value":null}`:                     "Invalid condition_value",
			`{"description":"not written","severity":"x"}`: "Invalid severity",
			`{"enabled":false,"condition_value":null}`:     "Invalid condition_value",
			`{"name":"Renamed","severity":"info","enabled":0,"condition_value":null}`: "Invalid condition_value",
		} {
			got := w.Do(replay.Request{Role: "admin", Method: "PATCH", Path: "/api/automation/rules/1", Body: replay.Text(body)})
			if got.Status != 400 || got.Body != `{"error":"`+want+`"}` {
				t.Errorf("rule 1 changed with %s: %d %s, want 400 %s", body, got.Status, got.Body, want)
			}
		}
		if after := w.Rows(columns, nil); after != before {
			t.Errorf("the refused changes changed something:\nbefore %s\n after %s", before, after)
		}

		on := db.Pick("1", "true")
		off := db.Pick("0", "false")
		for _, tt := range []struct{ enabled, stored string }{
			{`"false"`, off}, {`true`, on}, {`"0"`, off}, {`"no"`, on}, {`0`, off}, {`null`, on}, {`false`, off}, {`"False"`, on}, {`[]`, on},
		} {
			got := w.Do(replay.Request{Role: "admin", Method: "PATCH", Path: "/api/automation/rules/2", Body: replay.Text(`{"enabled":` + tt.enabled + `,"severity":"critical"}`)})
			if got.Status != 200 {
				t.Fatalf("rule 2 with enabled %s: %d %s", tt.enabled, got.Status, got.Body)
			}
			if stored, want := w.Rows("SELECT enabled, severity FROM alert_rules WHERE id = 2", nil), `[{"enabled":`+tt.stored+`,"severity":"critical"}]`; stored != want {
				t.Errorf("enabled %s: stored %s, want %s", tt.enabled, stored, want)
			}
		}
	})
}

// A cooldown of 0, or none, is the default of 300 seconds on a new rule
// and in a change, so the stored value is the one the alert engine uses;
// any other whole number is stored as it is (BUGS AE3, AU2, DECISIONS
// A73).
func TestCooldownZeroIsTheDefault(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		seedOne(t, db)
		w := replay.NewWorld(t, db, nil)
		cooldown := func(id string) string {
			t.Helper()
			return w.Rows("SELECT cooldown_secs FROM alert_rules WHERE id = "+id, nil)
		}
		for _, body := range []string{
			`{"name":"zero","condition_type":"custom","cooldown_seconds":0}`,
			`{"name":"null","condition_type":"custom","cooldown_seconds":null}`,
			`{"name":"none","condition_type":"custom"}`,
		} {
			got := w.Do(replay.Request{Role: "admin", Method: "POST", Path: "/api/automation/rules", Body: replay.Text(body)})
			if got.Status != 201 {
				t.Fatalf("create %s: %d %s", body, got.Status, got.Body)
			}
		}
		for _, id := range []string{"3", "4", "5"} {
			if got := cooldown(id); got != `[{"cooldown_secs":300}]` {
				t.Errorf("new rule %s: %s, want 300", id, got)
			}
		}
		for _, tt := range []struct{ body, stored string }{
			{`{"cooldown_seconds":60}`, "60"},
			{`{"cooldown_seconds":0}`, "300"},
			{`{"cooldown_seconds":45}`, "45"},
			{`{"cooldown_seconds":null}`, "300"},
			{`{"name":"renamed"}`, "300"},
		} {
			got := w.Do(replay.Request{Role: "admin", Method: "PATCH", Path: "/api/automation/rules/1", Body: replay.Text(tt.body)})
			if got.Status != 200 {
				t.Fatalf("change %s: %d %s", tt.body, got.Status, got.Body)
			}
			if stored := cooldown("1"); stored != `[{"cooldown_secs":`+tt.stored+`}]` {
				t.Errorf("after %s: %s, want %s", tt.body, stored, tt.stored)
			}
		}
	})
}

// Turning a rule off, and deleting it, forgets for which devices its
// condition held, so it checks each device anew when it is on again. A
// change that keeps it on, as the rule sheet sends for a new name, doesn't.
func TestTurningARuleOffForgetsWhereItHeld(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		seedOne(t, db)
		w := replay.NewWorld(t, db, nil)
		w.Exec("INSERT INTO alert_over (rule_id, device_id, condition, since_ms) VALUES (1, 'D1', 'c', 1), (2, 'D1', 'c', 1)", nil)
		left := func(want string) {
			t.Helper()
			if got := w.Rows("SELECT rule_id FROM alert_over ORDER BY rule_id", nil); got != want {
				t.Errorf("left %s, want %s", got, want)
			}
		}
		for _, step := range []struct{ method, path, body, want string }{
			{"PATCH", "/api/automation/rules/1", `{"name":"Other","enabled":true}`, `[{"rule_id":1},{"rule_id":2}]`},
			{"PATCH", "/api/automation/rules/1", `{"enabled":false}`, `[{"rule_id":2}]`},
			{"DELETE", "/api/automation/rules/2", ``, `[]`},
		} {
			req := replay.Request{Role: "admin", Method: step.method, Path: step.path}
			if step.body != "" {
				req.Body = replay.Text(step.body)
			}
			if got := w.Do(req); got.Status != 200 {
				t.Fatalf("%s %s: %d %s", step.method, step.path, got.Status, got.Body)
			}
			left(step.want)
		}
	})
}

// A rule on idle time takes "greater than" and ten minutes or more. One
// stored with another condition keeps it while the rest of it is changed.
func TestIdleRulesTakeTenMinutesOrMore(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorld(t, db, nil)
		do := func(method, path, body string) (int, string) {
			got := w.Do(replay.Request{Role: "admin", Method: method, Path: "/api/automation/rules" + path, Body: replay.Text(body)})
			return got.Status, got.Body
		}
		for condition, want := range map[string]int{
			`,"condition_value":600`:                      201,
			`,"condition_op":"gt","condition_value":7200`: 201,
			`,"condition_op":"gt","condition_value":599`:  400,
			`,"condition_op":"gte","condition_value":600`: 400,
			`,"condition_op":"lt","condition_value":7200`: 400,
			``: 400,
		} {
			if got, body := do("POST", "", `{"name":"Idle","condition_type":"idle_duration"`+condition+`}`); got != want {
				t.Errorf("a new rule with %q: %d %s, want %d", condition, got, body, want)
			}
		}
		if _, err := db.Exec(context.Background(), `INSERT INTO alert_rules (id, name, condition_type, condition_op, condition_value) VALUES (71, 'Back', 'idle_duration', 'lt', 120), (72, 'CPU', 'cpu_usage', 'lt', 120)`); err != nil {
			t.Fatal(err)
		}
		for _, tt := range []struct {
			id, body string
			want     int
		}{
			{"71", `{"name":"Back again"}`, 200},
			{"71", `{"name":"Back","condition_type":"idle_duration","condition_op":"lt","condition_value":120}`, 200},
			{"71", `{"condition_value":60}`, 400},
			{"71", `{"condition_op":"gt"}`, 400},
			{"72", `{"condition_type":"idle_duration"}`, 400},
			{"71", `{"condition_op":"gt","condition_value":900}`, 200},
			{"71", `{"condition_op":"lt"}`, 400},
		} {
			if got, body := do("PATCH", "/"+tt.id, tt.body); got != tt.want {
				t.Errorf("rule %s with %s: %d %s, want %d", tt.id, tt.body, got, body, tt.want)
			}
		}
	})
}
