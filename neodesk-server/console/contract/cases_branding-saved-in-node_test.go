//go:build contract

package contract_test

import "github.com/neodeskapp/neodesk/neodesk-server/console/contract"

// Branding saved through the settings routes, then read by every route
// that only reads it: the bootstrap, the sign-in page's data, the boot
// script, the settings and appearance, the stylesheets, the favicon and
// the profile list. admin saves with the switch to custom branding (a save
// alone never changes the branding mode), makes a profile, deletes it,
// resets the branding and switches back to NeoDesk in every turn, so the
// instance ends as it began.
func init() {
	roles := contract.Roles("signed-out", "guest_issuer", "viewer", "operator", "admin")
	saved := map[string]any{
		"branding_mode":    "custom",
		"app_name":         "Contract Console",
		"app_description":  "Saved by the settings route",
		"theme_mode":       "dark",
		"logo_type":        "text",
		"logo_icon":        "hub",
		"logo_text":        "Contract",
		"logo_text_accent": "Co",
		"logo_svg":         `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 4 4"><rect width="4" height="4"/></svg>`,
		"favicon_svg":      `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 4 4"><circle cx="2" cy="2" r="2"/></svg>`,
		"footer_text":      "Contract footer",
		"show_powered_by":  "false",
		"login_title":      "Welcome back",
		"login_subtitle":   "Sign in to the contract console",
		"login_promo_mode": "slides",
		"login_slides": []any{
			map[string]any{"id": "s1", "slide_key": "one", "image_url": "/wallpapers/a.jpg", "title": "First", "body": "Body one", "overlay": 0.4},
			map[string]any{"id": "s2", "title": "Second", "overlay": "0.7"},
			map[string]any{"title": "Third"},
		},
		"colors":        map[string]any{"accent_blue": "#ff5500", "bg_primary": "#101010"},
		"bg_type":       "gradient",
		"bg_gradient":   "linear-gradient(90deg, #111111 0%, #222222 100%)",
		"glass_enabled": "true",
		"custom_css":    ".contract-note { color: #c00; }",
	}
	css := []string{"x-branding-revision"}
	contract.Group("branding-saved-in-node",
		contract.Case{Name: "save", Method: "POST", Path: "/api/settings/branding", Body: saved, As: "admin", Roles: roles},
		contract.Case{Name: "bootstrap", Path: "/api/console/bootstrap", Roles: roles},
		contract.Case{Name: "login-page", Path: "/api/auth/login-page", Roles: roles},
		contract.Case{Name: "boot-script", Path: "/console-boot.js", Roles: roles},
		contract.Case{Name: "settings", Path: "/api/settings/branding", Roles: roles},
		contract.Case{Name: "appearance", Path: "/api/settings/appearance", Roles: roles},
		contract.Case{Name: "stylesheet", Path: "/css/branding.css", VolatileHeaders: css, Roles: roles},
		contract.Case{Name: "theme-stylesheet", Path: "/css/theme.css", Roles: roles},
		contract.Case{Name: "favicon", Path: "/branding/favicon.svg", Roles: roles},
		contract.Case{
			Name: "profile-create", Method: "POST", Path: "/api/settings/branding/profiles",
			Body:    map[string]any{"name": "Contract profile", "description": "made by the contract suite"},
			Capture: map[string]string{"profile": "data.id"}, As: "admin", Roles: roles,
		},
		contract.Case{Name: "profiles", Path: "/api/settings/branding/profiles", Roles: roles},
		contract.Case{Name: "profile-delete", Method: "DELETE", Path: "/api/settings/branding/profiles/{profile}", As: "admin", Roles: roles},
		contract.Case{Name: "reset", Method: "POST", Path: "/api/settings/branding/reset", Body: map[string]any{}, As: "admin", Roles: roles},
		contract.Case{Name: "mode-neodesk", Method: "POST", Path: "/api/settings/branding", Body: map[string]any{"branding_mode": "neodesk"}, As: "admin", Roles: roles},
		contract.Case{Name: "bootstrap-after-reset", Path: "/api/console/bootstrap", Roles: roles},
		contract.Case{Name: "stylesheet-after-reset", Path: "/css/branding.css", VolatileHeaders: css, Roles: roles},
	)
}
