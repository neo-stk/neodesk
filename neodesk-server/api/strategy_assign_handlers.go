package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/clientaudit"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

func strategyPayload(st *db.Strategy, summary *db.StrategyAssignmentSummary) map[string]any {
	var perms any
	if st.Permissions == "" || json.Unmarshal([]byte(st.Permissions), &perms) != nil {
		perms = map[string]any{}
	}
	out := map[string]any{
		"id":                st.ID,
		"guid":              st.GUID,
		"name":              st.Name,
		"user_group_guid":   st.UserGroupGUID,
		"device_group_guid": st.DeviceGroupGUID,
		"enabled":           st.Enabled,
		"permissions":       perms,
		"created_at":        st.CreatedAt,
		"updated_at":        st.UpdatedAt,
	}
	out["peer_count"] = summary.PeerCount
	out["user_count"] = summary.UserCount
	out["device_group_count"] = summary.DeviceGroupCount
	out["peers"] = summary.Peers
	out["users"] = summary.Users
	out["groups"] = summary.Groups
	return out
}

// handleStrategiesGetByGUID returns one strategy with direct assignment summary.
func (s *Server) handleStrategiesGetByGUID(w http.ResponseWriter, r *http.Request) {
	guid := clientaudit.Cut(r.PathValue("guid"), maxGUIDLen)
	if guid == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "guid is required"})
		return
	}
	st, err := s.db.GetStrategy(guid)
	if err != nil {
		writeInternalError(w, err, "GetStrategy")
		return
	}
	if st == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Strategy not found"})
		return
	}
	summary, err := s.db.GetStrategyAssignmentSummary(guid)
	if err != nil {
		writeInternalError(w, err, "GetStrategyAssignmentSummary")
		return
	}
	writeJSON(w, http.StatusOK, strategyPayload(st, summary))
}

// handleStrategiesAssign assigns or unassigns a strategy to peers/users/device groups.
// POST /api/strategies/assign  { strategy?, peers[], users[], groups[] }
func (s *Server) handleStrategiesAssign(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Strategy string   `json:"strategy"`
		Peers    []string `json:"peers"`
		Users    []string `json:"users"`
		Groups   []string `json:"groups"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	strategyGUID := clientaudit.Cut(body.Strategy, maxGUIDLen)
	if len(body.Peers) == 0 && len(body.Users) == 0 && len(body.Groups) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "at least one target is required"})
		return
	}

	peerKeys, err := resolveStrategyRefs(s.db.ResolvePeerAssignmentKey, body.Peers)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	userKeys, err := resolveStrategyRefs(s.db.ResolveUserAssignmentKey, body.Users)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	groupKeys, err := resolveStrategyRefs(s.db.ResolveDeviceGroupAssignmentKey, body.Groups)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if err := s.db.AssignStrategy(strategyGUID, peerKeys, userKeys, groupKeys); err != nil {
		if strings.Contains(err.Error(), "not found") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeInternalError(w, err, "AssignStrategy")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func resolveStrategyRefs(resolver func(string) (string, error), refs []string) ([]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		key, err := resolver(ref)
		if err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, nil
}

// handleStrategiesStatus turns a strategy on or off. The body is the bare
// JSON value or the object the console's route takes.
func (s *Server) handleStrategiesStatus(w http.ResponseWriter, r *http.Request) {
	guid := clientaudit.Cut(r.PathValue("guid"), maxGUIDLen)
	if guid == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "guid is required"})
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, 1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	var enabled *bool
	if json.Unmarshal(raw, &enabled) != nil {
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		// A value of another type leaves a false behind
		if json.Unmarshal(raw, &body) != nil {
			body.Enabled = nil
		}
		enabled = body.Enabled
	}
	if enabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enabled must be true or false"})
		return
	}
	if err := s.db.SetStrategyEnabled(guid, *enabled); err != nil {
		if strings.Contains(err.Error(), "not found") {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeInternalError(w, err, "SetStrategyEnabled")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// proDevicesFor is a page of the devices the caller sees, and how many it sees.
func (s *Server) proDevicesFor(r *http.Request, id string, limit, offset int) ([]db.ProDeviceRef, int, error) {
	visible, err := s.visibleDeviceIDs(r)
	if err != nil {
		return nil, 0, err
	}
	if visible == nil {
		return s.db.ListProDeviceRefs(id, limit, offset)
	}
	// The database gives out 1000 at once
	const step = 1000
	var seen []db.ProDeviceRef
	for from := 0; ; from += step {
		rows, total, err := s.db.ListProDeviceRefs(id, step, from)
		if err != nil {
			return nil, 0, err
		}
		for _, row := range rows {
			if visible[row.ID] {
				seen = append(seen, row)
			}
		}
		if from+step >= total {
			break
		}
	}
	if limit <= 0 {
		limit = 50
	}
	start := min(max(offset, 0), len(seen))
	return seen[start:min(start+min(limit, step), len(seen))], len(seen), nil
}

// handleProDevicesList returns {total,data:[{id,guid}]} for RustDesk Pro admin scripts.
func (s *Server) handleProDevicesList(w http.ResponseWriter, r *http.Request) {
	idFilter := clientaudit.Cut(r.URL.Query().Get("id"), maxIDLen)
	limit := 50
	if v := r.URL.Query().Get("pageSize"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	// As many as the database gives out at once, so that the pages follow
	// each other
	if limit > 1000 {
		limit = 1000
	} else if limit <= 0 {
		limit = 50
	}
	offset := 0
	if v := r.URL.Query().Get("current"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 1 {
			offset = (n - 1) * limit
		}
	}

	rows, total, err := s.proDevicesFor(r, idFilter, limit, offset)
	if err != nil {
		writeInternalError(w, err, "ListProDeviceRefs")
		return
	}
	data := make([]map[string]string, 0, len(rows))
	for _, row := range rows {
		data = append(data, map[string]string{"id": row.ID, "guid": row.GUID})
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "data": data})
}

// handleProDeviceAssign assigns metadata to a device (strategy_name, note, etc.).
func (s *Server) handleProDeviceAssign(w http.ResponseWriter, r *http.Request) {
	guid := clientaudit.Cut(r.PathValue("guid"), maxGUIDLen)
	if guid == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "guid is required"})
		return
	}

	var body struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	body.Type = strings.TrimSpace(body.Type)
	body.Value = strings.TrimSpace(body.Value)

	peerKey, err := s.db.ResolvePeerAssignmentKey(guid)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "device not found"})
		return
	}

	switch body.Type {
	case "strategy_name":
		if body.Value == "" {
			if err := s.db.AssignStrategy("", []string{peerKey}, nil, nil); err != nil {
				writeInternalError(w, err, "AssignStrategy")
				return
			}
			break
		}
		strategyGUID := ""
		if len(body.Value) == 36 && strings.Count(body.Value, "-") == 4 {
			if st, err := s.db.GetStrategy(body.Value); err == nil && st != nil {
				strategyGUID = st.GUID
			}
		}
		if strategyGUID == "" {
			all, err := s.db.ListStrategies()
			if err != nil {
				writeInternalError(w, err, "ListStrategies")
				return
			}
			for _, candidate := range all {
				if candidate.Name == body.Value {
					strategyGUID = candidate.GUID
					break
				}
			}
		}
		if strategyGUID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "strategy not found"})
			return
		}
		if err := s.db.AssignStrategy(strategyGUID, []string{peerKey}, nil, nil); err != nil {
			writeInternalError(w, err, "AssignStrategy")
			return
		}
	case "note":
		peerID, err := s.db.GetPeerIDByGUID(peerKey)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "device not found"})
			return
		}
		if err := s.db.UpdatePeerFields(peerID, map[string]string{"note": clientaudit.Cut(body.Value, 1024)}); err != nil {
			writeInternalError(w, err, "UpdatePeerFields")
			return
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported assign type"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
