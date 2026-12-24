package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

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

// eventViewFor is how long the events sockets of an account go by what they
// read about it. Reading it asks for every device, group and folder, which
// takes a good part of a second on a large installation, and thousands of
// events can come at once.
const eventViewFor = 5 * time.Second

// eventBuffer is how many events wait for an events socket while that is
// read.
const eventBuffer = 1024

// eventViews keeps what the accounts with an events socket may see, by who
// asks, for eventViewFor.
type eventViews struct {
	mu    sync.Mutex
	views map[string]*eventView
}

// eventView is what one account may see: every event for a nil view. err is
// errNoLongerAllowed for one that may see none, or why it can't be told.
type eventView struct {
	once sync.Once
	at   time.Time
	view *db.AuditView
	err  error
}

// of is the view of who, read when there is none or an old one. Sockets
// that ask at the same time share one reading.
func (e *eventViews) of(who string, now time.Time, read func() (*db.AuditView, error)) (*db.AuditView, error) {
	e.mu.Lock()
	v := e.views[who]
	if v == nil || now.Sub(v.at) >= eventViewFor {
		if e.views == nil {
			e.views = map[string]*eventView{}
		}
		for other, old := range e.views {
			if now.Sub(old.at) >= eventViewFor {
				delete(e.views, other)
			}
		}
		v = &eventView{at: now}
		e.views[who] = v
	}
	e.mu.Unlock()
	v.once.Do(func() { v.view, v.err = read() })
	return v.view, v.err
}

// seesEvent reports whether the caller of the events socket r may see evt.
// The account's role, its permission and its devices can change while the
// socket is open: they are read again every eventViewFor.
// errNoLongerAllowed when it may see none any more.
//
// The console opens no such socket: it reads the event bus (goapi.Events).
// A view it passed along would stay as it was at the start of the socket,
// so a socket that comes with one is refused.
func (s *Server) seesEvent(r *http.Request, evt eventsModule.Event) (bool, error) {
	if arrivedInternally(r) {
		if view, ok := db.AuditViewFrom(r.Context()); ok && view != nil {
			return false, errNoLongerAllowed
		}
	}
	byKey, _ := r.Context().Value(ctxKeyAPIKey).(bool)
	who := fmt.Sprintf("%q %q %q %v", getUsernameFromCtx(r), getRoleFromCtx(r), getOrgIDFromCtx(r), byKey)
	view, err := s.eventViews.of(who, time.Now(), func() (*db.AuditView, error) { return s.eventViewOf(r) })
	if err != nil {
		return false, err
	}
	return view.Sees(evt.Device(), evt.Timestamp.Time, evt.Account()), nil
}

// eventViewOf reads what the caller may see now: auditView with the
// account's role of now, and only with the permission to view the log.
func (s *Server) eventViewOf(r *http.Request) (*db.AuditView, error) {
	user, err := s.serverAccount(r)
	if err != nil {
		return nil, err
	}
	if user != nil {
		if user.Disabled {
			return nil, errNoLongerAllowed
		}
		r = r.WithContext(context.WithValue(r.Context(), ctxKeyRole, user.Role))
	}
	if may, err := s.RoleHasPermission(getRoleFromCtx(r), auth.PermAuditView); err != nil {
		return nil, err
	} else if !may {
		return nil, errNoLongerAllowed
	}
	return s.auditView(r)
}
