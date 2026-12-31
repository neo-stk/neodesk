package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestOrgPolicyIsCheckedBeforeItIsStored: a policy group is stored only
// with known settings of the right kind and range, as the Policies page
// offers them; anything else is refused with 400 and a reason naming the
// setting, and the stored group stays as it was (BUGS L395).
func TestOrgPolicyIsCheckedBeforeItIsStored(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	if err := database.CreateOrganization(&db.Organization{ID: "org-a", Name: "Acme", Slug: "acme", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	good := map[string]string{
		"connection": `{"mode":"attended","max_session_duration_minutes":480,"idle_lock_timeout_minutes":15,"wallpaper":"hide_during_session"}`,
		"features":   `{"allow_file_transfer":true,"allow_clipboard":false,"allow_audio":false,"allow_recording":true,"allow_printing":false}`,
		"security":   `{"require_2fa":true,"password_min_length":12,"password_require_special":true,"password_max_age_days":90,"allowed_operators":["admin","op1"],"allow_uninstall":false}`,
		"network":    `{"block_direct_p2p":true,"allowed_relay_servers":["relay.example.com:21117","relay2.example.com","[2001:db8::1]:21117"],"ip_allowlist":["192.168.1.0/24","10.0.0.5","2001:db8::/32"],"ip_blocklist":["10.0.0.66","2001:db8:bad::/48"]}`,
		"update":     `{"auto_update":false,"channel":"beta"}`,
	}
	for category, body := range good {
		if status, answer := asConsole(t, srv, http.MethodPut, "/api/org/org-a/policy/"+category, body); status != http.StatusOK {
			t.Fatalf("%s %s: %d %s, want 200", category, body, status, answer)
		}
	}
	for _, c := range []struct{ category, body, reason string }{
		{"connection", `{"mode":"whatever"}`, "mode"},
		{"connection", `{"max_session_duration_minutes":-5}`, "max_session_duration_minutes"},
		{"connection", `{"max_session_duration_minutes":1441}`, "max_session_duration_minutes"},
		{"connection", `{"idle_lock_timeout_minutes":"abc"}`, "idle_lock_timeout_minutes"},
		{"connection", `{"idle_lock_timeout_minutes":2.5}`, "idle_lock_timeout_minutes"},
		{"connection", `{"wallpaper":7}`, "wallpaper"},
		{"connection", `["attended","unattended"]`, "JSON object"},
		{"connection", `{"mode":"attended","typo_setting":1}`, "typo_setting"},
		{"features", `{"allow_clipboard":"no"}`, "allow_clipboard"},
		{"features", `{"allow_printing":"no"}`, "allow_printing"},
		{"security", `{"password_min_length":5}`, "password_min_length"},
		{"security", `{"password_max_age_days":400}`, "password_max_age_days"},
		{"security", `{"allowed_operators":"admin"}`, "allowed_operators"},
		{"security", `{"allow_uninstall":"no"}`, "allow_uninstall"},
		{"network", `{"block_direct_p2p":"yes"}`, "block_direct_p2p"},
		{"network", `{"allowed_relay_servers":"not a list"}`, "allowed_relay_servers"},
		{"network", `{"allowed_relay_servers":["relay with space"]}`, "allowed_relay_servers"},
		{"network", `{"allowed_relay_servers":["relay.example.com:99999"]}`, "allowed_relay_servers"},
		{"network", `{"ip_allowlist":["not-a-cidr"]}`, "ip_allowlist"},
		{"network", `{"ip_allowlist":["999.1.1.1/77"]}`, "ip_allowlist"},
		{"network", `{"ip_blocklist":["10.0.0"]}`, "ip_blocklist"},
		{"update", `{"channel":"nightly"}`, "channel"},
		{"update", `{"channel":"dev"}`, "channel"},
	} {
		status, answer := asConsole(t, srv, http.MethodPut, "/api/org/org-a/policy/"+c.category, c.body)
		if status != http.StatusBadRequest || !strings.Contains(answer, c.reason) {
			t.Errorf("%s %s: %d %s, want 400 naming %q", c.category, c.body, status, answer, c.reason)
		}
		stored, err := database.GetOrgSetting("org-a", "policy_"+c.category)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stored, strings.Trim(good[c.category], "{}")[:10]) {
			t.Errorf("%s: after a refused save the stored group is %s, want the earlier one", c.category, stored)
		}
	}
	// An empty group clears it, as the page's "Not set" needs
	if status, answer := asConsole(t, srv, http.MethodPut, "/api/org/org-a/policy/update", `{}`); status != http.StatusOK {
		t.Errorf("empty group: %d %s, want 200", status, answer)
	}
}

// TestPolicyListEntriesAreStoredAsChecked: list entries are checked
// without the spaces around them, and stored that way, so a device
// compares an operator name or an address without them.
func TestPolicyListEntriesAreStoredAsChecked(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	if err := database.CreateOrganization(&db.Organization{ID: "org-a", Name: "Acme", Slug: "acme", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ category, body, want string }{
		{"network", `{"allowed_relay_servers":[" relay.example.com:21117 "],"ip_allowlist":["\t10.0.0.0/8 "]}`,
			`{"allowed_relay_servers":["relay.example.com:21117"],"ip_allowlist":["10.0.0.0/8"]}`},
		{"security", `{"allowed_operators":["  admin ","op1"]}`, `{"allowed_operators":["admin","op1"]}`},
	} {
		if status, answer := asConsole(t, srv, http.MethodPut, "/api/org/org-a/policy/"+c.category, c.body); status != http.StatusOK {
			t.Fatalf("%s %s: %d %s, want 200", c.category, c.body, status, answer)
		}
		stored, err := database.GetOrgSetting("org-a", "policy_"+c.category)
		if err != nil {
			t.Fatal(err)
		}
		if stored != c.want {
			t.Errorf("%s: stored %s, want %s", c.category, stored, c.want)
		}
	}
}

// TestPolicyFieldsAreTheCheckedSettings: the field list the console's
// resolved policies answer with is the list the check takes, per group in
// the order of the categories and sorted within a group.
func TestPolicyFieldsAreTheCheckedSettings(t *testing.T) {
	want := []PolicyGroupFields{
		{"connection", []string{"idle_lock_timeout_minutes", "max_session_duration_minutes", "mode", "wallpaper"}},
		{"features", []string{"allow_audio", "allow_clipboard", "allow_file_transfer", "allow_printing", "allow_recording"}},
		{"security", []string{"allow_shell", "allow_shell_signed_out", "allow_uninstall", "allowed_operators", "auto_update_headless", "password_max_age_days", "password_min_length", "password_require_special", "require_2fa", "share_idle_time", "shell_login"}},
		{"network", []string{"allowed_relay_servers", "block_direct_p2p", "ip_allowlist", "ip_blocklist"}},
		{"update", []string{"auto_update", "channel"}},
	}
	got := PolicyFields()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("policy fields:\n got  %v\n want %v", got, want)
	}
	got[0].Fields[0] = "changed"
	if PolicyFields()[0].Fields[0] != "idle_lock_timeout_minutes" {
		t.Error("the list handed out is shared")
	}
}

// TestConnectionPolicyNamesTheRenamedSettings: a connection policy that
// sends the session length or idle lock under the old names is refused
// with a message that names the new setting.
func TestConnectionPolicyNamesTheRenamedSettings(t *testing.T) {
	for old, now := range map[string]string{"max_session_duration": "max_session_duration_minutes", "idle_lock_timeout": "idle_lock_timeout_minutes"} {
		if problem := checkOrgPolicy("connection", map[string]any{old: float64(30)}); !strings.Contains(problem, now) {
			t.Errorf("%s: %q, want it to name %s", old, problem, now)
		}
	}
}
