package settings_test

import (
	"net/http"
	"strings"
	"testing"
)

// Settings, Sign-in, "Require two-factor sign-in": the switch lives in the
// server's configuration; anything but "true" there is off, a save writes
// true or false and notes it in the audit log, and a body without the
// value is refused (A153).
func TestTwoFactorPolicy(t *testing.T) {
	s := newSite(t, nil, nil, nil)
	admin := s.As("admin")
	s.API.On("GET /api/config/require_two_factor", http.StatusOK, `{"value":""}`)
	if res := admin.Do("GET", "/api/settings/two-factor", ""); res.Body != `{"success":true,"data":{"required":false}}` {
		t.Errorf("never saved: %s", res.Body)
	}
	s.API.On("GET /api/config/require_two_factor", http.StatusOK, `{"value":"true"}`)
	if res := admin.Do("GET", "/api/settings/two-factor", ""); res.Body != `{"success":true,"data":{"required":true}}` {
		t.Errorf("on: %s", res.Body)
	}
	s.API.Calls()

	s.API.On("PUT /api/config/require_two_factor", http.StatusOK, `{"status":"ok"}`)
	if res := admin.Do("PUT", "/api/settings/two-factor", `{"required":false}`); res.Body != `{"success":true}` {
		t.Errorf("save: %s", res.Body)
	}
	calls := s.API.Calls()
	if len(calls) != 2 || calls[1] != `PUT /api/config/require_two_factor {"value":"false"}` {
		t.Errorf("calls: %q", calls)
	}
	if row := lastAudit(t, s.World); row != "two_factor_policy_changed|Two-factor sign-in required: false|127.0.0.1|1" {
		t.Errorf("audit %s", row)
	}
	if res := admin.Do("PUT", "/api/settings/two-factor", `{}`); res.Status != http.StatusBadRequest {
		t.Errorf("empty body: %d %s", res.Status, res.Body)
	}
}

// Settings, Sign-in, Security notices: a switch never saved is on, a save
// writes true or false for the switches it names and notes it in the audit
// log; an empty body and a value that is not true or false are refused.
func TestSecurityNoticeSwitches(t *testing.T) {
	s := newSite(t, nil, nil, nil)
	admin := s.As("admin")
	for _, key := range []string{"new_signin", "password_changed", "two_factor_changed", "email_changed"} {
		s.API.On("GET /api/config/security_notice_"+key, http.StatusOK, `{"value":""}`)
	}
	s.API.On("GET /api/config/security_notice_password_changed", http.StatusOK, `{"value":"false"}`)
	if res := admin.Do("GET", "/api/settings/security-notices", ""); res.Body != `{"success":true,"data":{"new_signin":true,"password_changed":false,"two_factor_changed":true,"email_changed":true}}` {
		t.Errorf("read: %s", res.Body)
	}
	s.API.Calls()
	s.API.On("PUT /api/config/security_notice_new_signin", http.StatusOK, `{"status":"ok"}`)
	if res := admin.Do("PUT", "/api/settings/security-notices", `{"new_signin":false}`); res.Body != `{"success":true}` {
		t.Errorf("save: %s", res.Body)
	}
	if calls := s.API.Calls(); len(calls) != 2 || calls[1] != `PUT /api/config/security_notice_new_signin {"value":"false"}` {
		t.Errorf("calls: %q", calls)
	}
	if row := lastAudit(t, s.World); row != "security_notices_changed|Security notices: new_signin=false|127.0.0.1|1" {
		t.Errorf("audit %s", row)
	}
	if res := admin.Do("PUT", "/api/settings/security-notices", `{}`); res.Status != http.StatusBadRequest {
		t.Errorf("empty body: %d %s", res.Status, res.Body)
	}
	if res := admin.Do("PUT", "/api/settings/security-notices", `{"new_signin":"no"}`); res.Status != http.StatusBadRequest {
		t.Errorf("text value: %d %s", res.Status, res.Body)
	}
	if res := s.As("operator").Do("GET", "/api/settings/security-notices", ""); res.Status != http.StatusForbidden {
		t.Errorf("operator: %d", res.Status)
	}
}

// A switch with a value of the wrong type is refused and nothing is saved.
func TestSwitchesTakeOnlyBooleans(t *testing.T) {
	s := newSite(t, nil, nil, nil)
	admin := s.As("admin")
	if res := admin.Do("PUT", "/api/settings/console-sessions", `{"single_session":true}`); res.Status != http.StatusOK {
		t.Fatalf("on: %d %s", res.Status, res.Body)
	}
	s.API.On("PUT /api/config/require_two_factor", http.StatusOK, `{"status":"ok"}`)
	s.API.Calls()
	for _, value := range []string{`"true"`, `1`, `null`} {
		for path, field := range map[string]string{"/api/settings/console-sessions": "single_session", "/api/settings/two-factor": "required"} {
			if res := admin.Do("PUT", path, `{"`+field+`":`+value+`}`); res.Status != http.StatusBadRequest {
				t.Errorf("%s with %s: %d %s, want 400", path, value, res.Status, res.Body)
			}
		}
	}
	if res := admin.Do("GET", "/api/settings/console-sessions", ""); !strings.Contains(res.Body, `"single_session":true`) {
		t.Errorf("one session per account afterwards: %s, want it on", res.Body)
	}
	if calls := s.API.Calls(); len(calls) != 0 {
		t.Errorf("two-factor sign-in was saved: %q", calls)
	}
}

// The other switches: a value that is no boolean is refused with its name, and one the
// request leaves out stays as it is.
func TestSwitchesOfTheClientsTakeOnlyBooleans(t *testing.T) {
	s := newSite(t, nil, nil, nil)
	admin := s.As("admin")
	s.API.On("GET /api/connection/config", http.StatusOK, `{"mode":"relay_only","p2p_fallback_ms":5000,"same_nat_relay":false,`+
		`"allow_shared_nat_initiator":true,"logged_in_only_initiator":true,"operator_only_outbound":true}`)
	s.API.On("PUT /api/connection/config", http.StatusOK, `{"config":{}}`)
	for key, value := range map[string]string{"expiry_days": "20", "sliding": "false", "max_days": "90"} {
		s.API.On("GET /api/config/client_session_"+key, http.StatusOK, `{"value":"`+value+`"}`)
		s.API.On("PUT /api/config/client_session_"+key, http.StatusOK, `{"status":"ok"}`)
	}
	s.API.Calls()
	const connection, sessions, enrollment = "/api/settings/connection-mode", "/api/settings/client-sessions", "/api/settings/enrollment"
	for _, c := range []struct{ path, field, values string }{
		{connection, "mode", `"relay-only" null 1`},
		{connection, "same_nat_relay", `"false" null 0`},
		{connection, "allow_shared_nat_initiator", `"false" null 1`},
		{connection, "logged_in_only_initiator", `"true" null 1`},
		{connection, "operator_only_outbound", `"true" null 1`},
		{sessions, "sliding", `"false" null 0`},
		{enrollment, "require_approval", `"true" null 1`},
		{enrollment, "rich_approve", `"false" null 0`},
		{enrollment, "tag_picker", `"false" null 0`},
	} {
		for _, value := range strings.Fields(c.values) {
			res := admin.Do("PUT", c.path, `{"`+c.field+`":`+value+`}`)
			if res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"code":"invalid_value"`) {
				t.Errorf("%s with %s %s: %d %s, want 400", c.path, c.field, value, res.Status, res.Body)
			}
		}
	}
	if calls := s.API.Calls(); len(calls) != 0 {
		t.Errorf("refused values reached the server: %q", calls)
	}

	last := func(path, body string) string {
		t.Helper()
		if res := admin.Do("PUT", path, body); res.Status != http.StatusOK {
			t.Fatalf("%s %s: %d %s", path, body, res.Status, res.Body)
		}
		var puts []string
		for _, call := range s.API.Calls() {
			if strings.HasPrefix(call, "PUT ") {
				puts = append(puts, call[strings.Index(call, "{"):])
			}
		}
		return strings.Join(puts, "")
	}
	for body, want := range map[string]string{
		`{"p2p_fallback_ms":3000}`: `{"mode":"relay_only","p2p_fallback_ms":3000,"same_nat_relay":false,` +
			`"allow_shared_nat_initiator":true,"logged_in_only_initiator":true,"operator_only_outbound":true}`,
		`{"mode":"p2p_first","operator_only_outbound":false}`: `{"mode":"p2p_first","p2p_fallback_ms":5000,"same_nat_relay":false,` +
			`"allow_shared_nat_initiator":true,"logged_in_only_initiator":true,"operator_only_outbound":false}`,
	} {
		if got := last(connection, body); got != want {
			t.Errorf("connection mode %s saved %s, want %s", body, got, want)
		}
	}
	for body, want := range map[string]string{
		`{"expiry_days":30}`: `{"value":"30"}{"value":"false"}{"value":"90"}`,
		`{"sliding":true}`:   `{"value":"20"}{"value":"true"}{"value":"90"}`,
	} {
		if got := last(sessions, body); got != want {
			t.Errorf("client sessions %s saved %s, want %s", body, got, want)
		}
	}
	// With renewal on, the saved maximum counts too
	if res := admin.Do("PUT", sessions, `{"expiry_days":100,"sliding":true}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"field":"max_days"`) {
		t.Errorf("longer than the saved maximum: %d %s", res.Status, res.Body)
	}
}
