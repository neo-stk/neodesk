package api

import (
	"encoding/json"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/clientaudit"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

func normalizeRustDeskStrategyPermissions(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "{}", nil
	}
	var input map[string]any
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", err
	}
	output := make(map[string]string)
	for key, value := range input {
		if _, allowed := rustDeskStrategyOptionKeys[key]; !allowed {
			continue
		}
		normalized, ok := normalizeStrategyOptionValue(value)
		if ok {
			output[key] = normalized
		}
	}
	normalized, err := json.Marshal(output)
	if err != nil {
		return "", err
	}
	return string(normalized), nil
}

// ── User Groups ───────────────────────────────────────────────────────

// handleUserGroupsGet lists user groups. The route asks user.view; a
// "pro" account that an override gave it still sees an empty list.
func (s *Server) handleUserGroupsGet(w http.ResponseWriter, r *http.Request) {
	if auth.IsProRole(getRoleFromCtx(r)) {
		writeJSON(w, http.StatusOK, map[string]any{"data": []*db.UserGroup{}, "total": 0})
		return
	}
	rows, err := s.db.ListUserGroups()
	if err != nil {
		writeInternalError(w, err, "ListUserGroups")
		return
	}
	rows = nonNil(rows)
	writeJSON(w, http.StatusOK, map[string]any{"data": rows, "total": len(rows)})
}

// handleUserGroupsPost creates a user group. Auth enforced by route wrapper.
func (s *Server) handleUserGroupsPost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name   string `json:"name"`
		Note   string `json:"note"`
		TeamID string `json:"team_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	body.Name = clientaudit.Cut(body.Name, maxHostnameLen)
	if body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	g := &db.UserGroup{Name: body.Name, Note: clientaudit.Cut(body.Note, 1024), TeamID: clientaudit.Cut(body.TeamID, maxIDLen)}
	if err := s.db.CreateUserGroup(g); err != nil {
		writeInternalError(w, err, "CreateUserGroup")
		return
	}
	writeJSON(w, http.StatusOK, g)
}

// ── Device Groups ─────────────────────────────────────────────────────

// handleDeviceGroupsPost creates a device group. Auth enforced by route wrapper.
func (s *Server) handleDeviceGroupsPost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name       string `json:"name"`
		Note       string `json:"note"`
		TeamID     string `json:"team_id"`
		SourceType string `json:"source_type"`
		TagFilter  string `json:"tag_filter"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	body.Name = clientaudit.Cut(body.Name, maxHostnameLen)
	if body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	g := &db.DeviceGroup{
		Name:       body.Name,
		Note:       clientaudit.Cut(body.Note, 1024),
		TeamID:     clientaudit.Cut(body.TeamID, maxIDLen),
		SourceType: body.SourceType,
		TagFilter:  clientaudit.Cut(body.TagFilter, 256),
	}
	if err := s.db.CreateDeviceGroup(g); err != nil {
		writeInternalError(w, err, "CreateDeviceGroup")
		return
	}
	writeJSON(w, http.StatusOK, g)
}

// ── Strategies ────────────────────────────────────────────────────────

// handleStrategiesGet lists access-control strategies. Auth enforced by route wrapper.
// permissions is emitted as a parsed JSON object for consumer convenience.
func (s *Server) handleStrategiesGet(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.ListStrategies()
	if err != nil {
		writeInternalError(w, err, "ListStrategies")
		return
	}
	data := make([]map[string]any, 0, len(rows))
	for _, st := range rows {
		var perms any
		if st.Permissions == "" || json.Unmarshal([]byte(st.Permissions), &perms) != nil {
			perms = map[string]any{}
		}
		data = append(data, map[string]any{
			"id":                st.ID,
			"guid":              st.GUID,
			"name":              st.Name,
			"user_group_guid":   st.UserGroupGUID,
			"device_group_guid": st.DeviceGroupGUID,
			"enabled":           st.Enabled,
			"permissions":       perms,
			"created_at":        st.CreatedAt,
			"updated_at":        st.UpdatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "total": len(data)})
}

// handleStrategiesPost creates or updates a strategy. Auth enforced by route wrapper.
func (s *Server) handleStrategiesPost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GUID            string          `json:"guid"`
		Name            string          `json:"name"`
		UserGroupGUID   string          `json:"user_group_guid"`
		DeviceGroupGUID string          `json:"device_group_guid"`
		Enabled         *bool           `json:"enabled"`
		Permissions     json.RawMessage `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	body.Name = clientaudit.Cut(body.Name, maxHostnameLen)
	if body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	perms, err := normalizeRustDeskStrategyPermissions(body.Permissions)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid strategy permissions"})
		return
	}

	guid := clientaudit.Cut(body.GUID, maxGUIDLen)
	if guid != "" {
		existing, err := s.db.GetStrategy(guid)
		if err != nil {
			writeInternalError(w, err, "GetStrategy")
			return
		}
		if existing == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Strategy not found"})
			return
		}
		st := &db.Strategy{
			Name:            body.Name,
			UserGroupGUID:   clientaudit.Cut(body.UserGroupGUID, maxGUIDLen),
			DeviceGroupGUID: clientaudit.Cut(body.DeviceGroupGUID, maxGUIDLen),
			Enabled:         enabled,
			Permissions:     perms,
		}
		if err := s.db.UpdateStrategy(guid, st); err != nil {
			writeInternalError(w, err, "UpdateStrategy")
			return
		}
		updated, err := s.db.GetStrategy(guid)
		if err != nil {
			writeInternalError(w, err, "GetStrategy")
			return
		}
		writeJSON(w, http.StatusOK, updated)
		return
	}

	st := &db.Strategy{
		Name:            body.Name,
		UserGroupGUID:   clientaudit.Cut(body.UserGroupGUID, maxGUIDLen),
		DeviceGroupGUID: clientaudit.Cut(body.DeviceGroupGUID, maxGUIDLen),
		Enabled:         enabled,
		Permissions:     perms,
	}
	if err := s.db.CreateStrategy(st); err != nil {
		writeInternalError(w, err, "CreateStrategy")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleStrategiesDelete removes a strategy by GUID.
func (s *Server) handleStrategiesDelete(w http.ResponseWriter, r *http.Request) {
	guid := clientaudit.Cut(r.PathValue("guid"), maxGUIDLen)
	existing, err := s.db.GetStrategy(guid)
	if err != nil {
		writeInternalError(w, err, "GetStrategy")
		return
	}
	if existing == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Strategy not found"})
		return
	}
	if err := s.db.DeleteStrategy(guid); err != nil {
		writeInternalError(w, err, "DeleteStrategy")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
