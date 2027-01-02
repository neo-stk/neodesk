//go:build contract

package contract_test

import "github.com/neo-stk/neodesk/neodesk-server/console/contract"

// Device fields (console/routes/devicefields). These routes came with the
// Go console; their goldens were recorded from Go (CONTRACT_RECORD_NEW).
//
// In each role's turn admin makes a text field and a restricted number
// field; the role lists and reads them, changes the label, sets values on
// 900100001 (and a value that doesn't fit), reads them back, filters,
// sets one in bulk, tries a type change that the stored value doesn't
// fit, a bad order and a delete without confirm. Admin makes a field
// group by both fields, the role reads the device's groups and tries two
// field groups that are refused. Admin deletes the group and both fields
// at the end of the turn.
func init() {
	field := []string{"~data.field.id", "%data.field.created_at", "%data.field.updated_at"}
	fields := []string{"~data.fields[*].id", "%data.fields[*].created_at", "%data.fields[*].updated_at", "%data.fields[*].updated_at"}
	device := map[string][]string{"device": {"900100001"}}

	contract.Group("device-fields",
		contract.Case{
			Name: "create", Method: "POST", Path: "/api/device-fields", As: "admin",
			Body:     map[string]any{"key": "contract_customer", "label": "Customer", "type": "text", "help": "Who the computer belongs to"},
			Capture:  map[string]string{"field": "data.field.id"},
			Volatile: field,
		},
		contract.Case{
			Name: "create-restricted", Method: "POST", Path: "/api/device-fields", As: "admin",
			Body:     map[string]any{"key": "contract_price", "label": "Contract price", "type": "number", "restricted": true},
			Capture:  map[string]string{"price": "data.field.id"},
			Volatile: field,
		},
		contract.Case{Name: "list", Path: "/api/device-fields", Volatile: fields},
		contract.Case{Name: "create-bad-key", Method: "POST", Path: "/api/device-fields", Body: map[string]any{"key": "Bad Key", "label": "Bad", "type": "text"}},
		contract.Case{Name: "create-bad-type", Method: "POST", Path: "/api/device-fields", Body: map[string]any{"key": "contract_bad", "label": "Bad", "type": "colour"}},
		contract.Case{Name: "get", Path: "/api/device-fields/{field}", Volatile: field},
		contract.Case{Name: "get-unknown", Path: "/api/device-fields/999999999"},
		contract.Case{Name: "change", Method: "PATCH", Path: "/api/device-fields/{field}", Body: map[string]any{"label": "Customer name"}, Volatile: field},
		contract.Case{
			Name: "set", Method: "PUT", Path: "/api/devices/900100001/fields",
			Body:     map[string]any{"values": map[string]any{"contract_customer": "Acme"}},
			Volatile: fields,
		},
		contract.Case{Name: "set-misfit", Method: "PUT", Path: "/api/devices/900100001/fields", Body: map[string]any{"values": map[string]any{"contract_price": "lots"}}},
		contract.Case{Name: "set-unknown-key", Method: "PUT", Path: "/api/devices/900100001/fields", Body: map[string]any{"values": map[string]any{"contract_nosuch": "x"}}},
		contract.Case{Name: "device", Path: "/api/devices/900100001/fields", Volatile: fields},
		contract.Case{Name: "values", Path: "/api/device-fields/values", Query: device},
		contract.Case{Name: "values-filter", Path: "/api/device-fields/values", Query: map[string][]string{"device": {"900100001"}, "f": {"contract_customer:eq:acme"}}},
		contract.Case{Name: "values-filter-unknown", Path: "/api/device-fields/values", Query: map[string][]string{"f": {"contract_nosuch:eq:1"}}},
		contract.Case{
			Name: "bulk", Method: "POST", Path: "/api/device-fields/bulk",
			Body: map[string]any{"devices": []string{"900100001"}, "key": "contract_customer", "value": "Acme Corp"},
		},
		contract.Case{Name: "bulk-unknown-device", Method: "POST", Path: "/api/device-fields/bulk", Body: map[string]any{"devices": []string{"contract-no-such-device"}, "key": "contract_customer", "value": "x"}},
		contract.Case{Name: "change-type-misfit", Method: "PATCH", Path: "/api/device-fields/{field}", Body: map[string]any{"type": "number"}},
		contract.Case{Name: "order-bad", Method: "PUT", Path: "/api/device-fields/order", Body: map[string]any{"ids": []int{0}}},
		contract.Case{Name: "delete-unconfirmed", Method: "DELETE", Path: "/api/device-fields/{field}"},
		// A field group by both fields: each role sees only the conditions
		// on fields it sees (field groups, routes/devices/fieldgroups.go)
		contract.Case{
			Name: "group-create", Method: "POST", Path: "/api/device-groups", As: "admin",
			Body:     map[string]any{"name": "Contract big customers", "source_type": "field", "field_filter": []string{"contract_customer:notempty", "contract_price:min:100"}},
			Capture:  map[string]string{"group": "data.guid"},
			Volatile: []string{"~data.id", "~data.guid", "%data.created_at"},
		},
		contract.Case{Name: "group-create-empty", Method: "POST", Path: "/api/device-groups", Body: map[string]any{"name": "Contract empty", "source_type": "field", "field_filter": []string{}}},
		contract.Case{Name: "group-create-unknown", Method: "POST", Path: "/api/device-groups", Body: map[string]any{"name": "Contract unknown", "source_type": "field", "field_filter": []string{"contract_nosuch:eq:1"}}},
		contract.Case{
			Name: "group-memberships", Path: "/api/devices/900100001/groups",
			Volatile: []string{"~data.groups[*].id", "~data.groups[*].guid", "%data.groups[*].created_at", "~data.groups[*].member_count", "~data.memberships[*].id", "~data.memberships[*].guid", "%data.memberships[*].created_at", "~data.memberships[*].member_count"},
		},
		contract.Case{Name: "group-cleanup", Method: "DELETE", Path: "/api/device-groups/{group}", As: "admin"},
		contract.Case{Name: "cleanup", Method: "DELETE", Path: "/api/device-fields/{field}", Query: map[string][]string{"confirm": {"true"}}, As: "admin", Volatile: []string{"~data.deleted"}},
		contract.Case{Name: "cleanup-restricted", Method: "DELETE", Path: "/api/device-fields/{price}", Query: map[string][]string{"confirm": {"true"}}, As: "admin", Volatile: []string{"~data.deleted"}},
	)
}
