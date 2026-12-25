package api

import (
	"context"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A remote target is a device of the console's list: folders, device groups
// and grants name it by its id. So the scope of the devices holds for the
// targets too, as on the console's routes.

// visibleRemoteTargets keeps the targets the caller may see: a caller with
// an organization scope those of its organization, and every caller those
// the device groups, folders and grants let it see.
func (s *Server) visibleRemoteTargets(r *http.Request, targets []*db.RemoteTarget) ([]*db.RemoteTarget, error) {
	username, role := getUsernameFromCtx(r), getRoleFromCtx(r)
	if auth.IsSuperAdminRole(role) || role == auth.RoleGlobalAdmin {
		return targets, nil
	}
	// The rules go by the id; a target has no tags
	devices := make(map[string]*db.Peer, len(targets))
	for _, target := range targets {
		if orgID := getOrgIDFromCtx(r); orgID == "" || target.OrgID == orgID {
			devices[target.ID] = &db.Peer{ID: target.ID}
		}
	}
	visible, err := s.rustDeskVisiblePeerSet(s.rustDeskUserForGroups(r, username, role), role, devices)
	if err != nil {
		return nil, err
	}
	kept := make([]*db.RemoteTarget, 0, len(targets))
	for _, target := range targets {
		if devices[target.ID] != nil && (visible == nil || visible[target.ID]) {
			kept = append(kept, target)
		}
	}
	return kept, nil
}

// scopedRemoteTarget runs handler only for a target the caller may see; the
// target is the path value {id}. For an id without a target the handler
// answers.
func (s *Server) scopedRemoteTarget(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		target, err := s.db.GetRemoteTarget(strings.TrimSpace(r.PathValue("id")))
		if err != nil {
			writeInternalError(w, err, "GetRemoteTarget")
			return
		}
		if target != nil {
			visible, err := s.visibleRemoteTargets(r, []*db.RemoteTarget{target})
			if err != nil {
				writeInternalError(w, err, "remote target scope")
				return
			}
			if len(visible) == 0 {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Device not in your scope"})
				return
			}
		}
		handler(w, r)
	}
}

// ClientFeatures returns the client features an account may not use in
// remote sessions (access.Service.ClientFeaturesOff).
type ClientFeatures func(ctx context.Context, userID int64) ([]string, error)

// SetClientFeatures gives the server the console's client features.
func (s *Server) SetClientFeatures(features ClientFeatures) {
	s.clientFeatures.Store(&features)
}

// accountLimits are the limits the client features of the caller's account
// set on a session with a target: read only without remote control, no
// clipboard, no sound. The console sets them in the request for its own
// accounts, and an API key stands for no account. A failed lookup sets them
// all.
func (s *Server) accountLimits(r *http.Request) remoteTargetLimits {
	features := s.clientFeatures.Load()
	if byKey, _ := r.Context().Value(ctxKeyAPIKey).(bool); features == nil || s.panelStore == nil || byKey || arrivedInternally(r) {
		return remoteTargetLimits{}
	}
	username := getUsernameFromCtx(r)
	userID, err := s.panelStore.GetUserIDByUsername(username)
	var off []string
	if err == nil {
		off, err = (*features)(r.Context(), userID)
	}
	if err != nil {
		log.Printf("[remote-target] client features of %s: %v; the session is read only", username, err)
		return remoteTargetLimits{readOnly: true, noClipboard: true, noAudio: true}
	}
	return remoteTargetLimits{
		readOnly:    slices.Contains(off, "remote_control"),
		noClipboard: slices.Contains(off, "clipboard"),
		noAudio:     slices.Contains(off, "audio"),
	}
}
