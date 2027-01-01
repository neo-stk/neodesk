package api

// Panel grouping endpoints: device groups, their membership and ACL, folders,
// and per-user device grants.
//
// These are the write side of what the RustDesk client reads through
// /api/device-group/accessible and /api/peers/list. Go owns both sides, so
// the panel and the client can never disagree about who sees which device.
//
// Routes (mounted with requirePanelAdmin / requirePermission wrappers):
//
//	GET    /api/panel/device-groups                    list groups with ACL + count
//	POST   /api/panel/device-groups                    create or update a group
//	DELETE /api/panel/device-groups/{guid}             delete a group
//	GET    /api/panel/device-groups/{guid}/peers       membership
//	PUT    /api/panel/device-groups/{guid}/peers       replace membership
//	GET    /api/panel/device-groups/{guid}/acl         ACL
//	PUT    /api/panel/device-groups/{guid}/acl         replace ACL
//	GET    /api/panel/folders                          list folders
//	POST   /api/panel/folders                          create a folder
//	PUT    /api/panel/folders/{id}                     update a folder
//	DELETE /api/panel/folders/{id}                     delete a folder
//	PUT    /api/panel/devices/{id}/folder              assign / clear a folder
//	PUT    /api/panel/devices/{id}/device-group        set the manual group
//	GET    /api/panel/users/{id}/grants                direct device grants
//	PUT    /api/panel/users/{id}/grants                replace direct grants

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/neodeskapp/neodesk/neodesk-server/clientaudit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// panelGroupStore returns the write store for the active database.
func (s *Server) panelGroupStore() (db.PanelGroupStore, error) {
	store, ok := s.db.(db.PanelGroupStore)
	if !ok {
		return nil, fmt.Errorf("the selected database does not support the console's grouping")
	}
	return store, nil
}

// requirePanelGroupStore answers 503 (not 500) when the database cannot store
// panel grouping, so the console can fall back to its own writer during a
// staged rollout instead of showing a crash.
func (s *Server) requirePanelGroupStore(w http.ResponseWriter) (db.PanelGroupStore, bool) {
	store, err := s.panelGroupStore()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return nil, false
	}
	return store, true
}

// panelGroupView is the JSON shape the console renders.
type panelGroupView struct {
	GUID       string `json:"guid"`
	Name       string `json:"name"`
	Note       string `json:"note"`
	TeamID     string `json:"team_id"`
	SourceType string `json:"source_type"`
	TagFilter  string `json:"tag_filter"`
	// FieldFilter, FieldFilterHidden and FilterLocked are a field group's
	// filter as the caller may see it (fieldgroups.go); TagFilter then
	// holds the same conditions.
	FieldFilter       []string `json:"field_filter,omitempty"`
	FieldFilterHidden int      `json:"field_filter_hidden_count,omitempty"`
	FilterLocked      bool     `json:"filter_locked,omitempty"`
	MemberCount       int      `json:"member_count"`
	AllowedUsers      []string `json:"allowed_users"`
	AllowedGroups     []string `json:"allowed_groups"`
}

// handlePanelDeviceGroupsList lists the groups with their access lists
// and member counts. An account that sees only part of the devices gets
// the groups open to it and counts only the members it sees, as the
// console lists them (L425).
func (s *Server) handlePanelDeviceGroupsList(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	groups, err := s.db.ListDeviceGroups()
	if err != nil {
		writeInternalError(w, err, "ListDeviceGroups")
		return
	}
	visible, err := s.visibleDeviceIDs(r)
	if err != nil {
		writeInternalError(w, err, "device scope")
		return
	}
	user, role := s.panelCaller(r)
	var userGroups map[string]bool
	if visible != nil {
		userGroups = s.consoleUserGroupGUIDs(user.ID)
	}
	out := make([]panelGroupView, 0, len(groups))
	var viewer *devicefields.Viewer
	for _, g := range groups {
		acl, err := store.GetDeviceGroupACL(g.GUID)
		if err != nil {
			writeInternalError(w, err, "GetDeviceGroupACL")
			return
		}
		if visible != nil && acl != nil && !panelAccessAllowed(user, role, userGroups, acl.AllowedUsers, acl.AllowedUserGroups) {
			continue
		}
		view := panelGroupView{
			GUID:          g.GUID,
			Name:          g.Name,
			Note:          g.Note,
			TeamID:        g.TeamID,
			SourceType:    g.SourceType,
			TagFilter:     g.TagFilter,
			AllowedUsers:  []string{},
			AllowedGroups: []string{},
		}
		if g.SourceType == devicefields.GroupSource {
			view.TagFilter, view.FieldFilter, view.FieldFilterHidden = s.fieldFilterView(r, &viewer, g.TagFilter)
			view.FilterLocked = view.FieldFilterHidden > 0
		}
		peers, err := store.ListDeviceGroupPeerIDs(g.GUID)
		if err != nil {
			writeInternalError(w, err, "ListDeviceGroupPeerIDs")
			return
		}
		view.MemberCount = len(onlyVisible(peers, visible))
		if acl != nil {
			view.AllowedUsers = acl.AllowedUsers
			view.AllowedGroups = acl.AllowedUserGroups
		}
		out = append(out, view)
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": out, "total": len(out)})
}

// panelGroupBody is a submitted group. Note, TeamID and the access lists
// are nil when the body leaves them out: an update then keeps the stored
// ones.
type panelGroupBody struct {
	GUID       string  `json:"guid"`
	Name       string  `json:"name"`
	Note       *string `json:"note"`
	TeamID     *string `json:"team_id"`
	SourceType string  `json:"source_type"`
	TagFilter  string  `json:"tag_filter"`
	// FieldFilter is a field group's filter: a list of key:op:value or of
	// {key, op, value}, or text with one condition per line. Without it a
	// field group takes tag_filter.
	FieldFilter   any       `json:"field_filter"`
	AllowedUsers  *[]string `json:"allowed_users"`
	AllowedGroups *[]string `json:"allowed_groups"`
	// The console's form also accepts a single comma-separated string.
	AllowedUsersRaw  *string `json:"allowed_users_csv"`
	AllowedGroupsRaw *string `json:"allowed_groups_csv"`
}

// accessList is the access list a body sends: the array, or else the
// comma-separated field. sent is false when the body has neither.
func accessList(list *[]string, csv *string) (names []string, sent bool) {
	if list != nil && len(*list) > 0 {
		return *list, true
	}
	if csv != nil && *csv != "" {
		return strings.Split(*csv, ","), true
	}
	return nil, list != nil || csv != nil
}

// handlePanelDeviceGroupsSave creates or updates a group and its ACL.
func (s *Server) handlePanelDeviceGroupsSave(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	var body panelGroupBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	body.GUID = strings.TrimSpace(body.GUID)
	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	body.Name = clientaudit.Cut(body.Name, 80)
	sourceType := "manual"
	if body.SourceType == "tag" || body.SourceType == devicefields.GroupSource {
		sourceType = body.SourceType
	}
	tagFilter := ""
	if sourceType == "tag" {
		tagFilter = clientaudit.Cut(strings.TrimSpace(body.TagFilter), 50)
	}
	var fieldFilter any = body.TagFilter
	if body.FieldFilter != nil {
		fieldFilter = body.FieldFilter
	}
	var note, teamID string
	if body.Note != nil {
		note = clientaudit.Cut(*body.Note, 512)
	}
	if body.TeamID != nil {
		teamID = clientaudit.Cut(strings.TrimSpace(*body.TeamID), 64)
	}
	// The form may send either arrays or one comma-separated field.
	users, usersSent := accessList(body.AllowedUsers, body.AllowedUsersRaw)
	groups, groupsSent := accessList(body.AllowedGroups, body.AllowedGroupsRaw)

	var created bool
	if body.GUID == "" {
		// Who may see the group's devices is the access list: setting one
		// asks user.edit and a scope without a limit, a group without one
		// asks device.edit only.
		if (len(accessNames(users)) > 0 || len(accessNames(groups)) > 0) && !s.mayChangeAccessLists(w, r) {
			return
		}
		if (sourceType == "tag" || sourceType == devicefields.GroupSource) && !s.mayMakeTagGroup(w, r) {
			return
		}
		if sourceType == devicefields.GroupSource {
			checked, err := s.checkFieldGroupFilter(r, fieldFilter, nil)
			if err != nil {
				fieldFilterRefusal(w, err)
				return
			}
			tagFilter = checked
		}
		g := &db.DeviceGroup{
			Name:       body.Name,
			Note:       note,
			TeamID:     teamID,
			SourceType: sourceType,
			TagFilter:  tagFilter,
		}
		if err := s.db.CreateDeviceGroup(g); err != nil {
			writeInternalError(w, err, "CreateDeviceGroup")
			return
		}
		body.GUID = g.GUID
		created = true
	} else {
		existing, err := s.db.GetDeviceGroup(body.GUID)
		if err != nil {
			writeInternalError(w, err, "GetDeviceGroup")
			return
		}
		if existing == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "group not found"})
			return
		}
		if !s.panelGroupOpenTo(w, r, body.GUID) {
			return
		}
		if sourceType != devicefields.GroupSource && s.lockedFieldGroup(r, existing) {
			fieldFilterRefusal(w, devicefields.FilterLocked())
			return
		}
		if sourceType == devicefields.GroupSource {
			checked, err := s.checkFieldGroupFilter(r, fieldFilter, existing)
			if err != nil {
				fieldFilterRefusal(w, err)
				return
			}
			tagFilter = checked
		}
		if body.Note == nil {
			note = existing.Note
		}
		if body.TeamID == nil {
			teamID = existing.TeamID
		}
		acl, err := store.GetDeviceGroupACL(body.GUID)
		if err != nil {
			writeInternalError(w, err, "GetDeviceGroupACL")
			return
		}
		var storedUsers, storedGroups []string
		if acl != nil {
			storedUsers, storedGroups = acl.AllowedUsers, acl.AllowedUserGroups
		}
		if !usersSent {
			users = storedUsers
		}
		if !groupsSent {
			groups = storedGroups
		}
		// Renaming keeps device.edit; changing the access list asks
		// user.edit and a scope without a limit, also when the form sends
		// the lists unchanged along.
		if (!sameAccessNames(users, storedUsers) || !sameAccessNames(groups, storedGroups)) && !s.mayChangeAccessLists(w, r) {
			return
		}
		if (sourceType == "tag" || sourceType == devicefields.GroupSource) && (existing.SourceType != sourceType || existing.TagFilter != tagFilter) && !s.mayMakeTagGroup(w, r) {
			return
		}
		update := &db.DeviceGroup{
			GUID:       body.GUID,
			Name:       body.Name,
			Note:       note,
			TeamID:     teamID,
			SourceType: sourceType,
			TagFilter:  tagFilter,
		}
		if err := s.db.UpdateDeviceGroup(body.GUID, update); err != nil {
			writeInternalError(w, err, "UpdateDeviceGroup")
			return
		}
	}

	if err := store.SetDeviceGroupACL(body.GUID, &db.DeviceGroupACL{
		AllowedUsers:      users,
		AllowedUserGroups: groups,
	}); err != nil {
		writeInternalError(w, err, "SetDeviceGroupACL")
		return
	}
	// The answer lists what the ACL stored: only existing accounts and
	// user groups
	stored, err := store.GetDeviceGroupACL(body.GUID)
	if err != nil {
		writeInternalError(w, err, "GetDeviceGroupACL")
		return
	}
	allowedUsers, allowedGroups := []string{}, []string{}
	if stored != nil {
		allowedUsers, allowedGroups = stored.AllowedUsers, stored.AllowedUserGroups
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	answer := map[string]any{
		"guid":           body.GUID,
		"name":           body.Name,
		"source_type":    sourceType,
		"tag_filter":     tagFilter,
		"allowed_users":  allowedUsers,
		"allowed_groups": allowedGroups,
		"created":        created,
	}
	if sourceType == devicefields.GroupSource {
		var viewer *devicefields.Viewer
		text, list, hidden := s.fieldFilterView(r, &viewer, tagFilter)
		answer["tag_filter"], answer["field_filter"], answer["field_filter_hidden_count"], answer["filter_locked"] = text, list, hidden, hidden > 0
	}
	writeJSON(w, status, answer)
}

func (s *Server) handlePanelDeviceGroupsDelete(w http.ResponseWriter, r *http.Request) {
	guid := strings.TrimSpace(r.PathValue("guid"))
	if guid == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "guid is required"})
		return
	}
	existing, err := s.db.GetDeviceGroup(guid)
	if err != nil {
		writeInternalError(w, err, "GetDeviceGroup")
		return
	}
	if existing == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "group not found"})
		return
	}
	if !s.panelGroupOpenTo(w, r, guid) || !s.mayDropAccessList(w, r, guid) {
		return
	}
	if err := s.db.DeleteDeviceGroup(guid); err != nil {
		writeInternalError(w, err, "DeleteDeviceGroup")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"guid": guid, "deleted": true})
}

func (s *Server) handlePanelDeviceGroupPeersGet(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	guid := strings.TrimSpace(r.PathValue("guid"))
	if !s.panelGroupOpenTo(w, r, guid) {
		return
	}
	peers, err := store.ListDeviceGroupPeerIDs(guid)
	if err != nil {
		writeInternalError(w, err, "ListDeviceGroupPeerIDs")
		return
	}
	visible, err := s.visibleDeviceIDs(r)
	if err != nil {
		writeInternalError(w, err, "device scope")
		return
	}
	peers = onlyVisible(peers, visible)
	writeJSON(w, http.StatusOK, map[string]any{"guid": guid, "peers": peers, "total": len(peers)})
}

func (s *Server) handlePanelDeviceGroupPeersPut(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	guid := strings.TrimSpace(r.PathValue("guid"))
	var body struct {
		Peers []string `json:"peers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if existing, err := s.db.GetDeviceGroup(guid); err != nil {
		writeInternalError(w, err, "GetDeviceGroup")
		return
	} else if existing == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "group not found"})
		return
	}
	if !s.panelGroupOpenTo(w, r, guid) {
		return
	}
	// A device joins the group's scope: only devices the caller sees go in
	for _, id := range body.Peers {
		if id = strings.TrimSpace(id); id != "" && !s.deviceInScope(w, r, id) {
			return
		}
	}
	before, err := store.ListDeviceGroupPeerIDs(guid)
	if err != nil {
		writeInternalError(w, err, "ListDeviceGroupPeerIDs")
		return
	}
	if err := store.SetDeviceGroupPeers(guid, body.Peers); err != nil {
		writeInternalError(w, err, "SetDeviceGroupPeers")
		return
	}
	if err := s.leaveOtherGroups(r, store, guid, before, body.Peers); err != nil {
		writeInternalError(w, err, "leave the other device groups")
		return
	}
	peers, err := store.ListDeviceGroupPeerIDs(guid)
	if err != nil {
		writeInternalError(w, err, "ListDeviceGroupPeerIDs")
		return
	}
	peers = nonNil(peers)
	writeJSON(w, http.StatusOK, map[string]any{"guid": guid, "peers": peers, "total": len(peers)})
}

// leaveOtherGroups takes the devices that just joined the group guid (those of
// peers that were not among before) out of the other manual groups open to the
// caller: a device is in one manual group, as when it is dropped on another one
// in the console. Its groups closed to the caller stay.
func (s *Server) leaveOtherGroups(r *http.Request, store db.PanelGroupStore, guid string, before, peers []string) error {
	if s.panelStore == nil {
		return nil
	}
	groups, err := s.panelStore.ListPanelDeviceGroups()
	if err != nil {
		return err
	}
	user, role := s.panelCaller(r)
	var userGroups map[string]bool
	if user != nil {
		userGroups = s.consoleUserGroupGUIDs(user.ID)
	}
	var open []string
	for _, g := range groups {
		manual := g.SourceType == "" || g.SourceType == "manual"
		if manual && panelGroupAllowedForUser(g, user, role, userGroups) {
			open = append(open, g.GUID)
		}
	}
	if !slices.Contains(open, guid) {
		return nil // a tag or field group: its members are no choice
	}
	for _, id := range peers {
		if id = strings.TrimSpace(id); id == "" || slices.Contains(before, id) {
			continue
		}
		if err := store.SetDeviceManualGroup(id, open, guid); err != nil {
			return err
		}
	}
	return nil
}

// handlePanelDeviceManualGroup sets a device's manual group with
// {guid, groups}: the device becomes a member of the group guid ("" for
// none) and leaves the other groups of groups, the manual groups the
// caller decides about, in one transaction. Its other groups stay. A guid
// that names no group is 404 and changes nothing.
func (s *Server) handlePanelDeviceManualGroup(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	peerID := strings.TrimSpace(r.PathValue("id"))
	if peerID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "device id is required"})
		return
	}
	var body struct {
		GUID   string   `json:"guid"`
		Groups []string `json:"groups"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	guid := strings.TrimSpace(body.GUID)
	for _, g := range append([]string{guid}, body.Groups...) {
		if g = strings.TrimSpace(g); g != "" && !s.panelGroupOpenTo(w, r, g) {
			return
		}
	}
	err := store.SetDeviceManualGroup(peerID, body.Groups, guid)
	if errors.Is(err, db.ErrDeviceGroupNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "group not found"})
		return
	}
	if err != nil {
		writeInternalError(w, err, "SetDeviceManualGroup")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"device_id": peerID, "guid": guid})
}

func (s *Server) handlePanelDeviceGroupACLGet(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	guid := strings.TrimSpace(r.PathValue("guid"))
	if !s.panelGroupOpenTo(w, r, guid) {
		return
	}
	acl, err := store.GetDeviceGroupACL(guid)
	if err != nil {
		writeInternalError(w, err, "GetDeviceGroupACL")
		return
	}
	if acl == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "group not found"})
		return
	}
	writeJSON(w, http.StatusOK, acl)
}

func (s *Server) handlePanelDeviceGroupACLPut(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	guid := strings.TrimSpace(r.PathValue("guid"))
	var body db.DeviceGroupACL
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if existing, err := s.db.GetDeviceGroup(guid); err != nil {
		writeInternalError(w, err, "GetDeviceGroup")
		return
	} else if existing == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "group not found"})
		return
	}
	if !s.panelGroupOpenTo(w, r, guid) || !s.mayChangeAccessLists(w, r) {
		return
	}
	if err := store.SetDeviceGroupACL(guid, &body); err != nil {
		writeInternalError(w, err, "SetDeviceGroupACL")
		return
	}
	acl, err := store.GetDeviceGroupACL(guid)
	if err != nil {
		writeInternalError(w, err, "GetDeviceGroupACL")
		return
	}
	writeJSON(w, http.StatusOK, acl)
}

// ── Folders ───────────────────────────────────────────────────────────

func (s *Server) handlePanelFoldersList(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	folders, err := store.ListPanelFolders()
	if err != nil {
		writeInternalError(w, err, "ListPanelFolders")
		return
	}
	folders = nonNil(folders)
	assignments, err := store.ListPanelDeviceFolderAssignments()
	if err != nil {
		writeInternalError(w, err, "ListPanelDeviceFolderAssignments")
		return
	}
	// The folder of a device the caller can't see is not its business (L425)
	visible, err := s.visibleDeviceIDs(r)
	if err != nil {
		writeInternalError(w, err, "device scope")
		return
	}
	for id := range assignments {
		if visible != nil && !visible[id] {
			delete(assignments, id)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"folders":     folders,
		"assignments": assignments,
	})
}

func (s *Server) handlePanelFoldersCreate(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	var body db.Folder
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	body.Name = clientaudit.Cut(strings.TrimSpace(body.Name), 80)
	if body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	if body.Color == "" {
		body.Color = "#6366f1"
	}
	if body.Icon == "" {
		body.Icon = "folder"
	}
	if err := store.CreatePanelFolder(&body); err != nil {
		writeInternalError(w, err, "CreatePanelFolder")
		return
	}
	writeJSON(w, http.StatusCreated, body)
}

func (s *Server) handlePanelFoldersUpdate(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	id, ok := parsePanelID(w, r.PathValue("id"))
	if !ok {
		return
	}
	var body db.Folder
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	body.Name = clientaudit.Cut(strings.TrimSpace(body.Name), 80)
	if body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	if !s.panelFolderOpenTo(w, r, id) {
		return
	}
	if err := store.UpdatePanelFolder(id, &body); err != nil {
		writeInternalError(w, err, "UpdatePanelFolder")
		return
	}
	body.ID = id
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) handlePanelFoldersDelete(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	id, ok := parsePanelID(w, r.PathValue("id"))
	if !ok {
		return
	}
	if !s.panelFolderOpenTo(w, r, id) || !s.mayDropAccessList(w, r, fmt.Sprintf("folder_%d", id)) {
		return
	}
	if err := store.DeletePanelFolder(id); err != nil {
		writeInternalError(w, err, "DeletePanelFolder")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "deleted": true})
}

// handlePanelDeviceFolder assigns a device to a folder (folder_id 0 clears it).
// Both the folder and the one the device is in now have to be open to the
// caller: a device that leaves a folder leaves its access list.
func (s *Server) handlePanelDeviceFolder(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	peerID := strings.TrimSpace(r.PathValue("id"))
	if peerID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "device id is required"})
		return
	}
	var body struct {
		FolderID int64 `json:"folder_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if body.FolderID > 0 && !s.panelFolderOpenTo(w, r, body.FolderID) {
		return
	}
	assignments, err := store.ListPanelDeviceFolderAssignments()
	if err != nil {
		writeInternalError(w, err, "ListPanelDeviceFolderAssignments")
		return
	}
	if now := assignments[peerID]; now > 0 && !s.panelFolderOpenTo(w, r, now) {
		return
	}
	if err := store.SetDevicePanelFolder(peerID, body.FolderID); err != nil {
		writeInternalError(w, err, "SetDevicePanelFolder")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"device_id": peerID, "folder_id": body.FolderID})
}

// ── Per-user grants ───────────────────────────────────────────────────

func (s *Server) handlePanelUserGrantsGet(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	id, ok := parsePanelID(w, r.PathValue("id"))
	if !ok {
		return
	}
	grants, err := store.ListPanelUserPeerGrants(id)
	if err != nil {
		writeInternalError(w, err, "ListPanelUserPeerGrants")
		return
	}
	grants = nonNil(grants)
	writeJSON(w, http.StatusOK, map[string]any{"user_id": id, "peers": grants, "total": len(grants)})
}

func (s *Server) handlePanelUserGrantsPut(w http.ResponseWriter, r *http.Request) {
	store, ok := s.requirePanelGroupStore(w)
	if !ok {
		return
	}
	id, ok := parsePanelID(w, r.PathValue("id"))
	if !ok {
		return
	}
	// The grants decide which devices the account reaches: only an account
	// that may give the account's role changes them, its own included, so
	// no account widens its own access (L390)
	target, err := s.db.GetUserByID(id)
	if err != nil || target == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
		return
	}
	if !s.mayGiveRole(r, target.Role) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cannot change the device access of this account"})
		return
	}
	var body struct {
		Peers []string `json:"peers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := store.SetUserPeerGrants(id, body.Peers); err != nil {
		writeInternalError(w, err, "SetUserPeerGrants")
		return
	}
	grants, err := store.ListPanelUserPeerGrants(id)
	if err != nil {
		writeInternalError(w, err, "ListPanelUserPeerGrants")
		return
	}
	grants = nonNil(grants)
	writeJSON(w, http.StatusOK, map[string]any{"user_id": id, "peers": grants, "total": len(grants)})
}

// ── helpers ───────────────────────────────────────────────────────────

// accessNames are the names of an access list without blanks and spaces
// around them.
func accessNames(list []string) []string {
	out := make([]string, 0, len(list))
	for _, name := range list {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// sameAccessNames reports whether two access lists name the same entries,
// in any order.
func sameAccessNames(a, b []string) bool {
	set := map[string]bool{}
	for _, name := range accessNames(a) {
		set[name] = true
	}
	other := map[string]bool{}
	for _, name := range accessNames(b) {
		if !set[name] {
			return false
		}
		other[name] = true
	}
	return len(set) == len(other)
}

// panelGroupOpenTo reports whether the caller may change the device group:
// a group whose access list keeps the caller out (panelGroupAllowedForUser)
// is refused with 403, so no one opens, empties or deletes a group closed
// to them. A group the panel store does not list has no access list.
func (s *Server) panelGroupOpenTo(w http.ResponseWriter, r *http.Request, guid string) bool {
	if s.panelStore == nil {
		return true
	}
	groups, err := s.panelStore.ListPanelDeviceGroups()
	if err != nil {
		writeInternalError(w, err, "ListPanelDeviceGroups")
		return false
	}
	for _, g := range groups {
		if g.GUID != guid {
			continue
		}
		user, role := s.panelCaller(r)
		if !panelGroupAllowedForUser(g, user, role, s.consoleUserGroupGUIDs(user.ID)) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "This device group is not open to you"})
			return false
		}
	}
	return true
}

// panelFolderOpenTo is panelGroupOpenTo for a folder and its access list.
func (s *Server) panelFolderOpenTo(w http.ResponseWriter, r *http.Request, folderID int64) bool {
	if s.panelStore == nil {
		return true
	}
	allowedUsers, allowedGroups, err := s.panelStore.FolderGroupAccess(folderID)
	if err != nil {
		writeInternalError(w, err, "FolderGroupAccess")
		return false
	}
	user, role := s.panelCaller(r)
	if !panelAccessAllowed(user, role, s.consoleUserGroupGUIDs(user.ID), allowedUsers, allowedGroups) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "This folder is not open to you"})
		return false
	}
	return true
}

// mayRetag reports whether the caller may give the device the tags, joined
// with commas: not when the device leaves a tag group closed to the caller
// with them, and with it the group's access list.
func (s *Server) mayRetag(r *http.Request, peerID, tags string) (bool, error) {
	if s.panelStore == nil {
		return true, nil
	}
	p, err := s.db.GetPeer(peerID)
	if err != nil {
		return false, fmt.Errorf("load device %s: %w", peerID, err)
	}
	if p == nil || p.Tags == "" {
		return true, nil
	}
	groups, err := s.panelStore.ListPanelDeviceGroups()
	if err != nil {
		return false, fmt.Errorf("read the device groups: %w", err)
	}
	user, role := s.panelCaller(r)
	mine := s.consoleUserGroupGUIDs(user.ID)
	for _, g := range groups {
		if g.SourceType != "tag" || !db.HasTag(p.Tags, g.TagFilter) || db.HasTag(tags, g.TagFilter) || panelGroupAllowedForUser(g, user, role, mine) {
			continue
		}
		// A stored member stays one without the tag
		members, err := s.panelStore.ListDeviceGroupMemberPeerIDs(g.ID)
		if err != nil {
			return false, fmt.Errorf("read the devices of group %d: %w", g.ID, err)
		}
		if !slices.Contains(members, peerID) {
			return false, nil
		}
	}
	return true, nil
}

// retagOpen is mayRetag for a route: it answers a refusal with 403 and a
// failure with 500 itself.
func (s *Server) retagOpen(w http.ResponseWriter, r *http.Request, peerID, tags string) bool {
	may, err := s.mayRetag(r, peerID, tags)
	if err != nil {
		writeInternalError(w, err, "device tags")
		return false
	}
	if !may {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "This device group is not open to you"})
	}
	return may
}

// mayDropAccessList reports whether the caller may delete the device group
// guid (a folder's is folder_<id>): a group with an access list asks what
// changing the list asks (mayChangeAccessLists), because its devices open
// to everyone when the list goes, and is refused with 403. A group without
// a list, or a database without access lists, passes.
func (s *Server) mayDropAccessList(w http.ResponseWriter, r *http.Request, guid string) bool {
	store, err := s.panelGroupStore()
	if err != nil {
		return true
	}
	acl, err := store.GetDeviceGroupACL(guid)
	if err != nil {
		writeInternalError(w, err, "GetDeviceGroupACL")
		return false
	}
	if acl == nil || len(accessNames(acl.AllowedUsers)) == 0 && len(accessNames(acl.AllowedUserGroups)) == 0 {
		return true
	}
	return s.mayChangeAccessLists(w, r)
}

// visibleDeviceIDs returns the ids of the devices the caller sees, or nil
// when it sees every device.
func (s *Server) visibleDeviceIDs(r *http.Request) (map[string]bool, error) {
	limited, err := s.scopeLimited(r)
	if err != nil || !limited {
		return nil, err
	}
	peers, err := s.db.ListPeers(false)
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	visible, err := s.visiblePeerSet(r, peers)
	if err == nil && visible == nil {
		visible = map[string]bool{}
	}
	return visible, err
}

// onlyVisible keeps the ids of ids that are in visible; all of them when
// visible is nil. It never returns nil.
func onlyVisible(ids []string, visible map[string]bool) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if visible == nil || visible[id] {
			out = append(out, id)
		}
	}
	return out
}

// scopeLimited reports whether the caller sees only part of the devices
// (visiblePeerSet). Super admins, global and server admins and the
// console's own identity in this process see every device.
func (s *Server) scopeLimited(r *http.Request) (bool, error) {
	visible, err := s.visiblePeerSet(r, nil)
	return visible != nil, err
}

// mayChangeAccessLists reports whether the caller may change who sees a
// device group's devices: user.edit and a scope without a limit, as the
// console decides it (access.GroupRightsForUser). An access list opens
// devices to accounts and closes them to others, so an account that sees
// only part of the devices would widen its own access with it (L390,
// L425). When the caller may not, the refusal has been written.
func (s *Server) mayChangeAccessLists(w http.ResponseWriter, r *http.Request) bool {
	if !s.permitted(w, r, auth.PermUserEdit) {
		return false
	}
	limited, err := s.scopeLimited(r)
	if err != nil {
		writeInternalError(w, err, "device scope")
		return false
	}
	if limited {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only an account that sees every device changes who sees a device group"})
		return false
	}
	return true
}

// mayMakeTagGroup reports whether the caller may make a tag group, or turn
// a group into one or change its tag: a tag group takes in every device
// with the tag, so an account that sees only part of the devices makes
// none, as in the console (L425). When it may not, the refusal has been
// written.
func (s *Server) mayMakeTagGroup(w http.ResponseWriter, r *http.Request) bool {
	limited, err := s.scopeLimited(r)
	if err != nil {
		writeInternalError(w, err, "device scope")
		return false
	}
	if limited {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Only an account that sees every device makes a tag group"})
		return false
	}
	return true
}

// panelCaller is the caller as the device group access lists name it.
func (s *Server) panelCaller(r *http.Request) (*db.User, string) {
	username, role := getUsernameFromCtx(r), getRoleFromCtx(r)
	return s.rustDeskUserForGroups(r, username, role), role
}

func parsePanelID(w http.ResponseWriter, raw string) (int64, bool) {
	raw = strings.TrimSpace(raw)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return 0, false
	}
	return id, true
}

// registerPanelGroupRoutes mounts the grouping endpoints. Writes need
// device.edit (groups, members, folders) or user.edit (grants and the
// access lists, which decide who sees a group's or folder's devices: the
// ACL route, the lists in a group save, and deleting a group or folder
// that has a list); reads need device.view or user.view, so a viewer can
// see the folders but not change them. An account that sees only part of
// the devices also changes no access list, makes no tag group and puts
// only devices it sees into a group (mayChangeAccessLists, mayMakeTagGroup).
func (s *Server) registerPanelGroupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/panel/device-groups",
		s.requirePermission(auth.PermDeviceView, s.handlePanelDeviceGroupsList))
	mux.HandleFunc("POST /api/panel/device-groups",
		s.requirePermission(auth.PermDeviceEdit, s.handlePanelDeviceGroupsSave))
	mux.HandleFunc("DELETE /api/panel/device-groups/{guid}",
		s.requirePermission(auth.PermDeviceEdit, s.handlePanelDeviceGroupsDelete))
	mux.HandleFunc("GET /api/panel/device-groups/{guid}/peers",
		s.requirePermission(auth.PermDeviceView, s.handlePanelDeviceGroupPeersGet))
	mux.HandleFunc("PUT /api/panel/device-groups/{guid}/peers",
		s.requirePermission(auth.PermDeviceEdit, s.handlePanelDeviceGroupPeersPut))
	mux.HandleFunc("GET /api/panel/device-groups/{guid}/acl",
		s.requirePermission(auth.PermDeviceView, s.handlePanelDeviceGroupACLGet))
	mux.HandleFunc("PUT /api/panel/device-groups/{guid}/acl",
		s.requirePermission(auth.PermUserEdit, s.handlePanelDeviceGroupACLPut))

	mux.HandleFunc("GET /api/panel/folders",
		s.requirePermission(auth.PermDeviceView, s.handlePanelFoldersList))
	mux.HandleFunc("POST /api/panel/folders",
		s.requirePermission(auth.PermDeviceEdit, s.handlePanelFoldersCreate))
	mux.HandleFunc("PUT /api/panel/folders/{id}",
		s.requirePermission(auth.PermDeviceEdit, s.handlePanelFoldersUpdate))
	mux.HandleFunc("DELETE /api/panel/folders/{id}",
		s.requirePermission(auth.PermDeviceEdit, s.handlePanelFoldersDelete))
	mux.HandleFunc("PUT /api/panel/devices/{id}/folder",
		s.requirePermission(auth.PermDeviceEdit, s.scopedDevice(s.handlePanelDeviceFolder)))
	mux.HandleFunc("PUT /api/panel/devices/{id}/device-group",
		s.requirePermission(auth.PermDeviceEdit, s.scopedDevice(s.handlePanelDeviceManualGroup)))

	mux.HandleFunc("GET /api/panel/users/{id}/grants",
		s.requirePermission(auth.PermUserView, s.handlePanelUserGrantsGet))
	mux.HandleFunc("PUT /api/panel/users/{id}/grants",
		s.requirePermission(auth.PermUserEdit, s.handlePanelUserGrantsPut))
}
