package api

import (
	"log"
	"net/http"
	"slices"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// ── RustDesk client compatibility shims ───────────────────────────────
// These endpoints round out the API surface so the RustDesk desktop client
// (which now talks to the Go server on the consolidated client-API port,
// 21121 by default) receives the same responses it previously got from the
// Node.js console. They mirror the shapes in
// web-nodejs/routes/rustdesk-api.routes.js for behavioural parity.

// handleClientSoftware answers the client's software-update probe.
// GET /api/software — public, returns an empty object (no managed updates).
func (s *Server) handleClientSoftware(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleClientSoftwareDownloadLink answers the client's download-link probe.
// GET /api/software/client-download-link — public, returns an empty object.
func (s *Server) handleClientSoftwareDownloadLink(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleClientUserGroup returns the caller's user-group info in the singular
// {data:{name,guid,groups:[...]}} envelope the Flutter client expects: the
// groups the caller's account is in, as the console's route of this name
// answers it, else the group Default.
// GET /api/user/group — requires authentication (enforced by authMiddleware).
func (s *Server) handleClientUserGroup(w http.ResponseWriter, r *http.Request) {
	if getRoleFromCtx(r) == auth.RolePro {
		writeJSON(w, http.StatusOK, map[string]any{
			"data": map[string]any{"name": "Default", "guid": "default"},
		})
		return
	}
	groups, err := s.userGroupsOf(r)
	if err != nil {
		log.Printf("[api] user groups of %s: %v", getUsernameFromCtx(r), err)
	}
	if err != nil || len(groups) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"data": map[string]any{"name": "Default", "guid": "default"},
		})
		return
	}
	out := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		out = append(out, map[string]any{
			"name":    g.Name,
			"guid":    g.GUID,
			"note":    g.Note,
			"team_id": g.TeamID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{
			"name":   groups[0].Name,
			"guid":   groups[0].GUID,
			"groups": out,
		},
	})
}

// userGroupsOf are the user groups the caller's account is in, by name; none
// for an API key and a member of an organization.
func (s *Server) userGroupsOf(r *http.Request) ([]*db.UserGroup, error) {
	_, account, err := s.consoleAccount(r)
	if err != nil || account == 0 {
		return nil, err
	}
	in, err := s.panelStore.ListUserGroupGUIDsForUser(account)
	if err != nil || len(in) == 0 {
		return nil, err
	}
	all, err := s.db.ListUserGroups()
	if err != nil {
		return nil, err
	}
	var own []*db.UserGroup
	for _, g := range all {
		if slices.Contains(in, g.GUID) {
			own = append(own, g)
		}
	}
	return own, nil
}

// handleClientAuditSummary returns a combined recent-audit snapshot used by the
// RustDesk client's audit view and the panel audit widgets.
// GET /api/audit — requires the audit.view permission.
func (s *Server) handleClientAuditSummary(w http.ResponseWriter, r *http.Request) {
	view, ok := s.auditViewOr(w, r)
	if !ok {
		return
	}
	f := db.AuditFilter{Limit: 50, View: view}
	conns, _ := s.db.ListAuditConnections(f)
	files, _ := s.db.ListAuditFiles(f)
	alarms, _ := s.db.ListAuditAlarms(f)
	if conns == nil {
		conns = []*db.AuditConnection{}
	}
	if files == nil {
		files = []*db.AuditFile{}
	}
	if alarms == nil {
		alarms = []*db.AuditAlarm{}
	}
	numberRows(view, len(conns), conns, func(a *db.AuditConnection, id int64) { a.ID = id })
	numberRows(view, len(files), files, func(a *db.AuditFile, id int64) { a.ID = id })
	numberRows(view, len(alarms), alarms, func(a *db.AuditAlarm, id int64) { a.ID = id })
	writeJSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{
			"connections": conns,
			"files":       files,
			"alarms":      alarms,
		},
	})
}
