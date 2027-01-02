//go:build contract

package contract_test

import "github.com/neo-stk/neodesk/neodesk-server/console/contract"

// Device passwords set from the console (console/routes/devices/
// devicepassword.go, api/device_passwords.go) and the desktop app's login
// answer on the console's port (console/routes/rustdeskapi/
// devicepassword.go). These routes came with the Go console; their goldens
// were recorded from Go (CONTRACT_RECORD_NEW).
//
// Only the super admin roles hold the three device password permissions,
// so every other role gets the refusal. Device 900100018 runs a stock
// RustDesk client (the suite never marks it as taking passwords), so each
// role that may set one is refused a typed and a generated password with
// stock_client (#615), is refused Show without two-factor sign-in, sets
// and clears a policy and finds nothing to remove, so the instance is left
// without one. The passwords are made up and open nothing.
func init() {
	contract.Group("device-password",
		contract.Case{Name: "status", Path: "/api/devices/900100018/password"},
		contract.Case{Name: "status-unknown", Path: "/api/devices/999999999/password"},
		contract.Case{
			Name: "set-too-short", Method: "PUT", Path: "/api/devices/900100018/password",
			Body: map[string]any{"password": "short"},
		},
		contract.Case{
			Name: "set", Method: "PUT", Path: "/api/devices/900100018/password",
			Body: map[string]any{"password": "Made-Up-Contract-Pass"},
		},
		contract.Case{Name: "status-after-set", Path: "/api/devices/900100018/password"},
		contract.Case{
			Name: "generate", Method: "PUT", Path: "/api/devices/900100018/password",
			Body: map[string]any{"generate": true},
		},
		contract.Case{
			Name: "reveal-without-second-factor", Method: "POST", Path: "/api/devices/900100018/password/reveal",
			Body: map[string]any{"password": "not-the-account-password", "code": "000000"},
		},
		contract.Case{
			Name: "bulk-bad-target", Method: "POST", Path: "/api/device-passwords/bulk",
			Body: map[string]any{"target_type": "site", "target_id": "x", "mode": "generate"},
		},
		contract.Case{
			Name: "policy-set", Method: "PUT", Path: "/api/device-password-policies",
			Body: map[string]any{"target_type": "device", "target_id": "900100018", "rotate_days": 30, "rotate_after_session": true},
		},
		contract.Case{
			Name: "policy-read", Path: "/api/device-password-policies",
			Query: map[string][]string{"target_type": {"device"}, "target_id": {"900100018"}},
		},
		contract.Case{
			Name: "policy-clear", Method: "PUT", Path: "/api/device-password-policies",
			Body: map[string]any{"target_type": "device", "target_id": "900100018"},
		},
		contract.Case{Name: "policies", Path: "/api/device-password-policies"},
		contract.Case{Name: "remove", Method: "DELETE", Path: "/api/devices/900100018/password"},
		contract.Case{Name: "status-after-remove", Path: "/api/devices/900100018/password"},
		contract.Case{
			Name: "desktop-answer-signed-out", Method: "POST", Path: "/api/device-password/answer", NoSession: true,
			Body: map[string]any{"id": "900100018", "salt": "contract-salt", "challenge": "contract-challenge"},
		},
	)
}
