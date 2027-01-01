package rustdeskapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Access control strategies: a name, a user group and a device group, a
// switch and a permission object, assigned to devices, accounts and
// device groups by their guids.

type strategyItem struct {
	GUID            any  `json:"guid"`
	Name            any  `json:"name"`
	UserGroupGUID   any  `json:"user_group_guid"`
	DeviceGroupGUID any  `json:"device_group_guid"`
	Enabled         bool `json:"enabled"`
	Permissions     any  `json:"permissions"`
}

// switchedOn reads the stored switch of a strategy: 1 on SQLite, true on
// PostgreSQL.
func switchedOn(s *goapi.Object) bool {
	enabled := plain(col(s, "enabled"))
	return enabled == float64(1) || enabled == true
}

// mayReadStrategies reports whether the account of a token may read the
// strategies: device.view with the overrides of its role, as the console's
// strategy pages ask of a session. A pro account never may. false with
// answered when the permissions cannot be read and the request was
// answered with 500.
func (h *handlers) mayReadStrategies(w http.ResponseWriter, r *http.Request, user *tokenUser) (allowed, answered bool) {
	allowed, err := h.d.Access.RoleHasEffectivePermission(r.Context(), user.role(), "device.view")
	if err != nil {
		h.serverFailure(w, r, "Permission lookup failed:", err)
		return false, true
	}
	return allowed, false
}

// strategies answers GET /api/strategies with a bearer token: every
// strategy, or none for an account that may not read them.
func (h *handlers) strategies(w http.ResponseWriter, r *http.Request) {
	if allowed, answered := h.mayReadStrategies(w, r, authUser(r)); !allowed {
		if !answered {
			kit.JSON(w, r, http.StatusOK, listAnswer{Data: []any{}})
		}
		return
	}
	rows, err := h.store.allStrategies(r.Context())
	if err != nil {
		h.strategyLog.Error("Error:", err.Error())
		kit.JSON(w, r, http.StatusOK, listAnswer{Data: []any{}})
		return
	}
	list := make([]any, len(rows))
	for i, s := range rows {
		list[i] = strategyItem{
			GUID: col(s, "guid"), Name: col(s, "name"),
			UserGroupGUID: or(col(s, "user_group_guid"), ""), DeviceGroupGUID: or(col(s, "device_group_guid"), ""),
			Enabled: switchedOn(s), Permissions: or(col(s, "permissions"), goapi.NewObject()),
		}
	}
	kit.JSON(w, r, http.StatusOK, listAnswer{Data: list, Total: len(rows)})
}

// strategyFields reads the body of a strategy write.
func strategyFields(body middleware.JSONObject) strategyData {
	permissions := member(body, "permissions")
	switch permissions.(type) {
	case *goapi.Object, []any, nil:
	default:
		permissions = goapi.NewObject()
	}
	return strategyData{
		name:            sanitize(member(body, "name"), maxHostnameLen),
		userGroupGUID:   sanitize(or(member(body, "user_group_guid"), ""), 64),
		deviceGroupGUID: sanitize(or(member(body, "device_group_guid"), ""), 64),
		enabled:         jsbind.Of(body.Get("enabled")),
		permissions:     permissions,
	}
}

// saveStrategy answers POST /api/strategies: with a guid an update, else
// a new strategy; the answer is the strategy's row.
func (h *handlers) saveStrategy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body := kit.Body(r)
	name, isText := member(body, "name").(string)
	if !isText || httpx.JSLength(jsbind.Trim(name)) == 0 {
		kit.FailText(w, r, http.StatusBadRequest, "Strategy name is required")
		return
	}
	data := strategyFields(body)
	var row *goapi.Object
	var err error
	if guid := body.Get("guid"); guid.Truthy() {
		var key string
		if key, err = h.boundGUID(ctx, guid); err == nil {
			row, err = h.store.updateStrategy(ctx, key, data, false)
		}
		if err == nil && row == nil {
			kit.FailText(w, r, http.StatusNotFound, "Strategy not found")
			return
		}
	} else {
		row, err = h.store.createStrategy(ctx, data)
	}
	if err != nil {
		h.strategyLog.Error("Create/update error:", jsbind.Message(err))
		kit.FailText(w, r, http.StatusInternalServerError, msgServerError)
		return
	}
	kit.JSON(w, r, http.StatusOK, row)
}

type deletedAnswer struct {
	Status string `json:"status"`
	GUID   string `json:"guid"`
}

type statusAnswer struct {
	Status string `json:"status"`
}

// pathGUID is sanitizeStr(req.params.guid || ”, 64).
func pathGUID(r *http.Request) string { return sanitize(r.PathValue("guid"), 64) }

// deleteStrategy answers DELETE /api/strategies/:guid.
func (h *handlers) deleteStrategy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	guid := pathGUID(r)
	if guid == "" {
		kit.FailText(w, r, http.StatusBadRequest, "Strategy guid is required")
		return
	}
	existing, err := h.store.strategyByGUID(ctx, guid)
	if err == nil && existing == nil {
		kit.FailText(w, r, http.StatusNotFound, "Strategy not found")
		return
	}
	if err == nil {
		err = h.store.deleteStrategy(ctx, guid)
	}
	if err != nil {
		h.strategyLog.Error("Delete error:", jsbind.Message(err))
		kit.FailText(w, r, http.StatusInternalServerError, msgServerError)
		return
	}
	kit.JSON(w, r, http.StatusOK, deletedAnswer{Status: "deleted", GUID: guid})
}

// strategy answers GET /api/strategies/:guid with a bearer token: the
// strategy with what it is assigned to, of the devices only those the
// account may see. For an account that may not read strategies no
// strategy exists.
func (h *handlers) strategy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	guid := pathGUID(r)
	if guid == "" {
		kit.FailText(w, r, http.StatusBadRequest, "Strategy guid is required")
		return
	}
	user := authUser(r)
	allowed, answered := h.mayReadStrategies(w, r, user)
	if answered {
		return
	}
	s, err := h.store.strategyByGUID(ctx, guid)
	if err == nil && (s == nil || !allowed) {
		kit.FailText(w, r, http.StatusNotFound, "Strategy not found")
		return
	}
	var summary assignmentSummary
	if err == nil {
		summary, err = h.store.assignmentSummary(ctx, guid)
	}
	if err == nil {
		summary, err = h.visibleAssignments(ctx, user, summary)
	}
	if err != nil {
		h.strategyLog.Error("Get error:", jsbind.Message(err))
		kit.FailText(w, r, http.StatusInternalServerError, msgServerError)
		return
	}
	kit.JSON(w, r, http.StatusOK, goapi.NewObject(
		"guid", col(s, "guid"), "name", col(s, "name"),
		"user_group_guid", or(col(s, "user_group_guid"), ""), "device_group_guid", or(col(s, "device_group_guid"), ""),
		"enabled", switchedOn(s),
		"permissions", or(col(s, "permissions"), goapi.NewObject()),
		"peer_count", float64(summary.PeerCount), "user_count", float64(summary.UserCount), "device_group_count", float64(summary.DeviceGroupCount),
		"peers", summary.Peers, "users", summary.Users, "groups", summary.Groups,
	))
}

// visibleAssignments cuts the devices of an assignment summary to those
// the account may see; peer_count counts what is left.
func (h *handlers) visibleAssignments(ctx context.Context, user *tokenUser, summary assignmentSummary) (assignmentSummary, error) {
	_, limit := h.deviceLimit(ctx, user)
	if limit == nil || len(summary.Peers) == 0 {
		return summary, nil
	}
	ids, err := h.store.assignedPeerIDs(ctx, summary.Peers)
	if err != nil {
		return summary, err
	}
	kept := []string{}
	for _, key := range summary.Peers {
		if id, known := ids[key]; known && limit[id] {
			kept = append(kept, key)
		}
	}
	summary.Peers, summary.PeerCount = kept, len(kept)
	return summary, nil
}

// iterationError is the TypeError of for...of over a value that is no
// list or text.
func iterationError(v any) error {
	switch x := v.(type) {
	case float64:
		return assignError("number " + jsbind.NumberString(x) + " is not iterable (cannot read property Symbol(Symbol.iterator))")
	case bool:
		return assignError(fmt.Sprintf("boolean %t is not iterable (cannot read property Symbol(Symbol.iterator))", x))
	}
	return assignError("object is not iterable (cannot read property Symbol(Symbol.iterator))")
}

// refs is for (const ref of body[name] || []): the items of a list, the
// characters of a text; anything else throws.
func refs(body middleware.JSONObject, name string) ([]any, error) {
	v := or(member(body, name), []any{})
	if items, ok := goapi.Items(v); ok {
		return items, nil
	}
	return nil, iterationError(v)
}

// resolveRefs is resolveRustDeskStrategyRefs: the guids of the devices,
// accounts and device groups the body names, in that order; the first
// that cannot be resolved fails all.
func (h *handlers) resolveRefs(ctx context.Context, body middleware.JSONObject) (strategyTargets, error) {
	var targets strategyTargets
	resolve := func(name string, lookup func(ctx context.Context, ref string) (string, error), into *[]string) error {
		items, err := refs(body, name)
		if err != nil {
			return err
		}
		*into = []string{}
		for _, item := range items {
			text, err := str(or(item, ""))
			if err != nil {
				return assignError(err.Error())
			}
			key, err := lookup(ctx, text)
			if err != nil {
				return err
			}
			*into = append(*into, key)
		}
		return nil
	}
	if err := resolve("peers", h.store.resolvePeerAssignmentKey, &targets.peers); err != nil {
		return targets, err
	}
	if err := resolve("users", h.d.Authn.ResolveUserAssignmentKey, &targets.users); err != nil {
		return targets, err
	}
	if err := resolve("groups", h.d.DeviceGroups.ResolveDeviceGroupAssignmentKey, &targets.groups); err != nil {
		return targets, err
	}
	return targets, nil
}

// lengthOf is value?.length as a truthy test: the length of a list or a
// text, a member named length of an object.
func lengthOf(v any) bool {
	switch x := v.(type) {
	case []any:
		return len(x) > 0
	case string:
		return x != ""
	case *goapi.Object:
		return truthy(x.Get("length"))
	}
	return false
}

// assignError is a failed assignment the client may read about: a
// reference that names nothing, or a list of the wrong type.
type assignError string

func (e assignError) Error() string { return string(e) }

// assignmentText is the text a failed assignment answers with: the text of
// an assignError or of a reference to no account or device group, else
// "Assign failed", so no text of the database reaches the client.
func assignmentText(err error) string {
	var own assignError
	var user authn.AssignmentError
	var group devicegroups.ErrNotFound
	text := ""
	switch {
	case errors.As(err, &own):
		text = string(own)
	case errors.As(err, &user):
		text = user.Text
	case errors.As(err, &group):
		text = group.Text
	}
	if text == "" {
		return "Assign failed"
	}
	return text
}

// assignStrategy answers POST /api/strategies/assign. Every failure is a
// 400: a reference to nothing or a list of the wrong type with its text,
// anything else with "Assign failed".
func (h *handlers) assignStrategy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body := kit.Body(r)
	if !(lengthOf(member(body, "peers")) || lengthOf(member(body, "users")) || lengthOf(member(body, "groups"))) {
		kit.FailText(w, r, http.StatusBadRequest, "At least one target is required")
		return
	}
	strategy := sanitize(or(member(body, "strategy"), ""), 64)
	targets, err := h.resolveRefs(ctx, body)
	if err == nil {
		err = h.store.assignStrategy(ctx, strategy, targets)
	}
	if err != nil {
		h.strategyLog.Error("Assign error:", jsbind.Message(err))
		kit.FailText(w, r, http.StatusBadRequest, assignmentText(err))
		return
	}
	h.logAssignment(r, strategy, named(body, "peers", ""), append(named(body, "users", "account "), named(body, "groups", "device group ")...))
	kit.JSON(w, r, http.StatusOK, statusAnswer{Status: "ok"})
}

// logAssignment writes the audit entry of an assignment: the strategy the
// targets got, or with "" that they lost theirs. The devices are named by
// their id, whatever the request referred to them by, and the entry is
// about the device when it is the only target.
func (h *handlers) logAssignment(r *http.Request, strategy string, peers, others []string) {
	ctx := r.Context()
	targets := make([]string, 0, len(peers)+len(others))
	for _, ref := range peers {
		id, err := store.PeerOfReference(ctx, h.d.Store, ref)
		if err != nil || id == "" {
			id = ref
		}
		targets = append(targets, "device "+id)
		if len(peers) == 1 && len(others) == 0 {
			ctx = auditlog.ForDevice(ctx, id)
		}
	}
	names := strings.Join(append(targets, others...), ", ")
	action, details := "strategy_unassigned", "Removed the strategy from "+names
	if strategy != "" {
		action, details = "strategy_assigned", "Assigned strategy: "+strategy+" to "+names
	}
	if err := h.d.Audit.Write(ctx, authUser(r).id(), action, details, kit.ClientIP(r)); err != nil {
		h.strategyLog.Warn("Assignment not in the audit log:", err.Error())
	}
}

// named are the targets of a list of an assignment body as the request named
// them, each with kind in front, for the audit entry.
func named(body middleware.JSONObject, list, kind string) []string {
	var names []string
	items, _ := goapi.Items(member(body, list))
	for _, item := range items {
		names = append(names, kind+jsbind.Trim(strOr(item)))
	}
	return names
}

// strategyStatus answers PUT /api/strategies/:guid/status with the body
// {"enabled": true} or {"enabled": false}. A body without a boolean
// enabled is refused before the strategy is looked up.
func (h *handlers) strategyStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	guid := pathGUID(r)
	if guid == "" {
		kit.FailText(w, r, http.StatusBadRequest, "Strategy guid is required")
		return
	}
	enabled, ok := kit.Body(r).Get("enabled").Bool()
	if !ok {
		kit.FailText(w, r, http.StatusBadRequest, "enabled must be true or false")
		return
	}
	row, err := h.store.updateStrategy(ctx, guid, strategyData{enabled: jsbind.Bool(enabled)}, true)
	if err != nil {
		h.strategyLog.Error("Status error:", jsbind.Message(err))
		kit.FailText(w, r, http.StatusInternalServerError, msgServerError)
		return
	}
	if row == nil {
		kit.FailText(w, r, http.StatusNotFound, "strategy not found")
		return
	}
	kit.JSON(w, r, http.StatusOK, statusAnswer{Status: "ok"})
}
