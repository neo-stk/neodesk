//go:build contract

package contract_test

import (
	"github.com/neo-stk/neodesk/neodesk-server/console/contract"
)

// Passkeys and security keys (console/routes/auth/passkey.go, the user's
// page in console/routes/users, Settings › Sign-in in
// console/routes/settings/passkeys.go). These routes came with the Go
// console; their goldens were recorded from Go. A test instance serves
// plain HTTP at a host name, where browsers offer no passkeys: the
// ceremonies answer 409 passkey_unavailable after their other checks,
// which is what the cases pin. The ceremonies themselves are covered by
// the Go tests with a software authenticator. The settings are put back
// at the end of each turn.
func init() {
	admins := contract.Roles("server_admin", "admin")
	// Every role that may change the settings puts them back in its turn
	settingsWriters := contract.Roles("server_admin", "super_admin", "admin")
	contract.Group("passkeys",
		contract.Case{Name: "list", Path: "/api/auth/passkeys"},
		contract.Case{Name: "register-options-no-password", Method: "POST", Path: "/api/auth/passkeys/register/options", Body: map[string]any{}},
		contract.Case{Name: "register-options-wrong-password", Method: "POST", Path: "/api/auth/passkeys/register/options",
			Body: map[string]any{"password": "not-the-password"}, Roles: admins},
		contract.Case{Name: "register-no-name", Method: "POST", Path: "/api/auth/passkeys/register", Body: map[string]any{}},
		contract.Case{Name: "register-no-credential", Method: "POST", Path: "/api/auth/passkeys/register",
			Body: map[string]any{"name": "Laptop"}, Roles: admins},
		contract.Case{Name: "rename-unknown", Method: "PATCH", Path: "/api/auth/passkeys/999999999", Body: map[string]any{"name": "Laptop"}},
		contract.Case{Name: "rename-bad-name", Method: "PATCH", Path: "/api/auth/passkeys/999999999", Body: map[string]any{"name": ""}, Roles: admins},
		contract.Case{Name: "remove-unknown", Method: "DELETE", Path: "/api/auth/passkeys/999999999"},
		contract.Case{Name: "signin-options", Method: "POST", Path: "/api/auth/passkeys/signin/options", Body: map[string]any{}},
		contract.Case{Name: "signin-options-second-step", Method: "POST", Path: "/api/auth/passkeys/signin/options",
			Body: map[string]any{"step": "second"}, Roles: admins},
		contract.Case{Name: "signin", Method: "POST", Path: "/api/auth/passkeys/signin", Body: map[string]any{"credential": map[string]any{"id": "x"}}},
		contract.Case{Name: "confirm-options", Method: "POST", Path: "/api/auth/passkeys/confirm/options", Body: map[string]any{}},
		contract.Case{Name: "confirm", Method: "POST", Path: "/api/auth/passkeys/confirm", Body: map[string]any{"credential": map[string]any{"id": "x"}}},
		contract.Case{Name: "user-passkeys-unknown", Path: "/api/users/999999999/passkeys"},

		contract.Case{Name: "settings", Path: "/api/settings/passkeys"},
		contract.Case{Name: "settings-nothing", Method: "PUT", Path: "/api/settings/passkeys", Body: map[string]any{}, Roles: admins},
		contract.Case{Name: "settings-unknown-role", Method: "PUT", Path: "/api/settings/passkeys",
			Body: map[string]any{"required_roles": []any{"wizard"}}, Roles: admins},
		contract.Case{Name: "settings-signin-not-a-switch", Method: "PUT", Path: "/api/settings/passkeys",
			Body: map[string]any{"signin": "yes"}, Roles: admins},
		contract.Case{Name: "settings-set", Method: "PUT", Path: "/api/settings/passkeys",
			Body: map[string]any{"signin": false, "required_roles": []any{"guest_issuer", "operator", "guest_issuer"}}},
		contract.Case{Name: "settings-after-set", Path: "/api/settings/passkeys", Roles: settingsWriters},
		contract.Case{Name: "settings-back", Method: "PUT", Path: "/api/settings/passkeys",
			Body: map[string]any{"signin": true, "required_roles": []any{}}, Roles: settingsWriters},
	)
}
