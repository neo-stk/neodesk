package wazuh

import (
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The lists of a connection cut to some devices hold the rows of those
// devices and of none, in their totals too; without a list they hold all.
func TestListsOfSomeDevices(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "pc-01", "", "acme")
		fl.device("100000002", "pc-02", "", "acme")
		c, _ := fl.connection(ScopeOrganization, "acme", active("001", "pc-01", ""), active("002", "pc-02", ""), active("003", "other", ""))
		fl.sync(c)
		fl.exec(`DELETE FROM wazuh_link_suggestions`)
		for agent, device := range map[string]string{"001": "100000001", "002": "100000002"} {
			fl.exec(`UPDATE wazuh_agents SET device_id = ? WHERE agent_id = ?`, device, agent)
			fl.exec(`INSERT INTO wazuh_link_suggestions (connection_id, agent_id, device_id, org_id, score, reasons, state, created_ms, updated_ms)
				VALUES (?, ?, ?, 'acme', 1, '', 'open', 1, 1)`, c.ID, agent, device)
		}
		for i, device := range []string{"100000001", "100000002", ""} {
			fl.exec(`INSERT INTO wazuh_alerts (connection_id, manager, alert_id, time_ms, first_ms, last_ms, imported_ms, agent_id, device_id, level, rule_id, alert_count)
				VALUES (?, 'm', ?, 1, 1, 1, 1, '001', ?, 12, '5710', 1)`, c.ID, string(rune('a'+i)), device)
		}
		for _, w := range []struct {
			devices                     []string
			agents, suggestions, alerts int
		}{{nil, 3, 2, 3}, {[]string{"100000001"}, 2, 1, 2}, {[]string{}, 1, 0, 1}} {
			agents, err := fl.s.Agents(t.Context(), c.ID, AgentFilter{Devices: w.devices})
			if err != nil {
				t.Fatal(err)
			}
			suggestions, err := fl.s.SuggestionsOf(t.Context(), c.ID, "", 0, 0, w.devices)
			if err != nil {
				t.Fatal(err)
			}
			alerts, err := fl.s.Alerts(t.Context(), AlertFilter{ConnectionID: c.ID, Devices: w.devices, Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			if agents.Total != w.agents || len(agents.Agents) != w.agents || suggestions.Total != w.suggestions || len(suggestions.Suggestions) != w.suggestions ||
				int(alerts.Total) != w.alerts || len(alerts.Alerts) != w.alerts {
				t.Errorf("devices %v: %d agents, %d suggestions, %d alerts; want %d, %d, %d", w.devices, agents.Total, suggestions.Total, alerts.Total,
					w.agents, w.suggestions, w.alerts)
			}
		}
	})
}

// A plan for an account names its devices and keeps the run's numbers.
func TestAPlanNamesTheAccountsDevices(t *testing.T) {
	p := RolloutPlan{Queue: []PlannedJob{{DeviceID: "a"}, {DeviceID: "b"}}, Waiting: []PlannedJob{{DeviceID: "b"}}, Ended: []string{"b", "a"},
		QueueCount: 2, WaitingCount: 1}
	p.NameOnly(func(id string) bool { return id == "a" })
	if len(p.Queue) != 1 || p.Queue[0].DeviceID != "a" || p.Waiting == nil || len(p.Waiting) != 0 || len(p.Ended) != 1 || p.Ended[0] != "a" ||
		p.QueueCount != 2 || p.WaitingCount != 1 {
		t.Errorf("the plan: %+v", p)
	}
}
