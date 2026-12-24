package meshcentral

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
)

func (g *Gateway) handleControlWS(w http.ResponseWriter, r *http.Request) {
	if !g.allowIP(w, r) {
		return
	}

	p, ok := g.controlPrincipalOf(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// The node list is what GET /api/mesh/status and the device list show.
	if !g.may(p, auth.PermDeviceView) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	conn, err := websocket.Accept(w, r, g.webSocketAcceptOptions())
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	ctx := r.Context()
	if g.ctx != nil {
		ctx = g.ctx
	}

	// Push initial nodes list
	g.sendNodesList(ctx, conn, p)

	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg map[string]interface{}
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		action, _ := msg["action"].(string)
		if action == "ping" {
			conn.Write(ctx, websocket.MessageText, []byte(`{"action":"pong"}`))
			continue
		}
		// Every action asks again, as every REST request does: the account
		// may have lost its role, its password or its sign-in meanwhile.
		p, ok := g.controlPrincipalOf(r)
		if !ok || !g.may(p, auth.PermDeviceView) {
			conn.Close(websocket.StatusPolicyViolation, "unauthorized")
			return
		}
		userID := p.user
		switch action {
		case "authcookie":
			// A relay cookie opens sessions, as POST /api/mesh/devices/{id}/desktop does.
			if !g.may(p, auth.PermDeviceConnect) {
				continue
			}
			cookie, err := g.cookies.Encode(&RelayCookieData{RUserID: userID, ExpireMin: 240}, 240)
			if err == nil {
				resp, _ := json.Marshal(map[string]string{"action": "authcookie", "cookie": cookie})
				conn.Write(ctx, websocket.MessageText, resp)
			}
		case "nodes":
			g.sendNodesList(ctx, conn, p)
		case "runcommands":
			// As POST /api/mesh/devices/{id}/exec: the terminal's permission.
			if !g.may(p, auth.PermMeshTerminal) {
				continue
			}
			nodeid, _ := msg["nodeid"].(string)
			cmds, _ := msg["cmds"].(string)
			peerID := g.peerIDFromNode(nodeid)
			if peerID != "" && g.sees(p, peerID) {
				_ = g.SendRunCommand(peerID, userID, cmds, true)
			}
		case "devicepower":
			if !g.may(p, auth.PermMeshPower) {
				continue
			}
			nodeid, _ := msg["nodeid"].(string)
			peerID := g.peerIDFromNode(nodeid)
			if peerID == "" || !g.sees(p, peerID) {
				continue
			}
			forced := false
			if f, ok := msg["forced"].(float64); ok && int(f) == 1 {
				forced = true
			}
			actionType := 0
			switch v := msg["actiontype"].(type) {
			case float64:
				actionType = int(v)
			case int:
				actionType = v
			}
			if actionType == 0 {
				if typ, ok := msg["type"].(string); ok {
					switch strings.ToLower(typ) {
					case "wake", "wakeup", "on":
						actionType = 6
					case "sleep":
						actionType = 2
					case "off", "poweroff":
						actionType = 3
					case "reset":
						actionType = 4
					}
				}
			}
			if actionType > 0 {
				_ = g.SendPowerAction(peerID, userID, actionType, forced)
			}
		default:
			log.Printf("[mesh] control action %s from %s", action, userID)
		}
	}
}

// sendNodesList sends the connected agents of the devices p sees.
func (g *Gateway) sendNodesList(ctx context.Context, conn *websocket.Conn, p controlPrincipal) {
	var ids []string
	g.agents.Range(func(key, _ any) bool {
		if pid, _ := key.(string); pid != "" {
			ids = append(ids, pid)
		}
		return true
	})
	visible, ok := g.visibleTo(p, ids)
	nodes := []map[string]interface{}{}
	g.agents.Range(func(key, value any) bool {
		pid, _ := key.(string)
		ac, _ := value.(*AgentConn)
		if ac == nil || !ac.authenticated.Load() || !ok || (visible != nil && !visible[pid]) {
			return true
		}
		nodes = append(nodes, map[string]interface{}{
			"_id":     "node//" + ac.meshNodeID,
			"name":    ac.hostname,
			"peer_id": pid,
			"conn":    1,
			"agent": map[string]interface{}{
				"ver":  g.assets.Version,
				"id":   ac.meshNodeID,
				"caps": 0,
			},
		})
		return true
	})
	resp := map[string]interface{}{
		"action": "nodes",
		"nodes":  nodes,
	}
	b, _ := json.Marshal(resp)
	conn.Write(ctx, websocket.MessageText, b)
}

func (g *Gateway) peerIDFromNode(nodeKey string) string {
	raw := strings.TrimPrefix(nodeKey, "node//")
	var found string
	g.agents.Range(func(key, value any) bool {
		pid, _ := key.(string)
		ac, _ := value.(*AgentConn)
		if ac != nil && ac.meshNodeID == raw {
			found = pid
			return false
		}
		return true
	})
	if found != "" {
		return found
	}
	peers, _ := g.db.ListPeers(false)
	for _, p := range peers {
		if stored, _ := g.db.GetConfig("mesh_node_id_" + p.ID); stored == raw || stored == nodeKey {
			return p.ID
		}
	}
	return ""
}

// ControlAuthBridge builds x-meshauth header value from JWT.
func ControlAuthBridge(jwt string, user *auth.Claims) string {
	return jwt
}
