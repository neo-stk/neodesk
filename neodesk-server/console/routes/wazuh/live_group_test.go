package wazuh_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	core "github.com/neo-stk/neodesk/neodesk-server/console/wazuh"
)

// groupDevice is the device of the organization step, in liveDevices.
const groupDevice = "990000016"

// organization installs through an organization's one-group connection
// (W100): NeoDesk registers through the narrowed role, a real agent
// connects with that key, and the agents sync then puts it into the
// organization's group and lists it. The server's connection leaves the
// manager first: an organization's connection doesn't share one with it.
func (lv *liveRollout) organization(t *testing.T) {
	ctx := context.Background()
	data(t, lv.a.Do("DELETE", base+"/"+lv.conn, "{}"), nil)
	// Initech: a group apart from the one TestLiveAgents makes for Acme on this manager
	for _, q := range []string{`INSERT INTO organizations (id, name, slug) VALUES ('initech', 'Initech', 'initech')`,
		`INSERT INTO org_devices (org_id, device_id) VALUES ('initech', '` + groupDevice + `')`} {
		if _, err := lv.db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	lv.wz.api("POST", "/groups", map[string]string{"group_id": "neodesk-initech"})
	body, _ := json.Marshal(map[string]any{"name": "Initech " + lv.version.String(), "scope": "organization", "org_id": "initech",
		"api_url": lv.env["WAZUH_API_URL"], "ca_certs": lv.env["CA"], "sync": map[string]bool{"agents": true}})
	var made struct {
		ID         string `json:"id"`
		AgentGroup string `json:"agent_group"`
	}
	data(t, lv.a.Do("POST", base, string(body)), &made)
	if made.AgentGroup != "neodesk-initech" {
		t.Fatalf("Initech's connection reads %q", made.AgentGroup)
	}
	login, _ := json.Marshal(map[string]string{"api_user": lv.env["WAZUH_API_ADMIN_USER"], "api_password": lv.env["WAZUH_API_ADMIN_PASSWORD"]})
	var setup core.SetupResult
	data(t, lv.a.Do("POST", base+"/"+made.ID+"/setup", string(login)), &setup)
	if !setup.OK {
		t.Fatalf("Initech's setup: %s", setup.Error)
	}
	org := *lv
	org.t, org.conn = t, made.ID
	agent := org.install(groupDevice, liveDevices[groupDevice], "group-01", lv.version)

	groups := func() []string {
		var got struct {
			Data struct {
				Items []struct {
					Group []string `json:"group"`
				} `json:"affected_items"`
			} `json:"data"`
		}
		_ = json.Unmarshal(lv.wz.api("GET", "/agents?agents_list="+agent+"&select=group", nil), &got)
		if len(got.Data.Items) != 1 {
			return nil
		}
		return got.Data.Items[0].Group
	}
	listed := func() bool {
		var list struct {
			Agents []core.AgentView `json:"agents"`
		}
		data(t, lv.a.Do("GET", base+"/"+made.ID+"/agents", ""), &list)
		for _, a := range list.Agents {
			if a.AgentID == agent {
				return true
			}
		}
		return false
	}
	if st := org.state(groupDevice); st.Code != core.CodeGroupPending && !slices.Contains(groups(), "neodesk-initech") {
		t.Errorf("the device before the move: %+v", st)
	}
	// The agent connects with its key (the container took it); once Wazuh
	// has it in default, the syncs put it into Initech's group and take it
	// out of default with the narrowed login (W104), and the next one
	// lists it
	moved := false
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Second) {
		org.sync()
		if slices.Equal(groups(), []string{"neodesk-initech"}) && listed() {
			moved = true
			break
		}
	}
	t.Logf("Wazuh %s: the new agent's groups after the syncs: %v", lv.version, groups())
	if moved {
		t.Logf("Wazuh %s: the narrowed login put the agent into neodesk-initech and took it out of default (DELETE /agents/%s/group/default answered)", lv.version, agent)
	}
	if !moved {
		// What the narrowed login hears from Wazuh, step by step, so the
		// job says which permission the move lacks
		c, err := lv.svc.Connection(t.Context(), made.ID)
		if err != nil {
			t.Fatal(err)
		}
		cl, err := lv.svc.Client(c)
		if err != nil {
			t.Fatal(err)
		}
		answer := func(err error) string {
			var re *core.RequestError
			if errors.As(err, &re) {
				return fmt.Sprintf("%v; failed items %+v", err, re.Failed)
			}
			return fmt.Sprint(err)
		}
		t.Logf("Wazuh %s: the narrowed login's plain assign to neodesk-initech: %s", lv.version, answer(cl.AssignAgentGroup(t.Context(), agent, "neodesk-initech")))
		t.Logf("Wazuh %s: the narrowed login takes the agent out of default: %s", lv.version, answer(cl.RemoveAgentGroup(t.Context(), agent, "default")))
		t.Logf("Wazuh %s: the agent's groups after these: %v", lv.version, groups())
		t.Fatalf("the agent never joined Initech's group and Initech's list: groups %v, listed %v", groups(), listed())
	}
	if st := org.state(groupDevice); st.Code == core.CodeGroupPending {
		t.Errorf("the device still waits after the move: %+v", st)
	}
}
