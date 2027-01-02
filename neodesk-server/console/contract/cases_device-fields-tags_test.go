//go:build contract

package contract_test

import "github.com/neo-stk/neodesk/neodesk-server/console/contract"

// Tags name:value as device fields (console/routes/devicefields/tags.go).
// These routes came with the Go console; their goldens are recorded from
// Go (CONTRACT_RECORD_NEW).
//
// The preview runs for every role: the server-level roles with
// device.fields_edit get the tag groups of the seeded devices, the others
// the refusal. The conversion runs only as admin and only with requests
// that are refused (no names, a name no device has, no token), so the
// instance keeps no fields for the groups after this one.
func init() {
	const path = "/api/device-fields/tag-conversion"
	admin := contract.Roles("admin")
	contract.Group("device-fields-tags",
		contract.Case{Name: "preview", Path: path},
		contract.Case{Name: "convert-nothing", Method: "POST", Path: path, Body: map[string]any{"fields": []any{}}, Roles: admin},
		contract.Case{Name: "convert-unknown-name", Method: "POST", Path: path,
			Body: map[string]any{"fields": []any{map[string]any{"name": "no-such-tag-name"}}}, Roles: admin},
		contract.Case{Name: "convert-without-token", Method: "POST", Path: path,
			Body: map[string]any{"fields": []any{map[string]any{"name": "customer"}}}, Roles: admin, NoCSRF: true},
	)
}
