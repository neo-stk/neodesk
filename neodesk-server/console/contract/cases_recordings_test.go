//go:build contract

package contract_test

import "github.com/neodeskapp/neodesk/neodesk-server/console/contract"

// Recordings kept on the server (console/routes/recordings). These routes
// came with the Go console; their goldens were recorded from Go
// (CONTRACT_RECORD_NEW).
//
// In each role's turn the role asks the rule of 900100001, starts a
// screen recording of it, uploads one piece, ends it, and reads,
// plays, downloads and deletes it as far as its permissions go; admin
// deletes what is left. The rules and the storage are read and set back
// to what they were. The NeoDesk app's side runs signed out with the
// device token of 900100001: its rule, and the RustDesk record upload
// (new, part, tail), which admin deletes again.
func init() {
	device := map[string]string{"Authorization": "Bearer {secret:device_token}"}
	signedOut := contract.Roles("signed-out")
	dev := func(c contract.Case) contract.Case {
		c.NoCSRF, c.NoCookies, c.Roles = true, true, signedOut
		return c
	}
	recording := []string{"~data.recording.id", "%data.recording.started_at", "%data.recording.last_data_at",
		"%data.recording.ended_at", "~data.recording.session_id", "~data.recording.duration_ms"}
	file := "incoming_900100001_20261129090000000_display0_vp9.webm"

	contract.Group("recordings",
		contract.Case{Name: "rule", Path: "/api/recordings/rule", Query: map[string][]string{"device_id": {"900100001"}}},
		contract.Case{Name: "rule-unknown-device", Path: "/api/recordings/rule", Query: map[string][]string{"device_id": {"contract-no-such-device"}}},
		contract.Case{
			Name: "start", Method: "POST", Path: "/api/recordings",
			Body:     map[string]any{"device_id": "900100001", "kind": "screen"},
			Capture:  map[string]string{"rec": "data.recording.id"},
			Volatile: recording,
		},
		contract.Case{Name: "start-bad-kind", Method: "POST", Path: "/api/recordings", Body: map[string]any{"device_id": "900100001", "kind": "film"}},
		contract.Case{
			Name: "upload", Method: "PUT", Path: "/api/recordings/{rec}/upload/0",
			RawBody: "a piece of a recording, 34 bytes\r\n", ContentType: "application/octet-stream",
			Headers: map[string]string{"X-Recording-Ms": "0"},
		},
		contract.Case{
			Name: "upload-out-of-order", Method: "PUT", Path: "/api/recordings/{rec}/upload/5",
			RawBody: "x", ContentType: "application/octet-stream",
		},
		contract.Case{Name: "end", Method: "POST", Path: "/api/recordings/{rec}/end", Body: map[string]any{"duration_ms": 1000}, Volatile: recording},
		contract.Case{Name: "get", Path: "/api/recordings/{rec}", Volatile: recording},
		contract.Case{
			Name: "list", Path: "/api/recordings", Query: map[string][]string{"device_id": {"900100001"}, "limit": {"1"}},
			Volatile: []string{"~data.recordings[*].id", "%data.recordings[*].started_at", "%data.recordings[*].last_data_at",
				"%data.recordings[*].ended_at", "~data.recordings[*].session_id", "~data.recordings[*].duration_ms", "~data.total"},
		},
		contract.Case{Name: "list-bad-date", Path: "/api/recordings", Query: map[string][]string{"from": {"yesterday"}}},
		contract.Case{Name: "media", Path: "/api/recordings/{rec}/media", VolatileHeaders: []string{"Last-Modified"}},
		contract.Case{Name: "media-range", Path: "/api/recordings/{rec}/media", Headers: map[string]string{"Range": "bytes=0-9"}, VolatileHeaders: []string{"Last-Modified"}},
		contract.Case{Name: "download", Path: "/api/recordings/{rec}/download", VolatileHeaders: []string{"Last-Modified", "Content-Disposition"}},
		contract.Case{Name: "delete", Method: "DELETE", Path: "/api/recordings/{rec}"},
		contract.Case{Name: "cleanup", Method: "DELETE", Path: "/api/recordings/{rec}", As: "admin"},
		contract.Case{Name: "unknown", Path: "/api/recordings/0123456789abcdef0123456789abcdef"},

		contract.Case{Name: "rules", Path: "/api/recordings/rules", Volatile: []string{"%data.rules[*].updated_at"}},
		contract.Case{
			Name: "rule-set", Method: "PUT", Path: "/api/recordings/rules",
			Body:     map[string]any{"scope": "device", "scope_id": "contract-device", "mode": "always"},
			Volatile: []string{"%data.rules[*].updated_at"},
		},
		contract.Case{Name: "rule-set-bad-mode", Method: "PUT", Path: "/api/recordings/rules", Body: map[string]any{"scope": "device", "scope_id": "contract-device", "mode": "sometimes"}},
		contract.Case{
			Name: "rule-delete", Method: "DELETE", Path: "/api/recordings/rules/device",
			Query:    map[string][]string{"scope_id": {"contract-device"}},
			Volatile: []string{"%data.rules[*].updated_at"},
		},

		contract.Case{
			Name: "storage", Path: "/api/recordings/storage",
			Volatile: []string{"~data.settings.key_id", "~data.settings.key_file", "~data.settings.default_folder", "~data.usage.bytes", "~data.usage.count", "~data.usage.recording", "~data.usage.percent"},
		},
		contract.Case{
			Name: "storage-set", Method: "PUT", Path: "/api/recordings/storage", Body: map[string]any{"warn_percent": 90},
			Volatile: []string{"~data.settings.key_id", "~data.settings.key_file", "~data.settings.default_folder", "~data.usage.bytes", "~data.usage.count", "~data.usage.recording", "~data.usage.percent"},
		},
		contract.Case{Name: "storage-set-bad", Method: "PUT", Path: "/api/recordings/storage", Body: map[string]any{"storage": "ftp"}},
		contract.Case{Name: "storage-check", Method: "POST", Path: "/api/recordings/storage/check", Body: map[string]any{}},
		contract.Case{Name: "usage", Path: "/api/recordings/usage", Volatile: []string{"~data.bytes", "~data.count", "~data.recording", "~data.percent"}},

		// The NeoDesk app on 900100001
		dev(contract.Case{Name: "device-rule", Path: "/api/nd/recording-rule", Headers: device}),
		dev(contract.Case{Name: "device-rule-without-token", Path: "/api/nd/recording-rule"}),
		dev(contract.Case{Name: "client-new-without-token", Method: "POST", Path: "/api/record", Query: map[string][]string{"type": {"new"}, "file": {file}}}),
		dev(contract.Case{
			Name: "client-new", Method: "POST", Path: "/api/record", Headers: device,
			Query:    map[string][]string{"type": {"new"}, "file": {file}},
			Capture:  map[string]string{"crec": "id"},
			Volatile: []string{"~id"},
		}),
		dev(contract.Case{
			Name: "client-part", Method: "POST", Path: "/api/record", Headers: device,
			Query:   map[string][]string{"type": {"part"}, "file": {file}, "offset": {"0"}, "length": {"10"}},
			RawBody: "OLDHEADER!", ContentType: "application/octet-stream",
		}),
		dev(contract.Case{
			Name: "client-tail", Method: "POST", Path: "/api/record", Headers: device,
			Query:   map[string][]string{"type": {"tail"}, "file": {file}, "offset": {"0"}, "length": {"10"}},
			RawBody: "NEWHEADER!", ContentType: "application/octet-stream",
		}),
		dev(contract.Case{Name: "client-bad-file", Method: "POST", Path: "/api/record", Headers: device, Query: map[string][]string{"type": {"new"}, "file": {"../x.webm"}}}),
		contract.Case{Name: "client-cleanup", Method: "DELETE", Path: "/api/recordings/{crec}", As: "admin", Roles: signedOut},
		dev(contract.Case{Name: "client-unrecorded", Method: "POST", Path: "/api/record", Headers: device, Query: map[string][]string{"type": {"unrecorded"}},
			Capture: map[string]string{"urec": "id"}, Volatile: []string{"~id"}}),
		contract.Case{Name: "client-unrecorded-cleanup", Method: "DELETE", Path: "/api/recordings/{urec}", As: "admin", Roles: signedOut},

		// A guest link's session (A297): admin makes a link that asks for
		// recording; the guest's upload token writes its own recording
		// only, reads nothing and ends with it
		contract.Case{
			Name: "guest-link", Method: "POST", Path: "/api/guest/access-links", As: "admin", Roles: signedOut,
			Body:          map[string]any{"peer_ids": []any{"900100001"}, "ttl_minutes": 5, "record": true},
			Capture:       map[string]string{"glink": "id"},
			CaptureSecret: map[string]string{"gtoken": "token"},
			Volatile:      []string{"~id", "%expires_at", "~token_prefix", "~path"},
		},
		contract.Case{Name: "guest-rule", Path: "/api/recordings/guest/rule", Roles: signedOut,
			Query: map[string][]string{"device_id": {"900100001"}, "guest": {"{secret:gtoken}"}}},
		contract.Case{Name: "guest-rule-without-link", Path: "/api/recordings/guest/rule", Roles: signedOut,
			Query: map[string][]string{"device_id": {"900100001"}}},
		contract.Case{Name: "guest-rule-other-device", Path: "/api/recordings/guest/rule", Roles: signedOut,
			Query: map[string][]string{"device_id": {"900100002"}, "guest": {"{secret:gtoken}"}}},
		contract.Case{
			Name: "guest-start", Method: "POST", Path: "/api/recordings/guest", Roles: signedOut,
			Query:         map[string][]string{"guest": {"{secret:gtoken}"}},
			Body:          map[string]any{"device_id": "900100001", "kind": "screen"},
			Capture:       map[string]string{"grec": "data.recording.id"},
			CaptureSecret: map[string]string{"gup": "data.upload_token"},
			Volatile:      recording,
		},
		contract.Case{
			Name: "guest-upload", Method: "PUT", Path: "/api/recordings/{grec}/upload/0", Roles: signedOut,
			RawBody: "frame", ContentType: "application/octet-stream", Headers: map[string]string{"X-Recording-Token": "{secret:gup}"},
		},
		contract.Case{
			Name: "guest-upload-without-token", Method: "PUT", Path: "/api/recordings/{grec}/upload/5", Roles: signedOut,
			RawBody: "x", ContentType: "application/octet-stream",
		},
		contract.Case{
			Name: "guest-other-recording", Method: "POST", Path: "/api/recordings", As: "admin", Roles: signedOut,
			Body: map[string]any{"device_id": "900100001", "kind": "screen"}, Capture: map[string]string{"arec": "data.recording.id"}, Volatile: recording,
		},
		contract.Case{
			Name: "guest-upload-to-another-recording", Method: "PUT", Path: "/api/recordings/{arec}/upload/0", Roles: signedOut,
			RawBody: "x", ContentType: "application/octet-stream", Headers: map[string]string{"X-Recording-Token": "{secret:gup}"},
		},
		contract.Case{Name: "guest-read-with-token", Path: "/api/recordings/{grec}/media", Roles: signedOut,
			Headers: map[string]string{"X-Recording-Token": "{secret:gup}"}},
		contract.Case{
			Name: "guest-end", Method: "POST", Path: "/api/recordings/{grec}/end", Roles: signedOut,
			Body: map[string]any{"duration_ms": 3000}, Headers: map[string]string{"X-Recording-Token": "{secret:gup}"}, Volatile: recording,
		},
		contract.Case{
			Name: "guest-upload-after-end", Method: "PUT", Path: "/api/recordings/{grec}/upload/5", Roles: signedOut,
			RawBody: "late", ContentType: "application/octet-stream", Headers: map[string]string{"X-Recording-Token": "{secret:gup}"},
		},
		contract.Case{Name: "guest-cleanup", Method: "DELETE", Path: "/api/recordings/{grec}", As: "admin", Roles: signedOut},
		contract.Case{Name: "guest-cleanup-other", Method: "DELETE", Path: "/api/recordings/{arec}", As: "admin", Roles: signedOut},
		contract.Case{Name: "guest-link-cleanup", Method: "DELETE", Path: "/api/guest/access-links/{glink}", As: "admin", Roles: signedOut},
	)
}
