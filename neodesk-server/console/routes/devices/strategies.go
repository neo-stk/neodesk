package devices

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"

	"github.com/google/uuid"
)

// Strategies are the access rules RustDesk clients get: which features a
// session may use, for the devices, accounts and device groups the rule
// is assigned to. The console keeps them in strategies and
// strategy_assignments; the server keeps a copy it applies, which the
// routes update on assignment and deletion.

// strategyPermissionKeys are the permissions a rule can set.
var strategyPermissionKeys = []string{
	"enable-file-transfer",
	"disable-clipboard",
	"enable-clipboard",
	"enable-audio",
	"enable-tunnel",
	"enable-camera",
	"enable-remote-restart",
	"enable-block-input",
	"enable-privacy-mode",
	// The device audit file for the Wazuh agent on the device, and the
	// file names in it; the server holds both back from macOS and Linux
	// desktops (api/device_audit_options.go)
	"nd-audit-file",
	"nd-audit-file-names",
}

// badRequest is a validation failure of a rule's payload: 400 with its
// text.
type badRequest string

func (e badRequest) Error() string { return string(e) }

// strategyPayload is a submitted rule after normalizeStrategyPayload.
type strategyPayload struct {
	Name, UserGroupGUID, DeviceGroupGUID string
	Enabled                              bool
	Permissions                          *goapi.Object
}

// normalizeStrategyPermissions keeps the members of an object that are
// one of strategyPermissionKeys and read as a setting: true, "Y" and "y"
// are "Y", false, "N" and "n" are "N". Every other member is left out.
func normalizeStrategyPermissions(raw any) *goapi.Object {
	out := goapi.NewObject()
	o, ok := raw.(*goapi.Object)
	if !ok || o == nil {
		return out
	}
	for _, key := range o.Keys() {
		if !slices.Contains(strategyPermissionKeys, key) {
			continue
		}
		switch v := o.Get(key); v {
		case true, "Y", "y":
			out.Set(key, "Y")
		case false, "N", "n":
			out.Set(key, "N")
		}
	}
	return out
}

// normalizeStrategyPayload reads a submitted rule: a name (cut to 80
// characters) is required, the group guids may be empty or valid.
func normalizeStrategyPayload(body *goapi.Object) (strategyPayload, error) {
	name, err := textOr(body.Get("name"), "")
	if err != nil {
		return strategyPayload{}, err
	}
	name = httpx.TrimJS(name)
	if name == "" {
		return strategyPayload{}, badRequest("Strategy name is required")
	}
	userGroup, err := textOr(body.Get("user_group_guid"), "")
	if err != nil {
		return strategyPayload{}, err
	}
	deviceGroup, err := textOr(body.Get("device_group_guid"), "")
	if err != nil {
		return strategyPayload{}, err
	}
	userGroup, deviceGroup = httpx.TrimJS(userGroup), httpx.TrimJS(deviceGroup)
	if userGroup != "" && !devicegroups.ValidGUID(userGroup) {
		return strategyPayload{}, badRequest("Invalid user group")
	}
	if deviceGroup != "" && !devicegroups.ValidGUID(deviceGroup) {
		return strategyPayload{}, badRequest("Invalid device group")
	}
	return strategyPayload{
		Name:            jsbind.Cut(name, 80),
		UserGroupGUID:   userGroup,
		DeviceGroupGUID: deviceGroup,
		Enabled:         body.Get("enabled") != false,
		Permissions:     normalizeStrategyPermissions(body.Get("permissions")),
	}, nil
}

// serializeStrategy is a rule as the routes answer it.
func serializeStrategy(row *goapi.Object) *goapi.Object {
	permissions := row.Get("permissions")
	switch p := permissions.(type) {
	case *goapi.Object:
		if p == nil {
			permissions = goapi.NewObject()
		}
	case []any:
	default:
		permissions = goapi.NewObject()
	}
	enabled := row.Get("enabled")
	return goapi.NewObject(
		"guid", row.Get("guid"),
		"name", goapi.Or(row.Get("name"), ""),
		"user_group_guid", goapi.Or(row.Get("user_group_guid"), ""),
		"device_group_guid", goapi.Or(row.Get("device_group_guid"), ""),
		"enabled", enabled == true || enabled == float64(1),
		"permissions", permissions,
		"permission_keys", strategyPermissionKeys,
		"created_at", goapi.Or(row.Get("created_at"), nil),
		"updated_at", goapi.Or(row.Get("updated_at"), nil),
	)
}

// auditFileNames is the access rule setting that writes the names of
// transferred files into the device audit file.
const auditFileNames = "nd-audit-file-names"

// errFileNamesNeedServerConfig refuses a change of auditFileNames by an
// account without server.config: it decides which personal data the
// devices write (W88). The rule's other settings follow device.edit.
var errFileNamesNeedServerConfig = errors.New("devices: changing the file names of the device audit file needs server.config")

// fileNamesAllowed checks that the request may set auditFileNames as
// after has it, coming from before (nil for a new rule).
func fileNamesAllowed(r *http.Request, before, after *goapi.Object) error {
	if before.Str(auditFileNames) == after.Str(auditFileNames) || kit.HasPermission(r, "server.config") {
		return nil
	}
	return errFileNamesNeedServerConfig
}

// strategyFailure answers the catch of the create and update routes: 403
// for a rule outside the account's scope or a change of the file names
// setting without server.config, 400 with the text of a validation
// failure, else 500.
func (h *handlers) strategyFailure(w http.ResponseWriter, r *http.Request, what string, err error) {
	if errors.Is(err, errOutOfScope) {
		kit.FailKey(w, r, http.StatusForbidden, "errors.forbidden")
		return
	}
	if errors.Is(err, errFileNamesNeedServerConfig) {
		kit.FailKey(w, r, http.StatusForbidden, "devices.strategy_audit_file_names_forbidden")
		return
	}
	var bad badRequest
	if errors.As(err, &bad) {
		h.log.Error(what, err)
		answer(w, r, http.StatusBadRequest, failure{Error: string(bad)})
		return
	}
	kit.ServerError(w, r, h.log, what, err)
}

// strategyGUID is the guid of the path, trimmed; ok is false when it is
// no valid guid, which is answered.
func strategyGUID(w http.ResponseWriter, r *http.Request) (string, bool) {
	guid := httpx.TrimJS(r.PathValue("guid"))
	if !devicegroups.ValidGUID(guid) {
		answer(w, r, http.StatusBadRequest, failure{Error: "Invalid strategy identifier"})
		return "", false
	}
	return guid, true
}

// strategies answers GET /api/panel/strategies.
func (h *handlers) strategies(w http.ResponseWriter, r *http.Request) {
	rows, err := allStrategies(r.Context(), h.d.Store)
	if err != nil {
		kit.ServerError(w, r, h.log, "Get strategies error:", err)
		return
	}
	list := make([]*goapi.Object, len(rows))
	for i, row := range rows {
		list[i] = serializeStrategy(row)
	}
	answer(w, r, http.StatusOK, withData{Success: true, Data: strategyList{Strategies: list, Total: len(rows)}})
}

type strategyList struct {
	Strategies []*goapi.Object `json:"strategies"`
	Total      int             `json:"total"`
}

type strategyAnswer struct {
	Strategy *goapi.Object `json:"strategy"`
}

// createStrategy answers POST /api/panel/strategies. An account whose
// device scope is limited binds a rule only to a device group open to it,
// and to no user group.
func (h *handlers) createStrategy(w http.ResponseWriter, r *http.Request) {
	payload, err := normalizeStrategyPayload(plainBody(r))
	if err == nil {
		err = fileNamesAllowed(r, nil, payload.Permissions)
	}
	if err == nil {
		err = h.ruleGroupInScope(r, payload.DeviceGroupGUID)
	}
	if err == nil {
		err = h.ruleUserGroupInScope(r, "", payload.UserGroupGUID)
	}
	var created *goapi.Object
	if err == nil {
		created, err = createStrategy(r.Context(), h.d.Store, payload)
	}
	var name string
	if err == nil {
		name, err = nameOf(created)
	}
	if err == nil {
		err = h.d.LogAction(r, "strategy_created", "Created strategy: "+name)
	}
	if err != nil {
		h.strategyFailure(w, r, "Create strategy error:", err)
		return
	}
	answer(w, r, http.StatusOK, withData{Success: true, Data: strategyAnswer{Strategy: serializeStrategy(created)}})
}

// nameOf is String(row.name), failing for a row that is not there.
func nameOf(row *goapi.Object) (string, error) {
	if row == nil {
		return "", errNoGroup
	}
	return text(row.Get("name"))
}

// updateStrategy answers PATCH /api/panel/strategies/{guid}: the body's
// fields over the stored rule. A field the body leaves out keeps its
// value; the stored switch is read as a boolean first (1 or 0 on SQLite).
// An account whose device scope is limited changes only a rule whose
// assignments and device group it may all see, binds it only to a device
// group open to it, and keeps its user group as it is.
func (h *handlers) updateStrategy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	guid, ok := strategyGUID(w, r)
	if !ok {
		return
	}
	existing, err := strategyByGUID(ctx, h.d.Store, guid)
	if err != nil {
		h.strategyFailure(w, r, "Update strategy error:", err)
		return
	}
	if existing == nil {
		kit.FailKey(w, r, http.StatusNotFound, "devices.strategy_not_found")
		return
	}
	merged := existing.Clone()
	stored := existing.Get("enabled")
	merged.Set("enabled", stored == true || stored == float64(1))
	body := plainBody(r)
	for _, key := range body.Keys() {
		merged.Set(key, body.Get(key))
	}
	err = h.ruleInScope(r, guid, existing)
	var payload strategyPayload
	if err == nil {
		payload, err = normalizeStrategyPayload(merged)
	}
	if err == nil {
		err = fileNamesAllowed(r, normalizeStrategyPermissions(existing.Get("permissions")), payload.Permissions)
	}
	if err == nil {
		err = h.ruleGroupInScope(r, payload.DeviceGroupGUID)
	}
	if err == nil {
		var stored string
		if stored, err = textOr(existing.Get("user_group_guid"), ""); err == nil {
			err = h.ruleUserGroupInScope(r, httpx.TrimJS(stored), payload.UserGroupGUID)
		}
	}
	var updated *goapi.Object
	if err == nil {
		updated, err = updateStrategy(ctx, h.d.Store, guid, payload)
	}
	var name string
	if err == nil {
		name, err = nameOf(updated)
	}
	if err == nil {
		err = h.d.LogAction(r, "strategy_updated", "Updated strategy: "+name)
	}
	if err != nil {
		h.strategyFailure(w, r, "Update strategy error:", err)
		return
	}
	answer(w, r, http.StatusOK, withData{Success: true, Data: strategyAnswer{Strategy: serializeStrategy(updated)}})
}

// strategy answers GET /api/panel/strategies/{guid}: the rule, from the
// server when the console has none, with its assignments. An account
// whose device scope is limited gets only the assignments it may see.
func (h *handlers) strategy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	guid, ok := strategyGUID(w, r)
	if !ok {
		return
	}
	strategy, err := strategyByGUID(ctx, h.d.Store, guid)
	if err != nil {
		kit.ServerError(w, r, h.log, "Get strategy detail error:", err)
		return
	}
	if strategy == nil {
		remote := h.api.GetStrategy(ctx, guid)
		if data, ok := remote.Get("data").(*goapi.Object); remote.Bool("success") && ok && data != nil && data.Bool("guid") {
			strategy = data
		}
	}
	if strategy == nil {
		kit.FailKey(w, r, http.StatusNotFound, "devices.strategy_not_found")
		return
	}
	refs, err := assignmentDisplayRefs(ctx, h.d.Store, guid)
	var scope *ruleScope
	if err == nil {
		scope, err = h.ruleScopeOf(r)
	}
	if err == nil {
		refs, _, err = h.visibleRefs(ctx, scope, refs)
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "Get strategy detail error:", err)
		return
	}
	out := serializeStrategy(strategy)
	for _, key := range refs.Keys() {
		out.Set(key, refs.Get(key))
	}
	answer(w, r, http.StatusOK, withData{Success: true, Data: strategyAnswer{Strategy: out}})
}

// targets are the peers, users and groups of an assignment body.
type targets struct {
	peers, users, groups any
}

func targetsOf(body *goapi.Object) targets {
	return targets{body.Get("peers"), body.Get("users"), body.Get("groups")}
}

// any reports body.peers?.length || body.users?.length ||
// body.groups?.length.
func (t targets) any() bool {
	for _, v := range []any{t.peers, t.users, t.groups} {
		if goapi.Truthy(goapi.Dig(lengthHolder(v), "length")) {
			return true
		}
	}
	return false
}

// lengthHolder is v as an object whose length the check reads: text and
// lists have one, an object may have its own.
func lengthHolder(v any) any {
	switch t := v.(type) {
	case string:
		return goapi.NewObject("length", float64(jsreq.Length(t)))
	case []any:
		return goapi.NewObject("length", float64(len(t)))
	}
	return v
}

// refs is for (const ref of v || []): the elements of a list, the
// characters of text, nothing for a falsy value. ok is false for anything
// else, which cannot be iterated.
func refs(v any) (items []any, ok bool) {
	if !goapi.Truthy(v) {
		return nil, true
	}
	return goapi.Items(v)
}

// refusal is an assignment its body or the rule cannot have: a list of
// references that is no list, a reference that is no text, is empty or
// names nothing, or a rule that is gone. It is answered with 400 and its
// text.
type refusal string

func (e refusal) Error() string { return string(e) }

// resolved are the stored keys of an assignment's targets.
type resolved struct {
	peers, users, groups []string
}

// errOutOfScope is an assignment that names a device or a device group
// the account may not see, or another account while the account's device
// scope is limited. It is answered with 403.
var errOutOfScope = errors.New("the assignment names a device, a device group or an account outside the account's scope")

// resolveAssignKeys turns the references of an assignment body into the
// keys the assignments are stored under. Every reference is checked, and
// then the account's scope over the devices, device groups and accounts
// named, before the first device or account gets a guid; the first bad
// one is the refusal.
func (h *handlers) resolveAssignKeys(r *http.Request, t targets) (resolved, error) {
	ctx := r.Context()
	if _, err := resolveRefs(ctx, h.d.Store, t, false); err != nil {
		return resolved{}, err
	}
	if err := h.assignmentInScope(r, t); err != nil {
		return resolved{}, err
	}
	return resolveRefs(ctx, h.d.Store, t, true)
}

// assignmentInScope returns errOutOfScope when an assignment, whose
// references were checked, names a device the account may not see (its
// device scope), a device group that is closed to it (the group's access
// list), or, while its device scope is limited, an account other than its
// own. The roles that see every device pass.
func (h *handlers) assignmentInScope(r *http.Request, t targets) error {
	ctx := r.Context()
	user := kit.User(r)
	if user == nil || access.IsAdminRole(user.Role) {
		return nil
	}
	peers, _ := refs(t.peers)
	ids := make([]string, 0, len(peers))
	for _, item := range peers {
		key, _ := item.(string)
		id, err := peerIDOfReference(ctx, h.d.Store, httpx.TrimJS(key))
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if ok, err := h.allInScope(r, ids); err != nil || !ok {
		if err == nil {
			err = errOutOfScope
		}
		return err
	}
	groups, _ := refs(t.groups)
	if len(groups) > 0 {
		accessUser := h.groups.UserAccessContext(ctx, user)
		for _, item := range groups {
			key, _ := item.(string)
			guid, err := resolveDeviceGroupAssignmentKey(ctx, h.d.Store, httpx.TrimJS(key), false)
			if err != nil {
				return err
			}
			group, err := h.groups.DeviceGroupByGUID(ctx, guid)
			if err != nil {
				return err
			}
			if group == nil || !access.GroupAllowedForUser(devicegroups.ScopeGroup(group), accessUser) {
				return errOutOfScope
			}
		}
	}
	return h.namesOnlyItself(r, t)
}

// namesOnlyItself returns errOutOfScope when the users list of an
// assignment names an account other than the caller's own while the
// caller's device scope is limited. A caller who sees every device names
// any account.
func (h *handlers) namesOnlyItself(r *http.Request, t targets) error {
	ctx := r.Context()
	users, _ := refs(t.users)
	if len(users) == 0 {
		return nil
	}
	scope, err := h.groups.DeviceScopeForUser(ctx, kit.User(r), nil)
	if err != nil || scope == nil {
		return err
	}
	self := kit.UserID(r)
	for _, item := range users {
		key, _ := item.(string)
		id, _, err := assignmentUser(ctx, h.d.Store, httpx.TrimJS(key))
		if err != nil {
			return err
		}
		if id != self {
			return errOutOfScope
		}
	}
	return nil
}

// resolveRefs resolves the references of the three lists in order. With
// write false it only checks them: a device or an account without a guid
// gets none, and its key is "".
func resolveRefs(ctx context.Context, db *store.DB, t targets, write bool) (resolved, error) {
	var out resolved
	steps := []struct {
		kind, list string
		refs       any
		resolve    func(context.Context, *store.DB, string, bool) (string, error)
		into       *[]string
	}{
		{"peer", "peers", t.peers, resolvePeerAssignmentKey, &out.peers},
		{"user", "users", t.users, resolveUserAssignmentKey, &out.users},
		{"device group", "groups", t.groups, resolveDeviceGroupAssignmentKey, &out.groups},
	}
	for _, step := range steps {
		items, ok := refs(step.refs)
		if !ok {
			return out, refusal(step.list + " must be a list")
		}
		for _, item := range items {
			key, isText := item.(string)
			if !isText {
				return out, refusal("invalid " + step.kind + " reference")
			}
			resolvedKey, err := step.resolve(ctx, db, httpx.TrimJS(key), write)
			if err != nil {
				return out, err
			}
			*step.into = append(*step.into, resolvedKey)
		}
	}
	return out, nil
}

// syncAssignToServer gives the server's copy the same assignment, with
// the references of the body; a failure is only logged.
func (h *handlers) syncAssignToServer(ctx context.Context, guid string, t targets) {
	payload := goapi.NewObject()
	if guid != "" {
		payload.Set("strategy", guid)
	}
	payload.Set("peers", goapi.Or(t.peers, []any{}))
	payload.Set("users", goapi.Or(t.users, []any{}))
	payload.Set("groups", goapi.Or(t.groups, []any{}))
	h.api.AssignStrategy(ctx, payload)
}

// assignStrategy answers POST /api/panel/strategies/{guid}/assign with
// {peers, users, groups}.
func (h *handlers) assignStrategy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	guid, ok := strategyGUID(w, r)
	if !ok {
		return
	}
	existing, err := strategyByGUID(ctx, h.d.Store, guid)
	if err != nil {
		h.assignFailure(w, r, "Assign strategy error:", err)
		return
	}
	if existing == nil {
		kit.FailKey(w, r, http.StatusNotFound, "devices.strategy_not_found")
		return
	}
	t := targetsOf(plainBody(r))
	if !t.any() {
		answer(w, r, http.StatusBadRequest, failure{Error: "At least one target is required"})
		return
	}
	keys, err := h.resolveAssignKeys(r, t)
	if err == nil {
		err = assign(ctx, h.d.Store, guid, keys)
	}
	var summary *goapi.Object
	if err == nil {
		h.syncAssignToServer(ctx, guid, t)
		summary, err = assignmentSummary(ctx, h.d.Store, guid)
	}
	var name string
	if err == nil {
		name, err = nameOf(existing)
	}
	if err == nil {
		err = h.d.LogAction(r, "strategy_assigned", "Assigned strategy: "+name)
	}
	if err != nil {
		h.assignFailure(w, r, "Assign strategy error:", err)
		return
	}
	answer(w, r, http.StatusOK, withData{Success: true, Data: summaryAnswer{Summary: summary}})
}

type summaryAnswer struct {
	Summary *goapi.Object `json:"summary"`
}

// assignFailure answers a failed assignment or removal: 403 for a device
// or device group outside the account's scope, 400 with the text of a
// refusal, 500 for anything else.
func (h *handlers) assignFailure(w http.ResponseWriter, r *http.Request, what string, err error) {
	if errors.Is(err, errOutOfScope) {
		kit.FailKey(w, r, http.StatusForbidden, "errors.forbidden")
		return
	}
	h.log.Error(what, err)
	var refused refusal
	if errors.As(err, &refused) {
		answer(w, r, http.StatusBadRequest, failure{Error: string(refused)})
		return
	}
	kit.FailKey(w, r, http.StatusInternalServerError, "errors.server_error")
}

// unassignStrategy answers POST /api/panel/strategies/unassign with
// {peers, users, groups}: their direct assignments are removed.
func (h *handlers) unassignStrategy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t := targetsOf(plainBody(r))
	if !t.any() {
		answer(w, r, http.StatusBadRequest, failure{Error: "At least one target is required"})
		return
	}
	keys, err := h.resolveAssignKeys(r, t)
	if err == nil {
		err = assign(ctx, h.d.Store, "", keys)
	}
	if err != nil {
		h.assignFailure(w, r, "Unassign strategy error:", err)
		return
	}
	h.syncAssignToServer(ctx, "", t)
	entry, details := h.unassignEntry(r, t)
	if err := h.d.LogAction(entry, "strategy_unassigned", details); err != nil {
		h.assignFailure(w, r, "Unassign strategy error:", err)
		return
	}
	answer(w, r, http.StatusOK, done{Success: true})
}

// unassignEntry is the audit entry of a removal: the devices by their id,
// the accounts and device groups as the request named them. The entry is
// about the device when it is the only target.
func (h *handlers) unassignEntry(r *http.Request, t targets) (*http.Request, string) {
	var names []string
	entry := r
	peers, _ := refs(t.peers)
	for _, item := range peers {
		key, _ := item.(string)
		id, err := peerIDOfReference(r.Context(), h.d.Store, httpx.TrimJS(key))
		if err != nil {
			id = httpx.TrimJS(key)
		}
		entry = kit.ForDevice(r, id)
		names = append(names, "device "+id)
	}
	for _, list := range []struct {
		word string
		refs any
	}{{"account", t.users}, {"device group", t.groups}} {
		items, _ := refs(list.refs)
		for _, item := range items {
			key, _ := item.(string)
			names = append(names, list.word+" "+httpx.TrimJS(key))
		}
	}
	if len(names) != 1 {
		entry = r
	}
	return entry, "Removed the strategy from " + strings.Join(names, ", ")
}

// deleteStrategy answers DELETE /api/panel/strategies/{guid}: the rule and
// its assignments go, and so does the server's copy. An account whose
// device scope is limited deletes only a rule whose assignments and
// device group it may all see.
func (h *handlers) deleteStrategy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	guid, ok := strategyGUID(w, r)
	if !ok {
		return
	}
	existing, err := strategyByGUID(ctx, h.d.Store, guid)
	if err != nil {
		kit.ServerError(w, r, h.log, "Delete strategy error:", err)
		return
	}
	if existing == nil {
		kit.FailKey(w, r, http.StatusNotFound, "devices.strategy_not_found")
		return
	}
	if err := h.ruleInScope(r, guid, existing); err != nil {
		h.strategyFailure(w, r, "Delete strategy error:", err)
		return
	}
	if err := deleteStrategy(ctx, h.d.Store, guid); err != nil {
		kit.ServerError(w, r, h.log, "Delete strategy error:", err)
		return
	}
	remote := h.api.DeleteStrategy(ctx, guid)
	if !remote.Bool("success") && !strings.Contains(strings.ToLower(jsreqText(remote.Get("error"))), "not found") {
		h.log.Warn("[strategies] Go delete failed:", jsreqText(remote.Get("error")))
	}
	name, err := nameOf(existing)
	if err == nil {
		err = h.d.LogAction(r, "strategy_deleted", "Deleted strategy: "+name)
	}
	if err != nil {
		kit.ServerError(w, r, h.log, "Delete strategy error:", err)
		return
	}
	answer(w, r, http.StatusOK, done{Success: true})
}

// ruleScope is what an account whose device scope is limited may see of a
// rule: the devices of its scope, its own account and the device groups
// open to it.
type ruleScope struct {
	devices  *access.DeviceScope
	username string
	user     *access.ScopeUser
}

// ruleScopeOf is the account's ruleScope, nil for an account that sees
// every device.
func (h *handlers) ruleScopeOf(r *http.Request) (*ruleScope, error) {
	ctx := r.Context()
	user := kit.User(r)
	if user == nil || access.IsAdminRole(user.Role) {
		return nil, nil
	}
	devices, err := h.groups.LimitedScope(ctx, user, func() []*goapi.Object {
		return h.backend.GetAllDevices(ctx, goapi.DeviceFilters{})
	})
	if err != nil || devices == nil {
		return nil, err
	}
	return &ruleScope{devices: devices, username: user.Username, user: h.groups.UserAccessContext(ctx, user)}, nil
}

// groupOpen reports whether the device group with the guid is open to the
// account; "" and a guid no group has are.
func (h *handlers) ruleGroupOpen(ctx context.Context, s *ruleScope, guid string) (bool, error) {
	if s == nil || guid == "" {
		return true, nil
	}
	group, err := h.groups.DeviceGroupByGUID(ctx, guid)
	if err != nil || group == nil {
		return err == nil, err
	}
	return access.GroupAllowedForUser(devicegroups.ScopeGroup(group), s.user), nil
}

// ruleGroupInScope returns errOutOfScope when the device group a rule is
// bound to is closed to an account whose device scope is limited.
func (h *handlers) ruleGroupInScope(r *http.Request, guid string) error {
	scope, err := h.ruleScopeOf(r)
	if err != nil {
		return err
	}
	open, err := h.ruleGroupOpen(r.Context(), scope, guid)
	if err == nil && !open {
		err = errOutOfScope
	}
	return err
}

// ruleUserGroupInScope returns errOutOfScope when an account whose device
// scope is limited binds a rule to another user group than the stored one,
// or clears it: a user group names other accounts, and such an account
// gives rules only to itself (A72). Keeping the stored user group passes.
func (h *handlers) ruleUserGroupInScope(r *http.Request, stored, next string) error {
	if stored == next {
		return nil
	}
	scope, err := h.ruleScopeOf(r)
	if err == nil && scope != nil {
		err = errOutOfScope
	}
	return err
}

// ruleInScope returns errOutOfScope when an account whose device scope is
// limited may not see all of the stored rule: its device group, or an
// assignment to a device, an account or a device group.
func (h *handlers) ruleInScope(r *http.Request, guid string, rule *goapi.Object) error {
	ctx := r.Context()
	scope, err := h.ruleScopeOf(r)
	if err != nil || scope == nil {
		return err
	}
	group, err := textOr(rule.Get("device_group_guid"), "")
	if err != nil {
		return err
	}
	open, err := h.ruleGroupOpen(ctx, scope, httpx.TrimJS(group))
	if err != nil {
		return err
	}
	if !open {
		return errOutOfScope
	}
	refs, err := assignmentDisplayRefs(ctx, h.d.Store, guid)
	if err != nil {
		return err
	}
	if _, hidden, err := h.visibleRefs(ctx, scope, refs); err != nil || hidden {
		if err == nil {
			err = errOutOfScope
		}
		return err
	}
	return nil
}

// visibleRefs leaves out of a rule's assignments (assignmentDisplayRefs)
// the devices outside the scope, the accounts other than the caller's own
// and the device groups closed to it, and counts what is left; hidden
// reports whether anything was left out. A nil scope keeps everything.
func (h *handlers) visibleRefs(ctx context.Context, s *ruleScope, refs *goapi.Object) (out *goapi.Object, hidden bool, err error) {
	if s == nil {
		return refs, false, nil
	}
	db := h.d.Store
	keep := func(list string, visible func(key string) (bool, error)) ([]any, error) {
		kept := []any{}
		items, _ := refs.Get(list).([]any)
		for _, item := range items {
			key, _ := item.(string)
			ok, err := visible(key)
			if err != nil {
				return nil, err
			}
			if ok {
				kept = append(kept, item)
			} else {
				hidden = true
			}
		}
		return kept, nil
	}
	peers, err := keep("peers", func(guid string) (bool, error) {
		id, err := lookupText(ctx, db, `SELECT id FROM peers WHERE guid = ? LIMIT 1`, guid)
		return err == nil && id != "" && s.devices.Has(id), err
	})
	if err != nil {
		return nil, false, fmt.Errorf("check the devices of a rule: %w", err)
	}
	users, err := keep("users", func(guid string) (bool, error) {
		name, err := lookupText(ctx, db, `SELECT username FROM users WHERE guid = ? LIMIT 1`, guid)
		return err == nil && name != "" && name == s.username, err
	})
	if err != nil {
		return nil, false, fmt.Errorf("check the accounts of a rule: %w", err)
	}
	groups, err := keep("groups", func(guid string) (bool, error) { return h.ruleGroupOpen(ctx, s, guid) })
	if err != nil {
		return nil, false, err
	}
	out = refs.Clone()
	out.Set("peer_count", float64(len(peers))).Set("user_count", float64(len(users))).Set("device_group_count", float64(len(groups)))
	out.Set("peers", peers).Set("users", users).Set("groups", groups).Set("group_guids", groups)
	ids, _ := refs.Get("peer_ids").([]any)
	shownIDs := []any{}
	for _, id := range ids {
		if text, _ := id.(string); s.devices.Has(text) {
			shownIDs = append(shownIDs, id)
		}
	}
	names, _ := refs.Get("user_names").([]any)
	shownNames := []any{}
	for _, name := range names {
		if name == s.username {
			shownNames = append(shownNames, name)
		}
	}
	out.Set("peer_ids", shownIDs).Set("user_names", shownNames)
	return out, hidden, nil
}

// jsreqText is String(v || ”) for a value of the server.
func jsreqText(v any) string {
	s, _ := textOr(v, "")
	return s
}

// randomUUID is a version 4 UUID as crypto.randomUUID writes it.
func randomUUID() (string, error) {
	id, err := uuid.NewRandom()
	return id.String(), err
}
