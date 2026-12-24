//go:build contract

package contract_test

import (
	"net/url"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/contract"
)

// The NeoDesk Companion generator. A test instance is not in embedded
// mode, and without it the generator builds nothing (#279: the download
// mode, whose templates trusted no console's signing key, is gone):
// installing the module, accepting its terms, creating, changing and
// rebuilding a bundle answer 409 embedded_builds_required, the module
// status says builds are unavailable, and there is no bundle for the
// download portal to show. The builds, embedded mode and the portal are
// pinned by the tests of console/routes/generator.
func init() {
	some := contract.Roles("signed-out", "viewer", "admin")
	admins := contract.Roles("signed-out", "operator", "global_admin", "admin")
	last := contract.Roles("admin")
	tarball := []byte("not really a tar.gz")
	contract.Group("generator",
		contract.Case{Name: "old-address-html", Path: "/generator", Headers: map[string]string{"Accept": "text/html"}, Roles: some},

		contract.Case{Name: "install-without-embedded", Method: "POST", Path: "/api/generator/module/install", Body: map[string]any{}},
		contract.Case{
			Name: "install-without-embedded-repo", Method: "POST", Path: "/api/generator/module/install",
			Body: map[string]any{"repo": "  example/repo ", "tag": "v1"}, Roles: admins,
		},
		contract.Case{
			Name: "install-local-without-embedded", Method: "POST", Path: "/api/generator/module/install-local",
			Multipart: []contract.Part{
				{Field: "version", Content: []byte("  2.0  ")},
				{Field: "archive", FileName: "templates.tar.gz", ContentType: "application/gzip", Content: tarball},
			},
			Roles: admins,
		},

		contract.Case{Name: "bundles-with-revoked-and-legacy", Path: "/api/generator/bundles", Query: url.Values{"include_revoked": {"1"}, "include_legacy": {"1"}}, Roles: admins},
		contract.Case{Name: "bundles-query-twice", Path: "/api/generator/bundles", Query: url.Values{"include_legacy": {"1", "1"}}, Roles: last},
		contract.Case{Name: "bundle-unknown", Path: "/api/generator/bundles/{nobody}"},
		contract.Case{Name: "bundle-unknown-escaped", Path: "/api/generator/bundles/a%2Fb", Roles: last},

		contract.Case{Name: "create-without-embedded", Method: "POST", Path: "/api/generator/bundles", Body: map[string]any{"name": "Acme", "branding": map[string]any{"server_host": "desk.example.com"}}},
		contract.Case{Name: "update-without-embedded", Method: "PUT", Path: "/api/generator/bundles/{nobody}", Body: map[string]any{"name": "Acme"}, Roles: admins},
		contract.Case{Name: "rebuild-unknown", Method: "POST", Path: "/api/generator/bundles/{nobody}/rebuild", Body: map[string]any{}, Roles: admins},
		contract.Case{Name: "rebuild-platform-unknown", Method: "POST", Path: "/api/generator/bundles/{nobody}/rebuild/windows/x64/portable", Body: map[string]any{}, Roles: admins},
		contract.Case{Name: "revoke-unknown", Method: "POST", Path: "/api/generator/bundles/{nobody}/revoke", Body: map[string]any{"revoked": false}, Roles: admins},
		contract.Case{Name: "delete-unknown", Method: "DELETE", Path: "/api/generator/bundles/{nobody}", Roles: admins},

		contract.Case{Name: "preview-empty", Method: "POST", Path: "/api/generator/preview", Body: map[string]any{}, Volatile: []string{"data.branding.server.public_key"}},
		contract.Case{
			Name: "preview-full", Method: "POST", Path: "/api/generator/preview", Roles: last,
			Body: map[string]any{"branding": map[string]any{
				"app_name": "  Acme Remote  ", "company_name": "Acme GmbH", "server_host": "https://Desk.Example.com:8443/path",
				"use_https": false, "api_port": 21114, "relay_host": " relay.example.com ",
				"short_text": strings.Repeat("x", 600), "product_label": " Remote help ", "hide_product_type": 1,
				"contact_email": "help@example.com", "contact_url": "example.com/help", "contact_phone": "+49 30 1",
				"primary_color": "#ABCDEF", "accent_color": "red", "text_muted_color": "#123456", "logo_data_url": "data:image/png;base64,AAAA",
				"allow_unattended": "yes", "autostart": true, "capabilities": map[string]any{"desktop": false, "files": nil, "audio": 0},
				"default_lang": "zh-TW", "disable_settings": false, "server": map[string]any{"address": "a", "api_url": 5, "public_key": "k"},
				"enrollment_token": "never", "public_key": "client-key",
			}},
			Volatile: []string{"data.branding.server.public_key"},
		},
		contract.Case{
			Name: "preview-invalid", Method: "POST", Path: "/api/generator/preview", Roles: last,
			Body: map[string]any{"branding": map[string]any{
				"server_host": "bad host!", "contact_url": "javascript:alert(1)", "logo_data_url": "http://x/logo.png",
				"primary_color": "#12345", "background_color": 5, "default_lang": "xx",
			}},
			Volatile: []string{"data.branding.server.public_key"},
		},
		contract.Case{
			Name: "preview-color-list", Method: "POST", Path: "/api/generator/preview", Roles: last,
			Body: map[string]any{"branding": map[string]any{"server_host": "h.example", "primary_color": []any{"#aabbcc"}}},
		},
		contract.Case{
			Name: "preview-text-branding", Method: "POST", Path: "/api/generator/preview", Roles: last,
			Body:     map[string]any{"branding": "abc"},
			Volatile: []string{"data.branding.server.public_key"},
		},

		contract.Case{Name: "manifest-unknown", Path: "/api/d/{nobody}/manifest"},
		contract.Case{Name: "page-unknown", Path: "/api/d/{nobody}/page", Roles: some},
		contract.Case{Name: "download-unknown", Path: "/api/d/{nobody}/download/windows/x64/portable", Roles: some},

		contract.Case{Name: "legacy-config", Path: "/api/generator/config", Volatile: []string{"data.public_key", "data.defaults.key"}},
		contract.Case{
			Name: "generate-config", Method: "POST", Path: "/api/generator/generate-config", Roles: some,
			Body:     map[string]any{"server_host": "desk.example.com", "relay_host": "relay.example.com", "relay_port": 0, "client_name": []any{"a", "b"}},
			Volatile: []string{"data.config"},
		},
		contract.Case{
			Name: "generate-config-ports", Method: "POST", Path: "/api/generator/generate-config", Roles: last,
			Body:     map[string]any{"server_host": 5, "server_port": "21200"},
			Volatile: []string{"data.config"},
		},
	)
}
