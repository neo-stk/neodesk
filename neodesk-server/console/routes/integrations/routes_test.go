package integrations_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	core "github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func data(t *testing.T, res routetest.Answer, into any) {
	t.Helper()
	if res.Status != http.StatusOK {
		t.Fatalf("status %d: %s", res.Status, res.Body)
	}
	var out struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil || !out.Success {
		t.Fatalf("answer %s (%v)", res.Body, err)
	}
	if into != nil {
		if err := json.Unmarshal(out.Data, into); err != nil {
			t.Fatalf("data %s: %v", out.Data, err)
		}
	}
}

type view struct {
	ID      string            `json:"id"`
	Kind    string            `json:"kind"`
	Name    string            `json:"name"`
	URL     string            `json:"url"`
	Events  []string          `json:"events"`
	Enabled bool              `json:"enabled"`
	Secret  string            `json:"secret"`
	Headers map[string]string `json:"headers"`
	Notice  string            `json:"notice"`
}

// Webhooks are server settings: only an account with server.config sees
// or changes them. Secrets and header values come back masked, except
// the new secret in the answer that made it; sending the mask keeps them.
// Every change writes an audit entry that holds no secret.
func TestWebhooksNeedServerConfigAndKeepSecretsMasked(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		for _, role := range []string{"viewer", "operator"} {
			if res := w.As(role).Do("GET", "/api/integrations/targets", ""); res.Status != http.StatusForbidden {
				t.Errorf("%s lists webhooks: %d", role, res.Status)
			}
			if res := w.As(role).Do("POST", "/api/integrations/targets", `{"kind":"webhook"}`); res.Status != http.StatusForbidden {
				t.Errorf("%s creates a webhook: %d", role, res.Status)
			}
		}
		a := w.As("admin")
		var made view
		data(t, a.Do("POST", "/api/integrations/targets", `{"kind":"webhook","name":"Ops","url":"https://hooks.example.com/in",
			"events":["alert.raised","ticket.created"],"headers":{"Authorization":"Bearer s3cr3t-token"}}`), &made)
		if !strings.HasPrefix(made.Secret, "whsec_") || made.Headers["Authorization"] != core.Mask {
			t.Fatalf("created: %+v", made)
		}
		var got view
		data(t, a.Do("GET", "/api/integrations/targets/"+made.ID, ""), &got)
		if got.Secret != core.Mask || got.Headers["Authorization"] != core.Mask || got.URL != "https://hooks.example.com/in" {
			t.Fatalf("read back: %+v", got)
		}
		data(t, a.Do("PATCH", "/api/integrations/targets/"+made.ID, `{"name":"Ops 2","secret":"********","headers":{"Authorization":"********","X-Team":"blue"}}`), &got)
		if got.Name != "Ops 2" || len(got.Headers) != 2 {
			t.Fatalf("changed: %+v", got)
		}
		tg, err := w.Server.Deps().Integrations.Target(t.Context(), made.ID)
		if err != nil {
			t.Fatal(err)
		}
		o, err := w.Server.Deps().Integrations.Open(tg)
		if err != nil || o.Secret != made.Secret || o.Headers["Authorization"] != "Bearer s3cr3t-token" || o.Headers["X-Team"] != "blue" {
			t.Fatalf("the mask did not keep the values: %+v %v", o, err)
		}
		var rotated struct{ Secret string }
		data(t, a.Do("POST", "/api/integrations/targets/"+made.ID+"/secret", "{}"), &rotated)
		if !strings.HasPrefix(rotated.Secret, "whsec_") || rotated.Secret == made.Secret {
			t.Fatalf("rotated: %q", rotated.Secret)
		}
		data(t, a.Do("PATCH", "/api/integrations/targets/"+made.ID, `{"enabled":false}`), nil)
		data(t, a.Do("DELETE", "/api/integrations/targets/"+made.ID, ""), nil)
		if res := a.Do("GET", "/api/integrations/targets/"+made.ID, ""); res.Status != http.StatusNotFound {
			t.Errorf("deleted webhook: %d", res.Status)
		}

		rows := strings.Join(w.AuditRows(), "\n")
		for _, action := range []string{"integration_created|", "integration_changed|", "integration_secret_rotated|", "integration_disabled|", "integration_deleted|"} {
			if !strings.Contains(rows, action) {
				t.Errorf("no %s entry in:\n%s", action, rows)
			}
		}
		for _, secret := range []string{made.Secret, rotated.Secret, "s3cr3t-token"} {
			if strings.Contains(rows, secret) {
				t.Errorf("a secret is in the audit log:\n%s", rows)
			}
		}
		// the sealed values in the table aren't the secrets either
		dump := ""
		r, _ := db.Query(t.Context(), `SELECT secret_sealed || headers_sealed FROM integration_targets`)
		for r.Next() {
			var s string
			_ = r.Scan(&s)
			dump += s
		}
		r.Close()
		if strings.Contains(dump, "s3cr3t") || strings.Contains(dump, "whsec_") {
			t.Error("secrets stored in clear")
		}
	})
}

// Header values and tokens stay with the server they were given for:
// another one needs them again, left out or masked.
func TestStoredValuesStayWithTheirServer(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		a := routetest.New(t, routetest.Options{DB: db}).As("admin")
		for _, c := range []struct {
			name, make, code string
			refused, stored  []string
		}{
			{"webhook", `{"kind":"webhook","name":"Ops","url":"https://hooks.example.com/in","events":["alert.raised"],"headers":{"Authorization":"Bearer t"}}`,
				"invalid_headers",
				[]string{`{"url":"https://other.example.com/in"}`, `{"url":"http://hooks.example.com/in"}`, `{"url":"https://hooks.example.com:8443/in"}`,
					`{"url":"https://other.example.com/in","headers":{"Authorization":"********","X-Team":"blue"}}`},
				[]string{`{"url":"https://HOOKS.example.com:443/out"}`, `{"url":"https://other.example.com/in","headers":{"Authorization":"Bearer u"}}`,
					`{"headers":{}}`, `{"url":"https://hooks.example.com/in"}`}},
			{"gotify", `{"kind":"gotify","name":"Ops","settings":{"server":"https://gotify.example.com"},"secrets":{"token":"AbC123"}}`,
				"invalid_secrets.token",
				[]string{`{"settings":{"server":"https://other.example.com"}}`, `{"settings":{"server":"https://other.example.com"},"secrets":{"token":"********"}}`},
				[]string{`{"settings":{"server":"https://gotify.example.com/push"},"secrets":{"token":"********"}}`,
					`{"settings":{"server":"https://other.example.com"},"secrets":{"token":"DeF456"}}`}},
		} {
			var made view
			data(t, a.Do("POST", "/api/integrations/targets", c.make), &made)
			for _, body := range c.refused {
				if res := a.Do("PATCH", "/api/integrations/targets/"+made.ID, body); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"`+c.code+`"`) {
					t.Errorf("%s: %s: %d %s", c.name, body, res.Status, res.Body)
				}
			}
			for _, body := range c.stored {
				if res := a.Do("PATCH", "/api/integrations/targets/"+made.ID, body); res.Status != http.StatusOK {
					t.Errorf("%s: %s: %d %s", c.name, body, res.Status, res.Body)
				}
			}
		}
	})
}

// The address rule: loopback, link-local, multicast, unspecified and the
// metadata service are refused when a webhook is saved.
func TestWebhookAddressesAreChecked(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		a := routetest.New(t, routetest.Options{DB: db}).As("admin")
		for _, url := range []string{"http://127.0.0.1:9000/x", "http://localhost/x", "http://169.254.169.254/latest", "http://[::1]/",
			"http://0.0.0.0/", "http://224.0.0.1/", "http://[fe80::1]/", "ftp://example.com/", "https://u:p@example.com/"} {
			res := a.Do("POST", "/api/integrations/targets", `{"kind":"webhook","name":"x","url":"`+url+`","events":["alert.raised"]}`)
			if res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "invalid_url") {
				t.Errorf("%s: %d %s", url, res.Status, res.Body)
			}
		}
		res := a.Do("POST", "/api/integrations/targets", `{"kind":"webhook","name":"x","url":"http://10.0.0.7:8080/hook","events":["alert.raised"]}`)
		if res.Status != http.StatusOK {
			t.Errorf("a LAN address is refused: %s", res.Body)
		}
		res = a.Do("POST", "/api/integrations/targets", `{"kind":"webhook","name":"x","url":"https://a.example/","events":["nope"]}`)
		if res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "invalid_events") {
			t.Errorf("an unknown event: %d %s", res.Status, res.Body)
		}
	})
}

// The test button sends one signed webhook.test, the delivery log shows
// it with the answer, and redeliver sends it again.
func TestTestButtonDeliveryLogAndRedeliver(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		svc := w.Server.Deps().Integrations
		svc.UseGuard(&core.Guard{AllowLoopback: true})
		var mu sync.Mutex
		var bodies []string
		var sigs []string
		rcv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(b))
			sigs = append(sigs, r.Header.Get(core.HeaderSignature))
			mu.Unlock()
			rw.WriteHeader(http.StatusAccepted)
			_, _ = rw.Write([]byte("thanks"))
		}))
		defer rcv.Close()
		a := w.As("admin")
		var made view
		data(t, a.Do("POST", "/api/integrations/targets", `{"kind":"webhook","name":"Lab","url":"`+rcv.URL+`","events":["device.offline"]}`), &made)
		var delivery map[string]any
		data(t, a.Do("POST", "/api/integrations/targets/"+made.ID+"/test", "{}"), &delivery)
		if delivery["status"] != "succeeded" || delivery["last_status"] != float64(202) || delivery["response_excerpt"] != "thanks" {
			t.Fatalf("test delivery: %v", delivery)
		}
		mu.Lock()
		if len(bodies) != 1 || !strings.Contains(bodies[0], `"type":"webhook.test"`) || !strings.HasPrefix(sigs[0], "sha256=") {
			t.Fatalf("received %v %v", bodies, sigs)
		}
		mu.Unlock()
		var log struct {
			Deliveries []map[string]any `json:"deliveries"`
		}
		data(t, a.Do("GET", "/api/integrations/targets/"+made.ID+"/deliveries", ""), &log)
		if len(log.Deliveries) != 1 || log.Deliveries[0]["id"] != delivery["id"] {
			t.Fatalf("log: %v", log)
		}
		var one struct {
			Event map[string]any `json:"event"`
		}
		data(t, a.Do("GET", "/api/integrations/deliveries/"+delivery["id"].(string), ""), &one)
		if one.Event["type"] != "webhook.test" {
			t.Fatalf("delivery event: %v", one)
		}
		data(t, a.Do("POST", "/api/integrations/deliveries/"+delivery["id"].(string)+"/redeliver", "{}"), nil)
		svc.Step(t.Context(), nil, nil)
		mu.Lock()
		n := len(bodies)
		mu.Unlock()
		if n != 2 {
			t.Fatalf("%d requests after redeliver", n)
		}
		rows := strings.Join(w.AuditRows(), "\n")
		if !strings.Contains(rows, "integration_tested|") || !strings.Contains(rows, "integration_redelivered|") {
			t.Errorf("audit:\n%s", rows)
		}
	})
}

// Ticket changes in the console reach the queue: created, commented with
// the comment and whether it is internal, changed, closed.
func TestTicketChangesAreQueued(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		a := w.As("admin")
		res := a.Do("POST", "/api/tickets", `{"title":"Printer jams","priority":"high"}`)
		if res.Status != http.StatusCreated {
			t.Fatalf("create: %d %s", res.Status, res.Body)
		}
		var made struct {
			Ticket struct {
				ID json.Number `json:"id"`
			} `json:"ticket"`
		}
		_ = json.Unmarshal([]byte(res.Body), &made)
		id := made.Ticket.ID.String()
		if r := a.Do("POST", "/api/tickets/"+id+"/comments", `{"body":"Looking at it","is_internal":true}`); r.Status != http.StatusCreated {
			t.Fatalf("comment: %d %s", r.Status, r.Body)
		}
		if r := a.Do("PATCH", "/api/tickets/"+id, `{"assigned_to":"e2e_admin"}`); r.Status != http.StatusOK {
			t.Fatalf("assign: %d %s", r.Status, r.Body)
		}
		if r := a.Do("PATCH", "/api/tickets/"+id, `{"status":"closed"}`); r.Status != http.StatusOK {
			t.Fatalf("close: %d %s", r.Status, r.Body)
		}
		rows, err := db.Query(t.Context(), `SELECT type, body FROM integration_events ORDER BY created_ms, id`)
		if err != nil {
			t.Fatal(err)
		}
		var types []string
		var bodies []map[string]any
		for rows.Next() {
			var ty, body string
			_ = rows.Scan(&ty, &body)
			var ev map[string]any
			_ = json.Unmarshal([]byte(body), &ev)
			types = append(types, ty)
			bodies = append(bodies, ev)
		}
		rows.Close()
		if strings.Join(types, ",") != "ticket.created,ticket.commented,ticket.changed,ticket.closed" {
			t.Fatalf("queued %v", types)
		}
		comment := bodies[1]["data"].(map[string]any)["comment"].(map[string]any)
		if comment["body"] != "Looking at it" || comment["internal"] != true {
			t.Errorf("comment event: %v", comment)
		}
		closed := bodies[3]["data"].(map[string]any)
		if closed["status"] != "closed" || closed["previous_status"] != "open" || closed["origin"] != "console" || closed["title"] != "Printer jams" {
			t.Errorf("closed event: %v", closed)
		}
		if link, _ := bodies[0]["link"].(string); link != "" && !strings.HasSuffix(link, "/tickets?ticket="+id) {
			t.Errorf("link %v", bodies[0]["link"])
		}
	})
}

// The channels as recipients: an alert rule's channels are read and
// replaced by an account with server.config, the change is audited, and a
// rule or channel that doesn't exist is refused. The list of channel names
// holds no settings and no secrets.
func TestRuleChannelsAndChannelNames(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		a := w.As("admin")
		for _, path := range []string{"/api/integrations/channels", "/api/integrations/rule-channels", "/api/integrations/rule-channels/1"} {
			if res := w.As("viewer").Do("GET", path, ""); res.Status != http.StatusForbidden {
				t.Errorf("viewer reads %s: %d", path, res.Status)
			}
		}
		if res := w.As("viewer").Do("PUT", "/api/integrations/rule-channels/1", `{"channels":[]}`); res.Status != http.StatusForbidden {
			t.Errorf("viewer sets a rule's channels: %d", res.Status)
		}
		var slack, quiet, hook view
		data(t, a.Do("POST", "/api/integrations/targets", `{"kind":"slack","name":"Ops","events":["alert.raised"],
			"secrets":{"webhook_url":"https://hooks.slack.example/services/T/B/s3cr3t"},"settings":{"language":"de"}}`), &slack)
		data(t, a.Do("POST", "/api/integrations/targets", `{"kind":"ntfy","name":"alarm phone","events":[],"settings":{"topic":"neodesk"}}`), &quiet)
		data(t, a.Do("POST", "/api/integrations/targets", `{"kind":"webhook","name":"Hook","url":"https://hooks.example.com/in","events":["alert.raised"]}`), &hook)

		// kind takes a list, with or without spaces after the commas
		for _, q := range []string{"slack,ntfy", "slack,%20ntfy", "%20slack%20,%20ntfy%20,"} {
			var listed struct {
				Targets []view `json:"targets"`
			}
			data(t, a.Do("GET", "/api/integrations/targets?kind="+q, ""), &listed)
			var kinds []string
			for _, tg := range listed.Targets {
				kinds = append(kinds, tg.Kind)
			}
			if len(kinds) != 2 || strings.Contains(strings.Join(kinds, ","), "webhook") {
				t.Errorf("kind=%s lists %v", q, kinds)
			}
		}

		res := a.Do("GET", "/api/integrations/channels", "")
		var names struct {
			Channels []map[string]any `json:"channels"`
		}
		data(t, res, &names)
		if len(names.Channels) != 2 || names.Channels[0]["name"] != "alarm phone" || names.Channels[1]["kind"] != "slack" {
			t.Fatalf("names: %s", res.Body)
		}
		if strings.Contains(res.Body, "s3cr3t") || strings.Contains(res.Body, "settings") || strings.Contains(res.Body, "secrets") {
			t.Errorf("the names carry more than names: %s", res.Body)
		}

		var rule struct {
			Rule struct {
				ID int `json:"id"`
			} `json:"rule"`
		}
		made := a.Do("POST", "/api/automation/rules", `{"name":"CPU high","condition_type":"cpu_usage","condition_value":90}`)
		if err := json.Unmarshal([]byte(made.Body), &rule); err != nil || rule.Rule.ID == 0 {
			t.Fatalf("rule: %d %s", made.Status, made.Body)
		}
		at := "/api/integrations/rule-channels/" + strconv.Itoa(rule.Rule.ID)
		var set struct {
			RuleID   string   `json:"rule_id"`
			Channels []string `json:"channels"`
		}
		data(t, a.Do("PUT", at, `{"channels":["`+slack.ID+`","`+quiet.ID+`"]}`), &set)
		if len(set.Channels) != 2 {
			t.Fatalf("set: %+v", set)
		}
		data(t, a.Do("GET", at, ""), &set)
		if len(set.Channels) != 2 || set.Channels[0] != quiet.ID {
			t.Fatalf("read back, by name: %+v", set)
		}
		var all struct {
			Rules map[string][]string `json:"rules"`
		}
		data(t, a.Do("GET", "/api/integrations/rule-channels", ""), &all)
		if len(all.Rules) != 1 || len(all.Rules[set.RuleID]) != 2 {
			t.Fatalf("all: %+v", all)
		}
		for name, body := range map[string]string{"a webhook": `{"channels":["` + hook.ID + `"]}`, "no list": `{}`, "an unknown channel": `{"channels":["nope"]}`} {
			if res := a.Do("PUT", at, body); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "invalid_channels") {
				t.Errorf("%s: %d %s", name, res.Status, res.Body)
			}
		}
		if res := a.Do("PUT", "/api/integrations/rule-channels/99999", `{"channels":[]}`); res.Status != http.StatusNotFound {
			t.Errorf("a rule that isn't there: %d", res.Status)
		}
		// a database that fails says nothing about the rule
		rename := func(from, to string) {
			t.Helper()
			if _, err := w.DB.Exec(context.Background(), "ALTER TABLE alert_rules RENAME COLUMN "+from+" TO "+to); err != nil {
				t.Fatal(err)
			}
		}
		rename("name", "name_gone")
		if res := a.Do("GET", at, ""); res.Status != http.StatusInternalServerError {
			t.Errorf("the channels while the database fails: %d %s, want 500", res.Status, res.Body)
		}
		rename("name_gone", "name")
		if rows := strings.Join(w.AuditRows(), "\n"); !strings.Contains(rows, "alert_rule_channels_changed|") || strings.Contains(rows, "s3cr3t") {
			t.Errorf("audit:\n%s", rows)
		}
		// deleting the rule takes its channels along
		if res := a.Do("DELETE", "/api/automation/rules/"+strconv.Itoa(rule.Rule.ID), ""); res.Status != http.StatusOK {
			t.Fatalf("delete: %d %s", res.Status, res.Body)
		}
		all.Rules = nil
		data(t, a.Do("GET", "/api/integrations/rule-channels", ""), &all)
		if len(all.Rules[set.RuleID]) != 0 {
			t.Errorf("the deleted rule kept its channels: %+v", all)
		}
	})
}

func TestSyslogWireSettingsAPI(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		a := routetest.New(t, routetest.Options{DB: db}).As("admin")
		const path = "/api/integrations/targets"
		const create = `{"kind":"syslog","name":"Logs","url":"tcp://siem.example.com","events":["audit.entry"],"settings":`
		for _, settings := range []string{
			`{"framing":"line"}`, `{"framing":12}`,
			`{"header":"rfc1234"}`, `{"header":{}}`,
		} {
			r := a.Do("POST", path, create+settings+"}")
			if r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "invalid_settings") {
				t.Errorf("settings %s: %d %s", settings, r.Status, r.Body)
			}
		}
		var made struct {
			ID       string            `json:"id"`
			Settings map[string]string `json:"settings"`
		}
		data(t, a.Do("POST", path, create+`{"framing":"newline","header":"rfc3164"}}`), &made)
		if made.Settings["framing"] != "newline" || made.Settings["header"] != "rfc3164" {
			t.Fatalf("created: %+v", made)
		}
		r := a.Do("PATCH", path+"/"+made.ID, `{"settings":{"framing":"bogus"}}`)
		if r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "invalid_settings") {
			t.Errorf("invalid update: %d %s", r.Status, r.Body)
		}
		for _, settings := range []string{`{"framing":null,"header":null}`, `{"framing":"","header":""}`} {
			data(t, a.Do("POST", path, create+settings+"}"), nil)
			data(t, a.Do("PATCH", path+"/"+made.ID, `{"settings":`+settings+"}"), nil)
		}
		data(t, a.Do("PATCH", path+"/"+made.ID, `{"settings":{"framing":"newline"}}`), nil)
		for _, body := range []string{`{"url":"udp://siem.example.com"}`, `{"settings":{"framing":"octet","header":"rfc5424"}}`} {
			made.Settings = nil
			data(t, a.Do("PATCH", path+"/"+made.ID, body), &made)
			if _, stored := made.Settings["framing"]; stored {
				t.Errorf("UDP update stored framing: %+v", made)
			}
		}
		made.Settings = nil
		udp := strings.Replace(create, "tcp://", "udp://", 1)
		data(t, a.Do("POST", path, udp+`{"framing":"newline","header":"rfc3164"}}`), &made)
		if _, stored := made.Settings["framing"]; stored || made.Settings["header"] != "rfc3164" {
			t.Errorf("UDP create should drop framing and keep header: %+v", made)
		}
	})
}
