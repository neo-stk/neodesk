package wazuh

// The agents of a connection, their links to devices, the suggestions,
// the sync and the coverage. Every route under the connection needs
// server.config; the device's own route needs device.security_view and
// sits behind the device scope check, so an account that may not see the
// device learns nothing, not even whether an agent is linked to it.
//
//	GET    /api/integrations/wazuh/connections/{id}/agents                 ?status=&linked=&link_kind=&org_id=&outdated=&gone=&search=&offset=&limit=
//	GET    /api/integrations/wazuh/connections/{id}/agents/{agent}
//	PUT    /api/integrations/wazuh/connections/{id}/agents/{agent}/link    {device_id, agent_version}
//	DELETE /api/integrations/wazuh/connections/{id}/agents/{agent}/link    ?agent_version=
//	GET    /api/integrations/wazuh/connections/{id}/suggestions            ?state=open|rejected|all&device_id=&offset=&limit=
//	POST   /api/integrations/wazuh/connections/{id}/suggestions/confirm    {pairs: [{agent_id, device_id}]}
//	POST   /api/integrations/wazuh/connections/{id}/suggestions/reject     {pairs: [{agent_id, device_id}]}
//	POST   /api/integrations/wazuh/connections/{id}/sync                   run the agent sync now
//	POST   /api/integrations/wazuh/connections/{id}/sca/read               read every linked agent's configuration checks again, the first ones now
//	GET    /api/integrations/wazuh/connections/{id}/coverage
//	GET    /api/integrations/wazuh/connections/{id}/devices-without-agent  ?search=&offset=&limit=
//	GET    /api/integrations/wazuh/coverage                                the devices the account may see, counted by their agent
//	GET    /api/integrations/wazuh/connections/{id}/fields                 the device fields the connection keeps
//	POST   /api/integrations/wazuh/connections/{id}/fields                 make them, or take them up again, and write them
//	DELETE /api/integrations/wazuh/connections/{id}/fields                 stop keeping them: values cleared, definitions stay
//	GET    /api/devices/{id}/wazuh                                         the device's linked agents and its agent's state per connection
//	POST   /api/devices/{id}/wazuh/agent                                   install the Wazuh agent on the device through a connection
//	                                                                       {connection_id, manager_address?, manager_port?}
//	POST   /api/devices/{id}/wazuh/agent/upgrade                           have Wazuh upgrade the agent NeoDesk manages on the device
//	                                                                       {connection_id}
//	POST   /api/devices/{id}/wazuh/agent/remove                            have the device uninstall the agent NeoDesk manages; Wazuh's
//	                                                                       registration goes once the device confirmed {connection_id}
//	POST   /api/devices/{id}/wazuh/agent/manage                            have NeoDesk manage the linked agent someone else installed
//	                                                                       {connection_id}
//
// Installing needs device.security_view and org.manage_devices, the
// permission of every fleet task: it registers an agent in Wazuh and
// sends the device a task that runs with full rights.

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// SecurityViewPermission is what the device's route needs.
const SecurityViewPermission = auth.PermDeviceSecurityView

// maxPairs is how many pairs one confirm or reject takes.
const maxPairs = 500

func registerAgents(d *kit.Deps, h *handlers) {
	r := d.Router
	perm := d.RequireAnyPermission(Permission, ManagePermission)
	const base = "/api/integrations/wazuh/connections/{id}"
	r.Get(base+"/agents", h.agents, d.RequireAuth, perm)
	r.Get(base+"/agents/{agent}", h.agent, d.RequireAuth, perm)
	r.Put(base+"/agents/{agent}/link", h.link, d.RequireAuth, perm)
	r.Delete(base+"/agents/{agent}/link", h.unlink, d.RequireAuth, perm)
	r.Get(base+"/suggestions", h.suggestions, d.RequireAuth, perm)
	r.Post(base+"/suggestions/confirm", h.confirm, d.RequireAuth, perm)
	r.Post(base+"/suggestions/reject", h.reject, d.RequireAuth, perm)
	r.Post(base+"/sync", h.sync, d.RequireAuth, perm)
	r.Post(base+"/sca/read", h.readSCA, d.RequireAuth, perm)
	r.Get(base+"/coverage", h.coverage, d.RequireAuth, perm)
	r.Get(base+"/devices-without-agent", h.devicesWithoutAgent, d.RequireAuth, perm, d.RequirePermission(auth.PermDeviceView))
	r.Get("/api/integrations/wazuh/coverage", h.deviceCoverage, d.RequireAuth, d.RequirePermission(SecurityViewPermission))
	r.Get(base+"/fields", h.fields, d.RequireAuth, perm)
	r.Post(base+"/fields", h.keepFields, d.RequireAuth, perm)
	r.Delete(base+"/fields", h.releaseFields, d.RequireAuth, perm)
	r.Get("/api/devices/{id}/wazuh", h.device, d.RequireAuth, d.RequirePermission(SecurityViewPermission))
	r.Post("/api/devices/{id}/wazuh/agent", h.installAgent, d.RequireAuth, d.RequirePermission(SecurityViewPermission),
		d.RequirePermission(InstallPermission))
	r.Post("/api/devices/{id}/wazuh/agent/upgrade", h.upgradeAgent, d.RequireAuth, d.RequirePermission(SecurityViewPermission),
		d.RequirePermission(InstallPermission))
	r.Post("/api/devices/{id}/wazuh/agent/remove", h.agentAction(core.ActionRemove), d.RequireAuth, d.RequirePermission(SecurityViewPermission),
		d.RequirePermission(InstallPermission))
	r.Post("/api/devices/{id}/wazuh/agent/manage", h.agentAction(core.ActionManage), d.RequireAuth, d.RequirePermission(SecurityViewPermission),
		d.RequirePermission(InstallPermission))
}

// InstallPermission is what installing the agent needs besides
// SecurityViewPermission: the permission of fleet tasks.
const InstallPermission = auth.PermOrgManageDevices

// queryInt reads a whole number of the query, def when it is missing;
// ok is false for anything else.
func queryInt(r *http.Request, name string, def, lo, hi int) (int, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return 0, false
	}
	return n, true
}

func (h *handlers) badQuery(w http.ResponseWriter, r *http.Request, name string) {
	kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.wazuh_bad_query", kit.Vars("name", name)), "invalid_"+name)
}

func (h *handlers) agents(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := core.AgentFilter{Linked: q.Get("linked"), LinkKind: q.Get("link_kind"), OrgID: q.Get("org_id"), Gone: q.Get("gone"),
		Search: q.Get("search"), Outdated: q.Get("outdated")}
	if raw := q.Get("status"); raw != "" {
		for _, st := range strings.Split(raw, ",") {
			if !oneOf(st, core.AgentStates...) {
				h.badQuery(w, r, "status")
				return
			}
			f.Status = append(f.Status, st)
		}
	}
	for name, v := range map[string]string{"linked": f.Linked, "outdated": q.Get("outdated")} {
		if !oneOf(v, "", "yes", "no") {
			h.badQuery(w, r, name)
			return
		}
	}
	if !oneOf(f.Gone, "", "no", "yes", "all") {
		h.badQuery(w, r, "gone")
		return
	}
	if f.LinkKind != "" && !oneOf(f.LinkKind, core.LinkKinds...) {
		h.badQuery(w, r, "link_kind")
		return
	}
	if len(f.Search) > 200 || len(f.OrgID) > 100 {
		h.badQuery(w, r, "search")
		return
	}
	var okOffset, okLimit bool
	f.Offset, okOffset = queryInt(r, "offset", 0, 0, 1<<30)
	f.Limit, okLimit = queryInt(r, "limit", 50, 1, core.MaxAgentList)
	if !okOffset || !okLimit {
		h.badQuery(w, r, "limit")
		return
	}
	scope, err := h.deviceScope(r)
	if h.refused(w, r, err) {
		return
	}
	f.Devices = devicesOf(scope)
	list, err := s.Agents(r.Context(), c.ID, f)
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, list)
}

func oneOf(v string, set ...string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

func (h *handlers) agent(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	a, _, ok := h.seenAgent(w, r, s, c)
	if !ok {
		return
	}
	kit.OK(w, r, a)
}

// seenAgent is the agent of the path and the account's devices. An agent
// linked to a device outside them answers as one that isn't there.
func (h *handlers) seenAgent(w http.ResponseWriter, r *http.Request, s *core.Service, c *core.Connection) (*core.AgentView, *access.DeviceScope, bool) {
	scope, err := h.deviceScope(r)
	if h.refused(w, r, err) {
		return nil, nil, false
	}
	a, err := s.Agent(r.Context(), c.ID, r.PathValue("agent"))
	if err == nil && a.DeviceID != "" && !scope.Has(a.DeviceID) {
		err = core.ErrAgentNotFound
	}
	if h.refused(w, r, err) {
		return nil, nil, false
	}
	return a, scope, true
}

// devicesOf lists the devices of a scope for a list's filter, nil for a
// scope without a limit.
func devicesOf(scope *access.DeviceScope) []string {
	if scope.Unlimited() {
		return nil
	}
	return scope.IDs()
}

func by(r *http.Request) string {
	if u := kit.User(r); u != nil {
		return u.Username
	}
	return ""
}

func (h *handlers) link(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	var in struct {
		DeviceID     string `json:"device_id"`
		AgentVersion string `json:"agent_version"`
	}
	if !h.body(w, r, &in) {
		return
	}
	in.DeviceID = strings.TrimSpace(in.DeviceID)
	_, scope, ok := h.seenAgent(w, r, s, c)
	if !ok {
		return
	}
	if !scope.Has(in.DeviceID) {
		h.refused(w, r, core.ErrDeviceNotVisible)
		return
	}
	a, err := s.Link(r.Context(), c.ID, r.PathValue("agent"), in.DeviceID, by(r), in.AgentVersion)
	if h.refused(w, r, err) {
		return
	}
	_ = h.d.LogAction(withConnRefs(r, c, a.DeviceID), "wazuh_agent_linked", fmt.Sprintf("%s: agent %s linked to device %s by hand", core.Label(c), a.AgentID, a.DeviceID))
	v, err := s.Agent(r.Context(), c.ID, a.AgentID)
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, v)
}

func (h *handlers) unlink(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	if _, _, ok := h.seenAgent(w, r, s, c); !ok {
		return
	}
	a, was, err := s.Unlink(r.Context(), c.ID, r.PathValue("agent"), by(r), r.URL.Query().Get("agent_version"))
	if h.refused(w, r, err) {
		return
	}
	if was != "" {
		_ = h.d.LogAction(withConnRefs(r, c, was), "wazuh_agent_unlinked", fmt.Sprintf("%s: agent %s unlinked from device %s", core.Label(c), a.AgentID, was))
	}
	v, err := s.Agent(r.Context(), c.ID, a.AgentID)
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, v)
}

func (h *handlers) suggestions(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	state := r.URL.Query().Get("state")
	if !oneOf(state, "", "open", "rejected", "all") {
		h.badQuery(w, r, "state")
		return
	}
	offset, okOffset := queryInt(r, "offset", 0, 0, 1<<30)
	limit, okLimit := queryInt(r, "limit", 50, 1, core.MaxAgentList)
	if !okOffset || !okLimit {
		h.badQuery(w, r, "limit")
		return
	}
	deviceID := r.URL.Query().Get("device_id")
	if deviceID != "" && !core.DeviceIDPattern.MatchString(deviceID) {
		h.badQuery(w, r, "device_id")
		return
	}
	scope, err := h.deviceScope(r)
	if h.refused(w, r, err) {
		return
	}
	list, err := s.SuggestionsOf(r.Context(), c.ID, state, offset, limit, devicesOf(scope), deviceID)
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, list)
}

// pairs reads {pairs: [...]} of a confirm or a reject.
func (h *handlers) pairs(w http.ResponseWriter, r *http.Request) ([]core.Pair, bool) {
	var in struct {
		Pairs []core.Pair `json:"pairs"`
	}
	if !h.body(w, r, &in) {
		return nil, false
	}
	if len(in.Pairs) == 0 || len(in.Pairs) > maxPairs {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.wazuh_bad_pairs", kit.Vars("max", maxPairs)), "invalid_pairs")
		return nil, false
	}
	for _, p := range in.Pairs {
		if !core.DeviceIDPattern.MatchString(p.DeviceID) || !core.DeviceIDPattern.MatchString(p.AgentID) {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.wazuh_bad_pairs", kit.Vars("max", maxPairs)), "invalid_pairs")
			return nil, false
		}
	}
	return in.Pairs, true
}

// seenPairs splits the pairs into those of the account's devices and the
// outcomes of the others.
func (h *handlers) seenPairs(w http.ResponseWriter, r *http.Request, pairs []core.Pair) (mine []core.Pair, others []core.Outcome, ok bool) {
	scope, err := h.deviceScope(r)
	if h.refused(w, r, err) {
		return nil, nil, false
	}
	for _, p := range pairs {
		if scope.Has(p.DeviceID) {
			mine = append(mine, p)
		} else {
			others = append(others, core.Outcome{AgentID: p.AgentID, DeviceID: p.DeviceID, Outcome: "not_visible"})
		}
	}
	return mine, others, true
}

// withConnRefs is the request with the references of an entry about a
// connection and a device (core.ConnectionRefs): a connection of the
// server's entries are server-wide.
func withConnRefs(r *http.Request, c *core.Connection, deviceID string) *http.Request {
	return r.WithContext(core.ConnectionRefs(r.Context(), c, deviceID))
}

// logPairs writes the audit entries of a bulk action: one per
// organization of the devices, each naming its pairs and carrying the
// organization (and the device, when it is one) as references.
func (h *handlers) logPairs(r *http.Request, c *core.Connection, out []core.Outcome, outcome, action, verb string) {
	byOrg := map[string][]core.Outcome{}
	var orgs []string
	for _, o := range out {
		if o.Outcome != outcome {
			continue
		}
		if _, ok := byOrg[o.OrgID]; !ok {
			orgs = append(orgs, o.OrgID)
		}
		byOrg[o.OrgID] = append(byOrg[o.OrgID], o)
	}
	sort.Strings(orgs)
	for _, org := range orgs {
		list := byOrg[org]
		device := ""
		if len(list) == 1 {
			device = list[0].DeviceID
		}
		_ = h.d.LogAction(withConnRefs(r, c, device), action, core.Label(c)+": "+verb+" "+strings.Join(pairList(list, outcome), ", "))
	}
}

// pairList names the pairs of one outcome for the audit entry.
func pairList(out []core.Outcome, outcome string) []string {
	var list []string
	for _, o := range out {
		if o.Outcome == outcome {
			list = append(list, "agent "+o.AgentID+" to device "+o.DeviceID)
		}
	}
	return list
}

func (h *handlers) confirm(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	pairs, ok := h.pairs(w, r)
	if !ok {
		return
	}
	pairs, others, ok := h.seenPairs(w, r, pairs)
	if !ok {
		return
	}
	out, err := s.Confirm(r.Context(), c.ID, pairs, by(r))
	h.logPairs(r, c, out, "confirmed", "wazuh_suggestion_confirmed", "linked")
	if h.refused(w, r, err) {
		return
	}
	replyOutcomes(w, r, append(out, others...))
}

func (h *handlers) reject(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	pairs, ok := h.pairs(w, r)
	if !ok {
		return
	}
	pairs, others, ok := h.seenPairs(w, r, pairs)
	if !ok {
		return
	}
	out, err := s.Reject(r.Context(), c.ID, pairs, by(r))
	h.logPairs(r, c, out, "rejected", "wazuh_suggestion_rejected", "rejected")
	if h.refused(w, r, err) {
		return
	}
	replyOutcomes(w, r, append(out, others...))
}

// A stale review is a conflict even when other pairs in the same submission succeeded.
func replyOutcomes(w http.ResponseWriter, r *http.Request, outcomes []core.Outcome) {
	data := map[string]any{"outcomes": outcomes}
	for _, result := range outcomes {
		if result.Outcome == "review_changed" {
			kit.JSON(w, r, http.StatusConflict, map[string]any{
				"success": false, "error": kit.T(r, "wazuh_agents.outcome_review_changed", nil),
				"code": "wazuh_review_changed", "data": data,
			})
			return
		}
	}
	kit.OK(w, r, data)
}

func (h *handlers) sync(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	res, err := s.SyncAgentsByHand(r.Context(), c.ID)
	if h.refused(w, r, err) {
		return
	}
	outcome := "ok"
	switch {
	case res.Error != "":
		outcome = "failed: " + res.Error
	case !res.Complete:
		outcome = "read part of the list"
	}
	_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_agents_synced", fmt.Sprintf("%s: %s; %d agents, %d new, %d gone, %d linked, %d unlinked, %d requests",
		core.Label(c), outcome, res.Agents, res.New, res.Gone, res.Linked, res.Unlinked, res.Requests))
	kit.OK(w, r, res)
}

// readSCA makes every linked agent's configuration checks due now and
// reads the first of them; what Wazuh answered is in the result.
func (h *handlers) readSCA(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	res, err := s.ReadSCANow(r.Context(), c.ID)
	if h.refused(w, r, err) {
		return
	}
	outcome := "ok"
	if res.Error != "" {
		outcome = "failed: " + res.Error
	}
	_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_sca_read", fmt.Sprintf("%s: %s; %d agents read now, %d waiting, %d requests",
		core.Label(c), outcome, res.Agents, res.Waiting, res.Requests))
	kit.OK(w, r, res)
}

func (h *handlers) coverage(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	cov, err := s.Coverage(r.Context(), c.ID)
	if h.refused(w, r, err) {
		return
	}
	cov.LastSyncError = sharedText(r, cov.LastSyncError)
	kit.OK(w, r, cov)
}

// devicesWithoutAgent lists the devices of a connection no agent is
// linked to, of those the account may see.
func (h *handlers) devicesWithoutAgent(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	search := r.URL.Query().Get("search")
	if len(search) > 200 {
		h.badQuery(w, r, "search")
		return
	}
	offset, okOffset := queryInt(r, "offset", 0, 0, 1<<30)
	limit, okLimit := queryInt(r, "limit", 50, 1, core.MaxAgentList)
	if !okOffset || !okLimit {
		h.badQuery(w, r, "limit")
		return
	}
	scope, err := h.deviceScope(r)
	if h.refused(w, r, err) {
		return
	}
	var ids []string
	if !scope.Unlimited() {
		ids = scope.IDs()
	}
	list, err := s.DevicesWithoutAgent(r.Context(), c.ID, search, offset, limit, ids, !scope.Unlimited())
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, list)
}

// deviceCoverage counts the devices the account may see by their Wazuh
// agent, over the connections it reads, for the dashboard.
func (h *handlers) deviceCoverage(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	scope, err := h.deviceScope(r)
	if h.refused(w, r, err) {
		return
	}
	ids, limited, connections, err := h.reachedDevices(r, scope, SecurityViewPermission)
	if h.refused(w, r, err) {
		return
	}
	counts, err := s.DeviceCoverageOf(r.Context(), ids, limited, connections)
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, counts)
}

// deviceScope is the devices the account may see.
func (h *handlers) deviceScope(r *http.Request) (*access.DeviceScope, error) {
	ctx := r.Context()
	return h.d.DeviceGroups.LimitedScope(ctx, kit.User(r), func() []*goapi.Object {
		return h.d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{})
	})
}

// device answers the agents linked to a device. The device scope check
// in front of every /api/devices/{id} route refuses a device the account
// may not see; it is checked here again.
func (h *handlers) device(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	id := r.PathValue("id")
	dev := h.d.Backend.GetDeviceByID(ctx, id, false)
	if dev == nil {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "devices.not_found", nil))
		return
	}
	if allowed, err := h.d.DeviceGroups.UserCanAccessDevice(ctx, kit.User(r), dev); err != nil {
		h.fail(w, r, err)
		return
	} else if !allowed {
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "errors.forbidden", nil))
		return
	}
	syncEnabled, err := s.DeviceAgentSync(ctx, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	agents, err := s.DeviceAgents(ctx, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	states, err := s.DeviceAgentStates(ctx, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	rows, err := h.deviceRows(r, id, SecurityViewPermission)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	keptAgents := agents[:0]
	for _, a := range agents {
		if named, ok := rows(a.ConnectionID); ok {
			if !named {
				a.ConnectionName, a.ConnectionURL = "", ""
			}
			keptAgents = append(keptAgents, a)
		}
	}
	keptStates := states[:0]
	for _, st := range states {
		if named, ok := rows(st.ConnectionID); ok {
			if !named {
				st.ConnectionName, st.ConnectionID = "", ""
			}
			keptStates = append(keptStates, st)
		}
	}
	agents, states = keptAgents, keptStates
	kit.OK(w, r, map[string]any{"device_id": id, "agent_sync_enabled": syncEnabled, "agents": agents, "agent_states": states})
}

// installAgent registers the device's agent through a connection and
// queues the task that installs it.
func (h *handlers) installAgent(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	id := r.PathValue("id")
	dev := h.d.Backend.GetDeviceByID(ctx, id, false)
	if dev == nil {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "devices.not_found", nil))
		return
	}
	if allowed, err := h.d.DeviceGroups.UserCanAccessDevice(ctx, kit.User(r), dev); err != nil {
		h.fail(w, r, err)
		return
	} else if !allowed {
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "errors.forbidden", nil))
		return
	}
	var in struct {
		ConnectionID   string `json:"connection_id"`
		ManagerAddress string `json:"manager_address"`
		ManagerPort    int    `json:"manager_port"`
	}
	if !h.body(w, r, &in) {
		return
	}
	req := core.InstallRequest{ConnectionID: strings.TrimSpace(in.ConnectionID), DeviceID: id, Account: by(r),
		ManagerAddress: strings.TrimSpace(in.ManagerAddress), ManagerPort: in.ManagerPort}
	if h.d.Mail != nil {
		req.PublicURL = h.d.Mail.GetPanelBaseURL()
	}
	_, c, ok := h.connectionWith(w, r, req.ConnectionID, InstallPermission)
	if !ok {
		return
	}
	view, err := s.InstallAgent(ctx, req)
	if h.installRefused(w, r, err) || h.refused(w, r, err) {
		return
	}
	_ = h.d.LogAction(withConnRefs(r, c, id), "wazuh_agent_install_requested",
		fmt.Sprintf("%s: device %s, agent %s, task %d", core.Label(c), id, view.AgentID, view.TaskID))
	kit.OK(w, r, map[string]any{"device_id": id, "agent_state": view})
}

// deviceRows tells which rows of a device the account reads: a row that
// came through a connection the account may use, named; and on a device
// that is the account's (Reach.Device), a row of a connection of the
// server whose link holds, without the connection's name or id. A row of
// another organization's connection is never read, also on a device of
// several organizations. ok is false for a row the account doesn't read;
// an error when the device's organizations can't be read.
func (h *handlers) deviceRows(r *http.Request, deviceID, permission string) (func(connID string) (named, ok bool), error) {
	ctx := r.Context()
	x, err := ReachOf(h.d, r)
	if err != nil {
		return nil, err
	}
	theirs, err := x.Device(ctx, deviceID, permission)
	if err != nil {
		return nil, err
	}
	seen := map[string][2]bool{}
	return func(connID string) (bool, bool) {
		if got, done := seen[connID]; done {
			return got[0], got[1]
		}
		named, server := false, false
		if c, err := h.d.Wazuh.Connection(ctx, connID); err == nil {
			named = x.Connection(ctx, c, permission)
			server = c.Scope == core.ScopeServer
		}
		ok := named || (theirs && server)
		seen[connID] = [2]bool{named, ok}
		return named, ok
	}, nil
}

// deviceFor reads the device of the route and checks the account may see
// it; false when it answered.
func (h *handlers) deviceFor(w http.ResponseWriter, r *http.Request) (string, bool) {
	ctx := r.Context()
	id := r.PathValue("id")
	dev := h.d.Backend.GetDeviceByID(ctx, id, false)
	if dev == nil {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "devices.not_found", nil))
		return "", false
	}
	if allowed, err := h.d.DeviceGroups.UserCanAccessDevice(ctx, kit.User(r), dev); err != nil {
		h.fail(w, r, err)
		return "", false
	} else if !allowed {
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "errors.forbidden", nil))
		return "", false
	}
	return id, true
}

// upgradeAgent has Wazuh upgrade the device's agent through a
// connection: to the rollout's version, else the manager's.
func (h *handlers) upgradeAgent(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	id, ok := h.deviceFor(w, r)
	if !ok {
		return
	}
	var in struct {
		ConnectionID string `json:"connection_id"`
	}
	if !h.body(w, r, &in) {
		return
	}
	_, c, ok := h.connectionWith(w, r, strings.TrimSpace(in.ConnectionID), InstallPermission)
	if !ok {
		return
	}
	view, err := s.UpgradeAgent(r.Context(), core.UpgradeRequest{ConnectionID: c.ID, DeviceID: id, Account: by(r)})
	if h.agentJobRefused(w, r, err) || h.installRefused(w, r, err) || h.refused(w, r, err) {
		return
	}
	to := ""
	if view.Upgrade != nil {
		to = view.Upgrade.ToVersion + ", " + view.Upgrade.State
	}
	_ = h.d.LogAction(withConnRefs(r, c, id), "wazuh_agent_upgrade_requested",
		fmt.Sprintf("%s: device %s, agent %s, upgrade to %s", core.Label(c), id, view.AgentID, to))
	kit.OK(w, r, map[string]any{"device_id": id, "agent_state": view})
}

// agentAction queues remove or manage for the device's agent.
func (h *handlers) agentAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, ok := h.svc(w, r)
		if !ok {
			return
		}
		id, ok := h.deviceFor(w, r)
		if !ok {
			return
		}
		var in struct {
			ConnectionID string `json:"connection_id"`
		}
		if !h.body(w, r, &in) {
			return
		}
		_, c, ok := h.connectionWith(w, r, strings.TrimSpace(in.ConnectionID), InstallPermission)
		if !ok {
			return
		}
		var err error
		req := core.ActionRequest{ConnectionID: c.ID, DeviceID: id, Account: by(r)}
		if h.d.Mail != nil {
			req.PublicURL = h.d.Mail.GetPanelBaseURL()
		}
		var view *core.AgentJobView
		if action == core.ActionRemove {
			view, err = s.RemoveAgent(r.Context(), req)
		} else {
			view, err = s.ManageAgent(r.Context(), req)
		}
		if h.agentJobRefused(w, r, err) || h.installRefused(w, r, err) || h.refused(w, r, err) {
			return
		}
		details := fmt.Sprintf("%s: device %s, agent %s, task %d", core.Label(c), id, view.AgentID, view.TaskID)
		if action == core.ActionRemove {
			_ = h.d.LogAction(withConnRefs(r, c, id), "wazuh_agent_remove_requested", details)
		} else {
			_ = h.d.LogAction(withConnRefs(r, c, id), "wazuh_agent_manage_requested", details)
		}
		kit.OK(w, r, map[string]any{"device_id": id, "agent_state": view})
	}
}

// wazuhFailed answers a request Wazuh refused or didn't answer, with why;
// false when err is none.
func (h *handlers) wazuhFailed(w http.ResponseWriter, r *http.Request, err error) bool {
	var re *core.RequestError
	if !errors.As(err, &re) {
		return false
	}
	kit.FailCode(w, r, http.StatusBadGateway, kit.T(r, "api_errors.wazuh_agent_request_failed", kit.Vars("reason", re.Error())), "wazuh_failed")
	return true
}

// agentJobRefused answers the refusals of the agent's upgrade and
// removal; false when err is none of them.
func (h *handlers) agentJobRefused(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case h.wazuhFailed(w, r, err):
	case errors.Is(err, core.ErrNoManagedAgent):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_not_managed_here", nil), "agent_not_managed")
	case errors.Is(err, core.ErrAgentNotActive):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_not_connected", nil), "agent_not_connected")
	case errors.Is(err, core.ErrAgentUpToDate):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_up_to_date", nil), "up_to_date")
	case errors.Is(err, core.ErrUpgradeBusy):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_upgrade_busy", nil), "busy")
	case errors.Is(err, core.ErrAgentManagedAlready):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_managed_already", nil), "managed_already")
	case errors.Is(err, core.ErrNoLinkedAgent):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_none_linked", nil), "no_linked_agent")
	case errors.Is(err, core.ErrAgentNotReported):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_not_reported", nil), "agent_not_reported")
	default:
		return false
	}
	return true
}

// installRefused answers the refusals of InstallAgent and of a Wazuh
// version NeoDesk doesn't work with; false when err is
// none of them.
func (h *handlers) installRefused(w http.ResponseWriter, r *http.Request, err error) bool {
	var restricted *core.DeviceRestrictedError
	var re *core.RequestError
	var version *core.UnsupportedVersionError
	var unfinished *core.RegistrationUnfinishedError
	var taken *core.NameTakenError
	switch {
	case err == nil:
		return false
	case errors.As(err, &version):
		key := "api_errors.wazuh_version_unsupported"
		if version.TooOld {
			key = "api_errors.wazuh_version_too_old"
		}
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, key, kit.Vars("version", version.Version.String(),
			"major", strconv.Itoa(version.Min.Major), "min", version.Min.String())), "version_unsupported")
	case errors.Is(err, core.ErrNoFleet):
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "api_errors.integrations_not_available_server", nil))
	case errors.Is(err, core.ErrConnectionOff):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_connection_off", nil), "connection_off")
	case errors.Is(err, core.ErrAgentsSyncOff):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agents_sync_off", nil), core.CodeAgentsSyncOff)
	case errors.Is(err, core.ErrAgentOSUnsupported):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_os_unsupported", nil), "os_unsupported")
	case errors.Is(err, core.ErrClientTooOld):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_client_too_old", nil), "client_too_old")
	case errors.Is(err, core.ErrAgentNotManaged):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_not_managed", nil), "agent_not_managed")
	case errors.Is(err, core.ErrAgentJobBusy):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_install_busy", nil), "busy")
	case errors.Is(err, core.ErrManagerAddress):
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.wazuh_manager_address_invalid", nil), "invalid_manager_address")
	case errors.Is(err, core.ErrManagerVersionUnset):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_manager_version_unknown", nil), "manager_version_unknown")
	case errors.As(err, &unfinished):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_registration_unfinished", kit.Vars("name", unfinished.Name)), core.CodeRegistrationPending)
	case errors.Is(err, core.ErrRegistrationPending):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_registration_pending", nil), core.CodeRegistrationPending)
	case errors.As(err, &taken):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_name_taken", kit.Vars("name", taken.Name)), "agent_name_taken")
	case errors.Is(err, core.ErrNoAgentPackage):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_no_package", nil), "no_package")
	case errors.As(err, &restricted):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_device_restricted", nil), "device_restricted")
	case errors.As(err, &re):
		kit.FailCode(w, r, http.StatusBadGateway, kit.T(r, "api_errors.wazuh_agent_register_failed", kit.Vars("reason", re.Error())), "wazuh_failed")
	default:
		return false
	}
	return true
}

// agentRefused answers the errors of the agent routes; false when err is
// none of them.
func (h *handlers) agentRefused(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case errors.Is(err, core.ErrReviewChanged):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "wazuh_agents.outcome_review_changed", nil), "wazuh_review_changed")
	case errors.Is(err, core.ErrAgentNotFound):
		kit.FailCode(w, r, http.StatusNotFound, kit.T(r, "api_errors.wazuh_agent_not_found", nil), "agent_not_found")
	case errors.Is(err, core.ErrAgentGone):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_agent_gone", nil), "agent_gone")
	case errors.Is(err, core.ErrLinkConflict):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_link_conflict", nil), "link_conflict")
	case errors.Is(err, core.ErrManagerAgent):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_manager_agent", nil), "manager_agent")
	case errors.Is(err, core.ErrDeviceNotVisible):
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.wazuh_device_not_visible", nil), "invalid_device_id")
	case errors.Is(err, core.ErrSyncRunning):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_sync_running", nil), "busy")
	case errors.Is(err, core.ErrFieldsTaken):
		key, reason := core.TakenKey(err), core.TakenReason(err)
		var message string
		switch reason {
		case "key_taken":
			message = kit.T(r, "customfields.err_key_taken", kit.Vars("key", key))
		case "too_many_fields":
			message = key + " · " + kit.T(r, "customfields.err_too_many_fields", kit.Vars("max", devicefields.MaxFields))
		default:
			message = kit.T(r, "wazuh_agents.fields_"+reason, kit.Vars("key", key))
		}
		kit.JSON(w, r, http.StatusConflict, map[string]any{"success": false, "error": message, "code": "fields_taken", "key": key, "reason": reason})
	case errors.Is(err, core.ErrNoFields):
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "api_errors.integrations_not_available_server", nil))
	case errors.Is(err, core.ErrSyncOff):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_sync_off", nil), "sync_off")
	default:
		return false
	}
	return true
}

func (h *handlers) fields(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	v, err := s.Fields(r.Context(), c.ID)
	if h.refused(w, r, err) {
		return
	}
	// The console names these fields in its confirmation before an
	// administrator takes one up.
	v.DeviceViewKeys = core.StateFieldKeys()
	kit.OK(w, r, v)
}

func fieldKeys(v *core.FieldsView) string {
	keys := make([]string, 0, len(v.Fields))
	for _, f := range v.Fields {
		keys = append(keys, f.Key)
	}
	return strings.Join(keys, ", ")
}

func (h *handlers) keepFields(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	var in struct {
		Keys     []string `json:"keys"`
		Release  []string `json:"release_keys"`
		Expected []string `json:"expected_keys"`
	}
	if !h.body(w, r, &in) {
		return
	}
	v, err := s.EditKeptFields(r.Context(), c.ID, in.Keys, in.Release, in.Expected)
	if h.refused(w, r, err) {
		return
	}
	message := core.Label(c) + ": keeps the device fields " + fieldKeys(v)
	if len(in.Release) > 0 {
		message += "; no longer keeps " + strings.Join(in.Release, ", ") + " and cleared their values"
	}
	_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_fields_kept", message)
	kit.OK(w, r, v)
}

func (h *handlers) releaseFields(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	before, err := s.Fields(r.Context(), c.ID)
	if h.refused(w, r, err) {
		return
	}
	n, err := s.ReleaseFields(r.Context(), c.ID)
	if h.refused(w, r, err) {
		return
	}
	if n > 0 {
		_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_fields_released", core.Label(c)+": no longer keeps the device fields "+fieldKeys(before)+"; their values were cleared")
	}
	v, err := s.Fields(r.Context(), c.ID)
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, v)
}
