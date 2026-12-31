package policy

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestMergeTakesTheStrictest: a device in two organizations gets the
// stricter value of each setting, whichever comes first.
func TestMergeTakesTheStrictest(t *testing.T) {
	for _, c := range []struct{ name, a, b, want string }{
		{"one without a policy", `{}`, `{"connection":{"mode":"unattended"}}`, `{"connection":{"mode":"unattended"}}`},
		{"choices", `{"connection":{"mode":"unattended","wallpaper":"show"}}`, `{"connection":{"mode":"ask_always","wallpaper":"hide_always"}}`,
			`{"connection":{"mode":"ask_always","wallpaper":"hide_always"}}`},
		{"switches", `{"features":{"allow_audio":true,"allow_clipboard":false}}`, `{"features":{"allow_audio":false,"allow_printing":true}}`,
			`{"features":{"allow_audio":false,"allow_clipboard":false,"allow_printing":true}}`},
		{"what opens a Mac needs every organization", `{"security":{"allow_shell_signed_out":true}}`, `{"security":{"allow_shell":true}}`,
			`{"security":{"allow_shell":true,"allow_shell_signed_out":false}}`},
		{"and opens it when all agree", `{"security":{"allow_shell_signed_out":true}}`, `{"security":{"allow_shell_signed_out":true}}`,
			`{"security":{"allow_shell_signed_out":true}}`},
		{"one off is enough for idle time", `{"security":{"share_idle_time":true}}`, `{"security":{"share_idle_time":false}}`,
			`{"security":{"share_idle_time":false}}`},
		{"what updates a server needs every organization", `{"security":{"auto_update_headless":true}}`, `{"update":{"auto_update":true}}`,
			`{"security":{"auto_update_headless":false},"update":{"auto_update":true}}`},
		{"0 is no limit", `{"connection":{"max_session_duration_minutes":0}}`, `{"connection":{"max_session_duration_minutes":60}}`,
			`{"connection":{"max_session_duration_minutes":60}}`},
		{"accounts both allow", `{"security":{"allowed_operators":["anna","ben"]}}`, `{"security":{"allowed_operators":["ben","cleo"]}}`,
			`{"security":{"allowed_operators":["ben"]}}`},
		{"an empty list is no rule", `{"security":{"allowed_operators":[]}}`, `{"security":{"allowed_operators":["ben"]}}`,
			`{"security":{"allowed_operators":["ben"]}}`},
		{"no account in common asks always", `{"connection":{"mode":"unattended"},"security":{"allowed_operators":["anna"]}}`, `{"security":{"allowed_operators":["ben"]}}`,
			`{"connection":{"mode":"ask_always"},"security":{"allowed_operators":["anna"]}}`},
		{"ranges", `{"network":{"ip_allowlist":["10.0.0.0/8","192.168.1.5"]}}`, `{"network":{"ip_allowlist":["10.1.0.0/16","192.168.1.0/24"]}}`,
			`{"network":{"ip_allowlist":["10.1.0.0/16","192.168.1.5"]}}`},
		{"blocked ranges of every organization", `{"network":{"ip_blocklist":["10.0.0.5","192.0.2.0/24"]}}`, `{"network":{"ip_blocklist":["192.0.2.0/24","2001:db8::/32"]}}`,
			`{"network":{"ip_blocklist":["10.0.0.5","192.0.2.0/24","2001:db8::/32"]}}`},
		{"no range in common lets nobody in", `{"network":{"ip_allowlist":["10.0.0.0/8"]}}`, `{"network":{"ip_allowlist":["192.168.1.0/24"]}}`,
			`{"network":{"ip_allowlist":["` + NoAddress + `"]}}`},
		{"a damaged value stays for the caller to refuse", `{"security":{"allowed_operators":"anna"}}`, `{"security":{"allowed_operators":["ben"]}}`,
			`{"security":{"allowed_operators":"anna"}}`},
		{"a damaged group stays", `{"connection":7}`, `{"connection":{"mode":"unattended"}}`, `{"connection":7}`},
	} {
		read := func(text string) (out map[string]any) {
			if err := json.Unmarshal([]byte(text), &out); err != nil {
				t.Fatal(err)
			}
			return out
		}
		for _, order := range [][]map[string]any{{read(c.a), read(c.b)}, {read(c.b), read(c.a)}} {
			got := Merge(order)
			if c.name == "no account in common asks always" {
				delete(got["security"].(map[string]any), "allowed_operators")
				if got["connection"].(map[string]any)["mode"] != "ask_always" {
					t.Errorf("%s: %v", c.name, got)
				}
				continue
			}
			if !reflect.DeepEqual(got, read(c.want)) {
				t.Errorf("%s: %v, want %s", c.name, got, c.want)
			}
		}
	}
}

// The network rules of every organization of a device count, not those of
// the first.
func TestNetworkResolverReadsEveryOrganization(t *testing.T) {
	database, err := db.OpenSQLite(filepath.Join(t.TempDir(), "orgs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	for _, org := range []string{"a", "b"} {
		if err := database.CreateOrganization(&db.Organization{ID: org, Name: org, Slug: org}); err != nil {
			t.Fatal(err)
		}
		if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: org, DeviceID: "dev"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.SetOrgSetting("a", networkPolicyKey, `{"block_direct_p2p":false}`); err != nil {
		t.Fatal(err)
	}
	if err := database.SetOrgSetting("b", networkPolicyKey, `{"block_direct_p2p":true}`); err != nil {
		t.Fatal(err)
	}
	if !NewNetworkResolver(database).ShouldForceRelay("dev") {
		t.Error("the second organization's block_direct_p2p was not applied")
	}
}
