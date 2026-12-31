package ndcli

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// Some routes take a setting left out as its default (#623), or did in an
// older version: the command reads the current settings and sends them with
// the ones given over them, so a change of one setting leaves the others as
// they were.
func TestPartialSetsKeepTheOtherSettings(t *testing.T) {
	f := newFake(t)
	f.answer = func(r *http.Request) (int, string) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/panel/billing/clock/settings":
			return 200, `{"success":true,"dockerMode":false,"settings":{"ntp_servers":"ntp.example.com","max_skew_ms":750,"require_synced_clock":false,"trust_os_ntp":false,"server_timezone":"Europe/Berlin"}}`
		case "GET /api/panel/commercialization/email-config":
			return 200, `{"success":true,"config":{"help_requests_enabled":false,"notify_assigned_operators":false,"fallback_alert_email":true,"include_folder_in_subject":false}}`
		case "GET /api/settings/connection-mode":
			return 200, `{"success":true,"data":{"mode":"relay_only","p2p_fallback_ms":5000,"same_nat_relay":false,"allow_shared_nat_initiator":false,"logged_in_only_initiator":false,"operator_only_outbound":true,"source":"systemd","writable":true}}`
		case "GET /api/settings/client-sessions":
			return 200, `{"success":true,"data":{"expiry_days":20,"sliding":true,"max_days":90}}`
		}
		return 200, `{"success":true}`
	}
	env := map[string]string{"NEODESK_URL": f.srv.URL, "NEODESK_TOKEN": testToken}
	// sent runs the command and returns the body of its PUT
	sent := func(args ...string) map[string]any {
		t.Helper()
		before := len(f.reqs)
		if code, _, stderr := runCLI(t, env, "", args...); code != 0 {
			t.Fatalf("%v: %d %s", args, code, stderr)
		}
		for i := before; i < len(f.reqs); i++ {
			if f.reqs[i].Method == "PUT" {
				var body map[string]any
				if err := json.Unmarshal([]byte(f.body[i]), &body); err != nil {
					t.Fatalf("%v: body %q", args, f.body[i])
				}
				return body
			}
		}
		t.Fatalf("%v sent no PUT", args)
		return nil
	}

	got := sent("billing", "clock-set", "--max-skew-ms", "5000")
	want := map[string]any{"ntp_servers": "ntp.example.com", "max_skew_ms": float64(5000), "require_synced_clock": false, "trust_os_ntp": false, "server_timezone": "Europe/Berlin"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("clock-set --max-skew-ms 5000 sent %v, want %v", got, want)
	}
	got = sent("billing", "mail-settings-set", "--help-requests-enabled")
	want = map[string]any{"help_requests_enabled": true, "notify_assigned_operators": false, "fallback_alert_email": true, "include_folder_in_subject": false}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mail-settings-set --help-requests-enabled sent %v, want %v", got, want)
	}
	// Servers up to 4.3.6 put back the defaults of these two (relay_only back to p2p_first)
	got = sent("settings", "connection-mode-set", "--logged-in-only-initiator")
	want = map[string]any{"mode": "relay_only", "p2p_fallback_ms": float64(5000), "same_nat_relay": false, "allow_shared_nat_initiator": false,
		"logged_in_only_initiator": true, "operator_only_outbound": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("connection-mode-set --logged-in-only-initiator sent %v, want %v", got, want)
	}
	got = sent("settings", "client-sessions-set", "--sliding=false")
	want = map[string]any{"expiry_days": float64(20), "sliding": false, "max_days": float64(90)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("client-sessions-set --sliding=false sent %v, want %v", got, want)
	}

	// The MCP server's tool does the same
	answers, _ := mcpSession(t, env, []string{"--allow-writes"}, initialize,
		call(1, "billing_mail-settings-set", `{"include-folder-in-subject":true,"confirm":true}`))
	if text, isErr := resultText(answers["1"]); isErr {
		t.Fatalf("mail-settings-set through MCP: %s", text)
	}
	last := f.body[len(f.body)-1]
	if f.reqs[len(f.reqs)-1].Method != "PUT" || !strings.Contains(last, `"notify_assigned_operators":false`) || !strings.Contains(last, `"include_folder_in_subject":true`) {
		t.Errorf("mail-settings-set through MCP sent %s", last)
	}

	// When the settings cannot be read, nothing is changed
	f.answer = func(r *http.Request) (int, string) {
		if r.Method == "GET" {
			return 403, `{"success":false,"error":"Permission denied: billing.view"}`
		}
		return 200, `{"success":true}`
	}
	before := len(f.reqs)
	if code, _, _ := runCLI(t, env, "", "billing", "mail-settings-set", "--fallback-alert-email=false"); code == 0 {
		t.Error("mail-settings-set went through without reading the settings")
	}
	for _, r := range f.reqs[before:] {
		if r.Method != "GET" {
			t.Errorf("%s %s was sent after the read failed", r.Method, r.URL.Path)
		}
	}
}
