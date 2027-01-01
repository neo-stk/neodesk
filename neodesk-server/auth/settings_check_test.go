package auth

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// Every reason a directory or single sign-on setting is refused for has
// its text in the console's language files: the same English as the API
// answers, and German of its own (L419).
func TestSettingReasonsHaveTheirTexts(t *testing.T) {
	texts := func(lang string) map[string]any {
		raw, err := os.ReadFile(filepath.Join("..", "console", "static", "files", "lang", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var file struct {
			Settings struct {
				Signin map[string]any `json:"signin"`
			} `json:"settings"`
		}
		if err := json.Unmarshal(raw, &file); err != nil {
			t.Fatal(err)
		}
		return file.Settings.Signin
	}
	en, de := texts("en"), texts("de")
	for code, message := range settingMessages {
		key := "check_" + code
		if en[key] != message {
			t.Errorf("en.json settings.signin.%s = %q, the API answers %q", key, en[key], message)
		}
		if text, _ := de[key].(string); text == "" || text == message {
			t.Errorf("de.json settings.signin.%s = %q, want German", key, de[key])
		}
	}
}

func TestCheckGroupRoleMap(t *testing.T) {
	for raw, want := range map[string]string{
		"":                                    "",
		"admins=admin":                        "",
		"CN=Admins,OU=Groups,DC=x,DC=y=admin": "",
		"admins=admin|ops=operator\n\nviewers=viewer\r\n": "",
		"admins=superuser":  "map_role 1 admins=superuser",
		"admins=admin\nops": "map_line 2 ops",
		"=admin":            "map_line 1 =admin",
		"admins=":           "map_line 1 admins=",
	} {
		got := ""
		if err := CheckGroupRoleMap(raw); err != nil {
			got = err.Code + " " + strconv.Itoa(err.Line) + " " + err.Text
		}
		if got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}

// Every address of an issuer must be allowed, as at a sign-in.
func TestCheckIssuerAddresses(t *testing.T) {
	public, private := net.ParseIP("203.0.113.7"), net.ParseIP("10.1.2.3")
	allowed, err := newOIDCFetchPolicy("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		ips    []net.IP
		policy oidcFetchPolicy
		want   string
	}{
		{"public", []net.IP{public}, oidcFetchPolicy{}, ""},
		{"public and private", []net.IP{public, private}, oidcFetchPolicy{}, "issuer_private"},
		{"public and an allowed private one", []net.IP{public, private}, allowed, ""},
		{"public and link-local", []net.IP{public, net.ParseIP("169.254.1.1")}, allowed, "issuer_not_allowed"},
	} {
		got := ""
		if err := checkIssuerAddresses(c.ips, c.policy); err != nil {
			got = err.Code
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A list of allowed private networks with a wrong entry is refused, and the
// answer names the entry, also while the sign-in is switched off.
func TestCheckOIDCConfigNamesTheWrongNetwork(t *testing.T) {
	err := CheckOIDCConfig(context.Background(), &OIDCConfig{AllowedPrivateCIDRs: "10.0.0.0/8, 10.0.0.0/33"})
	if err == nil || err.Field != "allowed_private_cidrs" || err.Code != "network_invalid" || err.Text != "10.0.0.0/33" {
		t.Errorf("10.0.0.0/33: %+v", err)
	}
	if err := CheckOIDCConfig(context.Background(), &OIDCConfig{AllowedPrivateCIDRs: "10.0.0.0/8"}); err != nil {
		t.Errorf("10.0.0.0/8: %+v", err)
	}
}
