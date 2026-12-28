package automation

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/maintenance"
)

// snoozeBody is what pause and mute take: the end as ends_at (RFC 3339
// with a zone), or
// minutes from now.
type snoozeBody struct {
	UntilMS  *httpx.MilliTime `json:"ends_at"`
	Minutes  *int             `json:"minutes"`
	DeviceID string           `json:"device_id"`
}

// until reads the end of a pause or mute: in the future, at most a year
// away. ok is false for anything else.
func (b snoozeBody) until(now time.Time) (time.Time, bool) {
	var end time.Time
	switch {
	case b.UntilMS != nil:
		end = time.UnixMilli(int64(*b.UntilMS))
	case b.Minutes != nil:
		end = now.Add(time.Duration(*b.Minutes) * time.Minute)
	default:
		return time.Time{}, false
	}
	if !end.After(now) || end.Sub(now) > maintenance.MaxSnooze {
		return time.Time{}, false
	}
	return end, true
}

// snoozeRule loads the rule of the address for pause and mute; it answers
// 404 itself.
func (h *handlers) snoozeRule(w http.ResponseWriter, r *http.Request) (*record, int64, bool) {
	id, ok := idOf(r)
	if !ok {
		fail(w, r, http.StatusNotFound, "Rule not found")
		return nil, 0, false
	}
	rule, err := ruleByID(r.Context(), h.db, id)
	if err != nil {
		h.serverError(w, r, "Rule pause error", err)
		return nil, 0, false
	}
	if rule == nil {
		fail(w, r, http.StatusNotFound, "Rule not found")
		return nil, 0, false
	}
	n, _ := strconv.ParseInt(rule.text("id"), 10, 64)
	return rule, n, true
}

func (h *handlers) now() time.Time { return time.Now() }

func whenText(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// pauseRule answers POST rules/{id}/pause {ends_at | minutes}: the rule
// raises no alert until then, and turns itself back on at that time with
// an audit entry. A rule paused already gets the new end. Audit entry
// "alert_rule_paused".
func (h *handlers) pauseRule(w http.ResponseWriter, r *http.Request) {
	rule, id, ok := h.snoozeRule(w, r)
	if !ok {
		return
	}
	var b snoozeBody
	if err := kit.Bind(r, &b); errors.Is(err, httpx.ErrTimeFormat) {
		fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.time_format", kit.Vars("member", "ends_at", "example", httpx.TimeExample)))
		return
	}
	now := h.now()
	until, ok := b.until(now)
	if !ok {
		fail(w, r, http.StatusBadRequest, "Pick a time in the next 366 days")
		return
	}
	sz := &maintenance.Snooze{RuleID: id, UntilMS: httpx.MilliTime(until.UnixMilli()), CreatedByID: kit.UserID(r), CreatedMS: httpx.MilliTime(now.UnixMilli())}
	if user := kit.User(r); user != nil {
		sz.CreatedBy = user.Username
	}
	if err := maintenance.SetSnooze(r.Context(), h.db, sz); err != nil {
		h.serverError(w, r, "Rule pause error", err)
		return
	}
	h.invalidate()
	_ = h.d.LogAction(r, "alert_rule_paused", "Rule #"+rule.text("id")+": "+rule.text("name")+", until "+whenText(until))
	kit.JSON(w, r, http.StatusOK, map[string]any{"success": true, "snooze": sz})
}

// resumeRule answers DELETE rules/{id}/pause: the pause ends now, also the
// brake's pauses for single Wazuh connections. A rule that is not paused is
// 409. Audit entry "alert_rule_resumed".
func (h *handlers) resumeRule(w http.ResponseWriter, r *http.Request) {
	rule, id, ok := h.snoozeRule(w, r)
	if !ok {
		return
	}
	// A rule with response actions starts acting again: who resumes it
	// must hold their permissions
	parts, err := alerts.WazuhRules(r.Context(), h.db)
	if err != nil {
		h.serverError(w, r, "Rule resume error", err)
		return
	}
	if p := parts[strconv.FormatInt(id, 10)]; p != nil && rule.text("condition_type") == alerts.RuleTypeWazuh {
		if refused := actionsRefusal(r, p.Actions); refused != "" {
			fail(w, r, http.StatusForbidden, refused)
			return
		}
	}
	was, err := maintenance.ClearSnooze(r.Context(), h.db, id, "", h.now())
	if err == nil && parts[strconv.FormatInt(id, 10)] != nil {
		var braked bool
		braked, err = alerts.ResumeWazuhRule(r.Context(), h.db, id)
		was = was || braked
	}
	if err != nil {
		h.serverError(w, r, "Rule resume error", err)
		return
	}
	if !was {
		fail(w, r, http.StatusConflict, "The rule is not paused")
		return
	}
	h.invalidate()
	_ = h.d.LogAction(r, "alert_rule_resumed", "Rule #"+rule.text("id")+": "+rule.text("name"))
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}

// muteRule answers POST rules/{id}/mute {device_id, ends_at | minutes}:
// the rule raises no alert for that device until then. A device the API
// server doesn't know is refused with 400. Audit entry
// "alert_rule_muted_for_device".
func (h *handlers) muteRule(w http.ResponseWriter, r *http.Request) {
	rule, id, ok := h.snoozeRule(w, r)
	if !ok {
		return
	}
	var b snoozeBody
	if err := kit.Bind(r, &b); errors.Is(err, httpx.ErrTimeFormat) {
		fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.time_format", kit.Vars("member", "ends_at", "example", httpx.TimeExample)))
		return
	}
	device := strings.TrimSpace(b.DeviceID)
	if device == "" || len(device) > 200 {
		fail(w, r, http.StatusBadRequest, "device_id is required")
		return
	}
	// A mute for a device the server doesn't know would count in "Muted
	// for N devices" and hold nothing (#635)
	if h.d.GoAPI.GetPeer(r.Context(), device) == nil {
		fail(w, r, http.StatusBadRequest, "Unknown device")
		return
	}
	scope, err := h.deviceScope(r)
	if err != nil {
		h.serverError(w, r, "Rule mute error", err)
		return
	}
	if !scope.Has(device) {
		fail(w, r, http.StatusForbidden, "Device is outside your device scope")
		return
	}
	now := h.now()
	until, ok := b.until(now)
	if !ok {
		fail(w, r, http.StatusBadRequest, "Pick a time in the next 366 days")
		return
	}
	sz := &maintenance.Snooze{RuleID: id, DeviceID: device, UntilMS: httpx.MilliTime(until.UnixMilli()), CreatedByID: kit.UserID(r), CreatedMS: httpx.MilliTime(now.UnixMilli())}
	if user := kit.User(r); user != nil {
		sz.CreatedBy = user.Username
	}
	if err := maintenance.SetSnooze(r.Context(), h.db, sz); err != nil {
		h.serverError(w, r, "Rule mute error", err)
		return
	}
	h.invalidate()
	_ = h.d.LogAction(kit.ForDevice(r, device), "alert_rule_muted_for_device", "Rule #"+rule.text("id")+": "+rule.text("name")+", device "+device+", until "+whenText(until))
	kit.JSON(w, r, http.StatusOK, map[string]any{"success": true, "snooze": sz})
}

// unmuteRule answers DELETE rules/{id}/mute?device_id=: the mute ends
// now. Audit entry "alert_rule_unmuted_for_device".
func (h *handlers) unmuteRule(w http.ResponseWriter, r *http.Request) {
	rule, id, ok := h.snoozeRule(w, r)
	if !ok {
		return
	}
	device, _, _ := jsbind.QueryText(r.URL.RawQuery, "device_id")
	if device == "" {
		fail(w, r, http.StatusBadRequest, "device_id is required")
		return
	}
	scope, err := h.deviceScope(r)
	if err != nil {
		h.serverError(w, r, "Rule unmute error", err)
		return
	}
	if !scope.Has(device) {
		fail(w, r, http.StatusForbidden, "Device is outside your device scope")
		return
	}
	was, err := maintenance.ClearSnooze(r.Context(), h.db, id, device, h.now())
	if err != nil {
		h.serverError(w, r, "Rule unmute error", err)
		return
	}
	if !was {
		fail(w, r, http.StatusConflict, "The rule is not muted for this device")
		return
	}
	h.invalidate()
	_ = h.d.LogAction(kit.ForDevice(r, device), "alert_rule_unmuted_for_device", "Rule #"+rule.text("id")+": "+rule.text("name")+", device "+device)
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}

// snoozes answers GET snoozes: the pauses and mutes that last, the ones
// that end first first, each with its rule's name. An account with a
// limited device scope gets the mutes of its devices.
func (h *handlers) snoozes(w http.ResponseWriter, r *http.Request) {
	list, err := h.activeSnoozes(r)
	if err != nil {
		h.serverError(w, r, "Snoozes error", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, map[string]any{"snoozes": list, "total": len(list)})
}

// activeSnoozes are the pauses that last, and the mutes of the devices in
// the account's scope. An account without a limit also gets the brake's
// pauses for single Wazuh connections, which name them in paused_for.
func (h *handlers) activeSnoozes(r *http.Request) ([]*maintenance.Snooze, error) {
	list, err := maintenance.ActiveSnoozes(r.Context(), h.db, h.now())
	if err != nil || !slices.ContainsFunc(list, func(sz *maintenance.Snooze) bool { return sz.DeviceID != "" }) {
		return list, err
	}
	scope, err := h.deviceScope(r)
	if err != nil {
		return nil, err
	}
	list = slices.DeleteFunc(list, func(sz *maintenance.Snooze) bool { return sz.DeviceID != "" && !scope.Has(sz.DeviceID) })
	for _, sz := range list {
		if connection, org, ok := alerts.BrakedPart(sz.DeviceID); ok {
			sz.DeviceID, sz.PausedFor = "", h.brakedName(r, connection, org)
		}
	}
	return list, nil
}

// brakedName names a connection, and with a connection of the server the
// organization, by their names; one that is gone by its id.
func (h *handlers) brakedName(r *http.Request, connection, org string) string {
	name, scope := connection, ""
	_ = h.db.QueryRow(r.Context(), `SELECT name, scope FROM wazuh_connections WHERE id = ?`, connection).Scan(&name, &scope)
	if org == "" || scope == "organization" {
		return name
	}
	_ = h.db.QueryRow(r.Context(), `SELECT name FROM organizations WHERE id = ?`, org).Scan(&org)
	return name + " (" + org + ")"
}

func (h *handlers) invalidate() {
	if h.d.Maintenance != nil {
		h.d.Maintenance.Invalidate()
	}
}

// withSnoozes adds to each rule that is paused pause_ends_at and
// paused_by, with paused_for when it is paused for some Wazuh connections
// only, and to each rule muted for devices muted_devices (how many the
// account sees).
func (h *handlers) withSnoozes(r *http.Request, rules []record) ([]record, error) {
	list, err := h.activeSnoozes(r)
	if err != nil || len(list) == 0 {
		return rules, err
	}
	paused := map[int64]*maintenance.Snooze{}
	muted := map[int64]int{}
	parts := map[int64][]string{}
	for _, sz := range list {
		switch {
		case sz.PausedFor != "":
			if !slices.Contains(parts[sz.RuleID], sz.PausedFor) {
				parts[sz.RuleID] = append(parts[sz.RuleID], sz.PausedFor)
			}
			if paused[sz.RuleID] == nil {
				paused[sz.RuleID] = sz
			}
		case sz.DeviceID == "":
			paused[sz.RuleID] = sz
		default:
			muted[sz.RuleID]++
		}
	}
	for i, rule := range rules {
		id, _ := strconv.ParseInt(rule.text("id"), 10, 64)
		sz, isPaused := paused[id]
		n := muted[id]
		if !isPaused && n == 0 {
			continue
		}
		columns := append([]string(nil), rule.columns...)
		values := append([]any(nil), rule.values...)
		if isPaused {
			// a pause with no end (the brake of a Wazuh alert rule) lasts
			// until a person resumes the rule: pause_ends_at is null
			var ends any = jsonText(httpx.ISOTime(sz.UntilMS.Time()))
			if sz.UntilMS == 0 {
				ends = json.RawMessage("null")
			}
			columns = append(columns, "pause_ends_at", "paused_by")
			values = append(values, ends, jsonText(sz.CreatedBy))
			if sz.PausedFor != "" {
				names, err := json.Marshal(parts[id])
				if err != nil {
					return nil, err
				}
				columns, values = append(columns, "paused_for"), append(values, json.RawMessage(names))
			}
		}
		if n > 0 {
			columns = append(columns, "muted_devices")
			values = append(values, jsonNumber(int64(n)))
		}
		rules[i] = record{columns: columns, values: values}
	}
	return rules, nil
}

// jsonNumber is a column that goes out as a number.
type jsonNumber int64

// MarshalJSON implements json.Marshaler.
func (n jsonNumber) MarshalJSON() ([]byte, error) {
	return []byte(strconv.FormatInt(int64(n), 10)), nil
}
