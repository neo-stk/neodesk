package limits

import (
	"encoding/json"
	"strings"
	"testing"
)

// The apps' requests with every value at its longest fit the client API port.
// An app that sends a new field or a new request adds it here. The fields of
// the registration the server reads are checked at their caps in package api.
func TestTheAppsLargestBodiesFit(t *testing.T) {
	type m = map[string]any
	// a quote takes two bytes in JSON, and an ID is at most 16 characters
	long := func(n int) string { return strings.Repeat(`"`, n) }
	id, uuid, nonce := strings.Repeat("1", 16), strings.Repeat("u", 88), strings.Repeat("n", 36)
	abilities := make([]string, 60) // twice what 1.7.1 has
	for i := range abilities {
		abilities[i] = "response_block_sessions_v10"
	}
	identity := m{
		"product_sku": "neodesk-headless", "conn_mode": "incoming-only", "app_name": long(100), "companion": true,
		"fleet_admin": true, "capabilities": abilities, "enrollment_status": "approved", "branding_revision": 1 << 40,
		"branding_source": "server", "effective_conn_mode": "incoming-only", "policy_revision": 1 << 40,
		"policy_status": "rejected", "last_command_id": strings.Repeat("c", 128), "policy_error": long(200),
		"shell_user": long(64), "shell_root": false,
	}
	with := func(more m) m {
		out := m{}
		for _, fields := range []m{identity, more} {
			for name, value := range fields {
				out[name] = value
			}
		}
		return out
	}
	files := make([][]any, 10)
	for i := range files {
		files[i] = []any{long(255), 1 << 50}
	}
	info := func(v m) string {
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for path, body := range map[string]m{
		"/api/devices/register": with(m{
			"device_id": id, "uuid": uuid, "hostname": long(255), "platform": "windows", "version": "27.10.10-test.1234",
			"device_type": "neodesk-desktop", "tags": "neodesk-support,incoming-only", "public_key": strings.Repeat("k", 44),
			"token": long(128), "group": long(128), "admission": strings.Repeat("a", 128),
		}),
		"/api/heartbeat": with(m{"id": id, "uuid": uuid, "ver": 1 << 40, "conns": make([]int, 200), "modified_at": 1 << 50}),
		"/api/sysinfo": with(m{
			"id": id, "uuid": uuid, "version": "27.10.10-test.1234", "cpu": long(200), "cpu_name": long(200), "memory": "1024.55GB",
			"os": long(200), "hostname": long(255), "domain": long(255), "username": long(255), "upstream_repo": long(100), "source_repo": long(100),
		}),
		"/api/audit/conn": {
			"id": id, "uuid": uuid, "conn_id": 1 << 31, "session_id": uint64(1) << 63, "nonce": nonce, "age_seconds": 604800,
			"peer": []string{long(128), long(128)}, "type": 0, "primary_auth": 1, "two_factor": 1, "target": long(128), "conn_audit_ref": nonce,
		},
		"/api/audit/alarm": {
			"id": id, "uuid": uuid, "conn_id": 1 << 31, "nonce": nonce, "typ": 10, "conn_audit_ref": nonce,
			"info": info(m{"id": long(128), "name": long(128), "ip": strings.Repeat("f", 45), "conn_type": "port_forward", "message": long(100)}),
		},
		"/api/audit/file": {
			"id": id, "uuid": uuid, "conn_id": 1 << 31, "nonce": nonce, "age_seconds": 604800, "peer_id": long(128), "type": 1, "is_file": false,
			"path": long(512), "info": info(m{"ip": strings.Repeat("f", 45), "name": long(128), "num": 1 << 40, "files": files}),
		},
		"/api/devices/deploy":         {"id": id, "uuid": uuid, "pk": strings.Repeat("k", 44)},
		"/api/device-password/answer": {"id": id, "salt": strings.Repeat("s", 64), "challenge": strings.Repeat("c", 64)},
		"/api/devices/1234567890123456/assign": {
			"user_name": long(255), "strategy_name": long(255), "address_book_name": long(255), "address_book_tag": long(255),
			"device_group_name": long(255), "device_username": long(255), "device_name": long(255), "note": long(1000),
		},
	} {
		if size, limit := int64(len(info(body))), BodyLimit(path); size > limit {
			t.Errorf("%s: %d bytes at the most, the port takes %d", path, size, limit)
		}
	}
}
