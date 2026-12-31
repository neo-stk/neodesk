package recordings

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
)

// ownsEveryRule reports whether the account may change every rule, the
// server's too: its device scope has no limit.
func (h *handlers) ownsEveryRule(r *http.Request) (bool, error) {
	user := kit.User(r)
	if user == nil {
		return false, nil
	}
	scope, err := h.d.DeviceGroups.DeviceScopeForUser(r.Context(), user, nil)
	return err == nil && scope.Unlimited(), err
}

// ownsRule reports whether an account with a limited device scope may change
// the rule of a scope: of the organizations it belongs to, of the device
// groups it may change (access.GroupRightsForUser) and of the devices it sees.
func (h *handlers) ownsRule(r *http.Request, scope, id string) (bool, error) {
	ctx, user := r.Context(), kit.User(r)
	if user == nil {
		return false, nil
	}
	switch scope {
	case recordings.ScopeOrg:
		member, _ := devicefields.Memberships(ctx, h.d.Store, user.ID, user.Username)
		return member[id], nil
	case recordings.ScopeGroup:
		group, err := h.d.Access.DeviceGroupByGUID(ctx, id)
		if err != nil || group == nil {
			return false, err
		}
		rights, err := h.d.Access.GroupRightsForUser(ctx, devicegroups.ScopeUser(user), group)
		return rights.Change, err
	case recordings.ScopeDevice:
		device := h.d.Backend.GetDeviceByID(ctx, id, true)
		if device == nil {
			return false, nil
		}
		return h.d.DeviceGroups.UserCanAccessDevice(ctx, user, device)
	}
	return false, nil
}

// mayChangeRule reports whether the account may change the rule of a scope
// (ownsEveryRule, ownsRule). It answers the refusal itself, 403 with
// errors.no_permission.
func (h *handlers) mayChangeRule(w http.ResponseWriter, r *http.Request, scope, id string) bool {
	owns, err := h.ownsEveryRule(r)
	if err == nil && !owns {
		owns, err = h.ownsRule(r, scope, id)
	}
	if err != nil {
		h.refuse(w, r, err)
		return false
	}
	if !owns {
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "errors.no_permission", nil))
	}
	return owns
}

// ownRules keeps the rules the account may change, and the server's, which
// holds for its devices too.
func (h *handlers) ownRules(r *http.Request, list []recordings.Rule) ([]recordings.Rule, error) {
	if every, err := h.ownsEveryRule(r); err != nil || every {
		return list, err
	}
	kept := []recordings.Rule{}
	for _, rule := range list {
		owns := rule.Scope == recordings.ScopeServer
		if !owns {
			var err error
			if owns, err = h.ownsRule(r, rule.Scope, rule.ScopeID); err != nil {
				return nil, err
			}
		}
		if owns {
			kept = append(kept, rule)
		}
	}
	return kept, nil
}
