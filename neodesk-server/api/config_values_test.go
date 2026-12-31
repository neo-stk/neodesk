package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

// PUT /api/config/{key} writes the settings the web console saves over it, each
// with a value its readers understand. A value they would take for off and a key
// that has a route of its own are refused, and nothing is written.
func TestConfigRouteWritesOnlyItsSettings(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	put := func(key, body string) int {
		status, _ := asConsole(t, srv, http.MethodPut, "/api/config/"+key, body)
		return status
	}
	quoted := func(value string) string {
		raw, err := json.Marshal(map[string]string{"value": value})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for key, c := range map[string]struct{ takes, refuses []string }{
		"require_two_factor":                  {[]string{"false", "true"}, []string{"", "True", "1", " true", "yes"}},
		"passkey_signin":                      {[]string{"", "true", "false"}, []string{"False", "0", "off"}},
		"passkey_required_roles":              {[]string{"[]", `["operator","super_admin"]`}, []string{"", "null", "operator", `["admin"]`, `["nobody"]`, `[1]`, `{}`}},
		"client_session_expiry_days":          {[]string{"", "1", "365"}, []string{"0", "366", "7 days"}},
		"client_session_sliding":              {[]string{"", "true", "false"}, []string{"False", "0"}},
		"client_session_max_days":             {[]string{"", "30"}, []string{"-1", "many"}},
		"inactive_disable_days":               {[]string{"0", "14", "3650"}, []string{"", "13", "3651", "90d"}},
		"security_notice_new_signin":          {[]string{"", "true", "false"}, []string{"False", "0"}},
		"availability_history_enabled":        {[]string{"", "true", "false"}, []string{"True", "1"}},
		"availability_history_retention_days": {[]string{"1", "3650"}, []string{"", "0", "3651"}},
		"cdap_enabled":                        {[]string{"", "Y", "N"}, []string{"maybe"}},
	} {
		saved := ""
		for _, value := range c.takes {
			if status := put(key, quoted(value)); status != http.StatusOK {
				t.Errorf("%s = %q: %d, want 200", key, value, status)
			}
			saved = value
		}
		for _, value := range c.refuses {
			if status := put(key, quoted(value)); status != http.StatusBadRequest {
				t.Errorf("%s = %q: %d, want 400", key, value, status)
			}
		}
		for _, body := range []string{`{}`, `{"value":null}`, `{"value":true}`} {
			if status := put(key, body); status != http.StatusBadRequest {
				t.Errorf("%s with %s: %d, want 400", key, body, status)
			}
		}
		if got, err := srv.db.GetConfig(key); err != nil || got != saved {
			t.Errorf("%s is %q (%v) after the refused writes, want %q", key, got, err, saved)
		}
	}
	for _, key := range []string{"console_single_session", "device_totp_enabled_123456789", "enrollment_mode", "console_allow_from",
		"server_key_check", "connection_strategy", "pending_device_123456789", "Require_Two_Factor", "sample_key"} {
		if status := put(key, `{"value":"true"}`); status != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", key, status)
		}
		if got, err := srv.db.GetConfig(key); err != nil || got == "true" {
			t.Errorf("%s was written: %q (%v)", key, got, err)
		}
	}
}
