package wazuh

import (
	"context"
	"errors"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// An install through Globex's connection never replaces the agent Acme's
// connection manages on a device of both organizations (W98): it is
// refused before anything is registered in Wazuh.
func TestAnInstallKeepsOffAnotherConnectionsAgent(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, _, _, _ := rolloutFleet(t, db)
		ctx := context.Background()
		fl.exec(`INSERT INTO org_devices (org_id, device_id) VALUES ('globex', '100000001')`)
		acme, _ := fl.connection(ScopeOrganization, "acme", active("001", "pc-01", ""))
		globex, gf := fl.connection(ScopeOrganization, "globex", active("001", "pc-01", ""))
		fl.sync(globex)
		fl.exec(`INSERT INTO wazuh_registrations (connection_id, agent_id, registered_ms, agent_name, device_id, device_key, key_fp, created_ms)
			VALUES (?, '077', 1, 'pc-01-100000001', '100000001', 'k', 'fp', 1)`, acme.ID)
		fl.reportAt("100000001", "077", "", fl.now)
		fl.exec(`UPDATE device_telemetry_snapshots SET payload = `+fl.db.Pick("?", "CAST(? AS JSONB)")+` WHERE device_id = '100000001'`,
			`{"installed":true,"managed":true,"agent_id":"077"}`)
		before := len(gf.agents)
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: globex.ID, DeviceID: "100000001"}); !errors.Is(err, ErrAgentManagedAlready) {
			t.Errorf("an install over Acme's agent: %v", err)
		}
		if len(gf.agents) != before {
			t.Errorf("Globex's connection registered an agent in Wazuh")
		}
	})
}
