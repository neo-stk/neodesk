package wazuh_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	core "github.com/neo-stk/neodesk/neodesk-server/console/wazuh"
)

type presetList struct {
	Critical bool
	Agents   bool
	Matches  map[string][]string
}

// The devices list offers "Critical vulnerabilities" while an active
// connection keeps the critical count and reads vulnerabilities, marks
// the devices with a count above 0, and offers it to accounts without
// device.security_view too: a kept count is an ordinary device field
// once an administrator takes it up (W71).
func TestDevicesListOffersTheCriticalPreset(t *testing.T) {
	w, id := agentWorld(t, nil)
	conn := base + "/" + id
	admin := w.As("super_admin")
	data(t, admin.Do("POST", conn+"/fields", `{"keys":["`+core.FieldCriticalVulnerabilities+`"]}`), nil)
	var field int64
	if err := w.DB.QueryRow(context.Background(), `SELECT id FROM device_field_defs WHERE field_key = ?`,
		core.FieldCriticalVulnerabilities).Scan(&field); err != nil {
		t.Fatal(err)
	}
	for device, n := range map[string]string{"123456789": "3", "PC4": "0", "PC3": "12"} {
		if _, err := w.DB.Exec(context.Background(), `INSERT INTO device_field_values (field_id, device_id, value, value_num)
			VALUES (?, ?, ?, ?)`, field, device, n, n); err != nil {
			t.Fatal(err)
		}
	}
	read := func(role string) presetList {
		t.Helper()
		got := w.As(role).Do("GET", "/api/devices", "")
		if got.Status != http.StatusOK {
			t.Fatalf("%s: %d %s", role, got.Status, got.Body)
		}
		var body struct {
			Data struct {
				Devices []struct {
					ID      string   `json:"id"`
					Presets []string `json:"wazuh_agent_presets"`
				} `json:"devices"`
				Agents   bool `json:"wazuh_agent_presets"`
				Critical bool `json:"wazuh_critical_preset"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(got.Body), &body); err != nil {
			t.Fatal(err)
		}
		out := presetList{Critical: body.Data.Critical, Agents: body.Data.Agents, Matches: map[string][]string{}}
		for _, d := range body.Data.Devices {
			if len(d.Presets) > 0 {
				out.Matches[d.ID] = d.Presets
			}
		}
		return out
	}

	got := read("super_admin")
	if !got.Critical || !slices.Contains(got.Matches["123456789"], "critical") || !slices.Contains(got.Matches["PC3"], "critical") ||
		slices.Contains(got.Matches["PC4"], "critical") {
		t.Fatalf("critical preset for the admin: %+v", got)
	}
	// The operator sees Acme's devices and holds no device.security_view
	op := read("operator")
	if !op.Critical || !slices.Contains(op.Matches["123456789"], "critical") || op.Agents {
		t.Fatalf("critical preset for an account without device.security_view: %+v", op)
	}

	data(t, admin.Do("PATCH", conn, `{"sync":{"vulnerabilities":false}}`), nil)
	if got := read("super_admin"); got.Critical || len(got.Matches) != 0 {
		t.Fatalf("the preset outlived the vulnerability sync: %+v", got)
	}
}
