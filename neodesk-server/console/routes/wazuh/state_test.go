package wazuh_test

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	core "github.com/neo-stk/neodesk/neodesk-server/console/wazuh"
)

func TestStateListRoutePreservesThePageReadTime(t *testing.T) {
	w, _ := agentWorld(t, nil)
	srv := recordedWazuh(t, map[string]string{
		"GET /agents":                                  "agents_three",
		"GET /agents/002/config/agent/labels":          "agent_labels",
		"POST /wazuh-states-vulnerabilities-*/_search": "state_recorded_vulnerability",
	})
	credentials, err := json.Marshal(map[string]any{
		"name": "Device state", "api_url": srv.URL, "ca_certs": caOf(srv),
		"api_user": "neodesk", "api_password": "Api-Passw0rd.",
		"indexer_url": srv.URL, "indexer_user": "neodesk", "indexer_password": "Indexer-Passw0rd.",
		"sync": map[string]bool{"agents": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	admin := w.As("super_admin")
	var connection view
	data(t, admin.Do("POST", base, string(credentials)), &connection)
	conn := base + "/" + connection.ID
	data(t, admin.Do("POST", conn+"/sync", "{}"), nil)
	data(t, admin.Do("PUT", conn+"/agents/001/link", `{"device_id":"PC3"}`), nil)
	path := "/api/devices/PC3/wazuh/vulnerabilities?severity=low&limit=1"
	var page, cached map[string]any
	data(t, admin.Do("GET", path, ""), &page)
	stamp, ok := page["cached_at"].(string)
	if _, err := time.Parse(time.RFC3339Nano, stamp); !ok || err != nil {
		t.Fatalf("available list needs a read time: %+v", page)
	}
	data(t, admin.Do("GET", path, ""), &cached)
	if !reflect.DeepEqual(page, cached) {
		t.Fatalf("cache hit changed the page: %+v / %+v", page, cached)
	}
	if page["connection_id"] != connection.ID {
		t.Fatalf("wrong connection: %+v", page)
	}
	page["cached_at"] = "<time>"
	page["connection_id"] = "<connection>"
	raw, err := json.MarshalIndent(page, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	const golden = "testdata/device-wazuh-vulnerabilities.json"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(golden, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(append(raw, '\n')) != string(want) {
		t.Errorf("page differs from %s:\n%s", golden, raw)
	}
}

func TestWazuhKeptFieldSelectionReleasesOnlyReviewedFields(t *testing.T) {
	w, id := agentWorld(t, nil)
	path := base + "/" + id + "/fields"
	admin := w.As("super_admin")
	var selected core.FieldsView
	data(t, admin.Do("POST", path, `{"keys":["wazuh_critical_vulnerabilities","wazuh_serial_number"]}`), &selected)
	if got := admin.Do("POST", path, `{"keys":[],"release_keys":["wazuh_serial_number"],"expected_keys":["wazuh_serial_number"]}`); got.Status != http.StatusConflict {
		t.Fatalf("a stale field selection was accepted: %d %s", got.Status, got.Body)
	}
	data(t, admin.Do("POST", path, `{"keys":["wazuh_sca_score"],"release_keys":["wazuh_serial_number"],"expected_keys":["wazuh_serial_number","wazuh_critical_vulnerabilities"]}`), &selected)
	keys := map[string]bool{}
	for _, field := range selected.Fields {
		keys[field.Key] = true
	}
	if len(keys) != 2 || !keys[core.FieldCriticalVulnerabilities] || !keys[core.FieldSCAScore] {
		t.Fatalf("the edit did not preserve the unrelated field: %+v", keys)
	}
}
