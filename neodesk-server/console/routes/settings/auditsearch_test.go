package settings_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// auditSearchSite is a console whose audit log holds entries the tests
// search: the first 600 are older than the rest, so a search that only
// looked at the newest entries would miss them.
func auditSearchSite(t *testing.T, db *store.DB) *site {
	t.Helper()
	s := newSite(t, db, nil, nil)
	exec(t, db, `DELETE FROM audit_log`)
	exec(t, db, `UPDATE users SET first_name = 'Anna', last_name = 'Berg' WHERE username = 'e2e_operator'`)
	add := func(user any, action, details, ip, when string) {
		exec(t, db, `INSERT INTO audit_log (user_id, action, details, ip_address, created_at) VALUES (?, ?, ?, ?, ?)`,
			user, action, details, ip, when)
	}
	add(5, "login", "User logged in", "10.0.0.7", "2026-10-01 08:00:00")
	add(nil, "peer_banned", "Device 900100019 banned", "10.0.0.8", "2026-10-02 09:00:00")
	add(6, "login_failed", "Username: mallory", "10.0.0.9", "2026-10-03 23:30:00")
	add(5, "tenant_created", "Created tenant Acme 50% off", "", "2026-10-04 10:00:00")
	add(nil, "audit_retention_changed", "=HYPERLINK(\"x\")", "", "2026-10-05 10:00:00")
	// 600 more in six statements, so the test stays quick on PostgreSQL
	for day := range 6 {
		values := make([]string, 0, 100)
		var args []any
		for i := day * 100; i < day*100+100; i++ {
			values = append(values, "(?, ?, ?)")
			args = append(args, "settings_changed", fmt.Sprintf("entry %d", i), fmt.Sprintf("2026-11-%02d %02d:%02d:00", 1+i/100, (i/60)%10, i%60))
		}
		exec(t, db, `INSERT INTO audit_log (action, details, created_at) VALUES `+strings.Join(values, ", "), args...)
	}
	return s
}

type searchAnswer struct {
	Data struct {
		Entries []struct {
			Action      string `json:"action"`
			Details     string `json:"details"`
			Username    string `json:"username"`
			DisplayName string `json:"display_name"`
		} `json:"entries"`
		Total int `json:"total"`
		All   int `json:"all"`
	} `json:"data"`
}

func search(t *testing.T, s *site, query url.Values) searchAnswer {
	t.Helper()
	res := s.As("admin").Do(http.MethodGet, "/api/settings/audit/search?"+query.Encode(), "")
	var out searchAnswer
	if res.Status != http.StatusOK || json.Unmarshal([]byte(res.Body), &out) != nil {
		t.Fatalf("%s: %d %s", query.Encode(), res.Status, res.Body)
	}
	return out
}

func actions(a searchAnswer) []string {
	out := make([]string, len(a.Data.Entries))
	for i, e := range a.Data.Entries {
		out[i] = e.Action
	}
	return out
}

// TestAuditSearchCoversTheWholeLog: the search, the kinds and the date
// range run on the server over every entry, also those older than the
// newest 500, and the answer says how many match.
func TestAuditSearchCoversTheWholeLog(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := auditSearchSite(t, db)
		cases := []struct {
			name  string
			query url.Values
			want  []string
		}{
			{"username", url.Values{"q": {"E2E_OPERATOR"}}, []string{"tenant_created", "login"}},
			{"full name", url.Values{"q": {"anna berg"}}, []string{"tenant_created", "login"}},
			{"action in words", url.Values{"q": {"login failed"}}, []string{"login_failed"}},
			{"details", url.Values{"q": {"900100019"}}, []string{"peer_banned"}},
			{"address", url.Values{"q": {"10.0.0.9"}}, []string{"login_failed"}},
			{"a percent sign is text", url.Values{"q": {"50%"}}, []string{"tenant_created"}},
			{"an underscore is text", url.Values{"q": {"User_logged"}}, nil},
			{"label codes the console sends", url.Values{"q": {"angemeldet"}, "actions": {"login,not a code"}}, []string{"login"}},
			{"codes without a search do nothing", url.Values{"actions": {"login"}, "type": {"bans"}}, []string{"peer_banned"}},
			{"bans", url.Values{"type": {"bans"}}, []string{"peer_banned"}},
			{"sign-ins", url.Values{"type": {"signins"}}, []string{"login_failed", "login"}},
			{"failed", url.Values{"type": {"failed"}}, []string{"login_failed"}},
			{"devices", url.Values{"type": {"devices"}}, []string{"peer_banned"}},
			{"people", url.Values{"type": {"people"}}, []string{"tenant_created"}},
			{"kind and search", url.Values{"type": {"signins"}, "q": {"mallory"}}, []string{"login_failed"}},
			{"dates", url.Values{"from": {"2026-10-02"}, "to": {"2026-10-03"}}, []string{"login_failed", "peer_banned"}},
			{"times", url.Values{"from": {"2026-10-03T22:00:00Z"}, "to": {"2026-10-04T02:00:00+02:00"}}, []string{"login_failed"}},
		}
		for _, c := range cases {
			got := search(t, s, c.query)
			if !reflect.DeepEqual(actions(got), c.want) && !(len(c.want) == 0 && len(got.Data.Entries) == 0) {
				t.Errorf("%s: %q, want %q", c.name, actions(got), c.want)
			}
			if got.Data.Total != len(c.want) || got.Data.All != 605 {
				t.Errorf("%s: total %d of %d, want %d of 605", c.name, got.Data.Total, got.Data.All, len(c.want))
			}
		}
		// An entry far behind the newest 500 is found, and pages go on with offset
		old := search(t, s, url.Values{"q": {"login"}, "type": {"signins"}})
		if old.Data.Total != 2 {
			t.Errorf("old sign-ins: %d", old.Data.Total)
		}
		page := search(t, s, url.Values{"type": {"settings"}, "limit": {"2"}, "offset": {"600"}})
		if got := actions(page); !reflect.DeepEqual(got, []string{"audit_retention_changed"}) || page.Data.Total != 601 {
			t.Errorf("last page of settings: %q of %d", got, page.Data.Total)
		}
		all := search(t, s, url.Values{"type": {"no such kind"}})
		if all.Data.Total != 605 || len(all.Data.Entries) != 50 || all.Data.Entries[0].Details != "entry 599" {
			t.Errorf("unfiltered: %d entries of %d, first %+v", len(all.Data.Entries), all.Data.Total, all.Data.Entries[0])
		}
		if e := search(t, s, url.Values{"q": {"anna"}}).Data.Entries[0]; e.Username != "e2e_operator" || e.DisplayName != "Anna Berg" {
			t.Errorf("entry %+v", e)
		}
		for _, bad := range []string{"from=yesterday", "to=2026-13-01", "from=2026-10-01T25:00:00Z"} {
			if res := s.As("admin").Do(http.MethodGet, "/api/settings/audit/search?"+bad, ""); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "audit_bad_date") {
				t.Errorf("%s: %d %s", bad, res.Status, res.Body)
			}
		}
		// A range that ends before it starts says so instead of finding
		// nothing (#635); the same day as both ends is a range
		for _, path := range []string{"search", "export"} {
			res := s.As("admin").Do(http.MethodGet, "/api/settings/audit/"+path+"?from=2026-10-02&to=2026-10-01", "")
			if res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "audit_range_reversed") {
				t.Errorf("%s with a reversed range: %d %s", path, res.Status, res.Body)
			}
		}
		if res := s.As("admin").Do(http.MethodGet, "/api/settings/audit/search?from=2026-10-01&to=2026-10-01", ""); res.Status != http.StatusOK {
			t.Errorf("one day: %d %s", res.Status, res.Body)
		}
	})
}

// TestAuditSearchFindsCapitalUmlauts: any case also covers letters SQLite's
// own LOWER leaves as they are.
func TestAuditSearchFindsCapitalUmlauts(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSite(t, db, nil, nil)
		exec(t, db, `UPDATE users SET first_name = 'Änne', last_name = 'Öztürk' WHERE username = 'e2e_operator'`)
		exec(t, db, `INSERT INTO audit_log (user_id, action, details) VALUES (5, 'login', 'Ülzen')`)
		for _, q := range []string{"Änne", "öztürk", "ülzen"} {
			if got := search(t, s, url.Values{"q": {q}}); !reflect.DeepEqual(actions(got), []string{"login"}) {
				t.Errorf("%s: %q", q, actions(got))
			}
		}
	})
}

// TestAuditExportWritesTheFilteredEntries: the export has every entry the
// filters keep, newest first, and texts a spreadsheet would run as a
// formula stay text.
func TestAuditExportWritesTheFilteredEntries(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := auditSearchSite(t, db)
		zone := otherDayZone(t)
		day := time.Now().In(zone).Format(time.DateOnly)
		res := s.As("admin").Do(http.MethodGet, "/api/settings/audit/export?from=2026-10-01&to=2026-10-31", "")
		if res.Status != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/csv") {
			t.Fatalf("%d %v", res.Status, res.Header)
		}
		// The day of the file name is today in the server's time zone
		if got := res.Header.Get("Content-Disposition"); got != `attachment; filename="audit-log-`+day+`.csv"` {
			t.Errorf("Content-Disposition %q, want the day %s", got, day)
		}
		if !strings.HasPrefix(res.Body, "\uFEFF") {
			t.Errorf("no byte order mark: %q", res.Body[:20])
		}
		lines, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(res.Body, "\uFEFF"))).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		want := [][]string{
			{"id", "time", "username", "name", "action", "details", "ip_address"},
			{"5", "2026-10-05T10:00:00.000Z", "", "", "audit_retention_changed", `'=HYPERLINK("x")`, ""},
			{"4", "2026-10-04T10:00:00.000Z", "e2e_operator", "Anna Berg", "tenant_created", "Created tenant Acme 50% off", ""},
			{"3", "2026-10-03T23:30:00.000Z", "e2e_viewer", "", "login_failed", "Username: mallory", "10.0.0.9"},
			{"2", "2026-10-02T09:00:00.000Z", "", "", "peer_banned", "Device 900100019 banned", "10.0.0.8"},
			{"1", "2026-10-01T08:00:00.000Z", "e2e_operator", "Anna Berg", "login", "User logged in", "10.0.0.7"},
		}
		// The ids depend on the database's sequence: compare them in order
		for i := range lines {
			if i > 0 && len(lines[i]) > 0 {
				lines[i][0] = want[i][0]
			}
		}
		if !reflect.DeepEqual(lines, want) {
			t.Errorf("export:\n got  %q\n want %q", lines, want)
		}
		res = s.As("admin").Do(http.MethodGet, "/api/settings/audit/export?type=settings&q=entry%2059", "")
		lines, _ = csv.NewReader(strings.NewReader(strings.TrimPrefix(res.Body, "\uFEFF"))).ReadAll()
		// entry 59 and entry 590 to 599
		if len(lines) != 12 || lines[1][5] != "entry 599" || lines[11][5] != "entry 59" {
			t.Errorf("search export: %d lines %q", len(lines), lines)
		}
		if res := s.As("admin").Do(http.MethodGet, "/api/settings/audit/export?to=soon", ""); res.Status != http.StatusBadRequest {
			t.Errorf("bad date: %d", res.Status)
		}
	})
}

// TestAuditSearchAndExportNeedAuditView: both read the audit log.
func TestAuditSearchAndExportNeedAuditView(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := auditSearchSite(t, db)
		for _, path := range []string{"/api/settings/audit/search", "/api/settings/audit/export"} {
			if res := s.As("guest_issuer").Do(http.MethodGet, path, ""); res.Status != http.StatusForbidden {
				t.Errorf("%s without audit.view: %d", path, res.Status)
			}
			if res := s.As("viewer").Do(http.MethodGet, path, ""); res.Status != http.StatusOK {
				t.Errorf("%s with audit.view: %d %s", path, res.Status, res.Body)
			}
		}
	})
}

// TestAuditKindsTakeTheActionsTheServerWrites: the tenant and organization
// changes are People, the retention and integration changes Settings,
// and every action of each kind is found.
func TestAuditKindsTakeTheActionsTheServerWrites(t *testing.T) {
	var people []string
	for _, file := range []string{"../tenants/routes.go", "../organizations/changes.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`\b(?:audit\(r|Note\(r, h\.log), "([a-z_]+)"`).FindAllStringSubmatch(string(src), -1) {
			people = append(people, m[1])
		}
	}
	if !slices.Contains(people, "tenant_created") || !slices.Contains(people, "tenant_user_removed") || !slices.Contains(people, "org_changed") {
		t.Fatalf("tenant and organization actions: %q", people)
	}
	kinds := map[string][]string{
		"people": people,
		"settings": {"audit_retention_changed", "integration_created", "settings_update", "wazuh_events_changed", "wazuh_events_tested", "oidc_config_updated",
			"audit_verified", "audit_chain_broken", "backup_created", "backup_downloaded"},
		"bans":    {"device_banned", "device_revoked", "ip_unban", "blocklist_added"},
		"signins": {"login", "logout", "2fa_enabled", "session_ended", "api_login_success_totp_bypassed", "console_device_login_allowed", "console_device_login_denied"},
		"failed":  {"login_failed", "auth_login_failed", "device_token_refused", "console_device_login_denied"},
		"devices": {"device_deleted", "enrollment_approved", "recording_refused_by_device", "device_revoked",
			"help_request", "help_request_accept", "help_request_resolve", "quick_support_allowed", "quick_support_declined"},
	}
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSite(t, db, nil, nil)
		exec(t, db, `DELETE FROM audit_log`)
		seen := map[string]bool{}
		for _, actions := range kinds {
			for _, a := range actions {
				if !seen[a] {
					seen[a] = true
					exec(t, db, `INSERT INTO audit_log (action, details) VALUES (?, '')`, a)
				}
			}
		}
		for kind, want := range kinds {
			got := actions(search(t, s, url.Values{"type": {kind}, "limit": {"500"}}))
			for _, a := range want {
				if !slices.Contains(got, a) {
					t.Errorf("%s: %s missing from %q", kind, a, got)
				}
			}
			if kind != "signins" && kind != "failed" && slices.Contains(got, "login") {
				t.Errorf("%s holds the sign-in", kind)
			}
		}
	})
}

// TestAuditExportIsInTheLog: an export leaves an entry of its own, by the
// account that made it, with how many entries went out and the filters,
// and the file holds the entries from before it, not its own.
func TestAuditExportIsInTheLog(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := auditSearchSite(t, db)
		res := s.As("admin").Do(http.MethodGet, "/api/settings/audit/export?from=2026-10-01&to=2026-10-31&q=x&type=people", "")
		if res.Status != http.StatusOK || strings.Contains(res.Body, "audit_log_exported") {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
		var user, details string
		if err := db.QueryRow(t.Context(), `SELECT COALESCE(u.username, ''), a.details FROM audit_log a LEFT JOIN users u ON u.id = a.user_id WHERE a.action = 'audit_log_exported'`).Scan(&user, &details); err != nil {
			t.Fatalf("no entry of the export: %v", err)
		}
		if want := `Exported 0 audit log entries (search "x", kind people, from 2026-10-01T00:00:00.000Z, to 2026-10-31T23:59:59.999Z)`; user != "e2e_admin" || details != want {
			t.Errorf("entry by %q: %q, want %q", user, details, want)
		}
		s.As("admin").Do(http.MethodGet, "/api/settings/audit/export", "")
		var n int
		if err := db.QueryRow(t.Context(), `SELECT COUNT(*) FROM audit_log WHERE action = 'audit_log_exported' AND details = 'Exported 606 audit log entries'`).Scan(&n); err != nil || n != 1 {
			t.Errorf("the unfiltered export's entry: %d %v", n, err)
		}
	})
}

// TestAuditExportThatBreaksOffFails: when an entry can't be read on the way
// the download fails instead of ending like a whole file, and the log says
// that the export broke off.
func TestAuditExportThatBreaksOffFails(t *testing.T) {
	db := storetest.Migrated(t)
	s := auditSearchSite(t, db)
	// The name of account 5 can't be read; one entry of October is newer than its last
	exec(t, db, `ALTER TABLE users RENAME COLUMN last_name TO last_name_was`)
	exec(t, db, `ALTER TABLE users ADD COLUMN last_name TEXT GENERATED ALWAYS AS (CASE WHEN id = 5 THEN json('{') END) VIRTUAL`)
	if res, err := s.As("admin").TryContext(context.Background(), http.MethodGet, "/api/settings/audit/export?to=2026-10-31", ""); err == nil {
		t.Errorf("the download ended well: %d, %d bytes", res.Status, len(res.Body))
	}
	// The client may try a dropped request again, so there can be two entries
	var details string
	if err := db.QueryRow(t.Context(), `SELECT details FROM audit_log WHERE action = 'audit_log_exported' LIMIT 1`).Scan(&details); err != nil {
		t.Fatalf("no entry of the broken export: %v", err)
	}
	if want := "Exported 1 audit log entries (to 2026-10-31T23:59:59.999Z), then the export broke off"; details != want {
		t.Errorf("entry %q, want %q", details, want)
	}
}

// otherDayZone makes a zone whose date differs from UTC's right now the
// server's time zone, and returns it: Kiritimati (UTC+14) from 10:00 UTC
// on, Pago Pago (UTC-11) before.
func otherDayZone(t *testing.T) *time.Location {
	t.Helper()
	name := "Pacific/Kiritimati"
	if time.Now().UTC().Hour() < 10 {
		name = "Pacific/Pago_Pago"
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(loc))
	return loc
}
