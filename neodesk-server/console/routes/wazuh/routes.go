// Package wazuh holds the routes of the connections to Wazuh servers
// (package console/wazuh): the connections, their test, the setup of
// NeoDesk's users on Wazuh, and the roles those users need. Every route
// needs server.config, like the other integrations, and every change
// writes an audit entry. Passwords are answered masked; the mask sent
// back keeps the stored one. An admin login (setup, delete) is used for
// that one request and kept nowhere, not even its user name in the audit
// log.
//
//	GET    /api/integrations/wazuh/connections
//	POST   /api/integrations/wazuh/connections              {scope, org_id, name, enabled, api_url, api_user, api_password, indexer_url, indexer_user, indexer_password, ca_certs, dashboard_url, min_level, request_budget_count, sync}
//	GET    /api/integrations/wazuh/connections/{id}         with the last test's result
//	PATCH  /api/integrations/wazuh/connections/{id}         the fields to change; scope and organization are fixed
//	DELETE /api/integrations/wazuh/connections/{id}         optional {api_user, api_password, indexer_user, indexer_password}: remove the setup's objects from Wazuh first
//	POST   /api/integrations/wazuh/connections/{id}/test    every stage, every missing permission and unreadable index
//	POST   /api/integrations/wazuh/connections/{id}/setup   {api_user, api_password, indexer_user, indexer_password} of a Wazuh admin
//	GET    /api/integrations/wazuh/roles                    the API role and indexer role NeoDesk's users need; ?connection_id= those of one connection
//	GET    /api/integrations/wazuh/connections/{id}/pack           the content pack: shipped, installed, the run in work or the last one; ?live=true reads the files on the manager
//	POST   /api/integrations/wazuh/connections/{id}/pack/install   start an install or update of the pack: 202 with the run
//	POST   /api/integrations/wazuh/connections/{id}/pack/uninstall start the removal of the pack's rule and decoder files: 202 with the run
//	POST   /api/integrations/wazuh/connections/{id}/pack/loaded    confirm that every node of a cluster loaded the change that waits
//	GET    /api/integrations/wazuh/connections/{id}/sca-policy     the NeoDesk client's configuration-check policy as YAML, ?os=windows|linux&product=neodesk-desktop|neodesk-companion|neodesk-headless
//
// A run works in the server: its POST answers at once with the run's id,
// and the pack's status shows its stage and, once it ended, its result.
// The run writes its own audit entry when it ends, as the person who
// started it. Stages and audit entries hold NeoDesk's words and Wazuh's
// numbers, never Wazuh's text.
//
// The agents, links, suggestions, sync and coverage are in agents.go.
package wazuh

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// Permission is what every route of a connection needs, or
// ManagePermission instead: server.config opens every server setting,
// wazuh.manage only the Wazuh connections the account reaches.
const (
	Permission       = "server.config"
	ManagePermission = auth.PermWazuhManage
)

type handlers struct {
	d   *kit.Deps
	log *kit.Logger
}

// Register adds the routes.
func Register(d *kit.Deps) {
	h := &handlers{d: d, log: d.Log.Child("WAZUH")}
	r := d.Router
	perm := d.RequireAnyPermission(Permission, ManagePermission)
	const base = "/api/integrations/wazuh/connections"
	r.Get(base, h.list, d.RequireAuth, perm)
	r.Post(base, h.create, d.RequireAuth, perm)
	r.Get(base+"/{id}", h.get, d.RequireAuth, perm)
	r.Patch(base+"/{id}", h.update, d.RequireAuth, perm)
	r.Delete(base+"/{id}", h.remove, d.RequireAuth, perm)
	r.Post(base+"/{id}/test", h.test, d.RequireAuth, perm)
	r.Post(base+"/{id}/setup", h.setup, d.RequireAuth, perm)
	const events = base + "/{id}/events"
	r.Get(events, h.eventTarget, d.RequireAuth, perm)
	r.Patch(events, h.updateEvents, d.RequireAuth, perm)
	r.Post(events+"/test", h.testEvents, d.RequireAuth, perm)
	r.Get(events+"/deliveries", h.eventDeliveries, d.RequireAuth, perm)
	r.Get(events+"/deliveries/{deliveryId}", h.eventDelivery, d.RequireAuth, perm)
	r.Get("/api/integrations/wazuh/roles", h.roles, d.RequireAuth, perm)
	r.Get(base+"/{id}/pack", h.packStatus, d.RequireAuth, perm)
	r.Post(base+"/{id}/pack/install", h.packInstall, d.RequireAuth, perm)
	r.Post(base+"/{id}/pack/uninstall", h.packUninstall, d.RequireAuth, perm)
	r.Post(base+"/{id}/pack/loaded", h.packLoaded, d.RequireAuth, perm)
	r.Get(base+"/{id}/sca-policy", h.scaPolicy, d.RequireAuth, perm)
	registerAgents(d, h)
	registerState(d, h)
	registerActiveResponse(d, h)
	registerAlerts(d, h)
	registerRollout(d, h)
}

func (h *handlers) svc(w http.ResponseWriter, r *http.Request) (*core.Service, bool) {
	if h.d.Wazuh == nil {
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "api_errors.integrations_not_available_server", nil))
		return nil, false
	}
	return h.d.Wazuh, true
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	all, err := s.Connections(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	type eventStatus struct {
		Enabled      bool                 `json:"enabled"`
		Mode         string               `json:"mode"`
		State        string               `json:"state"`
		Reason       string               `json:"reason"`
		LastLoopback *core.LoopbackResult `json:"last_loopback"`
	}
	type listEntry struct {
		core.View
		Events eventStatus `json:"events"`
	}
	scopes, err := s.OrganizationScopes(r.Context())
	if h.refused(w, r, err) {
		return
	}
	x, ok := h.reach(w, r)
	if !ok {
		return
	}
	if orgs := x.Orgs(); orgs != nil {
		kept := scopes[:0]
		for _, o := range scopes {
			if orgs[o.ID] {
				kept = append(kept, o)
			}
		}
		scopes = kept
	}
	out := make([]listEntry, 0, len(all))
	for _, c := range all {
		if !x.Connection(r.Context(), c, Permission) {
			continue
		}
		target, err := s.EventTargetOf(r.Context(), c)
		if h.refused(w, r, err) {
			return
		}
		out = append(out, listEntry{
			View:   s.ViewOf(r.Context(), c),
			Events: eventStatus{target.Enabled, target.Mode, target.State, target.Reason, target.LastLoopback},
		})
	}
	// server_wide: the account may make and see connections of the server
	// (the console offers the scope and the server-wide choices then)
	kit.OK(w, r, map[string]any{"connections": out, "organizations": scopes, "server_wide": x.ServerWide()})
}

// body reads the request's JSON into v; an empty body leaves v as it is.
func (h *handlers) body(w http.ResponseWriter, r *http.Request, v any) bool {
	raw := middleware.BodyValue(r).Raw()
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, v); err != nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_integration", kit.Vars("error", "the body is not a JSON object of the fields")))
		return false
	}
	return true
}

func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	var in core.Input
	if !h.body(w, r, &in) {
		return
	}
	if !h.mayCreate(w, r, in) {
		return
	}
	by := ""
	if u := kit.User(r); u != nil {
		by = u.Username
	}
	c, err := s.Create(r.Context(), in, by)
	if h.refused(w, r, err) {
		return
	}
	_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_connection_created", core.Label(c))
	kit.OK(w, r, s.ViewOf(r.Context(), c))
}

// indexerChange reports whether an input sets the indexer's address or
// login.
func indexerChange(in core.Input, c *core.Connection) bool {
	changed := func(v *string, now string) bool { return v != nil && strings.TrimSpace(*v) != now }
	if c == nil {
		return (in.IndexerURL != nil && strings.TrimSpace(*in.IndexerURL) != "") || (in.IndexerUser != nil && strings.TrimSpace(*in.IndexerUser) != "")
	}
	return changed(in.IndexerURL, c.IndexerURL) || changed(in.IndexerUser, c.IndexerUser) ||
		(in.IndexerPassword != nil && *in.IndexerPassword != integrations.Mask && *in.IndexerPassword != "")
}

// readsSharedIndexer reports whether an input makes c a one-group
// connection with an indexer: it gives one an indexer, or turns one with an
// indexer from the whole manager to one group.
func readsSharedIndexer(in core.Input, c *core.Connection) bool {
	after := *c
	if in.WholeManager != nil {
		after.WholeManager = *in.WholeManager
	}
	if in.IndexerURL != nil {
		after.IndexerURL = strings.TrimSpace(*in.IndexerURL)
	}
	return core.OneGroup(&after) && after.IndexerURL != "" && (!core.OneGroup(c) || c.IndexerURL == "")
}

// mayCreate holds a new connection to the account's reach: one of the
// server only for a server-wide account, one of an organization for an
// account that reaches it. An organization the account doesn't reach is
// refused as one that isn't there.
func (h *handlers) mayCreate(w http.ResponseWriter, r *http.Request, in core.Input) bool {
	x, ok := h.reach(w, r)
	if !ok {
		return false
	}
	if in.WholeManager != nil && *in.WholeManager && !x.ServerWide() {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.wazuh_whole_manager_server_only", nil), "whole_manager_server_only")
		return false
	}
	if !x.ServerWide() && indexerChange(in, nil) {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.wazuh_indexer_server_only", nil), "indexer_server_only")
		return false
	}
	if in.AgentGroup != nil && !x.ServerWide() && in.OrgID != nil {
		if g := strings.TrimSpace(*in.AgentGroup); g != "" && g != core.OrgGroupName(strings.TrimSpace(*in.OrgID)) {
			kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.wazuh_agent_group_server_only", nil), "agent_group_server_only")
			return false
		}
	}
	if in.Scope == nil || strings.TrimSpace(*in.Scope) != core.ScopeOrganization {
		if ok, _ := x.Allow(r.Context(), Request{Platform: true, Permission: Permission}); ok {
			return true
		}
		h.refused(w, r, &core.InvalidError{Field: "scope", Key: "wazuh_scope_org_only",
			Message: "An organization's admin makes connections of its own organizations: choose the scope organization."})
		return false
	}
	org := ""
	if in.OrgID != nil {
		org = strings.TrimSpace(*in.OrgID)
	}
	if ok, err := x.Allow(r.Context(), Request{OrgID: org, Permission: Permission}); err != nil {
		h.fail(w, r, err)
		return false
	} else if org != "" && ok {
		return true
	}
	h.refused(w, r, &core.InvalidError{Field: "org_id", Message: "Pick an organization that exists."})
	return false
}

// connection loads the route's connection with the permission every
// route of a connection needs.
func (h *handlers) connection(w http.ResponseWriter, r *http.Request) (*core.Service, *core.Connection, bool) {
	return h.connectionWith(w, r, r.PathValue("id"), Permission)
}

// connectionWith loads a connection the account may see and use with
// the permission; one it may not answers 404, as one that isn't there.
func (h *handlers) connectionWith(w http.ResponseWriter, r *http.Request, id, permission string) (*core.Service, *core.Connection, bool) {
	s, ok := h.svc(w, r)
	if !ok {
		return nil, nil, false
	}
	x, ok := h.reach(w, r)
	if !ok {
		return nil, nil, false
	}
	c, err := s.Connection(r.Context(), id)
	if err == nil && !x.Connection(r.Context(), c, permission) {
		err = core.ErrNotFound
	}
	if h.refused(w, r, err) {
		return nil, nil, false
	}
	return s, c, true
}

// detail is a connection with the result of its last test, null before
// the first.
type detail struct {
	core.View
	LastTest  *core.TestResult              `json:"last_test"`
	StateSync map[string]core.StateSyncView `json:"state_sync"`
}

func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	var last *core.TestResult
	if json.Unmarshal([]byte(c.LastTest), &last) != nil {
		last = nil
	}
	if last != nil {
		// Older rows were encoded before the test set Stored on its reply.
		last.Stored = true
	}
	state, err := s.StateSyncs(r.Context(), c)
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, detail{View: s.ViewOf(r.Context(), c), LastTest: last, StateSync: state})
}

func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	var in core.Input
	if !h.body(w, r, &in) {
		return
	}
	before := c.ClientMinVersion
	// Whether this Wazuh serves only the organization is a server-wide
	// account's call: it gives the connection the full role and every
	// agent of the manager
	x, ok := h.reach(w, r)
	if !ok {
		return
	}
	if in.WholeManager != nil && *in.WholeManager != c.WholeManager && !x.ServerWide() {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.wazuh_whole_manager_server_only", nil), "whole_manager_server_only")
		return
	}
	if !x.ServerWide() && core.OneGroup(c) && indexerChange(in, c) {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.wazuh_indexer_server_only", nil), "indexer_server_only")
		return
	}
	// On a one-group connection with an indexer login the API's address is
	// a server-wide account's, as the login is, and that account names both
	// in one change.
	if core.OneGroup(c) && c.IndexerURL != "" && in.APIURL != nil && strings.TrimSpace(*in.APIURL) != c.APIURL && !x.ServerWide() {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.wazuh_indexer_server_only", nil), "indexer_server_only")
		return
	}
	if in.APIURL == nil && readsSharedIndexer(in, c) {
		h.refused(w, r, &core.InvalidError{Field: "api_url",
			Message: "Name the API's address (api_url) in the change that gives a connection with one agent group an indexer."})
		return
	}
	// The group too: another group could be another organization's
	if in.AgentGroup != nil && strings.TrimSpace(*in.AgentGroup) != c.AgentGroup && !x.ServerWide() {
		if g := strings.TrimSpace(*in.AgentGroup); g != "" && g != core.OrgGroupName(c.OrgID) {
			kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.wazuh_agent_group_server_only", nil), "agent_group_server_only")
			return
		}
	}
	after, changes, err := s.Update(r.Context(), c.ID, in)
	if h.refused(w, r, err) {
		return
	}
	// The minimum client version names its old and new value: it decides
	// which devices fail a check
	for i, field := range changes {
		if field == "client_min_version" {
			changes[i] = fmt.Sprintf("client_min_version %q to %q", before, after.ClientMinVersion)
		}
	}
	if len(changes) > 0 {
		_ = h.d.LogAction(withConnRefs(r, after, ""), "wazuh_connection_changed", core.Label(after)+": "+strings.Join(changes, ", "))
	}
	kit.OK(w, r, s.ViewOf(r.Context(), after))
}

func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	var admin core.AdminLogin
	if !h.body(w, r, &admin) {
		return
	}
	admin.APIUser, admin.IndexerUser = strings.TrimSpace(admin.APIUser), strings.TrimSpace(admin.IndexerUser)
	_, res, err := s.Delete(r.Context(), c.ID, admin)
	if h.refused(w, r, err) {
		return
	}
	details := core.Label(c)
	if removed := doneNames(res.Steps, "removed"); len(removed) > 0 {
		details += "; removed from Wazuh with an administrator login: " + strings.Join(removed, ", ")
	}
	if len(res.LeftInWazuh) > 0 {
		details += "; left in Wazuh: " + strings.Join(res.LeftInWazuh, ", ")
	}
	if res.Deleted == "" {
		// The connection stays: removing its objects from Wazuh failed
		_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_connection_changed", details+"; not deleted: "+res.Error)
	} else {
		_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_connection_deleted", details)
	}
	kit.OK(w, r, res)
}

// doneNames lists "target what" of the steps that ended as done.
func doneNames(steps []core.SetupStep, done string) []string {
	var out []string
	for _, st := range steps {
		if st.Done == done {
			out = append(out, st.Target+" "+st.What)
		}
	}
	return out
}

func (h *handlers) test(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	res, err := s.Test(r.Context(), c.ID)
	if h.refused(w, r, err) {
		return
	}
	outcome := "ok"
	if !res.OK {
		outcome = "failed"
	}
	if res.Version != "" {
		outcome += ", Wazuh " + res.Version
	}
	if !res.Stored {
		outcome += ", not stored: the connection changed meanwhile"
	}
	_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_connection_tested", core.Label(c)+": "+outcome)
	kit.OK(w, r, res)
}

func (h *handlers) setup(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	var admin core.AdminLogin
	if !h.body(w, r, &admin) {
		return
	}
	res, err := s.SetUp(r.Context(), c.ID, admin)
	if h.refused(w, r, err) {
		return
	}
	// The entry says what was done and with which kind of login, never
	// whose
	var sides []string
	if strings.TrimSpace(admin.APIUser) != "" {
		sides = append(sides, "the API")
	}
	if strings.TrimSpace(admin.IndexerUser) != "" {
		sides = append(sides, "the indexer")
	}
	outcome := "ok"
	switch {
	case res.Collision:
		outcome = "stopped before any change: " + res.Error
	case !res.OK:
		outcome = "failed: " + res.Error
	}
	details := core.Label(c) + ": with an administrator login for " + strings.Join(sides, " and ") + ": " + outcome
	if done := append(doneNames(res.Steps, "created"), doneNames(res.Steps, "updated")...); len(done) > 0 {
		details += "; made or changed: " + strings.Join(done, ", ")
	}
	_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_connection_set_up", details)
	kit.OK(w, r, res)
}

func (h *handlers) roles(w http.ResponseWriter, r *http.Request) {
	// With a connection, the role of that connection: an organization's
	// is narrowed to its agent group
	if id := r.URL.Query().Get("connection_id"); id != "" {
		s, c, ok := h.connectionWith(w, r, id, Permission)
		if ok {
			kit.OK(w, r, s.RolesFor(c))
		}
		return
	}
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	kit.OK(w, r, s.Roles())
}

// refused answers 400 for settings that aren't valid, 404 for a
// connection that is not there, 409 while a setup works on it or when it
// changed meanwhile, 503 without the key file, and reports whether it
// answered at all.
func (h *handlers) refused(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	if h.agentRefused(w, r, err) {
		return true
	}
	if errors.Is(err, core.ErrPackElsewhere) {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_pack_elsewhere", nil), "pack_elsewhere")
		return true
	}
	if bad, ok := core.IsInvalid(err); ok {
		msg := bad.Message
		if bad.Key != "" {
			msg = kit.T(r, "api_errors."+bad.Key, i18n.V("group", bad.Group))
		}
		kit.FailCode(w, r, http.StatusBadRequest, msg, "invalid_"+bad.Field)
		return true
	}
	switch {
	case errors.Is(err, core.ErrNotFound):
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.integration_not_found", nil))
	case errors.Is(err, core.ErrPackBusy):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_pack_busy", nil), "pack_busy")
	case errors.Is(err, core.ErrPackInWork):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_pack_in_work", nil), "pack_in_work")
	case errors.Is(err, core.ErrBusy):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_setup_running", nil), "busy")
	case errors.Is(err, core.ErrChanged):
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_connection_changed_meanwhile", nil), "changed")
	case errors.Is(err, integrations.ErrNoKey):
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "api_errors.server_cannot_store_secrets_key_file", nil))
	default:
		h.fail(w, r, err)
	}
	return true
}

func (h *handlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	h.log.Error("Wazuh error:", err)
	kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "errors.server_error", nil))
}

func (h *handlers) packStatus(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	st, err := s.PackStatus(r.Context(), c.ID, r.URL.Query().Get("live") == "true")
	if h.wazuhFailed(w, r, err) || h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, st)
}

// mayChangeManager holds what changes a Wazuh manager for every
// connection on it (the content pack) to a server-wide account when
// another connection reads the same manager: an organization's admin
// changes only a manager its organization has to itself.
func (h *handlers) mayChangeManager(w http.ResponseWriter, r *http.Request, s *core.Service, c *core.Connection) bool {
	x, ok := h.reach(w, r)
	if !ok {
		return false
	}
	if x.ServerWide() {
		return true
	}
	// A one-group connection's pack changes a manager others may share
	if core.OneGroup(c) {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.wazuh_pack_server_only", nil), "pack_server_only")
		return false
	}
	others, err := s.SharingManager(r.Context(), c)
	if h.refused(w, r, err) {
		return false
	}
	// The newer connection yields: only an older one on the manager
	// makes it shared for this one
	older := 0
	for _, o := range others {
		if core.MadeBefore(o, c) {
			older++
		}
	}
	if older > 0 {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.wazuh_manager_shared", nil), "manager_shared")
		return false
	}
	return true
}

// runActor is who starts a run, captured from the request: the run goes
// on when its request ends, and writes its audit entry as them.
func runActor(r *http.Request) core.RunActor {
	who := core.RunActor{UserID: kit.UserID(r), ActorID: kit.ActorID(r), IP: kit.ClientIP(r)}
	if u := kit.User(r); u != nil {
		who.Name = u.Username
	}
	return who
}

// noFields refuses a body other than none or an empty object ({}): the
// pack's runs take no settings.
func (h *handlers) noFields(w http.ResponseWriter, r *http.Request) bool {
	raw := bytes.TrimSpace(middleware.BodyValue(r).Raw())
	var fields map[string]json.RawMessage
	if len(raw) == 0 || (len(raw) <= 64 && raw[0] == '{' && json.Unmarshal(raw, &fields) == nil && fields != nil && len(fields) == 0) {
		return true
	}
	kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_integration", kit.Vars("error", "this request takes no fields")), "invalid_body")
	return false
}

func (h *handlers) packInstall(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok || !h.noFields(w, r) || !h.mayChangeManager(w, r, s, c) {
		return
	}
	run, err := s.StartPackInstall(r.Context(), c.ID, runActor(r))
	if h.refused(w, r, err) {
		return
	}
	kit.JSON(w, r, http.StatusAccepted, map[string]any{"success": true, "data": run})
}

func (h *handlers) packUninstall(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok || !h.noFields(w, r) || !h.mayChangeManager(w, r, s, c) {
		return
	}
	run, err := s.StartPackUninstall(r.Context(), c.ID, runActor(r))
	if h.refused(w, r, err) {
		return
	}
	kit.JSON(w, r, http.StatusAccepted, map[string]any{"success": true, "data": run})
}

// packLoaded takes the admin's word that every node of a cluster loaded
// the change that waits, and answers the pack's status.
func (h *handlers) packLoaded(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok || !h.noFields(w, r) || !h.mayChangeManager(w, r, s, c) {
		return
	}
	change, err := s.ConfirmPackLoaded(r.Context(), c.ID)
	if errors.Is(err, core.ErrNothingToLoad) {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_pack_nothing_waits", nil), "pack_nothing_waits")
		return
	}
	if h.refused(w, r, err) {
		return
	}
	details := core.Label(c) + ": every node of the cluster loaded the change of run " + change.RunID + ", confirmed by hand"
	if change.Operation == core.OpUninstall {
		_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_pack_uninstalled", details)
	} else {
		_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_pack_installed", details)
	}
	st, err := s.PackStatus(r.Context(), c.ID, false)
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, st)
}

// sharedText answers a stored one-manager refusal in the request's
// language; any other text as it is.
func sharedText(r *http.Request, text string) string {
	if key, group, ok := core.SharedRefusalKey(text); ok {
		return kit.T(r, "api_errors."+key, i18n.V("group", group))
	}
	return text
}
