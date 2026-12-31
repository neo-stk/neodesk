package onboard_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestSeveralServicesAreApprovedAtOnce: the keys of the background services
// of Macs that are in the console already wait in one list, one request
// approves those that were shown, and an approval can be taken back.
func TestSeveralServicesAreApprovedAtOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		admin := w.browser("admin")
		one, two := w.macWaits(t, "289485451", 0xA1), w.macWaits(t, "289485452", 0xB2)
		list := admin.do(http.MethodGet, "/api/onboard/service-keys", "")
		for _, want := range []string{one, two, `"serial":"C289485451"`, `"device_id":"289485452"`} {
			if list.status != http.StatusOK || !strings.Contains(list.body, want) {
				t.Fatalf("the list lacks %s: %d %s", want, list.status, list.body)
			}
		}
		if res := w.browser("operator").do(http.MethodPost, "/api/onboard/service-keys/approve", `{"keys":["289485451=`+one+`"]}`); res.status != http.StatusForbidden {
			t.Fatalf("an operator approved: %d %s", res.status, res.body)
		}
		// A broken entry behind a good one: nothing is approved
		if res := admin.do(http.MethodPost, "/api/onboard/service-keys/approve", `{"keys":["289485451=`+one+`","broken"]}`); res.status != http.StatusBadRequest {
			t.Fatalf("a broken entry: %d %s", res.status, res.body)
		}
		if list := admin.do(http.MethodGet, "/api/onboard/service-keys", ""); !strings.Contains(list.body, one) {
			t.Fatalf("a refused request approved a key: %s", list.body)
		}
		// The second one's fingerprint is another's: it goes on waiting
		res := admin.do(http.MethodPost, "/api/onboard/service-keys/approve", `{"keys":["289485451=`+one+`","289485452=`+one+`"]}`)
		if res.status != http.StatusOK || !strings.Contains(res.body, `"results":[{"device_id":"289485451"},{`) || !strings.Contains(res.body, `"error":"service_key_changed"`) {
			t.Fatalf("approve: %d %s", res.status, res.body)
		}
		page := admin.do(http.MethodGet, "/api/devices/289485451", "")
		if !strings.Contains(page.body, `"service_key":{"approved":{`) || !strings.Contains(page.body, `"approved_by":"e2e_admin"`) {
			t.Fatalf("the device page: %s", page.body)
		}
		if list := admin.do(http.MethodGet, "/api/onboard/service-keys", ""); strings.Contains(list.body, one) || !strings.Contains(list.body, two) {
			t.Fatalf("the list after it: %s", list.body)
		}
		for _, step := range []struct{ id, verb, fingerprint string }{{"289485451", "withdraw", one}, {"289485452", "refuse", two}} {
			if res := admin.do(http.MethodPost, "/api/onboard/devices/"+step.id+"/service-key/"+step.verb, `{"fingerprint":"`+step.fingerprint+`"}`); res.status != http.StatusOK {
				t.Fatalf("%s: %d %s", step.verb, res.status, res.body)
			}
			if page := admin.do(http.MethodGet, "/api/devices/"+step.id, ""); strings.Contains(page.body, `"approved":{`) || !strings.Contains(page.body, `"refused":true`) {
				t.Fatalf("after %s: %s", step.verb, page.body)
			}
		}
	})
}

// TestServiceKeysKeepToTheAccountsDevices: an account that may admit
// computers, but sees only some, finds and decides only about the keys of
// those.
func TestServiceKeysKeepToTheAccountsDevices(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		if err := w.gdb.SetRolePermission("operator", "enrollment.approve", true); err != nil {
			t.Fatal(err)
		}
		open, closed := w.macWaits(t, "289485451", 0xA1), w.macWaits(t, "289485452", 0xB2)
		// A group with an access list closes the second one to everyone but
		// the admin
		for _, q := range []string{
			`INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-closed', 'Closed', '', '', 'manual', '')`,
			`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 1 FROM device_groups WHERE guid = 'g-closed'`,
			`INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, '289485452' FROM device_groups WHERE guid = 'g-closed'`,
		} {
			if _, err := sdb.Exec(context.Background(), q); err != nil {
				t.Fatal(err)
			}
		}
		admin, operator := w.browser("admin"), w.browser("operator")
		if list := operator.do(http.MethodGet, "/api/onboard/service-keys", ""); list.status != http.StatusOK || !strings.Contains(list.body, open) || strings.Contains(list.body, closed) {
			t.Fatalf("the operator's list: %d %s", list.status, list.body)
		}
		if res := operator.do(http.MethodPost, "/api/onboard/service-keys/approve", `{"keys":["289485451=`+open+`","289485452=`+closed+`"]}`); !strings.Contains(res.body, `{"device_id":"289485451"},{"device_id":"289485452","error":"no_service_key"}`) {
			t.Fatalf("the operator approves both: %d %s", res.status, res.body)
		}
		for _, path := range []string{"service-key/refuse", "service-key/withdraw", "approve-key"} {
			for _, id := range []string{"289485452", "%20289485452", "289485452%20", "%C2%85289485452"} {
				if res := operator.do(http.MethodPost, "/api/onboard/devices/"+id+"/"+path, `{"fingerprint":"`+closed+`"}`); res.status != http.StatusForbidden {
					t.Errorf("%s of %s by the operator: %d %s", path, id, res.status, res.body)
				}
			}
		}
		if list := admin.do(http.MethodGet, "/api/onboard/service-keys", ""); strings.Contains(list.body, open) || !strings.Contains(list.body, closed) {
			t.Fatalf("the admin's list after it: %s", list.body)
		}
	})
}

// macWaits puts a Mac into the console whose background service waits for the
// approval of its key, and answers that key's fingerprint.
func (w *world) macWaits(t *testing.T, id string, first byte) string {
	t.Helper()
	admin := w.browser("admin")
	lab := newLabKey(t)
	code := str(admin.do(http.MethodPost, "/api/onboard/invites", `{"name":"Lab","lifetime_hours":24,"uses":1}`).json(t), "code")
	if res := w.app().do(http.MethodPost, "/api/onboard/join",
		`{"code":"`+code+`","device_id":"`+id+`","uuid":"machine-`+id+`","hostname":"mac-`+id+`","platform":"macos","public_key":"`+lab.b64+`"}`); res.status != http.StatusOK {
		t.Fatalf("join %s: %d %s", id, res.status, res.body)
	}
	key := make([]byte, 32)
	key[0] = first
	record, _ := json.Marshal(map[string]any{"request": map[string]any{
		"key": base64.StdEncoding.EncodeToString(key), "device_key": lab.b64, "ip": "198.51.100.4", "at": "2026-12-24T01:00:00.000Z",
		"computer": map[string]any{"name": "mac-" + id, "model": "Mac14,2", "serial": "C" + id, "system": "macOS 15.6"}}})
	if _, err := w.db.Exec(context.Background(), `INSERT INTO server_config (key, value) VALUES (?, ?)`, "device_service_key_"+id, string(record)); err != nil {
		t.Fatal(err)
	}
	return hexGroups(key[:8])
}

func hexGroups(b []byte) string {
	const digits = "0123456789ABCDEF"
	parts := make([]string, len(b))
	for i, c := range b {
		parts[i] = string([]byte{digits[c>>4], digits[c&15]})
	}
	return strings.Join(parts, ":")
}
