package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/meshcentral"
)

func (s *Server) handleMeshServerID(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh compatibility disabled"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"server_id": s.meshGw.ServerID(),
	})
}

func (s *Server) handleMeshStatus(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"enabled": false,
		})
		return
	}
	certPath, certPresent, certModified := s.meshGw.AgentCertInfo()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"enabled":       true,
		"core_version":  s.cfg.MeshCoreVersion,
		"agents_online": s.meshGw.ActiveAgentCount(),
		"server_id":     s.meshGw.ServerID(),
		"cert_file":     certPath,
		"cert_present":  certPresent,
		"cert_modified": httpx.StoredTime(certModified),
	})
}

func (s *Server) handleMeshGroupsList(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	groups, err := s.meshGw.ListGroups()
	if err != nil {
		log.Printf("[mesh] %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"groups": groups})
}

func (s *Server) handleMeshGroupsSave(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	var body struct {
		Groups []struct {
			meshcentral.MeshGroup
			// A group saved without one of these keeps what it has, so an
			// older script doesn't turn the question off
			AskDesktop  *bool `json:"ask_desktop"`
			AskTerminal *bool `json:"ask_terminal"`
			AskFiles    *bool `json:"ask_files"`
		} `json:"groups"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	// The default group stays: without it the server made a new one with
	// a new MeshID, so .msh files handed out named a group that was gone.
	// A group ID is a short name without spaces, as the console's hint
	// says (BUGS L384).
	hasDefault := false
	for _, g := range body.Groups {
		if !meshGroupIDPattern.MatchString(g.ID) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid group ID: use letters, digits, dots, hyphens and underscores, without spaces"})
			return
		}
		hasDefault = hasDefault || g.ID == "default"
	}
	if !hasDefault {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "The default group can't be removed"})
		return
	}
	before, err := s.meshGw.ListGroups()
	if err != nil {
		log.Printf("[mesh] %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	asked := map[string]meshcentral.Asks{}
	for _, g := range before {
		asked[g.ID] = g.Asks
	}
	groups := make([]meshcentral.MeshGroup, len(body.Groups))
	for i, g := range body.Groups {
		groups[i] = g.MeshGroup
		groups[i].Asks = asked[g.ID]
		for _, one := range []struct {
			sent *bool
			to   *bool
		}{{g.AskDesktop, &groups[i].Asks.Desktop}, {g.AskTerminal, &groups[i].Asks.Terminal}, {g.AskFiles, &groups[i].Asks.Files}} {
			if one.sent != nil {
				*one.to = *one.sent
			}
		}
	}
	if err := s.meshGw.SaveGroups(groups); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	for _, g := range groups {
		s.auditAsks(r, audit.ActionConfigChanged, "mesh_group:"+g.ID, "mesh_ask_changed", asked[g.ID], g.Asks)
		delete(asked, g.ID)
	}
	for id, was := range asked {
		s.auditAsks(r, audit.ActionConfigChanged, "mesh_group:"+id, "mesh_ask_changed", was, meshcentral.Asks{})
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// auditAsks notes a change of what the person at a computer is asked for.
func (s *Server) auditAsks(r *http.Request, action audit.Action, target, event string, before, after meshcentral.Asks) {
	if s.auditLog == nil || before == after {
		return
	}
	s.auditLog.Log(action, usernameFromRequest(r), target, map[string]string{
		"event": event, "asked_before": before.Names(), "asked_after": after.Names(),
	})
}

// meshGroupIDPattern is a group ID: a short name without spaces.
var meshGroupIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func (s *Server) handleMeshDownloadMSH(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	meshName := r.URL.Query().Get("name")
	if meshName == "" {
		meshName = "NeoDesk Mesh"
	}
	// Prefer explicit mesh_id (64 or 96 hex); otherwise use stable per-group
	// SHA-384. A mesh_id that is given and no mesh id is refused, not taken
	// for the default group (L383).
	explicit := r.URL.Query().Get("mesh_id")
	if explicit != "" && !meshcentral.IsValidMeshIDHex(meshcentral.NormalizeMeshIDHex(explicit)) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid mesh_id: 64 or 96 hexadecimal characters"})
		return
	}
	serverURL := r.URL.Query().Get("mesh_server")
	if serverURL == "" {
		host := r.Host
		if idx := strings.Index(host, ":"); idx > 0 {
			host = host[:idx]
		}
		serverURL = "wss://" + host + "/agent.ashx"
	}
	content, err := s.meshGw.BuildMSH(meshName, explicit, serverURL)
	if err != nil {
		log.Printf("[mesh] %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "mesh id unavailable"})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename=\"meshagents.msh\"")
	w.Write([]byte(content))
}

func (s *Server) handleMeshDesktopTunnel(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	peerID := r.PathValue("id")
	username := usernameFromRequest(r)
	viewOnly := false
	guestToken := strings.TrimSpace(r.URL.Query().Get("guest"))
	var holds func() bool
	if guestToken != "" {
		links := s.guestAccessStore()
		// Every desktop uses the link once, but not one that can't open
		take := links.Consume
		if !s.meshGw.IsConnected(peerID) {
			take = links.Validate
		}
		grant, err := take(guestToken, peerID)
		if err != nil {
			guestLinkRefused(w, http.StatusForbidden, err)
			return
		}
		holds = func() bool { return links.StillHolds(guestToken, peerID) }
		viewOnly = grant.ViewOnly
		if grant.CreatedBy != "" {
			username = grant.CreatedBy
		}
	}
	if v := r.URL.Query().Get("view_only"); v == "1" || strings.EqualFold(v, "true") {
		viewOnly = true
	}
	record := r.URL.Query().Get("record") == "1" || strings.EqualFold(r.URL.Query().Get("record"), "true")
	relayBase := r.URL.Query().Get("relay_base")
	if relayBase == "" {
		relayBase = "/"
	}
	if !strings.HasSuffix(relayBase, "/") {
		relayBase += "/"
	}
	relayID, browserURL, err := s.meshGw.CreateDesktopTunnel(r.Context(), peerID, username, relayBase, record, viewOnly, holds)
	s.answerTunnel(w, relayID, browserURL, err)
}

// answerTunnel answers the routes that open a tunnel: its address, and whether
// the person at the computer is asked before anything comes through it.
func (s *Server) answerTunnel(w http.ResponseWriter, relayID, browserURL string, err error) {
	if err != nil {
		body := map[string]string{"error": err.Error()}
		if errors.Is(err, meshcentral.ErrCannotAsk) {
			body["code"] = "agent_cannot_ask"
		}
		writeJSON(w, http.StatusBadRequest, body)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"relay_id":    relayID,
		"browser_url": browserURL,
		"asks_person": s.meshGw.RelayAsks(relayID),
	})
}

// handleMeshShareCreate makes a guest link to the desktop of one mesh agent:
// it is listed with the others, can be taken back and ends as they do.
// POST /api/mesh/devices/{id}/share
func (s *Server) handleMeshShareCreate(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	peerID := r.PathValue("id")
	var body struct {
		TTLMinutes int  `json:"ttl_minutes"`
		ViewOnly   bool `json:"view_only"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if !s.meshGw.IsConnected(peerID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mesh agent not connected"})
		return
	}
	token, _, err := s.makeGuestLink(r, []string{peerID}, body.TTLMinutes, body.ViewOnly, "", 0)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	path := "/remote/" + peerID + "?transport=mesh&guest=" + token
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"token":       token,
		"path":        path,
		"view_only":   body.ViewOnly,
		"ttl_minutes": body.TTLMinutes,
	})
}

func (s *Server) handleMeshTerminalTunnel(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	peerID := r.PathValue("id")
	username := usernameFromRequest(r)
	relayBase := r.URL.Query().Get("relay_base")
	if relayBase == "" {
		relayBase = "/"
	}
	if !strings.HasSuffix(relayBase, "/") {
		relayBase += "/"
	}
	relayID, browserURL, err := s.meshGw.CreateTerminalTunnel(peerID, username, relayBase)
	s.answerTunnel(w, relayID, browserURL, err)
}

func (s *Server) handleMeshFilesTunnel(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	peerID := r.PathValue("id")
	username := usernameFromRequest(r)
	relayBase := r.URL.Query().Get("relay_base")
	if relayBase == "" {
		relayBase = "/"
	}
	if !strings.HasSuffix(relayBase, "/") {
		relayBase += "/"
	}
	relayID, browserURL, err := s.meshGw.CreateFilesTunnel(peerID, username, relayBase)
	s.answerTunnel(w, relayID, browserURL, err)
}

func (s *Server) handleMeshTcpRelay(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	peerID := r.PathValue("id")
	username := usernameFromRequest(r)
	var body struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	relayBase := r.URL.Query().Get("relay_base")
	if relayBase == "" {
		relayBase = "/"
	}
	if !strings.HasSuffix(relayBase, "/") {
		relayBase += "/"
	}
	relayID, browserURL, err := s.meshGw.CreateTcpRelayTunnel(peerID, username, relayBase, body.Host, body.Port)
	s.answerTunnel(w, relayID, browserURL, err)
}

func (s *Server) handleMeshUdpRelay(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	peerID := r.PathValue("id")
	username := usernameFromRequest(r)
	var body struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	relayBase := r.URL.Query().Get("relay_base")
	if relayBase == "" {
		relayBase = "/"
	}
	if !strings.HasSuffix(relayBase, "/") {
		relayBase += "/"
	}
	relayID, browserURL, err := s.meshGw.CreateUdpRelayTunnel(peerID, username, relayBase, body.Host, body.Port)
	s.answerTunnel(w, relayID, browserURL, err)
}

func (s *Server) handleMeshPower(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	peerID := r.PathValue("id")
	username := usernameFromRequest(r)
	var body struct {
		Action string `json:"action"`
		Forced bool   `json:"forced"`
		MAC    string `json:"mac"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	actionType := meshPowerActionType(body.Action)
	if actionType == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown power action"})
		return
	}
	if actionType == 6 && !s.meshGw.IsConnected(peerID) {
		mac := strings.TrimSpace(body.MAC)
		if mac == "" {
			mac = meshcentral.MeshMACFromPeerConfig(s.db, peerID)
		}
		peer, _ := s.db.GetPeer(peerID)
		if mac == "" && peer != nil && peer.LinkedPeerID != "" {
			mac = meshcentral.MeshMACFromPeerConfig(s.db, peer.LinkedPeerID)
		}
		if mac != "" {
			route, err := s.sendWake(r.Context(), peer, mac)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			if s.auditLog != nil {
				fields := route.Fields(map[string]string{"event": "mesh_devicepower", "action_type": "6", "transport": "wol", "mac": mac})
				if peer != nil && peer.LinkedPeerID != "" {
					fields["linked_peer_id"] = peer.LinkedPeerID
				}
				s.auditLog.Log(audit.ActionPeerUpdated, username, peerID, fields)
			}
			writeJSON(w, http.StatusOK, route.Members(map[string]any{"status": "sent", "action": body.Action, "transport": "wol", "mac": mac}))
			return
		}
	}
	if err := s.meshGw.SendPowerAction(peerID, username, actionType, body.Forced); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "sent", "action": body.Action})
}

func meshPowerActionType(action string) int {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "wake", "wakeup", "on":
		return 6
	case "sleep":
		return 2
	case "off", "poweroff", "shutdown":
		return 3
	case "reset", "reboot":
		return 4
	default:
		return 0
	}
}

func (s *Server) handleMeshExec(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	peerID := r.PathValue("id")
	username := usernameFromRequest(r)
	var body struct {
		Command string `json:"command"`
		Shell   bool   `json:"shell"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := s.meshGw.SendRunCommand(peerID, username, body.Command, body.Shell); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
}

func (s *Server) handleUnifiedPeerExec(w http.ResponseWriter, r *http.Request) {
	peerID := r.PathValue("id")
	var body struct {
		Command string `json:"command"`
		Shell   bool   `json:"shell"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	username := usernameFromRequest(r)
	if s.meshGw != nil && s.meshGw.IsConnected(peerID) {
		if !s.permitted(w, r, auth.PermMeshTerminal) {
			return
		}
		if err := s.meshGw.SendRunCommand(peerID, username, body.Command, body.Shell); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"transport": "mesh", "status": "sent"})
		return
	}
	if s.cdapGw != nil && s.cdapGw.IsConnected(peerID) {
		if !s.permitted(w, r, auth.PermCDAPTerminal) {
			return
		}
		err := s.cdapGw.SendCommandJSON(r.Context(), peerID, "exec-"+peerID, "shell", "run",
			map[string]string{"command": body.Command}, username, "unified exec")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"transport": "cdap", "status": "sent"})
		return
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "device not connected via mesh or cdap"})
}

// usernameFromRequest is who acts on a MeshCentral device: the person the
// console acts for, else the caller (actorFromCtx).
func usernameFromRequest(r *http.Request) string {
	if actor := actorFromCtx(r); actor != "" {
		return actor
	}
	return "operator"
}

func (s *Server) handleMeshRecordingsList(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	list, err := meshcentral.ListMeshRecordings(s.cfg.ServerDataDir())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	list, err = keepRecordings(s, r, list, func(rec meshcentral.MeshRecording) string { return rec.ID })
	if err != nil {
		writeInternalError(w, err, "device scope")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"recordings": list})
}

// keepRecordings leaves the recordings of the devices the caller sees. One
// that belongs to no device the server knows is for callers that see every
// device.
func keepRecordings[T any](s *Server, r *http.Request, list []T, name func(T) string) ([]T, error) {
	visible, err := s.visibleDeviceIDs(r)
	if err != nil || visible == nil {
		return list, err
	}
	kept := make([]T, 0, len(list))
	for _, rec := range list {
		if visible[meshcentral.RecordingDevice(name(rec))] {
			kept = append(kept, rec)
		}
	}
	return kept, nil
}

func (s *Server) handleMeshRecordingDownload(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	id := r.PathValue("id")
	path, err := meshcentral.MeshRecordingPath(s.cfg.ServerDataDir(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "recording not found"})
		return
	}
	seen, err := keepRecordings(s, r, []string{id}, func(id string) string { return id })
	if err != nil {
		writeInternalError(w, err, "device scope")
		return
	}
	if len(seen) == 0 {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Device not in your scope"})
		return
	}
	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionPeerUpdated, usernameFromRequest(r), id, map[string]string{
			"event": "mesh_recording_download",
			"file":  id,
		})
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, path)
}

func (s *Server) handleSessionRecordingsList(w http.ResponseWriter, r *http.Request) {
	list := []meshcentral.SessionRecording{}
	if s.meshGw != nil {
		meshList, err := meshcentral.ListSessionRecordings(s.cfg.ServerDataDir())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if list, err = keepRecordings(s, r, meshList, func(rec meshcentral.SessionRecording) string { return rec.ID }); err != nil {
			writeInternalError(w, err, "device scope")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"recordings": list,
		"note":       "CDAP and RustDesk client-side recordings are stored in the operator browser unless mesh server capture is enabled.",
	})
}

func (s *Server) handleMeshDeviceGroup(w http.ResponseWriter, r *http.Request) {
	if s.meshGw == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mesh disabled"})
		return
	}
	peerID := r.PathValue("id")
	var body struct {
		GroupID string `json:"group_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	before, err := s.meshGw.DeviceAsks(peerID)
	if err == nil {
		err = s.meshGw.AssignDeviceGroup(peerID, body.GroupID)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if after, err := s.meshGw.DeviceAsks(peerID); err == nil {
		s.auditAsks(r, audit.ActionPeerUpdated, peerID, "mesh_group_moved", before, after)
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "group_id": body.GroupID})
}
