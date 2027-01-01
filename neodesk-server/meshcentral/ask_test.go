package meshcentral

import (
	"context"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

// A device somebody moved to another group stays there when its agent connects
// again, until that group is gone.
func TestAMovedDeviceStaysInItsGroup(t *testing.T) {
	gw, srv := newTestGateway(t)
	groups := []MeshGroup{{ID: "default", Name: "Default", MeshID: strings.Repeat("ab", 48)}, {ID: "lab", Name: "Lab", MeshID: strings.Repeat("cd", 48)}}
	if err := gw.SaveGroups(groups); err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(groups[0].MeshID)
	if err != nil {
		t.Fatal(err)
	}
	key, cert, node := generateAgentKeyAndCert(t)
	approveAgent(t, gw, node)
	peerID := meshPeerID(node)
	connect := func() string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		conn, ok := agentHandshakeAs(t, ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/agent.ashx", key, cert, raw, "PC")
		if !ok {
			t.Fatal("the agent did not get in")
		}
		defer conn.CloseNow()
		for range 200 {
			if gw.IsConnected(peerID) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		stored, err := gw.db.GetConfig("mesh_group_id_" + peerID)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	own := connect()
	if err := gw.AssignDeviceGroup(peerID, "lab"); err != nil {
		t.Fatal(err)
	}
	if got := connect(); got != "lab" {
		t.Errorf("after the move and a new connection the group is %q, want lab", got)
	}
	if err := gw.SaveGroups(groups[:1]); err != nil {
		t.Fatal(err)
	}
	if got := connect(); got != own {
		t.Errorf("without that group it is %q, want the agent's own %q", got, own)
	}
}
