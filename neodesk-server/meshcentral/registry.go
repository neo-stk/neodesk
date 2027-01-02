package meshcentral

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

func (g *Gateway) registerAgent(ac *AgentConn) (string, error) {
	peerID := meshPeerID(ac.meshNodeID)
	hostname := ac.hostname
	if hostname == "" {
		hostname = "MeshAgent-" + ac.meshNodeID[:min(8, len(ac.meshNodeID))]
	}

	// The device is known and connected, but not online yet: it goes online
	// once its core runs (markAgentReady). Until then a command, terminal,
	// files or desktop sent to it would be lost, so the device is not
	// offered as reachable.
	peer := &db.Peer{
		ID:         peerID,
		Hostname:   hostname,
		Status:     "CONNECTING",
		IP:         ac.clientIP,
		DeviceType: "mesh_agent",
		LastOnline: httpx.TimeOf(time.Now()),
		OS:         "mesh",
		Version:    g.assets.Version,
	}
	// A mesh device ID is derived from the agent's stable node ID, so only the
	// same computer can present a given mesh ID; it may take the ID back even
	// when it is a former one, and UpsertPeerTakingID clears the reservation in
	// the same step.
	if err := g.db.UpsertPeerTakingID(peer); err != nil {
		return "", err
	}
	g.db.SetConfig("mesh_node_id_"+peerID, ac.meshNodeID)
	if assigned := g.assignedGroup(peerID); assigned != "" {
		ac.meshGroupID = assigned
	}
	g.db.SetConfig("mesh_group_id_"+peerID, ac.meshGroupID)

	if old, loaded := g.agents.LoadAndDelete(peerID); loaded {
		if oac, ok := old.(*AgentConn); ok {
			oac.disconnect("replaced")
		}
	}
	g.agents.Store(peerID, ac)

	if g.auditLog != nil {
		g.auditLog.Log(audit.ActionPeerUpdated, "mesh", peerID, map[string]string{
			"event": "mesh_agent_register",
			"node":  ac.meshNodeID,
		})
	}
	log.Printf("[mesh] Agent registered peer=%s node=%s host=%s", peerID, ac.meshNodeID, hostname)
	return peerID, nil
}

// markAgentReady marks a registered agent online once its core is running:
// the device goes to ONLINE, this instance holds it for the cluster, and
// the connect event goes out. From here tunnels and commands reach the
// agent.
func (g *Gateway) markAgentReady(ac *AgentConn) {
	peerID := ac.peerID
	if peerID == "" {
		return
	}
	g.db.UpdatePeerStatus(peerID, "ONLINE", ac.clientIP, "mesh")
	if g.presence != nil {
		g.presence.Hold("mesh", peerID)
	}
	if g.eventBus != nil {
		g.eventBus.Publish(events.Event{
			Type: events.EventType("mesh_agent_connect"),
			Data: map[string]string{
				"peer_id":      peerID,
				"mesh_node_id": ac.meshNodeID,
			},
		})
	}
	log.Printf("[mesh] Agent ready (core running) peer=%s", peerID)
}

func meshPeerID(nodeID string) string {
	s := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, nodeID)
	if len(s) > 15 {
		s = s[:15]
	}
	if len(s) < 6 {
		s = "mesh_" + s
	}
	return "M" + s
}

// ListGroups returns the stored groups, each with its mesh id. A server
// without the setting gets a default group. Groups that can't be read or
// stored are an error: a mesh id made up instead would shut out every agent
// that was set up with the stored one.
func (g *Gateway) ListGroups() ([]MeshGroup, error) {
	groups, err := g.loadGroupsRaw()
	if err != nil {
		return nil, err
	}
	groups, changed := ensureGroupMeshIDs(groups)
	if changed {
		if err := g.persistGroups(groups); err != nil {
			return nil, fmt.Errorf("store the MeshCentral groups: %w", err)
		}
	}
	return groups, nil
}

// knownMesh reports whether raw, the 48 bytes of mesh id an agent sends,
// is the mesh id of a stored group: its bytes, then zeros.
func (g *Gateway) knownMesh(raw []byte) (bool, error) {
	groups, err := g.ListGroups()
	if err != nil {
		return false, err
	}
	for _, gr := range groups {
		if gr.isMesh(raw) {
			return true, nil
		}
	}
	return false, nil
}

// loadGroupsRaw reads the stored groups; none when the setting is missing.
func (g *Gateway) loadGroupsRaw() ([]MeshGroup, error) {
	raw, err := g.db.GetConfig("mesh_groups")
	if err != nil {
		return nil, fmt.Errorf("read the MeshCentral groups: %w", err)
	}
	if raw == "" {
		return nil, nil
	}
	var groups []MeshGroup
	if err := json.Unmarshal([]byte(raw), &groups); err != nil {
		return nil, fmt.Errorf("the stored MeshCentral groups are damaged, restore mesh_groups in the table server_config from a backup: %w", err)
	}
	return groups, nil
}

func (g *Gateway) persistGroups(groups []MeshGroup) error {
	b, err := json.Marshal(groups)
	if err != nil {
		return err
	}
	return g.db.SetConfig("mesh_groups", string(b))
}

func (g *Gateway) SaveGroups(groups []MeshGroup) error {
	// A group saved again without its MeshID keeps the one it has: a new
	// one would orphan every .msh file handed out for it
	before, err := g.ListGroups()
	if err != nil {
		return err
	}
	stored := map[string]string{}
	for _, gr := range before {
		stored[gr.ID] = gr.MeshID
	}
	for i, gr := range groups {
		if !IsValidMeshIDHex(gr.MeshID) && IsValidMeshIDHex(stored[gr.ID]) {
			groups[i].MeshID = stored[gr.ID]
		}
	}
	groups, _ = ensureGroupMeshIDs(groups)
	return g.persistGroups(groups)
}

// DefaultMeshIDHex returns the stored 96-hex MeshID of the default group, or
// of the first group when there is no default one.
func (g *Gateway) DefaultMeshIDHex() (string, error) {
	groups, err := g.ListGroups()
	if err != nil {
		return "", err
	}
	for _, gr := range groups {
		if gr.ID == "default" {
			return NormalizeMeshIDHex(gr.MeshID), nil
		}
	}
	return NormalizeMeshIDHex(groups[0].MeshID), nil
}

// ResolveMeshIDHex picks a MeshAgent-valid MeshID: prefer explicit query value,
// otherwise the default/first group. Never returns the legacy 40-char placeholder.
func (g *Gateway) ResolveMeshIDHex(explicit string) (string, error) {
	if IsValidMeshIDHex(explicit) {
		return NormalizeMeshIDHex(explicit), nil
	}
	return g.DefaultMeshIDHex()
}

// assignedGroup is the group somebody moved the device to (AssignDeviceGroup),
// "" when nobody did or the group is gone: then the one of its .msh file counts.
// An agent's own mesh id is stored in another form and is no group's ID.
func (g *Gateway) assignedGroup(peerID string) string {
	stored, err := g.db.GetConfig("mesh_group_id_" + peerID)
	if err != nil || stored == "" {
		return ""
	}
	groups, err := g.ListGroups()
	if err != nil {
		// Groups that can't be read for a moment don't undo the move
		return stored
	}
	for _, gr := range groups {
		if gr.ID == stored {
			return stored
		}
	}
	return ""
}

// AssignDeviceGroup stores mesh group membership for a mesh_agent peer.
func (g *Gateway) AssignDeviceGroup(peerID, groupID string) error {
	groupID = strings.TrimSpace(groupID)
	if err := g.db.SetConfig("mesh_group_id_"+peerID, groupID); err != nil {
		return err
	}
	if v, ok := g.agents.Load(peerID); ok {
		if ac, ok := v.(*AgentConn); ok && ac != nil {
			ac.meshGroupID = groupID
		}
	}
	return nil
}

// mshValue is a value of one line of the .msh file: it ends at its first
// control character, a line break among them, so no value adds a line
// (L383).
func mshValue(v string) string {
	if i := strings.IndexFunc(v, func(r rune) bool {
		return r < 0x20 || r == 0x7f || r == 0x2028 || r == 0x2029
	}); i >= 0 {
		return v[:i]
	}
	return v
}

// BuildMSH returns the .msh file of the group with the mesh id, or of the
// default group when meshIDHex is none.
func (g *Gateway) BuildMSH(meshName, meshIDHex, meshServerURL string) (string, error) {
	meshID, err := g.ResolveMeshIDHex(meshIDHex)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("MeshName=%s\nMeshType=2\nMeshID=0x%s\nServerID=%s\nMeshServer=%s\n",
		mshValue(meshName), meshID, g.creds.ServerID, mshValue(meshServerURL)), nil
}

// CreateDesktopTunnel opens relay p=2 for a desktop session. holds says
// whether the guest link it is opened with is still good, nil without one: the
// desktop ends when the link does.
func (g *Gateway) CreateDesktopTunnel(ctx context.Context, peerID, userID, relayBase string, record, viewOnly bool, holds func() bool) (string, string, error) {
	relayID, browserPath, err := g.createRelayTunnel(peerID, userID, relayBase, relayProtocolKVM, "kvm", record, viewOnly, &TunnelOpts{Guest: holds != nil})
	if err == nil && holds != nil {
		time.AfterFunc(g.checkLinksEvery(), func() { g.endWithLink(relayID, holds) })
	}
	return relayID, browserPath, err
}

// linkCheckDefault is how often a desktop asks for its guest link again, as
// often as the console asks for the sessions of the web client.
const linkCheckDefault = 15 * time.Second

func (g *Gateway) checkLinksEvery() time.Duration {
	if g.linkCheck > 0 {
		return g.linkCheck
	}
	return linkCheckDefault
}

// endWithLink ends the desktop relayID once its guest link no longer holds,
// and asks again while the relay is there.
func (g *Gateway) endWithLink(relayID string, holds func() bool) {
	hub, open := g.relayHubs.Load(relayID)
	if !open && g.getRelayMeta(relayID) == nil {
		return
	}
	if !holds() {
		g.setRelayMeta(relayID, nil)
		if open {
			hub.(*relayHub).finish()
		}
	}
	time.AfterFunc(g.checkLinksEvery(), func() { g.endWithLink(relayID, holds) })
}

// CreateTerminalTunnel opens relay p=1 (admin shell) for browser terminal sessions.
func (g *Gateway) CreateTerminalTunnel(peerID, userID, relayBase string) (string, string, error) {
	return g.createRelayTunnel(peerID, userID, relayBase, relayProtocolTerminal, "terminal", false, false, nil)
}

// CreateFilesTunnel opens relay p=5 for remote file browser sessions.
func (g *Gateway) CreateFilesTunnel(peerID, userID, relayBase string) (string, string, error) {
	return g.createRelayTunnel(peerID, userID, relayBase, relayProtocolFiles, "files", false, false, nil)
}

func (g *Gateway) createRelayTunnel(peerID, userID, relayBase string, protocol int, sessionType string, record, viewOnly bool, tunnelOpts *TunnelOpts) (string, string, error) {
	relayID := newRelayID()
	nodeID := g.MeshNodeID(peerID)
	rights := uint32(meshRightsAll)
	if viewOnly {
		rights = meshRightRemoteView
	}
	opts := TunnelOpts{}
	if tunnelOpts != nil {
		opts = *tunnelOpts
	}
	ac, err := g.readyAgent(peerID)
	if err != nil {
		return "", "", err
	}
	ask, err := g.questionFor(ac, userID, protocol, &opts)
	if err != nil {
		return "", "", err
	}
	opts.ask = ask
	authCookie, err := g.cookies.Encode(&RelayCookieData{
		RUserID:   userID,
		NodeID:    nodeID,
		ExpireMin: 240,
		Browser:   true,
		RelayID:   relayID,
	}, 240)
	if err != nil {
		return "", "", err
	}
	rauthCookie, err := g.cookies.Encode(&RelayCookieData{
		RUserID:   userID,
		NodeID:    nodeID,
		ExpireMin: 240,
		RelayID:   relayID,
	}, 240)
	if err != nil {
		return "", "", err
	}
	tunnelPath := fmt.Sprintf("*/meshrelay.ashx?p=%d&id=%s&rauth=%s", protocol, relayID, rauthCookie)
	browserPath := fmt.Sprintf("%smeshrelay.ashx?browser=1&p=%d&id=%s&nodeid=%s&auth=%s",
		relayBase, protocol, relayID, nodeID, authCookie)

	meta := &relayMeta{
		PeerID:      peerID,
		UserID:      userID,
		SessionType: sessionType,
		Protocol:    protocol,
		Record:      record,
		ViewOnly:    viewOnly,
	}
	meta.ask.asked = ask.bits != 0
	g.setRelayMeta(relayID, meta)

	if err := g.SendTunnel(peerID, tunnelPath, rights, viewOnly, &opts); err != nil {
		g.setRelayMeta(relayID, nil)
		return "", "", err
	}
	// A relay no socket came to is forgotten, so its cookies open nothing.
	time.AfterFunc(g.waitForPeers(), func() {
		_, session := g.relays.Load(relayID)
		_, hub := g.relayHubs.Load(relayID)
		if !session && !hub {
			g.setRelayMeta(relayID, nil)
		}
	})
	if g.auditLog != nil {
		fields := map[string]string{
			"event": "mesh_session_start",
			"type":  sessionType,
		}
		if record {
			fields["record"] = "1"
		}
		if viewOnly {
			fields["view_only"] = "1"
		}
		if meta.ask.asked {
			fields["asked"] = "1"
		}
		if tunnelOpts != nil && tunnelOpts.TCPPort > 0 {
			fields["tcp_target"] = fmt.Sprintf("%s:%d", tunnelOpts.TCPAddr, tunnelOpts.TCPPort)
		}
		if tunnelOpts != nil && tunnelOpts.UDPPort > 0 {
			fields["udp_target"] = fmt.Sprintf("%s:%d", tunnelOpts.UDPAddr, tunnelOpts.UDPPort)
		}
		g.auditLog.Log(audit.ActionPeerUpdated, userID, peerID, fields)
	}
	return relayID, browserPath, nil
}

func newRelayID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}
