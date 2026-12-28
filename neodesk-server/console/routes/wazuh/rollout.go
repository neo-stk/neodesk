package wazuh

// The agent rollout of a connection (console/wazuh/rollout.go). Reading
// it needs server.config like every route of a connection; changing it
// or resuming it also needs org.manage_devices, the permission of fleet
// tasks: its runs register agents in Wazuh and send devices a task that
// runs with full rights, as the account that last changed it.
//
//	GET    /api/integrations/wazuh/connections/{id}/rollout           the settings, the state with counts by device state, the stop
//	PATCH  /api/integrations/wazuh/connections/{id}/rollout           {enabled, scope, scope_org_id, scope_group_id, version, org_groups, groups, remove_on_delete, manager_address, manager_port}
//	POST   /api/integrations/wazuh/connections/{id}/rollout/resume    start a stopped rollout again
//	POST   /api/integrations/wazuh/connections/{id}/rollout/dry-run   what the next run would do now, without doing it; with
//	                                                                  fields of PATCH, what it would do after that change
//	GET    /api/integrations/wazuh/connections/{id}/rollout/devices   ?state=&offset=&limit= the devices as the last run saw them

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

func registerRollout(d *kit.Deps, h *handlers) {
	r := d.Router
	perm := d.RequireAnyPermission(Permission, ManagePermission)
	change := d.RequirePermission(InstallPermission)
	const base = "/api/integrations/wazuh/connections/{id}/rollout"
	r.Get(base, h.rollout, d.RequireAuth, perm)
	r.Patch(base, h.updateRollout, d.RequireAuth, perm, change)
	r.Post(base+"/resume", h.resumeRollout, d.RequireAuth, perm, change)
	r.Post(base+"/dry-run", h.rolloutDryRun, d.RequireAuth, perm)
	r.Get(base+"/devices", h.rolloutDevices, d.RequireAuth, perm)
}

func (h *handlers) rollout(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	v, err := s.Rollout(r.Context(), c.ID)
	if h.rolloutRefused(w, r, err) {
		return
	}
	kit.OK(w, r, v)
}

func (h *handlers) updateRollout(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	var in core.RolloutInput
	if !h.body(w, r, &in) {
		return
	}
	before, err := s.Rollout(r.Context(), c.ID)
	if h.rolloutRefused(w, r, err) {
		return
	}
	v, err := s.UpdateRollout(r.Context(), c.ID, in, by(r))
	if h.rolloutRefused(w, r, err) {
		return
	}
	_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_rollout_changed", core.Label(c)+": "+rolloutChanges(before, v))
	kit.OK(w, r, v)
}

// rolloutChanges names what a change of the rollout changed, for the
// audit entry.
func rolloutChanges(a, b *core.Rollout) string {
	var out []string
	add := func(name, from, to string) {
		if from != to {
			out = append(out, fmt.Sprintf("%s %s → %s", name, orNone(from), orNone(to)))
		}
	}
	add("state", a.State, b.State)
	add("scope", rolloutScopeText(a), rolloutScopeText(b))
	add("version", orManager(a.Version), orManager(b.Version))
	add("organization groups", yesNo(a.OrgGroups), yesNo(b.OrgGroups))
	add("groups", strings.Join(a.Groups, ","), strings.Join(b.Groups, ","))
	add("remove with the device", yesNo(a.RemoveOnDelete), yesNo(b.RemoveOnDelete))
	add("manager", managerText(a), managerText(b))
	add("runs as", a.RunAs, b.RunAs)
	if len(out) == 0 {
		return "no change"
	}
	return strings.Join(out, "; ")
}

func rolloutScopeText(r *core.Rollout) string {
	switch r.Scope {
	case core.RolloutScopeOrganization:
		return "organization " + r.ScopeOrgID
	case core.RolloutScopeGroup:
		return fmt.Sprintf("device group %d", r.ScopeGroupID)
	}
	return r.Scope
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func orManager(v string) string {
	if v == "" {
		return "the manager's"
	}
	return v
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func managerText(r *core.Rollout) string {
	if r.ManagerAddress == "" && r.ManagerPort == 0 {
		return "the API's host"
	}
	return fmt.Sprintf("%s:%d", r.ManagerAddress, r.ManagerPort)
}

func (h *handlers) resumeRollout(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	v, err := s.ResumeRollout(r.Context(), c.ID, by(r))
	if h.rolloutRefused(w, r, err) {
		return
	}
	_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_rollout_resumed", core.Label(c)+": resumed")
	kit.OK(w, r, v)
}

func (h *handlers) rolloutDryRun(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	var in core.RolloutInput
	if !h.body(w, r, &in) {
		return
	}
	scope, err := h.deviceScope(r)
	if h.refused(w, r, err) {
		return
	}
	plan, err := s.RolloutDryRun(r.Context(), c.ID, in, by(r))
	if h.rolloutRefused(w, r, err) {
		return
	}
	plan.NameOnly(scope.Has)
	kit.OK(w, r, plan)
}

func (h *handlers) rolloutDevices(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	state := r.URL.Query().Get("state")
	if state != "" && !oneOf(state, core.RolloutStates...) {
		h.badQuery(w, r, "state")
		return
	}
	offset, okOffset := queryInt(r, "offset", 0, 0, 1<<30)
	limit, okLimit := queryInt(r, "limit", 50, 1, core.MaxRolloutDevices)
	if !okOffset || !okLimit {
		h.badQuery(w, r, "limit")
		return
	}
	scope, err := h.deviceScope(r)
	if h.refused(w, r, err) {
		return
	}
	list, err := s.RolloutDevices(r.Context(), c.ID, state, offset, limit, devicesOf(scope))
	if h.rolloutRefused(w, r, err) {
		return
	}
	kit.OK(w, r, list)
}

// rolloutRefused answers the refusals of the rollout's routes.
func (h *handlers) rolloutRefused(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, core.ErrRolloutNotStopped):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_rollout_not_stopped", nil), "not_stopped")
	case errors.Is(err, core.ErrAgentsSyncOff):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agents_sync_off", nil), core.CodeAgentsSyncOff)
	case errors.Is(err, core.ErrGroupMissing):
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.wazuh_rollout_group_missing", kit.Vars("group", core.MissingGroup(err))), "invalid_groups")
	default:
		return h.refused(w, r, err)
	}
	return true
}
