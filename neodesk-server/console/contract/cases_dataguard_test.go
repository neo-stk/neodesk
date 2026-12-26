//go:build contract

package contract_test

import (
	"net/url"

	"github.com/neodeskapp/neodesk/neodesk-server/console/contract"
)

// Data guard: the policy and event routes people use, and at the end the
// two device routes (dlp-policies, dlp-events). These take a device token,
// which the suite has none of: the headers of a case are written into its
// golden. So their cases show what comes before the route, the event list
// stays empty, and the answers with a token are pinned by
// routes/dataguard/testdata/node_device_*.json. The same routes answer
// under /api/nd, which the matrix and routes/dataguard cover.
//
// A role's turn creates three policies, works on the first and deletes
// them.
func init() {
	event := map[string]any{"event_source": "usb", "event_type": "violation", "details": map[string]any{"path": "E:\\"}}
	unknown := map[string]string{"Authorization": "Bearer contract-no-such-token"}
	const (
		mount  = "/api/dataguard"
		policy = "policy_dataguard"
		second = "second_dataguard"
		third  = "third_dataguard"
	)
	contract.Group("dataguard",
		contract.Case{Name: "dataguard-list-empty", Path: mount + "/policies"},
		contract.Case{
			Name: "dataguard-create", Method: "POST", Path: mount + "/policies",
			Body: map[string]any{
				"name": "  Block USB sticks ", "description": "No mass storage", "policy_type": "usb", "action": "block", "scope": "all",
				"enabled": true, "rules": []any{map[string]any{"rule_type": "usb", "action": "block", "filter": "*"}},
			},
			Capture: map[string]string{policy: "id"},
		},
		contract.Case{
			Name: "dataguard-create-with-defaults", Method: "POST", Path: mount + "/policies",
			Body:    map[string]any{"name": "Defaults"},
			Capture: map[string]string{second: "id"},
		},
		contract.Case{
			Name: "dataguard-create-other-types", Method: "POST", Path: mount + "/policies",
			Body: map[string]any{
				"name": "Types", "description": 5, "policy_type": 0, "action": "", "scope": 1.5, "enabled": 0,
				"rules": []any{1.0, "text", nil, true, []any{2, []any{}}, map[string]any{"b": 1, "10": "x", "2": "y", "a": map[string]any{}}},
			},
			Capture: map[string]string{third: "id"},
		},
		contract.Case{Name: "dataguard-create-without-name", Method: "POST", Path: mount + "/policies", Body: map[string]any{"description": "nameless"}},
		contract.Case{Name: "dataguard-create-blank-name", Method: "POST", Path: mount + "/policies", Body: map[string]any{"name": "   "}},
		contract.Case{Name: "dataguard-create-name-number", Method: "POST", Path: mount + "/policies", Body: map[string]any{"name": 7}},
		contract.Case{Name: "dataguard-create-rules-object", Method: "POST", Path: mount + "/policies", Body: map[string]any{"name": "x", "rules": map[string]any{}}},
		contract.Case{Name: "dataguard-create-rules-text", Method: "POST", Path: mount + "/policies", Body: map[string]any{"name": "x", "rules": "[]"}},
		contract.Case{Name: "dataguard-create-rules-null", Method: "POST", Path: mount + "/policies", Body: map[string]any{"name": "x", "rules": nil}},
		contract.Case{Name: "dataguard-create-flag-in-a-text-field", Method: "POST", Path: mount + "/policies", Body: map[string]any{"name": "x", "description": true}},
		contract.Case{Name: "dataguard-create-without-csrf-token", Method: "POST", Path: mount + "/policies", Body: map[string]any{"name": "x"}, NoCSRF: true},
		contract.Case{
			Name: "dataguard-create-as-form", Method: "POST", Path: mount + "/policies",
			RawBody: "name=Form+policy", ContentType: "application/x-www-form-urlencoded",
		},

		contract.Case{Name: "dataguard-read", Path: mount + "/policies/{" + policy + "}"},
		contract.Case{Name: "dataguard-read-other-types", Path: mount + "/policies/{" + third + "}"},
		contract.Case{Name: "dataguard-read-id-with-fraction", Path: mount + "/policies/{" + policy + "}.0"},
		contract.Case{Name: "dataguard-read-id-not-a-number", Path: mount + "/policies/abc"},
		contract.Case{Name: "dataguard-read-missing", Path: mount + "/policies/999999999"},
		contract.Case{Name: "dataguard-list", Path: mount + "/policies"},
		contract.Case{Name: "dataguard-list-head", Method: "HEAD", Path: mount + "/policies"},

		contract.Case{
			Name: "dataguard-update", Method: "PATCH", Path: mount + "/policies/{" + policy + "}",
			Body: map[string]any{"name": "Watch USB sticks", "description": "", "action": "log", "enabled": false, "rules": []any{}},
		},
		contract.Case{Name: "dataguard-update-enabled-by-truth", Method: "PATCH", Path: mount + "/policies/{" + policy + "}", Body: map[string]any{"enabled": "no"}},
		contract.Case{Name: "dataguard-update-nothing", Method: "PATCH", Path: mount + "/policies/{" + policy + "}", Body: map[string]any{"unknown": 1}},
		contract.Case{Name: "dataguard-update-rules-object", Method: "PATCH", Path: mount + "/policies/{" + policy + "}", Body: map[string]any{"rules": map[string]any{"a": 1}}},
		contract.Case{Name: "dataguard-update-name-null", Method: "PATCH", Path: mount + "/policies/{" + policy + "}", Body: map[string]any{"name": nil}},
		contract.Case{Name: "dataguard-update-flag-in-a-text-field", Method: "PATCH", Path: mount + "/policies/{" + policy + "}", Body: map[string]any{"scope": true}},
		contract.Case{Name: "dataguard-update-missing", Method: "PATCH", Path: mount + "/policies/999999999", Body: map[string]any{"name": "x"}},
		contract.Case{Name: "dataguard-update-missing-with-bad-rules", Method: "PATCH", Path: mount + "/policies/999999999", Body: map[string]any{"rules": 1}},
		contract.Case{Name: "dataguard-read-after-updates", Path: mount + "/policies/{" + policy + "}"},

		contract.Case{Name: "dataguard-events", Path: mount + "/events"},
		contract.Case{
			Name: "dataguard-events-filtered", Path: mount + "/events",
			Query: url.Values{"device_id": {"900100001"}, "event_source": {"usb"}, "event_type": {"info"}, "limit": {"5"}, "from": {"2000-01-01"}, "to": {"2100-01-01"}},
		},
		contract.Case{Name: "dataguard-events-limit-not-a-number", Path: mount + "/events", Query: url.Values{"limit": {"abc"}}},
		contract.Case{Name: "dataguard-events-limit-half", Path: mount + "/events", Query: url.Values{"limit": {"1.5"}}},
		contract.Case{Name: "dataguard-events-limit-negative", Path: mount + "/events", Query: url.Values{"limit": {"-1"}}},
		contract.Case{Name: "dataguard-events-device-twice", Path: mount + "/events", Query: url.Values{"device_id": {"a", "b"}}},
		contract.Case{Name: "dataguard-events-device-in-brackets", Path: mount + "/events", Query: url.Values{"device_id[]": {"a"}}},
		contract.Case{Name: "dataguard-events-device-object", Path: mount + "/events", Query: url.Values{"device_id[x]": {"a"}}},
		contract.Case{Name: "dataguard-stats", Path: mount + "/stats"},

		contract.Case{Name: "dataguard-delete-without-csrf-token", Method: "DELETE", Path: mount + "/policies/{" + policy + "}", NoCSRF: true},
		contract.Case{Name: "dataguard-delete", Method: "DELETE", Path: mount + "/policies/{" + policy + "}"},
		contract.Case{Name: "dataguard-delete-again", Method: "DELETE", Path: mount + "/policies/{" + policy + "}"},
		contract.Case{Name: "dataguard-delete-id-not-a-number", Method: "DELETE", Path: mount + "/policies/abc"},
		contract.Case{Name: "dataguard-delete-second", Method: "DELETE", Path: mount + "/policies/{" + second + "}"},
		contract.Case{Name: "dataguard-delete-third", Method: "DELETE", Path: mount + "/policies/{" + third + "}"},
		contract.Case{Name: "dataguard-list-after-deletes", Path: mount + "/policies"},

		// The device routes. The CSRF gate lets a write without a session
		// through below /api/nd/ and checks every other write.
		contract.Case{Name: "dataguard-device-policies-without-token", Path: mount + "/dlp-policies"},
		contract.Case{Name: "dataguard-device-policies-unknown-token", Path: mount + "/dlp-policies", Headers: unknown},
		contract.Case{Name: "dataguard-device-policies-device-id-alone", Path: mount + "/dlp-policies", Headers: map[string]string{"X-Device-Id": "900100001"}},
		contract.Case{Name: "dataguard-device-policies-as-a-device", Path: mount + "/dlp-policies", Headers: unknown, NoCookies: true, Roles: contract.Roles("signed-out")},
		contract.Case{Name: "dataguard-device-event-without-token", Method: "POST", Path: mount + "/dlp-events", Body: event},
		contract.Case{Name: "dataguard-device-event-unknown-token", Method: "POST", Path: mount + "/dlp-events", Body: event, Headers: unknown},
		contract.Case{Name: "dataguard-device-event-without-csrf-token", Method: "POST", Path: mount + "/dlp-events", Body: event, Headers: unknown, NoCSRF: true},
		contract.Case{
			Name: "dataguard-device-event-as-a-device", Method: "POST", Path: mount + "/dlp-events", Body: event, Headers: unknown,
			NoCSRF: true, NoCookies: true, Roles: contract.Roles("signed-out"),
		},
	)
}
