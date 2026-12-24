//go:build contract

package contract_test

import (
	"github.com/neodeskapp/neodesk/neodesk-server/console/contract"
)

// Devices without a desktop (A281 to A284): who a device's shell runs as,
// setting it, and the question such a device asks about a shell or file
// caller. The seed has no device without a desktop, so the reads show the
// answer for a device with one and the writes the refusals in front of
// the store; console/routes/devices/shell_test.go and
// console/routes/onboard/shell_test.go cover the rest.
func init() {
	device := map[string]string{"Authorization": "Bearer {secret:device_token}", "X-Device-Id": "900100001"}
	caller := func(kind string) map[string]any {
		return map[string]any{"session": "0e6b9c1e-5d8f-4f3a-9a52-6c1f2f0d7a11", "secret": "contract", "kind": kind}
	}
	asDevice := contract.Roles("signed-out")
	contract.Group("headless",
		contract.Case{Name: "shell", Path: "/api/devices/900100018/shell"},
		contract.Case{
			Name: "shell-user-not-headless", Method: "PUT", Path: "/api/devices/900100018/shell-user",
			Body: map[string]any{"shell_user": "ops"},
		},
		contract.Case{Name: "shell-user-no-body", Method: "PUT", Path: "/api/devices/900100018/shell-user", Body: map[string]any{}},
		contract.Case{
			Name: "shell-user-unknown", Method: "PUT", Path: "/api/devices/999999999/shell-user",
			Body: map[string]any{"shell_user": "ops"},
		},
		contract.Case{
			Name: "caller-plain-http", Method: "POST", Path: "/api/nd/shell/caller", Body: caller("terminal"),
			Headers: device, NoCSRF: true, NoCookies: true, Roles: asDevice,
		},
		contract.Case{
			Name: "caller-bad-kind", Method: "POST", Path: "/api/nd/shell/caller", Body: caller("screen"),
			Headers: device, NoCSRF: true, NoCookies: true, Roles: asDevice,
		},
		contract.Case{
			Name: "caller-without-token", Method: "POST", Path: "/api/nd/shell/caller", Body: caller("files"),
			NoCSRF: true, NoCookies: true, Roles: asDevice,
		},
	)
}
