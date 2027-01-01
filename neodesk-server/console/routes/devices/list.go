package devices

import (
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	fieldroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	wazuhroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/wazuh"
	"github.com/neodeskapp/neodesk/neodesk-server/console/sitedata"
	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/anylist"
	renamedfields "github.com/neodeskapp/neodesk/neodesk-server/renamed"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// sortFields are the fields the list may be ordered by.
var sortFields = map[string]bool{
	"last_online": true, "id": true, "hostname": true, "created_at": true,
	"os": true, "version": true, "username": true, "note": true,
}

// fieldSortPrefix starts a sort_by that orders the list by a device field:
// field.<key>.
const fieldSortPrefix = "field."

// list answers GET /api/devices: the devices of the server and the remote
// targets, with their folder and their device groups, those the account
// may see, filtered and ordered as the query says (search, status,
// has_notes, include_deleted, sort_by, sort_order; no pages). A parameter the
// query gives as a list or an object is ignored.
//
// Device fields (console/devicefields), for the fields the account sees:
// each device has "fields", its values by key (left out when the account
// sees no field; an organization's field without a value is null on the
// organization's devices). f (repeated, key:op:value) keeps the devices
// whose values meet every condition, and refuses a key the account
// doesn't see like one that doesn't exist (400 device_field_unknown_field).
// sort_by=field.<key> orders by the field's values, devices without one
// last; a key the account doesn't see is ignored like any unknown sort_by.
// The search also finds the values of text, long text and link fields.
// Remote targets have no fields and meet no field condition.
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	if refused := renamedfields.InQuery(renamedfields.DeviceList, r.URL.Query()); refused != "" {
		kit.Fail(w, r, http.StatusBadRequest, refused)
		return
	}
	ctx := r.Context()
	filters := goapi.DeviceFilters{SortBy: "last_online", SortOrder: "desc"}
	fieldSort := ""
	if s, ok := jsreq.Query(r, "sort_by").(string); ok && sortFields[s] {
		filters.SortBy = s
	} else if ok && strings.HasPrefix(s, fieldSortPrefix) && h.d.DeviceFields != nil {
		fieldSort = strings.TrimPrefix(s, fieldSortPrefix)
	}
	if order, ok := jsreq.Query(r, "sort_order").(string); ok {
		if lower := jsbind.ToLower(order); lower == "asc" || lower == "desc" {
			filters.SortOrder = lower
		}
	}
	filters.IncludeDeleted = jsreq.Query(r, "include_deleted") == "true"
	filters.Search, _ = jsreq.Query(r, "search").(string)
	filters.Status, _ = jsreq.Query(r, "status").(string)
	filters.HasNotes = jsreq.Query(r, "has_notes") == "true"

	fields := h.d.DeviceFields
	var viewer *devicefields.Viewer
	var conds []devicefields.Condition
	if fields != nil {
		viewer = fieldroutes.ViewerOf(h.d, r)
		var err error
		if conds, err = devicefields.ParseConditions(r.URL.Query()["f"]); err == nil && len(conds) > 0 {
			var all []*devicefields.Field
			if all, err = fields.Fields(ctx); err == nil {
				err = devicefields.Check(all, viewer, conds)
			}
		}
		if err != nil {
			fieldroutes.Refuse(h.d, w, r, err)
			return
		}
		if filters.Search != "" {
			found, err := fields.Search(ctx, viewer, filters.Search)
			if err != nil {
				h.serverError(w, r, "Get devices error:", err)
				return
			}
			filters.SearchAlso = func(device *goapi.Object) bool { return found(idText(device)) }
		}
	}

	devices, err := h.visible(r, h.backend.GetAllDevices(ctx, filters))
	if err != nil {
		h.serverError(w, r, "Get devices error:", err)
		return
	}
	var wazuhPresets presetAvailability
	if fields != nil {
		if devices, wazuhPresets, err = h.withFields(r, viewer, devices, conds, fieldSort, filters.SortOrder == "desc"); err != nil {
			fieldroutes.Refuse(h.d, w, r, err)
			return
		}
	}
	ids := make([]string, len(devices))
	for i, device := range devices {
		ids[i] = idText(device)
	}
	groups, err := h.groups.DeviceGroupsForPeers(ctx, ids)
	if err != nil {
		// The device list goes out with empty groups
		groups = nil
	}
	byFields := h.fieldMemberships(r, ids)
	for i, device := range devices {
		device.Set("groups", rowsOf(append(groups[ids[i]], byFields[ids[i]]...)))
	}
	// The site each device is at, on a server that has sites
	if find := h.d.Sites.Finder(); find != nil {
		for i, device := range devices {
			device.Set("site", siteValue(find(ids[i], device.Str("ip"))))
		}
	}
	// Each device's state in the Wazuh agent rollouts that select it, for
	// accounts that see devices' security data (the list's filter)
	rollout := false
	if h.d.Wazuh != nil && kit.HasPermission(r, "device.security_view") {
		// Only of the account's own devices: a rollout of another
		// organization's connection is that organization's
		own, connections, err := wazuhroutes.OwnDevices(h.d, r, ids, "device.security_view")
		if err != nil {
			h.serverError(w, r, "Get devices error:", err)
			return
		}
		states, err := h.d.Wazuh.DeviceRolloutStates(ctx, own, connections)
		if err != nil {
			h.serverError(w, r, "Get devices error:", err)
			return
		}
		for i, device := range devices {
			if st, ok := states[ids[i]]; ok {
				device.Set("wazuh_rollout_state", st.State)
				device.Set("wazuh_rollout_states", st.ByConnection)
				rollout = true
			}
		}
	}
	if newest := h.newestHeadless(); newest != "" {
		for _, device := range devices {
			markHeadlessOutdated(device, newest)
		}
	}
	answer(w, r, http.StatusOK, devicesAnswer{Success: true, Data: deviceList{Devices: devices, Total: len(devices), WazuhAgentPresets: wazuhPresets.agents,
		WazuhOutdatedPreset: wazuhPresets.outdated,
		WazuhCriticalPreset: wazuhPresets.critical, WazuhRollout: rollout}})
}

// newestHeadless is the version of the newest client release, "" when the
// console doesn't know it (no release cache, no internet, never asked).
func (h *handlers) newestHeadless() string {
	if h.d.Releases == nil {
		return ""
	}
	return h.d.Releases.NewestVersion()
}

// markHeadlessOutdated sets headless_outdated and headless_latest on a
// NeoDesk Headless device whose reported version is older than the newest
// release. A pre-release or a build newer than the release is not outdated.
func markHeadlessOutdated(device *goapi.Object, newest string) {
	if newest == "" || !strings.EqualFold(strings.TrimSpace(device.Str("device_type")), "neodesk-headless") {
		return
	}
	v := strings.TrimSpace(device.Str("version"))
	if v != "" && updater.CompareVersions(v, newest) < 0 {
		device.Set("headless_outdated", true).Set("headless_latest", newest)
	}
}

// dropDoneUpdate takes out of a NeoDesk Headless device's telemetry the word
// of an update that did not go through, once the device runs that version or a
// newer one: somebody installed it by hand, and the device keeps its last word.
func dropDoneUpdate(device *goapi.Object) {
	telemetry, _ := device.Get("telemetry").(*goapi.Object)
	update, _ := telemetry.Get("headless_update").(*goapi.Object)
	switch update.Str("state") {
	case "failed", "rolled_back", "cannot_update":
	default:
		return
	}
	about, runs := update.Str("version"), strings.TrimSpace(device.Str("version"))
	if about != "" && runs != "" && updater.CompareVersions(runs, about) >= 0 {
		telemetry.Delete("headless_update")
	}
}

// withFields keeps the devices whose field values meet conds, gives each
// its values ("fields", when the viewer sees any field) and orders them by
// the field sortKey when it names one the viewer sees.
func (h *handlers) withFields(r *http.Request, v *devicefields.Viewer, devices []*goapi.Object, conds []devicefields.Condition, sortKey string, descending bool) ([]*goapi.Object, presetAvailability, error) {
	ctx := r.Context()
	byID := make(map[string]*goapi.Object, len(devices))
	ids := make([]string, 0, len(devices))
	for _, device := range devices {
		id := idText(device)
		byID[id] = device
		if !devicefields.Fieldless(id) {
			ids = append(ids, id)
		}
	}
	if len(conds) > 0 {
		kept, err := h.d.DeviceFields.Match(ctx, v, conds, ids)
		if err != nil {
			return nil, presetAvailability{}, err
		}
		ids = kept
		devices = make([]*goapi.Object, len(ids))
		for i, id := range ids {
			devices[i] = byID[id]
		}
	}
	values, visible, err := h.d.DeviceFields.ListValues(ctx, v, ids)
	if err != nil {
		return nil, presetAvailability{}, err
	}
	if len(visible) == 0 {
		return devices, presetAvailability{}, nil
	}
	for _, device := range devices {
		m := values[idText(device)]
		if m == nil {
			m = map[string]any{}
		}
		device.Set("fields", m)
	}
	var presets presetAvailability
	if h.d.Wazuh != nil {
		presets, err = h.wazuhPresets(r, visible, devices, ids)
		if err != nil {
			return nil, presetAvailability{}, err
		}
	}

	f := devicefields.ByKey(visible, sortKey)
	if sortKey == "" || f == nil {
		return devices, presets, nil
	}
	order := make([]string, len(devices))
	for i, device := range devices {
		order[i] = idText(device)
	}
	f.SortByValue(order, values, descending)
	sorted := make([]*goapi.Object, len(order))
	for i, id := range order {
		sorted[i] = byID[id]
	}
	return sorted, presets, nil
}

type presetAvailability struct {
	agents, outdated, critical bool
}

// wazuhPresets projects shortcuts from stored values of active kept fields.
func (h *handlers) wazuhPresets(r *http.Request, visible []*devicefields.Field, devices []*goapi.Object, ids []string) (presetAvailability, error) {
	ctx := r.Context()
	fields, err := h.d.Wazuh.ActivePresetFields(ctx, visible, kit.HasPermission(r, "device.security_view"))
	if err != nil || len(fields) == 0 {
		return presetAvailability{}, err
	}
	stored, err := h.d.DeviceFields.StoredValues(ctx, fields, ids)
	if err != nil {
		return presetAvailability{}, err
	}
	var available presetAvailability
	defs := make(map[int64]*devicefields.Field, len(fields))
	for _, field := range fields {
		defs[field.ID] = field
		available.agents = available.agents || field.Key == wazuh.FieldAgent
		available.outdated = available.outdated || field.Key == wazuh.FieldAgentOutdated
		available.critical = available.critical || field.Key == wazuh.FieldCriticalVulnerabilities
	}
	for _, d := range devices {
		if d.Bool("soft_deleted") {
			continue
		}
		seen := map[string]bool{}
		for fieldID, value := range stored[idText(d)] {
			var match string
			field := defs[fieldID]
			parsed := field.Value(value.Value)
			if field.Key == wazuh.FieldCriticalVulnerabilities {
				if number, ok := parsed.(float64); ok && number > 0 {
					seen["critical"] = true
				}
				continue
			}
			if field.Key == wazuh.FieldAgentOutdated {
				seen["outdated"] = seen["outdated"] || parsed == true
				continue
			}
			switch parsed {
			case "No agent":
				match = "no_agent"
			case "Disconnected":
				match = "disconnected"
			}
			if match != "" {
				seen[match] = true
			}
		}
		var matches []string
		for _, preset := range []string{"no_agent", "disconnected", "outdated", "critical"} {
			if seen[preset] {
				matches = append(matches, preset)
			}
		}
		if len(matches) > 0 {
			d.Set("wazuh_agent_presets", matches)
		}
	}
	return available, nil
}

type devicesAnswer struct {
	Success bool       `json:"success"`
	Data    deviceList `json:"data"`
}

type deviceList struct {
	Devices             []*goapi.Object `json:"devices"`
	Total               int             `json:"total"`
	WazuhAgentPresets   bool            `json:"wazuh_agent_presets,omitempty"`
	WazuhOutdatedPreset bool            `json:"wazuh_outdated_preset,omitempty"`
	WazuhCriticalPreset bool            `json:"wazuh_critical_preset,omitempty"`
	// WazuhRollout: some device carries wazuh_rollout_state
	WazuhRollout bool `json:"wazuh_rollout,omitempty"`
}

// rowsOf is a list of rows as a JSON list, never null.
func rowsOf(rows []*goapi.Object) []any {
	return anylist.Of(rows)
}

// visible keeps the devices the account may see.
func (h *handlers) visible(r *http.Request, devices []*goapi.Object) ([]*goapi.Object, error) {
	scope, err := h.groups.DeviceScopeForUser(r.Context(), kit.User(r), devices)
	if err != nil {
		return nil, err
	}
	return access.FilterByScope(devices, scope, idText), nil
}

// visibleDevices is every device the account may see, unfiltered and in
// the default order (getVisibleDevicesForRequest).
func (h *handlers) visibleDevices(r *http.Request) ([]*goapi.Object, error) {
	return h.visible(r, h.backend.GetAllDevices(r.Context(), goapi.DeviceFilters{}))
}

// inScope answers 403 and reports false when the account may not see the
// device (rejectIfDeviceOutOfScope). err is a failure of the check, which
// the caller answers as its own.
func (h *handlers) inScope(w http.ResponseWriter, r *http.Request, device *goapi.Object) (bool, error) {
	ok, err := h.groups.UserCanAccessDevice(r.Context(), kit.User(r), device)
	if err != nil {
		return false, err
	}
	if !ok {
		fail(w, r, http.StatusForbidden, "errors.forbidden")
	}
	return ok, nil
}

// allInScope reports whether the account may see every device of ids.
// Each is looked up with the deleted ones; a device the device layer does
// not know is checked by its id alone, and a lookup that fails is an
// error. The roles that see every device pass without a lookup.
func (h *handlers) allInScope(r *http.Request, ids []string) (bool, error) {
	ctx := r.Context()
	user := kit.User(r)
	if len(ids) == 0 || user == nil || access.IsAdminRole(user.Role) {
		return true, nil
	}
	devices := make([]*goapi.Object, len(ids))
	for i, id := range ids {
		device, err := h.backend.FindDevice(ctx, id)
		if err != nil {
			return false, err
		}
		if device == nil {
			device = goapi.NewObject("id", id)
		}
		devices[i] = device
	}
	scope, err := h.groups.DeviceScopeForUser(ctx, user, devices)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if !scope.Has(id) {
			return false, nil
		}
	}
	return true, nil
}

// found looks the device of the path up and answers 404 or 403 when it
// is none or one the account may not see. ok is false when it answered;
// what names the route in the log of a failure.
func (h *handlers) found(w http.ResponseWriter, r *http.Request, what string) (*goapi.Object, bool) {
	return h.foundOr(w, r, func(err error) { h.serverError(w, r, what, err) })
}

// foundOr is found for a route whose failures answer otherwise: onError
// answers a failure of the scope check.
func (h *handlers) foundOr(w http.ResponseWriter, r *http.Request, onError func(err error)) (*goapi.Object, bool) {
	device := h.backend.GetDeviceByID(r.Context(), r.PathValue("id"), false)
	if device == nil {
		fail(w, r, http.StatusNotFound, "devices.not_found")
		return nil, false
	}
	ok, err := h.inScope(w, r, device)
	if err != nil {
		onError(err)
		return nil, false
	}
	return device, ok
}

// device answers GET /api/devices/{id}: the device, also a deleted one,
// with its system information, the latest metrics and a day of them, its
// telemetry and connection mode, who banned it, and its device groups.
func (h *handlers) device(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	device := h.backend.GetDeviceByID(ctx, id, false)
	if device == nil {
		device = h.backend.GetDeviceByID(ctx, id, true)
	}
	if device == nil {
		fail(w, r, http.StatusNotFound, "devices.not_found")
		return
	}
	if ok, err := h.inScope(w, r, device); err != nil || !ok {
		if err != nil {
			h.serverError(w, r, "Get device error:", err)
		}
		return
	}

	if h.d.Wazuh != nil && !devicefields.Fieldless(id) && !device.Bool("soft_deleted") && kit.HasPermission(r, "device.security_view") {
		if enabled, err := h.d.Wazuh.DeviceAgentSync(ctx, id); err == nil && enabled {
			device.Set("agent_sync_enabled", true)
		}
	}

	// The server keeps the device's basics; they stand in for system
	// information the console has no row of
	basics := func() {
		if !device.Bool("hostname") && !device.Bool("platform") && !device.Bool("version") {
			return
		}
		device.Set("sysinfo", goapi.NewObject(
			"hostname", or(device.Get("hostname"), ""),
			"platform", or(device.Get("platform"), or(device.Get("os"), "")),
			"os_full", or(device.Get("os"), or(device.Get("platform"), "")),
			"version", or(device.Get("version"), ""),
		))
	}
	if row, err := sysinfo(ctx, h.d.Store, id); err != nil || row == nil {
		basics()
	} else {
		device.Set("sysinfo", row)
	}

	if latest, err := metrics(ctx, h.d.Store, id, 1); err == nil && len(latest) > 0 {
		m := latest[0]
		device.Set("metrics", goapi.NewObject(
			"cpu_percent", m.CPU, "memory_percent", m.Memory, "disk_percent", m.Disk, "updated_at", m.CreatedAt,
		))
	}
	// 48 samples: a day of console heartbeats at one every 30 minutes, or
	// about an hour of a NeoDesk client's telemetry
	if history, err := metrics(ctx, h.d.Store, id, 48); err == nil && len(history) > 0 {
		list := make([]any, len(history))
		for i, m := range history {
			sample := goapi.NewObject("cpu_percent", m.CPU, "memory_percent", m.Memory, "disk_percent", m.Disk, "at", m.CreatedAt)
			if m.NetRx.Valid || m.NetTx.Valid {
				sample.Set("received_bps", m.NetRx).Set("transmitted_bps", m.NetTx)
			}
			list[i] = sample
		}
		device.Set("metrics_history", list)
	}

	if telemetry := h.api.GetPeerTelemetry(ctx, id); telemetry.Bool("success") && telemetry.Bool("data") {
		device.Set("telemetry", telemetry.Get("data"))
		dropDoneUpdate(device)
	}
	if mode := h.api.GetConnectionMode(ctx, id); mode.Bool("success") && mode.Bool("data") {
		device.Set("connection_mode", spread(mode.Get("data")).Set("can_change", kit.HasPermission(r, "device.connection_mode")))
	}

	// Who banned it: the console's own audit entry of the ban, if it fits
	// the time the server reports (a ban made elsewhere has no one here)
	if device.Bool("banned") {
		entry, err := latestAuditEntry(ctx, h.d.Store, "device_banned", "Device "+idText(device)+" banned")
		if err == nil && entry != nil && entry.Username.Valid && entry.Username.String != "" && auditEntryMatchesBan(entryTime(entry), device.Get("banned_at")) {
			device.Set("banned_by", entry.Username.String)
			if !device.Bool("banned_at") {
				device.Set("banned_at", entryTime(entry))
			}
		}
	}

	if groups, err := h.groups.DeviceGroupsForPeer(ctx, id); err == nil {
		if groups = append(groups, h.fieldMemberships(r, []string{id})[id]...); len(groups) > 0 {
			device.Set("groups", rowsOf(groups))
		}
	}
	// Its site and site pin, on a server that has sites
	if h.d.Sites.Finder() != nil {
		folder := int64(0)
		if n := jsreq.Number(device.Get("folder_id")); n > 0 && n <= math.MaxInt32 {
			folder = int64(n)
		}
		p := h.d.Sites.PlacementOf(id, device.Str("ip"), folder)
		device.Set("site", siteValue(p.Site))
		device.Set("site_pin", siteValue(p.Pin))
		device.Set("site_source", p.Source)
		// Its organizations, whose sites alone take its pin
		device.Set("site_org", p.Orgs[0])
		device.Set("site_orgs", p.Orgs)
		// The relay node it comes through, at a site without internet access
		device.Set("via_node", siteValue(p.ViaNode))
	}
	markHeadlessOutdated(device, h.newestHeadless())
	answer(w, r, http.StatusOK, withData{Success: true, Data: device})
}

// entryTime is the created_at of an audit entry as a value: null, or the
// time as the database's driver handed it over.
func entryTime(e *auditEntry) any {
	if e.CreatedAt.IsNull() {
		return nil
	}
	return e.CreatedAt
}

// viaAPI answers a call into the API server the way the availability
// and session routes do: 502 with its error when it failed, else its data
// (or the whole result when the data is empty).
func viaAPI(w http.ResponseWriter, r *http.Request, result *goapi.Object) {
	if result.Get("success") == false {
		answer(w, r, http.StatusBadGateway, failure{Error: or(result.Get("error"), kit.T(r, "errors.server_error", nil))})
		return
	}
	answer(w, r, http.StatusOK, withData{Success: true, Data: or(result.Get("data"), result)})
}

// availability answers GET /api/devices/{id}/availability?day=&from=&to=
// or ?day=&tz_offset_minutes=: the online and offline changes the server
// saw on one day. from and to are the day's start and end. Without them
// and without tz_offset_minutes it is a day in the server's time zone, and
// its offset from UTC is sent as Date.getTimezoneOffset gives it.
func (h *handlers) availability(w http.ResponseWriter, r *http.Request) {
	if refused := renamedfields.InQuery(renamedfields.Availability, r.URL.Query()); refused != "" {
		kit.Fail(w, r, http.StatusBadRequest, refused)
		return
	}
	if _, ok := h.found(w, r, "Get device availability error:"); !ok {
		return
	}
	var day any
	if s, ok := jsreq.Query(r, "day").(string); ok && s != "" {
		day = s
	}
	var opts []goapi.CallOption
	bounds := func(from, to string) {
		opts = append(opts, goapi.Query("from", from), goapi.Query("to", to))
	}
	from, _ := jsreq.Query(r, "from").(string)
	to, _ := jsreq.Query(r, "to").(string)
	if from != "" || to != "" {
		bounds(from, to)
	}
	tzOffset := jsreq.Query(r, "tz_offset_minutes")
	if tzOffset == nil {
		start := time.Now().In(serverzone.Location())
		text, _ := day.(string)
		if at, err := time.ParseInLocation(time.DateOnly, text, serverzone.Location()); err == nil {
			start = at
			// A day the clocks change on
			if end := at.AddDate(0, 0, 1); opts == nil && end.Sub(at) != 24*time.Hour {
				bounds(httpx.ISOTime(at), httpx.ISOTime(end))
			}
		}
		_, seconds := start.Zone()
		tzOffset = float64(-seconds / 60)
	}
	viaAPI(w, r, h.api.GetPeerAvailability(r.Context(), r.PathValue("id"), day, tzOffset, opts...))
}

// connectionSessions answers GET /api/devices/{id}/connection-sessions?limit=:
// the remote sessions the server saw. limit is parseInt of the query, held
// to 1 to 200, and 50 when it is no number.
func (h *handlers) connectionSessions(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.found(w, r, "Get device connection sessions error:"); !ok {
		return
	}
	limit := float64(50)
	if n, ok := jsreq.ParseInt(jsreq.Query(r, "limit"), 10); ok && !math.IsInf(n, 0) {
		limit = math.Min(math.Max(n, 1), 200)
	}
	result := h.api.GetPeerConnectionSessions(r.Context(), r.PathValue("id"), limit)
	withRelays(result, h.d.Sites)
	viaAPI(w, r, result)
}

// siteValue is a site in a device answer: {id, name}, or null.
func siteValue(site *sitedata.SiteRef) any {
	if site == nil {
		return nil
	}
	return goapi.NewObject("id", site.ID, "name", site.Name)
}

// withRelays gives each session of a connection session answer "relay":
// how it was relayed, {kind, nodes?}, read from its relay_via ("direct",
// "central", "lan", or the relay nodes by name). A session the server
// recorded no relay for gets none.
func withRelays(result *goapi.Object, data *sitedata.Service) {
	if result == nil || result.Get("success") == false {
		return
	}
	holder := result
	if inner, ok := result.Get("data").(*goapi.Object); ok {
		holder = inner
	}
	list, _ := holder.Get("sessions").([]any)
	var names sitedata.NodeNames
	for _, item := range list {
		session, ok := item.(*goapi.Object)
		if !ok {
			continue
		}
		via := session.Str("relay_via")
		if via == "" {
			continue
		}
		if names == nil {
			names = data.NodeNames()
		}
		relay := sitedata.RelayOf(via, names)
		if relay.Kind == "" {
			continue
		}
		value := goapi.NewObject("kind", relay.Kind)
		if len(relay.Nodes) > 0 {
			nodes := make([]any, len(relay.Nodes))
			for i, n := range relay.Nodes {
				nodes[i] = goapi.NewObject("id", n.ID, "name", n.Name)
			}
			value.Set("nodes", nodes)
		}
		session.Set("relay", value)
	}
}

// refreshTelemetry answers POST /api/devices/{id}/telemetry/refresh: the
// server queues a hardware inventory on the device. 202 with what it
// said, 502 when it refused.
func (h *handlers) refreshTelemetry(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.found(w, r, "Queue hardware refresh error:"); !ok {
		return
	}
	result := h.api.RefreshPeerHardware(r.Context(), r.PathValue("id"))
	status := http.StatusAccepted
	if result.Get("success") == false {
		status = http.StatusBadGateway
	}
	answer(w, r, status, result)
}

// telemetryCommand answers POST /api/devices/{id}/telemetry/command with
// {command, args}: the server queues an allowed command for the device's
// next heartbeat. 202, or 400 when the server refused.
func (h *handlers) telemetryCommand(w http.ResponseWriter, r *http.Request) {
	device, ok := h.found(w, r, "Queue telemetry command error:")
	if !ok {
		return
	}
	command, _ := value(r, "command").(string)
	// A command is one of the agent's tools: it needs that tool's
	// permission and client feature, and one the console does not know is
	// not sent (telemetryTools)
	tool, known := telemetryTools[command]
	if !known {
		answer(w, r, http.StatusBadRequest, goapi.NewObject("success", false, "error", "command_not_allowed"))
		return
	}
	if !h.mayUse(w, r, tool) {
		return
	}
	// A blocked device's files aren't browsed or read; service control and
	// ending a process stay open, they are repair. The API refuses them too,
	// for every caller; the console answers first, since an API refusal
	// comes back to it without its status
	if tool == filesTool && sessionsBlocked(w, r, device) {
		return
	}
	var args any = goapi.NewObject()
	switch a := value(r, "args").(type) {
	case *goapi.Object, []any:
		if a != nil {
			args = a
		}
	}
	result := h.api.QueuePeerTelemetryCommand(r.Context(), r.PathValue("id"), command, args)
	status := http.StatusAccepted
	if result.Get("success") == false {
		status = http.StatusBadRequest
	}
	answer(w, r, status, result)
}
