package wazuh

// The alerts NeoDesk reads from a connection's indexer (B3).
//
//	GET    /api/integrations/wazuh/connections/{id}/alert-import       the import's settings and the poller's state
//	PATCH  /api/integrations/wazuh/connections/{id}/alert-import       {enabled, min_level, keep_days, backfill_hours, reach_minutes}
//	POST   /api/integrations/wazuh/connections/{id}/alert-import/poll  run a poll now
//	GET    /api/integrations/wazuh/alerts                               ?connection_id=&device_id=&min_level=&rule_id=&group=&from=&to=&about_neodesk=&linked=&offset=&limit=
//	GET    /api/devices/{id}/wazuh/alerts                               ?connection_id=&min_level=&from=&to=&about_neodesk=&offset=&limit=
//	GET    /api/integrations/wazuh/alert-levels                         counts by level band of the devices the account may see
//
// What the reader covers: its own manager's alerts (or its cluster's)
// from the switch-on (or up to a day before it) up to now, and every
// alert the indexer takes in up to the reach (60 minutes unless set, at
// most a day) after its own time, read by the first sweep that starts
// after it arrived. An alert that reaches the indexer later than that is
// missed.
//
// Who sees what: the routes under the connection and the list of all
// imported alerts need server.config, like every connection route; that
// list holds the alerts of agents linked to no device too. The device's
// own route needs device.security_view and sits behind the device scope
// check: an account sees the alerts of the devices it may see, nothing
// of other devices and nothing of unlinked agents. The counts by level
// band need device.security_view too and count only the devices the
// account may see. Both lists hide a row
// of an organization's connection whose device is no longer in that
// organization (W60); a connection of the server follows the device.

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

func registerAlerts(d *kit.Deps, h *handlers) {
	r := d.Router
	perm := d.RequireAnyPermission(Permission, ManagePermission)
	const base = "/api/integrations/wazuh/connections/{id}/alert-import"
	r.Get(base, h.alertImport, d.RequireAuth, perm)
	r.Patch(base, h.updateAlertImport, d.RequireAuth, perm)
	r.Post(base+"/poll", h.pollAlerts, d.RequireAuth, perm)
	r.Get("/api/integrations/wazuh/alerts", h.alerts, d.RequireAuth, perm)
	r.Get("/api/devices/{id}/wazuh/alerts", h.deviceAlerts, d.RequireAuth, d.RequirePermission(SecurityViewPermission))
	r.Get("/api/integrations/wazuh/alert-levels", h.alertLevels, d.RequireAuth, d.RequirePermission(SecurityViewPermission))
}

func (h *handlers) alertImport(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	st, err := s.AlertImportOf(r.Context(), c)
	if h.refused(w, r, err) {
		return
	}
	st.LastError, st.Reason = sharedText(r, st.LastError), sharedText(r, st.Reason)
	kit.OK(w, r, st)
}

func (h *handlers) updateAlertImport(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	var in core.AlertImportInput
	if !h.body(w, r, &in) {
		return
	}
	after, changed, err := s.UpdateAlertImport(r.Context(), c.ID, in)
	if h.refused(w, r, err) {
		return
	}
	st, err := s.AlertImportOf(r.Context(), after)
	if h.refused(w, r, err) {
		return
	}
	if len(changed) > 0 {
		_ = h.d.LogAction(withConnRefs(r, c, ""), "wazuh_alert_import_changed", fmt.Sprintf("%s: changed %s; import %s, from level %d, kept %d days, backfill %d hours, reach %d minutes",
			core.Label(c), strings.Join(changed, ", "), onOff(st.Enabled), st.MinLevel, st.KeepDays, st.BackfillHours, st.ReachMinutes))
	}
	kit.OK(w, r, st)
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func (h *handlers) pollAlerts(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	res, err := s.PollAlertsNow(r.Context(), c.ID)
	if errors.Is(err, core.ErrAlertsOff) {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.wazuh_sync_off", nil), "alerts_off")
		return
	}
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, res)
}

// alertFilter reads the filters both lists share; ok is false after a
// refusal was answered.
func (h *handlers) alertFilter(w http.ResponseWriter, r *http.Request) (core.AlertFilter, bool) {
	q := r.URL.Query()
	f := core.AlertFilter{AboutNeoDesk: q.Get("about_neodesk"), Linked: q.Get("linked")}
	var ok bool
	if f.MinLevel, ok = queryInt(r, "min_level", 0, 0, 16); !ok {
		h.badQuery(w, r, "min_level")
		return f, false
	}
	if f.Offset, ok = queryInt(r, "offset", 0, 0, 1<<30); !ok {
		h.badQuery(w, r, "offset")
		return f, false
	}
	if f.Limit, ok = queryInt(r, "limit", 50, 1, core.MaxAlertList); !ok {
		h.badQuery(w, r, "limit")
		return f, false
	}
	for name, v := range map[string]string{"about_neodesk": f.AboutNeoDesk, "linked": f.Linked} {
		if !slices.Contains([]string{"", "yes", "no"}, v) {
			h.badQuery(w, r, name)
			return f, false
		}
	}
	for name, dst := range map[string]*int64{"from": &f.FromMS, "to": &f.ToMS} {
		raw := q.Get(name)
		if raw == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			h.badQuery(w, r, name)
			return f, false
		}
		*dst = t.UnixMilli()
	}
	return f, true
}

func (h *handlers) alerts(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	f, ok := h.alertFilter(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f.ConnectionID, f.DeviceID, f.RuleID, f.Group = q.Get("connection_id"), q.Get("device_id"), q.Get("rule_id"), q.Get("group")
	if len(f.ConnectionID) > 100 {
		h.badQuery(w, r, "connection_id")
		return
	}
	if f.DeviceID != "" && !core.DeviceIDPattern.MatchString(f.DeviceID) {
		h.badQuery(w, r, "device_id")
		return
	}
	if f.RuleID != "" {
		if _, err := strconv.Atoi(f.RuleID); err != nil || len(f.RuleID) > 9 {
			h.badQuery(w, r, "rule_id")
			return
		}
	}
	if f.Group != "" && !core.WazuhNamePattern.MatchString(f.Group) {
		h.badQuery(w, r, "group")
		return
	}
	if f.Connections, ok = h.usableConnections(w, r, Permission); !ok {
		return
	}
	scope, err := h.deviceScope(r)
	if h.refused(w, r, err) {
		return
	}
	f.Devices = devicesOf(scope)
	list, err := s.Alerts(r.Context(), f)
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, list)
}

// usableConnections lists the connections the account may use with the
// permission, nil for a server-wide account (every one); false when it
// answered.
func (h *handlers) usableConnections(w http.ResponseWriter, r *http.Request, permission string) ([]string, bool) {
	x, ok := h.reach(w, r)
	if !ok {
		return nil, false
	}
	out, err := x.readable(r.Context(), permission, false)
	if h.refused(w, r, err) {
		return nil, false
	}
	return out, true
}

// deviceAlerts answers the imported alerts of one device. The device
// scope check in front of every /api/devices/{id} route refuses a device
// the account may not see; it is checked here again.
func (h *handlers) deviceAlerts(w http.ResponseWriter, r *http.Request) {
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
	f, ok := h.alertFilter(w, r)
	if !ok {
		return
	}
	f.DeviceID, f.Linked = id, ""
	f.ConnectionID = r.URL.Query().Get("connection_id")
	if len(f.ConnectionID) > 100 {
		h.badQuery(w, r, "connection_id")
		return
	}
	// Rows of the connections the account may see, and on its own device
	// those of the server's connections too, named only where it may see
	// the connection
	x, ok := h.reach(w, r)
	if !ok {
		return
	}
	theirs, err := x.Device(ctx, id, SecurityViewPermission)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if f.Connections, err = x.readable(ctx, SecurityViewPermission, theirs); h.refused(w, r, err) {
		return
	}
	list, err := s.Alerts(ctx, f)
	if h.refused(w, r, err) {
		return
	}
	rows, err := h.deviceRows(r, id, SecurityViewPermission)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	for i := range list.Alerts {
		if named, _ := rows(list.Alerts[i].ConnectionID); !named {
			list.Alerts[i].ConnectionName, list.Alerts[i].ConnectionID, list.Alerts[i].DashboardURL = "", "", ""
		}
	}
	kit.OK(w, r, list)
}

// reachedDevices narrows the account's device scope to the devices that
// are the account's (Reach.Device): limited is false for every device.
// connections are the connections whose rows it reads there, nil for
// every one.
func (h *handlers) reachedDevices(r *http.Request, scope *access.DeviceScope, permission string) (ids []string, limited bool, connections []string, err error) {
	x, err := ReachOf(h.d, r)
	if err != nil {
		return nil, false, nil, err
	}
	if connections, err = x.readable(r.Context(), permission, true); err != nil {
		return nil, false, nil, err
	}
	if x.ServerWide() && scope.Unlimited() {
		return nil, false, connections, nil
	}
	if scope.Unlimited() {
		for _, dev := range h.d.Backend.GetAllDevices(r.Context(), goapi.DeviceFilters{}) {
			if id := dev.Str("id"); id != "" {
				ids = append(ids, id)
			}
		}
	} else {
		ids = scope.IDs()
	}
	ids, err = x.devices(r.Context(), ids, permission)
	return ids, true, connections, err
}

// alertLevels counts the imported alerts of the devices the account may
// see by level band, for the dashboard.
func (h *handlers) alertLevels(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	scope, err := h.deviceScope(r)
	if h.refused(w, r, err) {
		return
	}
	ids, limited, connections, err := h.reachedDevices(r, scope, SecurityViewPermission)
	if h.refused(w, r, err) {
		return
	}
	levels, err := s.AlertLevels(ctx, ids, limited, connections)
	if h.refused(w, r, err) {
		return
	}
	kit.OK(w, r, levels)
}
