//go:build contract

package contract_test

import (
	"github.com/neo-stk/neodesk/neodesk-server/console/contract"
)

// The console network restriction, Settings › Sign-in › Allowed networks
// (console/routes/settings/consoleallowfrom.go). The routes came with the
// Go console; their goldens were recorded from Go. The cases never save a
// list: one that leaves out the suite's own address is refused, and one
// with it would sign the other roles' turns out of a shared instance.
func init() {
	admins := contract.Roles("server_admin", "admin")
	contract.Group("console-allow-from",
		contract.Case{Name: "read", Path: "/api/settings/console-allow-from"},
		contract.Case{Name: "nothing", Method: "PUT", Path: "/api/settings/console-allow-from",
			Body: map[string]any{}, Roles: admins},
		contract.Case{Name: "not-an-address", Method: "PUT", Path: "/api/settings/console-allow-from",
			Body: map[string]any{"allow_from": "192.0.2.0/24, nope"}, Roles: admins},
		contract.Case{Name: "not-text", Method: "PUT", Path: "/api/settings/console-allow-from",
			Body: map[string]any{"allow_from": true}, Roles: admins},
		contract.Case{Name: "without-your-address", Method: "PUT", Path: "/api/settings/console-allow-from",
			Body: map[string]any{"allow_from": "192.0.2.0/24"}, Roles: admins},
	)
}
