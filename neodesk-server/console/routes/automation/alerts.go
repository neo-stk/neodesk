package automation

import (
	"database/sql"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qs"
	wazuhroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/wazuh"
)

type alertList struct {
	Alerts []record `json:"alerts"`
	Total  int      `json:"total"`
}

// alerts answers GET alerts?device_id=&severity=&acknowledged=&held=&limit=:
// the alert history with the name of each alert's rule, the alert
// triggered last first. The alerts a maintenance window held are left out
// unless held is "include" (with the others) or "only".
//
// Each filter is one text, and an empty one does not filter. acknowledged
// is "true" for the acknowledged alerts and "false" for the rest. The
// limit is limitOf's. Anything else is refused with 400. An account with a
// limited device scope gets the alerts about its devices and about none.
func (h *handlers) alerts(w http.ResponseWriter, r *http.Request) {
	var filter alertFilter
	if !readFilters(w, r, filterInto{"device_id", &filter.DeviceID}, filterInto{"severity", &filter.Severity}) {
		return
	}
	if text, given, err := qs.Text(qs.Of(r), "acknowledged"); given {
		if err != nil || text != "true" && text != "false" {
			kit.FailText(w, r, http.StatusBadRequest, "Invalid acknowledged")
			return
		}
		filter.Acknowledged = jsbind.FlagFor(h.db, text == "true")
	}
	if text, given, err := qs.Text(qs.Of(r), "held"); given {
		if err != nil || text != "" && text != "include" && text != "only" {
			kit.FailText(w, r, http.StatusBadRequest, "Invalid held")
			return
		}
		filter.Held = text
	}
	limit, ok := limitOf(r)
	if !ok {
		kit.FailText(w, r, http.StatusBadRequest, "Invalid limit")
		return
	}
	filter.Limit = limit
	scope, err := h.deviceScope(r)
	if err != nil {
		kit.InternalError(w, r, h.log, "Alerts list error", err)
		return
	}
	filter.Scope = scope
	alerts, err := listAlerts(r.Context(), h.db, filter)
	if err != nil {
		kit.InternalError(w, r, h.log, "Alerts list error", err)
		return
	}
	// A Wazuh alert's external_id names its connection and manager: only
	// an account of the whole server reads it (W94), since the connection
	// may be the server's on an organization's device
	if h.d.Wazuh != nil {
		x, err := wazuhroutes.ReachOf(h.d, r)
		if err != nil {
			kit.InternalError(w, r, h.log, "Alerts list reach", err)
			return
		}
		if !x.ServerWide() {
			for i := range alerts {
				alerts[i] = withoutColumn(alerts[i], "external_id")
			}
		}
	}
	kit.JSON(w, r, http.StatusOK, alertList{Alerts: alerts, Total: len(alerts)})
}

// acknowledge answers POST alerts/{id}/ack: the alert is marked as
// acknowledged by the account, now. An alert that is acknowledged already
// keeps its first acknowledgement, and one that does not exist is 404.
func (h *handlers) acknowledge(w http.ResponseWriter, r *http.Request) {
	username := kit.User(r).Username
	id, ok := idOf(r)
	if !ok {
		kit.FailText(w, r, http.StatusNotFound, "Alert not found")
		return
	}
	visible, err := h.seesAlert(r, id)
	if err != nil {
		kit.InternalError(w, r, h.log, "Ack error", err)
		return
	}
	if !visible {
		kit.FailText(w, r, http.StatusNotFound, "Alert not found")
		return
	}
	found, changed, err := acknowledgeAlert(r.Context(), h.db, id, username)
	if err != nil {
		kit.InternalError(w, r, h.log, "Ack error", err)
		return
	}
	if !found {
		kit.FailText(w, r, http.StatusNotFound, "Alert not found")
		return
	}
	h.log.Info("Alert #" + id.ToString() + " acknowledged by " + username)
	// an alert raised from Wazuh keeps its source: the audit entry and the
	// event of its acknowledgment never go back to a Wazuh target. One
	// whose source can't be read counts as raised from Wazuh
	var source sql.NullString
	if err := h.db.QueryRow(r.Context(), `SELECT source FROM alert_history WHERE id = ?`, id.ToString()).Scan(&source); err != nil || source.String == integrations.SourceWazuh {
		r = r.WithContext(auditlog.WithSource(r.Context(), integrations.SourceWazuh))
	}
	if changed {
		h.auditAcknowledged(r, id.ToString())
		h.emitAcknowledged(r, id.ToString(), username)
	}
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}

// seesAlert reports whether the alert is about no device or one in the
// account's device scope; an alert that isn't there passes.
func (h *handlers) seesAlert(r *http.Request, id jsbind.Value) (bool, error) {
	var q query
	q.add("SELECT device_id FROM alert_history WHERE id = ?", id)
	alert, err := q.row(r.Context(), h.db, "load alert "+id.ToString())
	if err != nil || alert == nil || alert.text("device_id") == "" {
		return err == nil, err
	}
	scope, err := h.deviceScope(r)
	return err == nil && scope.Has(alert.text("device_id")), err
}

// emitAcknowledged queues alert.acknowledged for the integrations, once
// per alert.
func (h *handlers) emitAcknowledged(r *http.Request, id, username string) {
	if h.d.Integrations == nil {
		return
	}
	var device, message, severity string
	var ruleID, ruleName sql.NullString
	_ = h.db.QueryRow(r.Context(), `SELECT COALESCE(a.device_id, ''), COALESCE(a.message, ''), COALESCE(a.severity, ''),
		CAST(a.rule_id AS TEXT), r.name FROM alert_history a LEFT JOIN alert_rules r ON r.id = a.rule_id WHERE a.id = ?`, id).
		Scan(&device, &message, &severity, &ruleID, &ruleName)
	ev := integrations.Event{
		Type: integrations.AlertAcknowledged, Subject: ruleName.String, Key: "alert.acknowledged:" + id,
		Link: integrations.AlertsLink(),
		Data: map[string]any{"alert_id": id, "rule_id": ruleID.String, "rule_name": ruleName.String,
			"severity": severity, "message": message, "acknowledged_by": username},
	}
	if device != "" {
		ev.Device, ev.Link = &integrations.Device{ID: device}, integrations.DeviceLink(device)
	}
	h.d.Integrations.Emit(r.Context(), ev)
}

// auditAcknowledged writes the audit entry of an alert's first
// acknowledgement: the alert, its rule and its device.
func (h *handlers) auditAcknowledged(r *http.Request, id string) {
	var device string
	var ruleName sql.NullString
	_ = h.db.QueryRow(r.Context(), `SELECT COALESCE(a.device_id, ''), r.name FROM alert_history a
		LEFT JOIN alert_rules r ON r.id = a.rule_id WHERE a.id = ?`, id).Scan(&device, &ruleName)
	details := "Alert #" + id
	if ruleName.String != "" {
		details += " of rule " + ruleName.String
	}
	if device != "" {
		details += ", device " + device
	}
	_ = h.d.LogAction(kit.ForDevice(r, device), "alert_acknowledged", details)
}
