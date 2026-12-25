package console

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// A correlation alert of many failed sign-ins from one address bans it
// only while the rule is switched on and only when the alert came
// through this installation's own transport (the agent and location of
// the heartbeat the connection's delivery check found): a NeoDesk event
// anyone wrote to a log another agent reads ("logger -t neodesk" on a
// monitored device, the review's case) bans nobody, and before a
// heartbeat was found nothing is banned. The ban never takes the
// console's trusted proxies or a Wazuh manager's address (the API server
// adds its own). One of many devices deleted by an API token proposes to
// revoke the token, from its own transport only, and revokes nothing.
func TestServerAlertBansAndProposes(t *testing.T) {
	sdb := storetest.Migrated(t)
	storetest.GoServer(t, sdb)
	w := newWorld(t, setup{db: sdb, trustProxy: "10.9.0.0/16"})
	ctx := context.Background()
	const file = "/var/lib/neodesk/wazuh/neodesk.json"
	if _, err := sdb.Exec(ctx, `INSERT INTO wazuh_connections (id, name, api_url, created_ms, updated_ms, event_settings) VALUES
		('wzc_ban', 'Wazuh', 'https://203.0.113.80:55000', 1, 1, '{"enabled":true,"mode":"file"}'),
		('wzc_api', 'Wazuh API', 'https://203.0.113.81:55000', 1, 1, '{"enabled":true,"mode":"api"}')`); err != nil {
		t.Fatal(err)
	}
	var bans []AddressBanRequest
	w.s.SetAddressBanner(func(b AddressBanRequest) AddressBanResult {
		bans = append(bans, b)
		return AddressBanResult{Outcome: "issued"}
	})
	data, _ := json.Marshal(map[string]any{"neodesk": map[string]any{"actor": map[string]any{"kind": "account", "ip": "198.51.100.9"}}})
	brute := wazuh.ServerAlert{ConnectionID: "wzc_ban", RuleID: "117900", Description: "Many failed sign-ins from one address", Data: data,
		AgentID: "000", Location: file}
	forged := brute
	forged.AgentID, forged.Location = "007", "journald"
	w.s.ServerAlert(ctx, brute)
	if len(bans) != 0 {
		t.Fatalf("banned while the rule is off: %+v", bans)
	}
	if err := alerts.ChangeResponseFence(ctx, sdb, alerts.ResponseFence{}, alerts.ResponseFence{BanFailedSignins: true, BanMinutes: 45}); err != nil {
		t.Fatal(err)
	}
	reasons := func() []string {
		t.Helper()
		rows, err := sdb.Query(ctx, `SELECT reason FROM device_response_auto WHERE kind = 'address_ban' ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var r string
			_ = rows.Scan(&r)
			out = append(out, r)
		}
		return out
	}
	// No heartbeat found yet: the connection can't tell
	w.s.ServerAlert(ctx, brute)
	if got := reasons(); len(bans) != 0 || len(got) != 1 || !strings.Contains(got[0], "can't tell") {
		t.Fatalf("banned before the transport is known: %+v, log %v", bans, got)
	}
	found, _ := json.Marshal(wazuh.LoopbackResult{State: "found", Stage: "complete", AgentID: "000", Location: file})
	if _, err := sdb.Exec(ctx, `UPDATE wazuh_connections SET event_loopback = ? WHERE id = 'wzc_ban'`, string(found)); err != nil {
		t.Fatal(err)
	}
	w.s.ServerAlert(ctx, forged)
	if got := reasons(); len(bans) != 0 || len(got) != 2 || !strings.Contains(got[1], "agent 007, journald") {
		t.Fatalf("a forged alert: bans %+v, log %v", bans, got)
	}
	// Through a connection in API mode every event is agent 000 at
	// API-Webhook, whoever sent it: no ban, whatever its heartbeat (W95)
	apiFound, _ := json.Marshal(wazuh.LoopbackResult{State: "found", Stage: "complete", AgentID: "000", Location: "API-Webhook"})
	if _, err := sdb.Exec(ctx, `UPDATE wazuh_connections SET event_loopback = ? WHERE id = 'wzc_api'`, string(apiFound)); err != nil {
		t.Fatal(err)
	}
	viaAPI := brute
	viaAPI.ConnectionID, viaAPI.AgentID, viaAPI.Location = "wzc_api", "000", "API-Webhook"
	w.s.ServerAlert(ctx, viaAPI)
	if got := reasons(); len(bans) != 0 || len(got) != 3 || !strings.Contains(got[2], "file mode") {
		t.Fatalf("an alert through the API mode: bans %+v, log %v", bans, got)
	}
	w.s.ServerAlert(ctx, brute)
	if len(bans) != 1 || bans[0].IP != "198.51.100.9" || bans[0].Minutes != 45 {
		t.Fatalf("bans %+v", bans)
	}
	if bans[0].Protected["10.9.0.0/16"] != "trusted_proxy" || bans[0].Protected["203.0.113.80"] != "wazuh_manager" {
		t.Fatalf("protected %v: want the console's trusted proxies and the manager", bans[0].Protected)
	}

	tokenData, _ := json.Marshal(map[string]any{"neodesk": map[string]any{"actor": map[string]any{"kind": "api_token", "id": "tok_1", "name": "ci"}}})
	token := wazuh.ServerAlert{ConnectionID: "wzc_ban", RuleID: "117902", Description: "Many devices deleted", Data: tokenData, AgentID: "000", Location: file}
	forgedToken := token
	forgedToken.AgentID = "007"
	w.s.ServerAlert(ctx, forgedToken)
	w.s.ServerAlert(ctx, token)
	var n int
	if err := sdb.QueryRow(ctx, `SELECT COUNT(*) FROM device_response_auto WHERE kind = 'token_revoke' AND outcome = 'proposed' AND action_id = 'token:tok_1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("proposals %d (%v)", n, err)
	}
	// An account's mass delete proposes nothing
	acct, _ := json.Marshal(map[string]any{"neodesk": map[string]any{"actor": map[string]any{"kind": "account", "id": "7"}}})
	w.s.ServerAlert(ctx, wazuh.ServerAlert{ConnectionID: "wzc_ban", RuleID: "117902", Data: acct, AgentID: "000", Location: file})
	if err := sdb.QueryRow(ctx, `SELECT COUNT(*) FROM device_response_auto WHERE kind = 'token_revoke'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("proposals after an account's delete: %d", n)
	}
}
