package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The billing routes keep to the caller's devices as the console's do
// (console/routes/commercialization/scope.go): sessions and work reports of
// devices it sees, contracts whose target it sees. The console itself sees
// every device here and names its account's with device_ids and
// contract_ids, which only narrow an answer.

// billingDeviceOpen reports whether the caller sees the device of a billing
// route; a device the server doesn't know is open to callers without a
// limit only. When it doesn't, the refusal has been written.
func (s *Server) billingDeviceOpen(w http.ResponseWriter, r *http.Request, deviceID string) bool {
	visible, err := s.visibleDeviceIDs(r)
	if err != nil {
		writeInternalError(w, err, "device scope")
		return false
	}
	if visible != nil && !visible[deviceID] {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Device not in your scope"})
		return false
	}
	return true
}

// billingDevices lists the devices whose rows a billing list holds: the
// ones the caller sees, cut to named when that is not nil. nil is every
// device.
func (s *Server) billingDevices(r *http.Request, named map[string]bool) ([]string, error) {
	visible, err := s.visibleDeviceIDs(r)
	if err != nil {
		return nil, err
	}
	if visible == nil {
		visible, named = named, nil
	}
	if visible == nil {
		return nil, nil
	}
	ids := make([]string, 0, len(visible))
	for id := range visible {
		if named == nil || named[id] {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// idsInQuery reads a parameter of the query that names ids, separated by
// commas. It is nil without the parameter, which leaves an answer as it
// is; an empty list keeps nothing.
func idsInQuery(r *http.Request, name string) map[string]bool {
	values, named := r.URL.Query()[name]
	if !named {
		return nil
	}
	keep := map[string]bool{}
	for _, value := range values {
		for _, id := range strings.Split(value, ",") {
			if id = strings.TrimSpace(id); id != "" {
				keep[id] = true
			}
		}
	}
	return keep
}

// visibleContracts keeps the contracts whose target the caller sees: a
// device it sees, a device group or folder open to it, an organization with
// a device it sees. A target of another kind or a group that is gone is
// left out for a caller with a limit.
func (s *Server) visibleContracts(r *http.Request, contracts []*db.BillingContract) ([]*db.BillingContract, error) {
	visible, err := s.visibleDeviceIDs(r)
	if err != nil || visible == nil {
		return contracts, err
	}
	kept := []*db.BillingContract{}
	orgs := map[string]bool{}
	for _, c := range contracts {
		var open bool
		switch c.TargetType {
		case db.BillingTargetDevice:
			open = visible[c.TargetKey]
		case db.BillingTargetDeviceGroup:
			open, err = s.billingGroupOpen(r, c.TargetKey, false)
		case db.BillingTargetFolder:
			open, err = s.billingGroupOpen(r, "folder_"+c.TargetKey, true)
		case db.BillingTargetOrg:
			var known bool
			if open, known = orgs[c.TargetKey]; !known {
				var peers []*db.Peer
				peers, err = s.db.ListPeersForOrg(c.TargetKey, false)
				open = slices.ContainsFunc(peers, func(p *db.Peer) bool { return p != nil && visible[p.ID] })
				orgs[c.TargetKey] = open
			}
		}
		if err != nil {
			return nil, fmt.Errorf("target of contract %s: %w", c.ID, err)
		}
		if open {
			kept = append(kept, c)
		}
	}
	return kept, nil
}

// billingGroupOpen reports whether the access list of the device group guid
// lets the caller in. A folder without a device group has no list.
func (s *Server) billingGroupOpen(r *http.Request, guid string, folder bool) (bool, error) {
	store, err := s.panelGroupStore()
	if err != nil {
		return false, err
	}
	group, err := s.db.GetDeviceGroup(guid)
	if err != nil {
		return false, err
	}
	if group == nil {
		return folder, nil
	}
	acl, err := store.GetDeviceGroupACL(guid)
	if err != nil {
		return false, err
	}
	if acl == nil {
		return true, nil
	}
	user, role := s.panelCaller(r)
	return panelAccessAllowed(user, role, s.consoleUserGroupGUIDs(user.ID), acl.AllowedUsers, acl.AllowedUserGroups), nil
}

// mayReportSession reports whether the caller may file the work report of a
// session: one of a device it sees, and without user.edit only its own,
// the one that names it as the operator. When it may not, the refusal has
// been written.
func (s *Server) mayReportSession(w http.ResponseWriter, r *http.Request, sess *db.BillingSession) bool {
	if !s.billingDeviceOpen(w, r, sess.DeviceID) {
		return false
	}
	me := getUsernameFromCtx(r)
	return me != "" && (sess.OperatorName == me || sess.OperatorID == me) || s.permitted(w, r, auth.PermUserEdit)
}
