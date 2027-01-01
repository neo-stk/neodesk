package automation

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/maintenance"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

type quietBody struct {
	Days           []string `json:"days"`
	StartTime      string   `json:"start_time"`
	EndTime        string   `json:"end_time"`
	TimeZone       string   `json:"time_zone"`
	Summary        string   `json:"summary"`
	BypassSeverity string   `json:"bypass_severity"`
}

// quietHours answers GET rules/{id}/quiet-hours: the rule's quiet hours,
// null when it has none.
func (h *handlers) quietHours(w http.ResponseWriter, r *http.Request) {
	_, id, ok := h.snoozeRule(w, r)
	if !ok {
		return
	}
	qh, err := maintenance.GetQuietHours(r.Context(), h.db, id)
	if err != nil {
		kit.InternalError(w, r, h.log, "Quiet hours error", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, map[string]any{"success": true, "quiet_hours": qh})
}

// setQuietHours answers PUT rules/{id}/quiet-hours {days, start_time,
// end_time, time_zone?, summary: send|drop, bypass_severity?}: in those
// hours the rule's alerts are recorded but not sent, and when they end
// its recipients get one summary unless summary is "drop". Alerts of
// bypass_severity or higher are sent at once all the same. Audit entry
// "alert_rule_quiet_hours_set".
func (h *handlers) setQuietHours(w http.ResponseWriter, r *http.Request) {
	rule, id, ok := h.snoozeRule(w, r)
	if !ok {
		return
	}
	var b quietBody
	_ = kit.Bind(r, &b)
	days, err := maintenance.ParseDays(strings.Join(b.Days, ","))
	if err != nil {
		kit.FailText(w, r, http.StatusBadRequest, "Pick the days of the week the quiet hours start on")
		return
	}
	zone := strings.TrimSpace(b.TimeZone)
	if zone != "" {
		if _, err := time.LoadLocation(zone); err != nil || strings.EqualFold(zone, "local") {
			kit.FailText(w, r, http.StatusBadRequest, "Pick a time zone such as Europe/Berlin")
			return
		}
	}
	summary := b.Summary
	if summary == "" {
		summary = maintenance.SummarySend
	}
	qh := &maintenance.QuietHours{RuleID: id, Days: days, StartTime: strings.TrimSpace(b.StartTime), EndTime: strings.TrimSpace(b.EndTime),
		TimeZone: zone, Summary: summary, BypassSeverity: b.BypassSeverity, UpdatedMS: httpx.MilliTime(time.Now().UnixMilli()),
		UpdatedBy: kit.User(r).Username}
	if err := qh.Check(); err != nil {
		kit.FailText(w, r, http.StatusBadRequest, strings.TrimPrefix(err.Error(), maintenance.ErrSchedule.Error()+": "))
		return
	}
	if err := maintenance.SetQuietHours(r.Context(), h.db, qh); err != nil {
		kit.InternalError(w, r, h.log, "Quiet hours error", err)
		return
	}
	h.invalidate()
	details := "Rule #" + rule.text("id") + ": " + rule.text("name") + ", " + strings.Join(days, ",") + " " + qh.StartTime + "-" + qh.EndTime + ", summary " + summary
	if qh.BypassSeverity != "" {
		details += ", " + qh.BypassSeverity + " and above sent at once"
	}
	_ = h.d.LogAction(r, "alert_rule_quiet_hours_set", details)
	kit.JSON(w, r, http.StatusOK, map[string]any{"success": true, "quiet_hours": qh})
}

// clearQuietHours answers DELETE rules/{id}/quiet-hours. Alerts recorded
// in them go out in the summary with the next sweep. Audit entry
// "alert_rule_quiet_hours_removed".
func (h *handlers) clearQuietHours(w http.ResponseWriter, r *http.Request) {
	rule, id, ok := h.snoozeRule(w, r)
	if !ok {
		return
	}
	had, err := maintenance.DeleteQuietHours(r.Context(), h.db, id)
	if err != nil {
		kit.InternalError(w, r, h.log, "Quiet hours error", err)
		return
	}
	if !had {
		kit.FailText(w, r, http.StatusNotFound, "The rule has no quiet hours")
		return
	}
	h.invalidate()
	_ = h.d.LogAction(r, "alert_rule_quiet_hours_removed", "Rule #"+rule.text("id")+": "+rule.text("name"))
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}

// withQuietHours adds quiet_hours to each rule that has some.
func withQuietHours(ctx context.Context, db *store.DB, rules []record) ([]record, error) {
	all, err := maintenance.AllQuietHours(ctx, db)
	if err != nil || len(all) == 0 {
		return rules, err
	}
	for i, rule := range rules {
		id, _ := strconv.ParseInt(rule.text("id"), 10, 64)
		qh, ok := all[id]
		if !ok {
			continue
		}
		columns := append(append([]string(nil), rule.columns...), "quiet_hours")
		values := append(append([]any(nil), rule.values...), jsonValue{qh})
		rules[i] = record{columns: columns, values: values}
	}
	return rules, nil
}

// jsonValue is a column that goes out as v encodes.
type jsonValue struct{ v any }

// MarshalJSON implements json.Marshaler.
func (j jsonValue) MarshalJSON() ([]byte, error) { return json.Marshal(j.v) }
