package settings_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// Settings, Joining, "Oldest key exchange": the setting as the server has
// it, with the devices that last ran an older version; saving passes a
// whole number from 0 to the newest version on to the server and notes
// it in the audit log. It needs server.config.
func TestKeyExchangeSetting(t *testing.T) {
	s := newSite(t, nil, nil, nil)
	admin := s.As("admin")
	answer := `{"min_version":0,"newest_version":2,"version_2_apps":{"desktop":"9.1.0","companion":"9.2.0"},"old_devices":[{"id":"OLD1","name":"old-pc","platform":"Windows","app_version":"1.6.0-rc.3","kx_version":0,"source":"signal","seen_at":"2026-12-04T10:00:00Z","last_online_at":null}],"unseen_devices_count":2}`
	s.API.On("GET /api/key-exchange", http.StatusOK, answer)
	res := admin.Do("GET", "/api/settings/key-exchange", "")
	if res.Status != http.StatusOK || !strings.Contains(res.Body, `"min_version":0`) || !strings.Contains(res.Body, `"id":"OLD1"`) ||
		!strings.Contains(res.Body, `"seen_at":"2026-12-04T10:00:00.000Z"`) || !strings.Contains(res.Body, `"last_online_at":null`) ||
		!strings.Contains(res.Body, `"unseen_devices_count":2`) || !strings.Contains(res.Body, `"version_2_apps":{"desktop":"9.1.0","companion":"9.2.0"}`) {
		t.Errorf("get: %d %s", res.Status, res.Body)
	}
	s.API.Calls()
	for _, body := range []string{`{}`, `{"min_version":"1"}`, `{"min_version":1.5}`, `{"min_version":-1}`, `{"min_version":3}`, `{"min_version":true}`} {
		if res := admin.Do("PUT", "/api/settings/key-exchange", body); res.Status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, res.Status, res.Body)
		}
	}
	if calls := s.API.Calls(); slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "PUT") }) {
		t.Errorf("refused saves wrote: %q", calls)
	}
	s.API.On("PUT /api/key-exchange", http.StatusOK, strings.Replace(answer, `"min_version":0`, `"min_version":1`, 1))
	if res := admin.Do("PUT", "/api/settings/key-exchange", `{"min_version":1}`); res.Status != http.StatusOK || !strings.Contains(res.Body, `"min_version":1`) {
		t.Errorf("save: %d %s", res.Status, res.Body)
	}
	if calls := s.API.Calls(); !slices.Contains(calls, `PUT /api/key-exchange {"min_version":1}`) {
		t.Errorf("calls: %q", calls)
	}
	if row := lastAudit(t, s.World); row != "key_exchange_minimum_changed|Oldest key exchange set to version 1: apps that know only older versions are refused|127.0.0.1|1" {
		t.Errorf("audit %s", row)
	}
	if res := s.As("viewer").Do("PUT", "/api/settings/key-exchange", `{"min_version":0}`); res.Status != http.StatusForbidden {
		t.Errorf("viewer: %d", res.Status)
	}
	if res := s.As("viewer").Do("GET", "/api/settings/key-exchange", ""); res.Status != http.StatusForbidden {
		t.Errorf("viewer reads: %d", res.Status)
	}
}
