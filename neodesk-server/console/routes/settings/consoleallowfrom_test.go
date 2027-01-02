package settings_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// Settings, Sign-in, "Allowed networks": saved as entries, one per line;
// a list that leaves out the saving request's own address, a bad entry or
// a save while CONSOLE_ALLOW_FROM sets the list are refused and save
// nothing. A save writes the old and the new list to the audit log. It
// needs server.config.
func TestConsoleAllowFromSetting(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSite(t, db, nil, nil)
		admin := s.As("admin")
		if res := admin.Do("GET", "/api/settings/console-allow-from", ""); res.Body != `{"success":true,"data":{"allow_from":[],"source":"none","env_value":null,"saved":[],"your_address":"127.0.0.1"}}` {
			t.Fatalf("never saved: %s", res.Body)
		}

		for body, code := range map[string]string{
			`{"allow_from":"192.0.2.0/24"}`:               "would_lock_out",
			`{"allow_from":"127.0.0.1, 192.0.2.300"}`:     "invalid_entry",
			`{"allow_from":["127.0.0.1", "example.com"]}`: "invalid_entry",
			`{"allow_from":5}`:                            "invalid_entry",
		} {
			res := admin.Do("PUT", "/api/settings/console-allow-from", body)
			if res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"code":"`+code+`"`) {
				t.Errorf("%s: %d %s, want 400 %s", body, res.Status, res.Body, code)
			}
		}
		if res := admin.Do("PUT", "/api/settings/console-allow-from", `{}`); res.Status != http.StatusBadRequest {
			t.Errorf("empty body: %d %s", res.Status, res.Body)
		}
		if n := countRows(t, db, `SELECT COUNT(*) FROM server_config WHERE key = 'console_allow_from'`); n != 0 {
			t.Fatalf("a refused save saved a list")
		}

		if res := admin.Do("PUT", "/api/settings/console-allow-from", `{"allow_from":"127.0.0.1\n192.0.2.0/24, 2001:db8::/32"}`); res.Body != `{"success":true}` {
			t.Fatalf("save: %d %s", res.Status, res.Body)
		}
		if row := lastAudit(t, s.World); row != "console_allow_from_changed|Console network restriction: everyone -> 127.0.0.1, 192.0.2.0/24, 2001:db8::/32|127.0.0.1|1" {
			t.Errorf("audit: %s", row)
		}
		if res := admin.Do("GET", "/api/settings/console-allow-from", ""); res.Body != `{"success":true,"data":{"allow_from":["127.0.0.1","192.0.2.0/24","2001:db8::/32"],"source":"setting","env_value":null,"saved":["127.0.0.1","192.0.2.0/24","2001:db8::/32"],"your_address":"127.0.0.1"}}` {
			t.Errorf("saved: %s", res.Body)
		}
		var sources struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		_ = json.Unmarshal([]byte(admin.Do("GET", "/api/panel/settings/sources", "").Body), &sources)
		if got := string(sources.Data["console_allow_from.allow_from"]); got != `{"value_source":"stored","env_var":"CONSOLE_ALLOW_FROM","locked":false,"default":[]}` {
			t.Errorf("source: %s", got)
		}

		// A list in the form of a list of entries; empty lets everyone in
		if res := admin.Do("PUT", "/api/settings/console-allow-from", `{"allow_from":[]}`); res.Body != `{"success":true}` {
			t.Fatalf("clear: %s", res.Body)
		}
		if row := lastAudit(t, s.World); row != "console_allow_from_changed|Console network restriction: 127.0.0.1, 192.0.2.0/24, 2001:db8::/32 -> everyone|127.0.0.1|1" {
			t.Errorf("audit of the clear: %s", row)
		}
		if res := s.As("viewer").Do("PUT", "/api/settings/console-allow-from", `{"allow_from":""}`); res.Status != http.StatusForbidden {
			t.Errorf("viewer: %d", res.Status)
		}
	})
}

// CONSOLE_ALLOW_FROM in the environment decides: the page shows it, read
// only, and a save is refused.
func TestConsoleAllowFromFromTheEnvironment(t *testing.T) {
	s := newSite(t, nil, nil, map[string]string{"CONSOLE_ALLOW_FROM": "127.0.0.0/8,192.0.2.0/24"})
	admin := s.As("admin")
	if res := admin.Do("GET", "/api/settings/console-allow-from", ""); res.Body != `{"success":true,"data":{"allow_from":["127.0.0.0/8","192.0.2.0/24"],"source":"env","env_value":"127.0.0.0/8,192.0.2.0/24","saved":[],"your_address":"127.0.0.1"}}` {
		t.Errorf("read: %s", res.Body)
	}
	res := admin.Do("PUT", "/api/settings/console-allow-from", `{"allow_from":"127.0.0.1"}`)
	if res.Status != http.StatusConflict || !strings.Contains(res.Body, `"code":"set_in_environment"`) {
		t.Errorf("save: %d %s", res.Status, res.Body)
	}
	var sources struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	_ = json.Unmarshal([]byte(admin.Do("GET", "/api/panel/settings/sources", "").Body), &sources)
	if got := string(sources.Data["console_allow_from.allow_from"]); got != `{"value_source":"environment","env_var":"CONSOLE_ALLOW_FROM","locked":true,"default":[]}` {
		t.Errorf("source: %s", got)
	}

	// A value that can't be read lets only this machine in, and says why
	s = newSite(t, nil, nil, map[string]string{"CONSOLE_ALLOW_FROM": "192.0.2.0/24, nope"})
	res = s.As("admin").Do("GET", "/api/settings/console-allow-from", "")
	if !strings.Contains(res.Body, `"source":"env"`) || !strings.Contains(res.Body, `"env_error":"\"nope\" is not an IP address or a CIDR range"`) {
		t.Errorf("broken value: %s", res.Body)
	}
}

func countRows(t *testing.T, db *store.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(t.Context(), query).Scan(&n); err != nil && !strings.Contains(err.Error(), "no such table") && !strings.Contains(err.Error(), "does not exist") {
		t.Fatal(err)
	}
	return n
}
