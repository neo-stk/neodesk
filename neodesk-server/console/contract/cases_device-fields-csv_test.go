//go:build contract

package contract_test

import (
	"github.com/neo-stk/neodesk/neodesk-server/console/contract"
)

// The CSV export and import of device field values and the device field
// presets of enrollment tokens (console/routes/devicefields/csv.go,
// console/routes/tokens/presets.go). These routes came with the Go
// console; their goldens are recorded from Go.
//
// In every role's turn admin makes a text field and a restricted number
// field, the role exports and imports (device.view exports,
// device.fields_edit imports, device.fields_restricted sees the
// restricted column), and admin deletes both fields with their values at
// the end of the turn. The import writes on 900100020 and 900100021,
// which have no values afterwards. The token cases are refusals and a
// read of a token nothing has: a token made here would move the ids the
// tokens groups' answers carry.
func init() {
	// The export's file name holds the day it was made
	dated := []string{"content-disposition"}
	csvFile := "id,contract_customer\r\n900100020,Acme\r\n900100021,-\r\n999999999,Nobody\r\n"
	contract.Group("device-fields-csv",
		contract.Case{
			Name: "setup-field", Method: "POST", Path: "/api/device-fields", As: "admin",
			Body:    map[string]any{"key": "contract_customer", "label": "Contract customer", "type": "text"},
			Capture: map[string]string{"customer_field": "data.field.id"},
		},
		contract.Case{
			Name: "setup-restricted-field", Method: "POST", Path: "/api/device-fields", As: "admin",
			Body:    map[string]any{"key": "contract_price", "label": "Contract price", "type": "number", "restricted": true},
			Capture: map[string]string{"price_field": "data.field.id"},
		},
		contract.Case{
			Name: "setup-values", Method: "POST", Path: "/api/device-fields/bulk", As: "admin",
			Body: map[string]any{"devices": []any{"900100021"}, "key": "contract_price", "value": 4711},
		},

		// Export
		contract.Case{Name: "export", Path: "/api/device-fields/export", VolatileHeaders: dated, Query: map[string][]string{"keys": {"contract_customer,contract_price"}}},
		contract.Case{Name: "export-semicolon", Path: "/api/device-fields/export", VolatileHeaders: dated, Query: map[string][]string{"keys": {"contract_customer"}, "sep": {"semicolon"}}},
		contract.Case{Name: "export-unknown-key", Path: "/api/device-fields/export", Query: map[string][]string{"keys": {"nosuch"}}},
		contract.Case{Name: "export-bad-separator", Path: "/api/device-fields/export", Query: map[string][]string{"sep": {"pipe"}}},
		contract.Case{Name: "export-filter-restricted", Path: "/api/device-fields/export", VolatileHeaders: dated, Query: map[string][]string{"f": {"contract_price:min:1"}}},

		// Import
		contract.Case{
			Name: "import-dry-run", Method: "POST", Path: "/api/device-fields/import",
			Query: map[string][]string{"dry_run": {"true"}}, RawBody: csvFile, ContentType: "text/csv",
		},
		contract.Case{
			Name: "import-dry-run-restricted-column", Method: "POST", Path: "/api/device-fields/import",
			Query: map[string][]string{"dry_run": {"true"}}, RawBody: "id,contract_price\n900100020,5\n", ContentType: "text/csv",
		},
		contract.Case{
			Name: "import-dry-run-multipart", Method: "POST", Path: "/api/device-fields/import",
			Multipart: []contract.Part{
				{Field: "file", FileName: "values.csv", ContentType: "text/csv", Content: []byte("id;contract_customer\n900100020;Initech\n")},
				{Field: "dry_run", Content: []byte("true")},
			},
		},
		contract.Case{
			Name: "import-no-id-column", Method: "POST", Path: "/api/device-fields/import",
			Query: map[string][]string{"dry_run": {"true"}}, RawBody: "contract_customer\nAcme\n", ContentType: "text/csv",
		},
		contract.Case{
			Name: "import-problems", Method: "POST", Path: "/api/device-fields/import",
			RawBody: csvFile, ContentType: "text/csv",
		},
		contract.Case{
			Name: "import-stale-plan", Method: "POST", Path: "/api/device-fields/import",
			Query: map[string][]string{"skip_bad_rows": {"true"}, "plan_id": {"0000000000000000"}}, RawBody: csvFile, ContentType: "text/csv",
		},
		contract.Case{
			Name: "import-skip-bad-rows", Method: "POST", Path: "/api/device-fields/import",
			Query: map[string][]string{"skip_bad_rows": {"true"}}, RawBody: csvFile, ContentType: "text/csv",
		},
		contract.Case{Name: "export-after-import", Path: "/api/device-fields/export", VolatileHeaders: dated, Query: map[string][]string{"keys": {"contract_customer"}}},

		// Presets of enrollment tokens: refusals before any token is made
		contract.Case{
			Name: "token-preset-misfit", Method: "POST", Path: "/api/panel/tokens",
			Body: map[string]any{"name": "never made", "max_uses": 1, "field_presets": map[string]any{"contract_price": "a lot"}},
		},
		contract.Case{
			Name: "token-preset-unknown-key", Method: "POST", Path: "/api/panel/tokens",
			Body: map[string]any{"name": "never made", "max_uses": 1, "field_presets": map[string]any{"nosuch": "x"}},
		},
		contract.Case{
			Name: "token-preset-not-an-object", Method: "POST", Path: "/api/panel/tokens",
			Body: map[string]any{"name": "never made", "max_uses": 1, "field_presets": "contract_customer=Acme"},
		},
		contract.Case{Name: "token-presets-of-no-token", Path: "/api/panel/tokens/999999999/field-presets"},

		// Cleanup
		contract.Case{Name: "cleanup-field", Method: "DELETE", Path: "/api/device-fields/{customer_field}", Query: map[string][]string{"confirm": {"true"}}, As: "admin"},
		contract.Case{Name: "cleanup-restricted-field", Method: "DELETE", Path: "/api/device-fields/{price_field}", Query: map[string][]string{"confirm": {"true"}}, As: "admin"},
	)
}
