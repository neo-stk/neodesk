package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	eventsModule "github.com/neodeskapp/neodesk/neodesk-server/events"
)

// auditView is what the caller reads of the server events and of the apps'
// reports: nil for a caller that sees every device, else the entries about
// its devices and its own account. The console passes the view of its
// signed-in account along (db.WithAuditView), since it calls as itself.
// Every route that shows entries asks this and answers an error with an
// error, never with entries.
func (s *Server) auditView(r *http.Request) (*db.AuditView, error) {
	if arrivedInternally(r) {
		if view, ok := db.AuditViewFrom(r.Context()); ok {
			return view, nil
		}
	}
	role := getRoleFromCtx(r)
	if auth.IsSuperAdminRole(role) || role == auth.RoleGlobalAdmin {
		return nil, nil
	}
	peers, err := s.db.ListPeers(false)
	if err != nil {
		return nil, fmt.Errorf("list the devices: %w", err)
	}
	visible, err := s.visiblePeerSet(r, peers)
	if err != nil || visible == nil {
		return nil, err
	}
	view := &db.AuditView{}
	there := make(map[string]bool, len(peers))
	for _, p := range peers {
		there[p.ID] = true
	}
	for id := range visible {
		view.Devices = append(view.Devices, id)
	}
	former, err := s.db.FormerPeerIDs(view.Devices)
	if err != nil {
		return nil, fmt.Errorf("read the devices' former IDs: %w", err)
	}
	for _, id := range former {
		if !there[id] {
			view.Devices = append(view.Devices, id)
		}
	}
	user, err := s.serverAccount(r)
	if err != nil {
		return nil, fmt.Errorf("read the account: %w", err)
	}
	if user != nil {
		view.Account, view.Since = user.Username, user.CreatedAt.Time
	}
	return view, nil
}

// auditViewOr is auditView for a handler: false when it wrote the refusal.
func (s *Server) auditViewOr(w http.ResponseWriter, r *http.Request) (*db.AuditView, bool) {
	view, err := s.auditView(r)
	if err != nil {
		log.Printf("[api] audit: which entries the caller may read: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "The devices of this account could not be read, so no entries are shown",
			"code":  "audit_devices_unknown",
		})
		return nil, false
	}
	return view, true
}

// numberRows gives the rows of a limited view numbers of their own, from
// first for the newest down: the tables' ids would tell how many others
// there are.
func numberRows[T any](view *db.AuditView, first int, rows []T, set func(T, int64)) {
	if view == nil {
		return
	}
	for i, row := range rows {
		set(row, int64(first-i))
	}
}

// errNoLongerAllowed ends an events socket.
var errNoLongerAllowed = errors.New("the account may no longer read the audit log")

// serverAccount is the caller's account as it is now, nil for a key and for
// a member of an organization: their names are no account's.
func (s *Server) serverAccount(r *http.Request) (*db.User, error) {
	username := getUsernameFromCtx(r)
	if byKey, _ := r.Context().Value(ctxKeyAPIKey).(bool); byKey || username == "" || getRoleFromCtx(r) == orgTokenRole {
		return nil, nil
	}
	return s.db.GetUser(username)
}

// seesEvent reports whether the caller of the events socket r may see evt
// now. The account's role, its permission and its devices are read again
// for each event, as each request reads them: they can change while the
// socket is open. errNoLongerAllowed when it may see none any more.
func (s *Server) seesEvent(r *http.Request, evt eventsModule.Event) (bool, error) {
	device, at := evt.Device(), evt.Timestamp.Time
	if arrivedInternally(r) {
		if view, ok := db.AuditViewFrom(r.Context()); ok {
			return view.Sees(device, at, evt.Account()), nil
		}
	}
	user, err := s.serverAccount(r)
	if err != nil {
		return false, err
	}
	view := &db.AuditView{}
	if user != nil {
		if user.Disabled {
			return false, errNoLongerAllowed
		}
		view.Account, view.Since = user.Username, user.CreatedAt.Time
		r = r.WithContext(context.WithValue(r.Context(), ctxKeyRole, user.Role))
	}
	if may, err := s.RoleHasPermission(getRoleFromCtx(r), auth.PermAuditView); err != nil {
		return false, err
	} else if !may {
		return false, errNoLongerAllowed
	}
	var peers []*db.Peer
	if device != "" {
		p, err := s.db.GetPeer(device)
		if err != nil {
			return false, err
		}
		if p != nil && !p.SoftDeleted {
			peers = append(peers, p)
		}
	}
	visible, err := s.visiblePeerSet(r, peers)
	if err != nil {
		return false, err
	}
	if visible == nil {
		return true, nil
	}
	if visible[device] {
		view.Devices = []string{device}
	}
	return view.Sees(device, at, evt.Account()), nil
}
