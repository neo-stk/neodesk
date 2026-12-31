package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
)

// TestDataProtectionOnTheComputersPorts: the apps read their Data protection
// rules and report events where they send their other calls (#1464): at the
// server's API port and at the client API port, which callers from other
// computers get there. Both answer as the console's own port: the rules that
// are on and for the token's computer, and an event of that computer.
func TestDataProtectionOnTheComputersPorts(t *testing.T) {
	w, front, apiSrv := computerChatWorld(t, func(c *consoleconfig.Config) { c.ClientAPIProxy = true })
	db := w.s.Deps().Store
	ctx := context.Background()
	on, off := db.Pick("1", "true"), db.Pick("0", "false")
	for _, q := range []string{
		`INSERT INTO dlp_policies (id, name, policy_type, action, scope, enabled, rules) VALUES (1, 'everywhere', 'usb', 'block', 'all', ` + on + `, '[{"type":"usb"}]')`,
		`INSERT INTO dlp_policies (id, name, policy_type, action, scope, enabled, rules) VALUES (2, 'mine', 'file', 'log', '` + otherDevice + `, ` + chatDevice + `', ` + on + `, '[]')`,
		`INSERT INTO dlp_policies (id, name, policy_type, action, scope, enabled, rules) VALUES (3, 'another computer', 'usb', 'block', '` + otherDevice + `', ` + on + `, '[]')`,
		`INSERT INTO dlp_policies (id, name, policy_type, action, scope, enabled, rules) VALUES (4, 'off', 'usb', 'block', 'all', ` + off + `, '[]')`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	clientAPI := httptest.NewServer(w.s.ClientAPIHandler())
	t.Cleanup(clientAPI.Close)

	const policies, events = "/api/nd/dlp-policies", "/api/nd/dlp-events"
	rules := `[{"id":1,"name":"everywhere","policy_type":"usb","action":"block","scope":"all","show_file_names":false,"rules":[{"type":"usb"}]},` +
		`{"id":2,"name":"mine","policy_type":"file","action":"log","scope":"` + otherDevice + `, ` + chatDevice + `","show_file_names":false,"rules":[]}]`
	for name, base := range map[string]string{"the API port": front.URL, "the client API port": clientAPI.URL} {
		t.Run(name, func(t *testing.T) {
			for _, c := range []struct {
				token, method, path, body string
				status                    int
				answer                    string
			}{
				{chatDeviceToken, "GET", policies, "", 200, rules},
				{chatDeviceToken, "GET", policies + "?device_id=" + chatDevice, "", 200, rules},
				{chatDeviceToken, "GET", policies + "?device_id=" + otherDevice, "", 403, `{"error":"Device ID mismatch"}`},
				{"no-such-token-0000000001", "GET", policies, "", 401, ""},
				{"no-such-token-0000000001", "POST", events, `{"event_source":"usb"}`, 401, ""},
				{chatDeviceToken, "POST", events, `{"event_source":"usb","device_id":"` + otherDevice + `"}`, 403, `{"error":"Device ID mismatch"}`},
				{chatDeviceToken, "POST", events, `{"event_type":"info"}`, 400, `{"error":"event_source is required (usb | file)"}`},
				{chatDeviceToken, "POST", events, `{"event_source":"usb","event_type":7}`, 400, `{"error":"Invalid event_type"}`},
				{chatDeviceToken, "POST", events, `{"event_source":"usb","policy_name":[]}`, 400, `{"error":"Invalid policy_name"}`},
				{chatDeviceToken, "POST", events, `{"event_source":"usb","action":true}`, 400, `{"error":"Invalid action"}`},
				{chatDeviceToken, "POST", events, `{"event_source":"usb","policy_id":99}`, 400, `{"error":"Invalid policy_id"}`},
				{chatDeviceToken, "POST", events, `{"event_source":"usb","details":"text"}`, 400, `{"error":"Invalid details"}`},
			} {
				status, answer := asComputer(t, base, c.token, c.method, c.path, c.body)
				if status != c.status || c.answer != "" && answer != c.answer {
					t.Errorf("%s %s %s: %d %s, want %d %s", c.method, c.path, c.body, status, answer, c.status, c.answer)
				}
			}

			// Nothing refused was stored, and what is stored is the token's
			// computer's, with the defaults
			for _, body := range []string{
				`{"event_source":"usb"}`,
				`{"event_source":"file","event_type":"violation","policy_id":2,"policy_name":"mine","action":"block","details":{"count":2},"device_id":"` + chatDevice + `"}`,
			} {
				if status, answer := asComputer(t, base, chatDeviceToken, "POST", events, body); status != http.StatusCreated || !strings.HasPrefix(answer, `{"ok":true,"id":`) {
					t.Errorf("POST %s: %d %s", body, status, answer)
				}
			}
			rows, err := db.Query(ctx, `SELECT device_id, event_source, event_type, COALESCE(policy_id, 0), policy_name, action FROM dlp_events ORDER BY id`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var got []string
			for rows.Next() {
				var device, source, kind, policy, policyName, action string
				if err := rows.Scan(&device, &source, &kind, &policy, &policyName, &action); err != nil {
					t.Fatal(err)
				}
				got = append(got, strings.Join([]string{device, source, kind, policy, policyName, action}, "|"))
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			want := chatDevice + "|usb|info|0||log\n" + chatDevice + "|file|violation|2|mine|block"
			if strings.Join(got, "\n") != want {
				t.Errorf("the events:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
			}
			if _, err := db.Exec(ctx, `DELETE FROM dlp_events`); err != nil {
				t.Fatal(err)
			}
		})
	}

	// Which types of rule the computer applies, and the page's read of it
	const report = policies + "/report"
	for name, base := range map[string]string{"the API port": front.URL, "the client API port": clientAPI.URL} {
		for _, c := range []struct {
			token, body string
			status      int
		}{
			{chatDeviceToken, `{"types":[{"policy_type":"file","supported":true,"reason":""},{"policy_type":"usb","supported":false,"reason":"not yet"}]}`, 200},
			{chatDeviceToken, `{"types":[],"device_id":"` + otherDevice + `"}`, 403},
			{chatDeviceToken, `{"types":[{"policy_type":"usb"}]}`, 400},
			{"no-such-token-0000000001", `{"types":[]}`, 401},
		} {
			if status, answer := asComputer(t, base, c.token, "POST", report, c.body); status != c.status {
				t.Errorf("%s, a report %s: %d %s, want %d", name, c.body, status, answer, c.status)
			}
		}
	}
	read := w.agent().signIn("admin").do(http.MethodGet, "/api/dataguard/reports", "")
	for _, part := range []string{`{"device_id":"` + chatDevice + `",`, `{"policy_type":"file","supported":true,"partial":false,"reason_code":"","reason":"","since":"2`,
		`{"policy_type":"usb","supported":false,"partial":false,"reason_code":"","reason":"not yet","since":"2`, `],"updated_at":"2`} {
		if read.status != http.StatusOK || !strings.Contains(read.body, part) {
			t.Errorf("the reports: %d %s, want %s", read.status, read.body, part)
		}
	}

	// While the console is away, the API port says to ask again
	apiSrv.SetDeviceChat(nil)
	if status, answer := asComputer(t, front.URL, chatDeviceToken, "GET", policies, ""); status != http.StatusServiceUnavailable {
		t.Errorf("without the console: %d %s, want 503", status, answer)
	}
}
