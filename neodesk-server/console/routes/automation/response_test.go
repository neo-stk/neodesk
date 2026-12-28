package automation_test

import (
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// A Wazuh alert rule carries response actions only when whoever saves it
// may take them; the saver becomes the account they run as, and someone
// without the permission may still switch the rule off but not change
// what it matches or switch it on.
func TestRuleActionsNeedTheirPermission(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorldWithAPI(t, db, nil, nil, fieldDevices)
		do := func(role, method, path, body string) replay.Answer {
			req := replay.Request{Role: role, Method: method, Path: path}
			if body != "" {
				req.Body = replay.Text(body)
			}
			return w.Do(req)
		}
		const isolating = `{"name":"Contain","condition_type":"wazuh_alert","severity":"critical",
			"wazuh":{"min_level":12,"actions":[{"action":"isolate","until_hours":6},{"action":"end_sessions","dry_run":true}]}}`
		if got := do("server_admin", "POST", "/api/automation/rules", isolating); got.Status != 403 || !strings.Contains(got.Body, "device.isolate") {
			t.Fatalf("a server admin saves an isolating rule: %d %s", got.Status, got.Body)
		}
		got := do("admin", "POST", "/api/automation/rules", isolating)
		if got.Status != 201 || !strings.Contains(got.Body, `"actions":[{"action":"isolate","until_hours":6},{"action":"end_sessions","dry_run":true}],"actions_by":"`) {
			t.Fatalf("an admin saves it: %d %s", got.Status, got.Body)
		}
		if rows := w.Rows("SELECT actions_by FROM alert_rule_wazuh", nil); rows == `[{"actions_by":""}]` {
			t.Fatalf("no account kept for the actions: %s", rows)
		}
		if got := do("server_admin", "PATCH", "/api/automation/rules/1", `{"enabled":false}`); got.Status != 200 {
			t.Fatalf("a server admin switches it off: %d %s", got.Status, got.Body)
		}
		for _, body := range []string{`{"enabled":true}`, `{"wazuh":{"min_level":3}}`, `{"cooldown_seconds":1}`, `{"severity":"info"}`,
			`{"scope_device_id":"D1"}`} {
			if got := do("server_admin", "PATCH", "/api/automation/rules/1", body); got.Status != 403 || !strings.Contains(got.Body, "device.isolate") {
				t.Fatalf("a server admin with %s: %d %s", body, got.Status, got.Body)
			}
		}
		if got := do("server_admin", "PATCH", "/api/automation/rules/1", `{"name":"Contain hosts","description":"x"}`); got.Status != 200 {
			t.Fatalf("a server admin renames it: %d %s", got.Status, got.Body)
		}
		// Resuming a paused rule with actions needs their permissions too
		if got := do("admin", "POST", "/api/automation/rules/1/pause", `{"minutes":60}`); got.Status != 200 {
			t.Fatalf("pause: %d %s", got.Status, got.Body)
		}
		if got := do("server_admin", "DELETE", "/api/automation/rules/1/pause", ""); got.Status != 403 || !strings.Contains(got.Body, "device.isolate") {
			t.Fatalf("a server admin resumes it: %d %s", got.Status, got.Body)
		}
		if got := do("admin", "DELETE", "/api/automation/rules/1/pause", ""); got.Status != 200 {
			t.Fatalf("an admin resumes it: %d %s", got.Status, got.Body)
		}
		// A block carries an end like an isolation
		if got := do("admin", "POST", "/api/automation/rules",
			`{"name":"Block","condition_type":"wazuh_alert","wazuh":{"actions":[{"action":"block_sessions","until_hours":6}]}}`); got.Status != 201 {
			t.Fatalf("a block with an end: %d %s", got.Status, got.Body)
		}
		for _, body := range []string{
			`{"name":"R","condition_type":"wazuh_alert","wazuh":{"actions":[{"action":"reboot"}]}}`,
			`{"name":"R","condition_type":"wazuh_alert","wazuh":{"actions":[{"action":"isolate","until_hours":48}]}}`,
			`{"name":"R","condition_type":"wazuh_alert","wazuh":{"actions":[{"action":"lock_screen","until_hours":2}]}}`,
			`{"name":"R","condition_type":"wazuh_alert","wazuh":{"actions":[{"action":"lock_screen"},{"action":"lock_screen"}]}}`,
		} {
			if got := do("admin", "POST", "/api/automation/rules", body); got.Status != 400 || !strings.Contains(got.Body, "Invalid wazuh.actions") {
				t.Errorf("%s: %d %s", body, got.Status, got.Body)
			}
		}
	})
}

// The fence: off by default, switched on only with confirm and by an
// account that may isolate, caps from 1 to 1000; anyone with
// server.config may switch it off.
func TestResponseFenceRoute(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		// the log is the signal server's table in the shared database
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		storetest.OneConnection(t, db)
		w := replay.NewWorldWithAPI(t, db, nil, nil, fieldDevices)
		do := func(role, method, path, body string) replay.Answer {
			req := replay.Request{Role: role, Method: method, Path: path}
			if body != "" {
				req.Body = replay.Text(body)
			}
			return w.Do(req)
		}
		if got := do("admin", "GET", "/api/automation/response", ""); got.Status != 200 ||
			!strings.Contains(got.Body, `"fence":{"auto_isolate":false,"per_hour_count":50,"per_org_hour_count":10,"per_source_hour_count":5,"actions_per_hour_count":300,"actions_per_org_hour_count":60,"actions_per_source_hour_count":20,"ban_failed_signins":false,"ban_minutes":60,"ban_file_mode":false},"entries":[]`) {
			t.Fatalf("default: %d %s", got.Status, got.Body)
		}
		// A cap saved for the installation alone holds per organization, also
		// after a change of something else
		if _, err := db.Exec(t.Context(), `INSERT INTO settings (key, value) VALUES ('response_auto_isolate_per_hour', '4'), ('response_auto_isolate_per_source_hour', '3')`); err != nil {
			t.Fatal(err)
		}
		for _, c := range [][2]string{{"GET", "/api/automation/response"}, {"PUT", "/api/automation/response/fence"}} {
			body := map[string]string{"PUT": `{"auto_isolate":false}`}[c[0]]
			if got := do("admin", c[0], c[1], body); got.Status != 200 || !strings.Contains(got.Body, `"per_hour_count":20,"per_org_hour_count":4,"per_source_hour_count":3,`) {
				t.Fatalf("%s %s: %d %s", c[0], c[1], got.Status, got.Body)
			}
		}
		if _, err := db.Exec(t.Context(), `DELETE FROM settings WHERE key LIKE 'response_auto_isolate%'`); err != nil {
			t.Fatal(err)
		}
		if got := do("admin", "PUT", "/api/automation/response/fence", `{"auto_isolate":true}`); got.Status != 400 || !strings.Contains(got.Body, "confirm") {
			t.Fatalf("on without confirm: %d %s", got.Status, got.Body)
		}
		if got := do("server_admin", "PUT", "/api/automation/response/fence", `{"auto_isolate":true,"confirm":true}`); got.Status != 403 {
			t.Fatalf("on by a server admin: %d %s", got.Status, got.Body)
		}
		if got := do("admin", "PUT", "/api/automation/response/fence", `{"per_hour_count":0}`); got.Status != 400 {
			t.Fatalf("a cap of 0: %d %s", got.Status, got.Body)
		}
		got := do("admin", "PUT", "/api/automation/response/fence", `{"auto_isolate":true,"confirm":true,"per_hour_count":4,"per_source_hour_count":2}`)
		if got.Status != 200 || !strings.Contains(got.Body, `"fence":{"auto_isolate":true,"per_hour_count":4,"per_org_hour_count":4,"per_source_hour_count":2,"actions_per_hour_count":300`) {
			t.Fatalf("on: %d %s", got.Status, got.Body)
		}
		if got := do("server_admin", "PUT", "/api/automation/response/fence", `{"per_hour_count":8}`); got.Status != 403 {
			t.Fatalf("a server admin raises the cap: %d %s", got.Status, got.Body)
		}
		// The ban after many failed sign-ins: off by default, 5 to 10080 minutes
		if got := do("admin", "PUT", "/api/automation/response/fence", `{"ban_minutes":2}`); got.Status != 400 {
			t.Fatalf("a ban of 2 minutes: %d %s", got.Status, got.Body)
		}
		// in the console's language
		german := w.Do(replay.Request{Role: "admin", Method: "PUT", Path: "/api/automation/response/fence", Body: replay.Text(`{"ban_minutes":2}`),
			Headers: map[string]string{"Accept-Language": "de"}})
		if german.Status != 400 || !strings.Contains(german.Body, "Ungültiger Wert für ban_minutes") {
			t.Fatalf("a ban of 2 minutes in German: %d %s", german.Status, german.Body)
		}
		// Switching it on needs device.isolate and confirm, which says what a
		// ban cuts
		if got := do("server_admin", "PUT", "/api/automation/response/fence", `{"ban_failed_signins":true,"confirm":true}`); got.Status != 403 ||
			!strings.Contains(got.Body, "device.isolate") {
			t.Fatalf("the ban on by a server admin: %d %s", got.Status, got.Body)
		}
		if got := do("admin", "PUT", "/api/automation/response/fence", `{"ban_failed_signins":true,"ban_minutes":30}`); got.Status != 400 ||
			!strings.Contains(got.Body, "NeoDesk Desktop behind the address") {
			t.Fatalf("the ban on without confirm: %d %s", got.Status, got.Body)
		}
		if got := do("admin", "PUT", "/api/automation/response/fence", `{"ban_failed_signins":true,"ban_minutes":30,"confirm":true}`); got.Status != 200 ||
			!strings.Contains(got.Body, `"ban_failed_signins":true,"ban_minutes":30`) {
			t.Fatalf("the ban on: %d %s", got.Status, got.Body)
		}
		if got := do("server_admin", "PUT", "/api/automation/response/fence", `{"ban_minutes":60}`); got.Status != 403 {
			t.Fatalf("a server admin changes the ban's length: %d %s", got.Status, got.Body)
		}
		if got := do("server_admin", "PUT", "/api/automation/response/fence", `{"auto_isolate":false}`); got.Status != 200 {
			t.Fatalf("off by a server admin: %d %s", got.Status, got.Body)
		}
		if rows := w.Rows("SELECT value FROM settings WHERE key = 'response_auto_isolate'", nil); rows != `[{"value":"false"}]` {
			t.Fatalf("stored %s", rows)
		}
		// Changing a cap needs device.isolate while the fence is off too,
		// lowering it included
		for _, body := range []string{`{"per_hour_count":2}`, `{"per_source_hour_count":1}`, `{"actions_per_hour_count":100}`,
			`{"actions_per_source_hour_count":5}`} {
			if got := do("server_admin", "PUT", "/api/automation/response/fence", body); got.Status != 403 || !strings.Contains(got.Body, "device.isolate") {
				t.Fatalf("a server admin with %s while off: %d %s", body, got.Status, got.Body)
			}
		}
		if got := do("admin", "PUT", "/api/automation/response/fence", `{"actions_per_hour_count":30,"actions_per_source_hour_count":40}`); got.Status != 400 {
			t.Fatalf("a source cap over the installation's: %d %s", got.Status, got.Body)
		}
		got = do("admin", "PUT", "/api/automation/response/fence", `{"actions_per_hour_count":30,"actions_per_source_hour_count":3}`)
		if got.Status != 200 || !strings.Contains(got.Body, `"actions_per_hour_count":30,"actions_per_org_hour_count":30,"actions_per_source_hour_count":3,`) {
			t.Fatalf("the actions' caps: %d %s", got.Status, got.Body)
		}
		// The cap per organization: at most the installation's
		if got := do("admin", "PUT", "/api/automation/response/fence", `{"actions_per_org_hour_count":31}`); got.Status != 400 ||
			!strings.Contains(got.Body, "actions_per_org_hour_count") {
			t.Fatalf("an organization's cap over the installation's: %d %s", got.Status, got.Body)
		}
		got = do("admin", "PUT", "/api/automation/response/fence", `{"actions_per_org_hour_count":12}`)
		if got.Status != 200 || !strings.Contains(got.Body, `"actions_per_hour_count":30,"actions_per_org_hour_count":12,"actions_per_source_hour_count":3,`) {
			t.Fatalf("an organization's cap: %d %s", got.Status, got.Body)
		}
		// Switching on needs confirm, and holds the stored caps
		if got := do("admin", "PUT", "/api/automation/response/fence", `{"auto_isolate":true}`); got.Status != 400 || !strings.Contains(got.Body, "4") {
			t.Fatalf("on without confirm names the caps: %d %s", got.Status, got.Body)
		}
		if got := do("admin", "GET", "/api/automation/response?outcome=lifted", ""); got.Status != 200 {
			t.Fatalf("the lifted entries: %d %s", got.Status, got.Body)
		}
		if _, err := db.Exec(t.Context(), `INSERT INTO device_response_auto (created_at, device_id, kind, source, source_name, account, alert, outcome, reason, until)
			VALUES ('2026-12-08T05:00:00Z', 'D1', 'isolate', 'rule:1', 'Contain', 'alice', 'alert #4', 'dry_run', '', '2026-12-08T09:00:00Z')`); err != nil {
			t.Fatal(err)
		}
		got = do("admin", "GET", "/api/automation/response?outcome=dry_run", "")
		if !strings.Contains(got.Body, `"device_id":"D1","action":"isolate","source":"rule:1","source_name":"Contain","account":"alice","alert":"alert #4","outcome":"dry_run","reason":"","action_id":"","until":"2026-12-08T09:00:00.000Z"`) {
			t.Fatalf("log: %s", got.Body)
		}
	})
}

// A fence that can't be read is neither changed nor shown as off, and a
// change stores only what it changes.
func TestResponseFenceThatCannotBeRead(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := replay.NewWorldWithAPI(t, db, nil, nil, fieldDevices)
		put := func() replay.Answer {
			return w.Do(replay.Request{Role: "admin", Method: "PUT", Path: "/api/automation/response/fence", Body: replay.Text(`{"ban_minutes":30}`)})
		}
		// A settings table whose value may be missing: the row without one
		// can be written, not read
		for _, q := range []string{
			`ALTER TABLE settings RENAME TO settings_before`,
			`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`,
			`INSERT INTO settings (key) VALUES ('response_auto_isolate')`,
		} {
			if _, err := db.Exec(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
		const stored = "SELECT key, value FROM settings WHERE key LIKE 'response_%' ORDER BY key"
		if got := put(); got.Status != 500 {
			t.Errorf("a change: %d %s, want 500", got.Status, got.Body)
		}
		if rows := w.Rows(stored, nil); rows != `[{"key":"response_auto_isolate","value":null}]` {
			t.Errorf("stored %s", rows)
		}
		if got := w.Do(replay.Request{Role: "admin", Method: "GET", Path: "/api/automation/response"}); got.Status != 500 {
			t.Errorf("the fence shown: %d %s, want 500", got.Status, got.Body)
		}
		if _, err := db.Exec(t.Context(), `UPDATE settings SET value = 'true' WHERE key = 'response_auto_isolate'`); err != nil {
			t.Fatal(err)
		}
		if got := put(); got.Status != 200 || !strings.Contains(got.Body, `"auto_isolate":true`) {
			t.Errorf("a change after that: %d %s", got.Status, got.Body)
		}
		if rows := w.Rows(stored, nil); rows != `[{"key":"response_auto_isolate","value":"true"},{"key":"response_ban_minutes","value":"30"}]` {
			t.Errorf("stored %s", rows)
		}
	})
}
