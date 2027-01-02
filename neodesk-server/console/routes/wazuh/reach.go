package wazuh

// What an account may reach of Wazuh. Every route of this package asks
// Reach.Allow, with the organization it acts in, the permission it
// needs and the device it touches, the shape of tenant.Authorizer's
// request. The console has no tenant actor for a session yet, and the
// tenant ownership is not active on an ordinary install, so Allow's body
// uses what the console has today for an account's organizations:
//
//   - A server-level role (super admin, admin, server admin, global
//     admin) acts server-wide, unless the request came with an API token
//     that isn't full (the rule of device fields' AllOrgs).
//   - Any other account reaches the organizations it is a member of
//     (org_users), as the organizations page and the fleet's routes
//     hold it; with none, it reaches the devices of no organization,
//     which is what the default organization of the tenant migration
//     will hold.
//
// A connection of the server is the platform's: only a server-wide
// account sees or uses it. A connection of an organization is seen and
// used by the accounts that reach the organization. A connection the
// account may not see answers 404, as one that isn't there.
//
// A device may be in several organizations and is held to each of them:
// it is the account's when one of its organizations is. On a device, an
// account reads a row of a connection it may see, and, on its own device,
// a row of a connection of the server; never a row of another
// organization's connection.
//
// A read that fails (the account's memberships, a device's
// organizations) refuses the request: it never counts as "in no
// organization".
//
// When the tenant authorizer serves console sessions, Allow's body
// becomes a call of tenant.Authorizer.Within with the same request; no
// route changes.

import (
	"context"
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/session"
	core "github.com/neo-stk/neodesk/neodesk-server/console/wazuh"
)

// Reach is what one request's account may reach.
type Reach struct {
	d    *kit.Deps
	user *session.User
	has  func(string) bool
	// all is a server-wide account.
	all bool
	// orgs are the organizations the account is a member of.
	orgs map[string]bool
}

// Request is what a route asks: its organization, or the whole server,
// the permission it needs and the device it touches.
type Request struct {
	// Platform is an act on the whole server: a connection of the server,
	// or a new one.
	Platform bool
	// OrgID is the organization acted in. "" without Platform is the
	// devices of no organization.
	OrgID string
	// Permission is the one the route needs.
	Permission string
	// DeviceID, when set, must be a device of OrgID (one of its
	// organizations; with OrgID "", a device of none).
	DeviceID string
}

// ReachOf reads what the request's account may reach; an error when its
// memberships can't be read.
func ReachOf(d *kit.Deps, r *http.Request) (*Reach, error) {
	x := &Reach{d: d, user: kit.User(r), has: func(p string) bool { return kit.HasPermission(r, p) }}
	if x.user == nil {
		return x, nil
	}
	x.all = auth.IsServerLevel(x.user.Role) && kit.RoleTrusted(r)
	if !x.all && d.Wazuh != nil {
		orgs, err := d.Wazuh.MembershipsOf(r.Context(), x.user.ID, x.user.Username)
		if err != nil {
			return nil, err
		}
		x.orgs = orgs
	}
	return x, nil
}

// reach is ReachOf for a route: false when it answered, with an error
// when the memberships couldn't be read.
func (h *handlers) reach(w http.ResponseWriter, r *http.Request) (*Reach, bool) {
	x, err := ReachOf(h.d, r)
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return x, true
}

// holds reports whether the account has the permission; the connections'
// permission (server.config) is also met by wazuh.manage, for an
// organization's connections (Allow).
func (x *Reach) holds(permission string) bool {
	return x.has(permission) || (permission == Permission && x.has(ManagePermission))
}

// ServerWide reports whether the account acts on the whole server.
func (x *Reach) ServerWide() bool { return x != nil && x.user != nil && x.all }

// reaches reports whether the account reaches an organization, "" for the
// devices of no organization.
func (x *Reach) reaches(org string) bool {
	switch {
	case x.all:
		return true
	case org == "":
		return len(x.orgs) == 0
	}
	return x.orgs[org]
}

// Allow is the one check of every Wazuh route.
func (x *Reach) Allow(ctx context.Context, req Request) (bool, error) {
	if x == nil || x.user == nil || req.Permission == "" || !x.holds(req.Permission) {
		return false, nil
	}
	// The server's own (a connection of the server, the whole server) needs
	// the permission itself: wazuh.manage stands in for server.config only
	// within organizations
	if req.Platform {
		return x.all && x.has(req.Permission), nil
	}
	if !x.reaches(req.OrgID) {
		return false, nil
	}
	if req.DeviceID == "" {
		return true, nil
	}
	if x.d.Wazuh == nil {
		return false, nil
	}
	orgs, err := x.d.Wazuh.OrgsOfDevice(ctx, req.DeviceID)
	if err != nil {
		return false, err
	}
	if req.OrgID == "" {
		return len(orgs) == 0, nil
	}
	for _, o := range orgs {
		if o == req.OrgID {
			return true, nil
		}
	}
	return false, nil
}

// Orgs lists the organizations the account reaches, nil for every one.
func (x *Reach) Orgs() map[string]bool {
	if x.ServerWide() {
		return nil
	}
	out := map[string]bool{}
	for id, ok := range x.orgs {
		if ok {
			out[id] = true
		}
	}
	return out
}

// requestOf is the request of a connection: its organization, or the
// whole server for a connection of the server.
func requestOf(c *core.Connection, permission string) Request {
	if c.Scope == core.ScopeServer {
		return Request{Platform: true, Permission: permission}
	}
	return Request{OrgID: c.OrgID, Permission: permission}
}

// Connection reports whether the account may see and use the connection
// with the permission.
func (x *Reach) Connection(ctx context.Context, c *core.Connection, permission string) bool {
	if c == nil {
		return false
	}
	ok, _ := x.Allow(ctx, requestOf(c, permission))
	return ok
}

// Device reports whether the device is the account's: one of its
// organizations is one the account reaches, or it has none and the
// account is in none.
func (x *Reach) Device(ctx context.Context, id, permission string) (bool, error) {
	if x == nil || x.user == nil || x.d.Wazuh == nil || !x.holds(permission) {
		return false, nil
	}
	if x.all {
		return true, nil
	}
	orgs, err := x.d.Wazuh.OrgsOfDevice(ctx, id)
	if err != nil {
		return false, err
	}
	return x.ownedBy(orgs), nil
}

// ownedBy reports whether a device of these organizations is the
// account's.
func (x *Reach) ownedBy(orgs []string) bool {
	if len(orgs) == 0 {
		return x.reaches("")
	}
	for _, o := range orgs {
		if x.reaches(o) {
			return true
		}
	}
	return false
}

// devices narrows a set of device ids to the account's: the same rule as
// Device, read once for the whole set.
func (x *Reach) devices(ctx context.Context, ids []string, permission string) ([]string, error) {
	if x.ServerWide() {
		return ids, nil
	}
	if x == nil || x.d.Wazuh == nil || x.user == nil || !x.holds(permission) {
		return []string{}, nil
	}
	orgs, err := x.d.Wazuh.OrgsOfDevices(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if x.ownedBy(orgs[id]) {
			out = append(out, id)
		}
	}
	return out, nil
}

// readable lists the connections whose rows the account reads on its own
// devices (nil for every one): those it may see with the permission and
// every connection of the server. On a device that isn't its own, only
// those it may see.
func (x *Reach) readable(ctx context.Context, permission string, ownDevice bool) ([]string, error) {
	if x.ServerWide() {
		return nil, nil
	}
	all, err := x.d.Wazuh.Connections(ctx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, c := range all {
		if x.Connection(ctx, c, permission) || (ownDevice && c.Scope == core.ScopeServer) {
			out = append(out, c.ID)
		}
	}
	return out, nil
}

// OwnDevices narrows device ids to the account's own (Reach.Device), and
// lists the connections whose rows it reads there (nil for every one), for
// route groups outside this package that show Wazuh data of devices.
func OwnDevices(d *kit.Deps, r *http.Request, ids []string, permission string) (own, connections []string, err error) {
	x, err := ReachOf(d, r)
	if err != nil {
		return nil, nil, err
	}
	if own, err = x.devices(r.Context(), ids, permission); err != nil {
		return nil, nil, err
	}
	connections, err = x.readable(r.Context(), permission, true)
	return own, connections, err
}
