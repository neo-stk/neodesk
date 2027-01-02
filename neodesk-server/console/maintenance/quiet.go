package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// QuietHours are a rule's quiet hours: days and hours when its alerts are
// recorded but not sent. When they end, the rule's recipients get one
// summary of what happened, unless Summary is "drop".
type QuietHours struct {
	RuleID int64 `json:"rule_id"`
	// Days are the weekdays the quiet hours start on (mon, tue, ...).
	Days []string `json:"days"`
	// StartTime and EndTime are HH:MM; an end at or before the start
	// is on the next day.
	StartTime string `json:"start_time"`
	EndTime   string `json:"end_time"`
	// TimeZone is "" for the server's.
	TimeZone string `json:"time_zone"`
	// Summary is "send" or "drop".
	Summary string `json:"summary"`
	// BypassSeverity is the lowest severity that is sent at once all the
	// same ("critical", "warning", "info"); "" for none.
	BypassSeverity string          `json:"bypass_severity"`
	UpdatedBy      string          `json:"updated_by"`
	UpdatedMS      httpx.MilliTime `json:"updated_at"`
}

// The summaries of quiet hours.
const (
	SummarySend = "send"
	SummaryDrop = "drop"
)

var severityRank = map[string]int{"info": 1, "warning": 2, "critical": 3}

// Check reports what is wrong with the quiet hours.
func (q *QuietHours) Check() error {
	if len(q.Days) == 0 {
		return scheduleError("pick at least one day")
	}
	sh, sm, err := ParseClock(q.StartTime)
	if err != nil {
		return err
	}
	eh, em, err := ParseClock(q.EndTime)
	if err != nil {
		return err
	}
	if sh == eh && sm == em {
		return scheduleError("the quiet hours need an end other than their start")
	}
	if q.Summary != SummarySend && q.Summary != SummaryDrop {
		return scheduleError("the summary is send or drop")
	}
	if q.BypassSeverity != "" && severityRank[q.BypassSeverity] == 0 {
		return scheduleError("the severity is info, warning or critical")
	}
	return nil
}

// schedule is the quiet hours as a weekly schedule: from the start for as
// long as it takes to the end.
func (q *QuietHours) schedule(zone *time.Location) Schedule {
	sh, sm, _ := ParseClock(q.StartTime)
	eh, em, _ := ParseClock(q.EndTime)
	length := (eh*60 + em) - (sh*60 + sm)
	if length <= 0 {
		length += 24 * 60
	}
	return Schedule{Kind: Weekly, Days: q.Days, StartTime: q.StartTime, DurationMin: length, Zone: zone}
}

// ActiveAt reports whether t is in the quiet hours.
func (q *QuietHours) ActiveAt(t time.Time, zone *time.Location) bool {
	_, ok := q.schedule(zone).RunAt(t)
	return ok
}

// Bypasses reports whether an alert of the severity is sent at once in
// the quiet hours.
func (q *QuietHours) Bypasses(severity string) bool {
	return q.BypassSeverity != "" && severityRank[severity] >= severityRank[q.BypassSeverity]
}

func scanQuiet(row interface{ Scan(...any) error }) (*QuietHours, error) {
	var q QuietHours
	var days string
	if err := row.Scan(&q.RuleID, &days, &q.StartTime, &q.EndTime, &q.TimeZone, &q.Summary, &q.BypassSeverity, &q.UpdatedBy, &q.UpdatedMS); err != nil {
		return nil, err
	}
	q.Days = []string{}
	if days != "" {
		q.Days = strings.Split(days, ",")
	}
	return &q, nil
}

const quietColumns = `rule_id, days, start_time, end_time, time_zone, summary, bypass_severity, updated_by, updated_ms`

// GetQuietHours returns a rule's quiet hours, nil for none.
func GetQuietHours(ctx context.Context, q store.Querier, ruleID int64) (*QuietHours, error) {
	qh, err := scanQuiet(q.QueryRow(ctx, `SELECT `+quietColumns+` FROM maintenance_quiet_hours WHERE rule_id = ?`, ruleID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the quiet hours of rule %d: %w", ruleID, err)
	}
	return qh, nil
}

// AllQuietHours are the quiet hours of every rule that has some.
func AllQuietHours(ctx context.Context, q store.Querier) (map[int64]*QuietHours, error) {
	rows, err := q.Query(ctx, `SELECT `+quietColumns+` FROM maintenance_quiet_hours`)
	if err != nil {
		return nil, fmt.Errorf("read the quiet hours: %w", err)
	}
	defer rows.Close()
	out := map[int64]*QuietHours{}
	for rows.Next() {
		qh, err := scanQuiet(rows)
		if err != nil {
			return nil, err
		}
		out[qh.RuleID] = qh
	}
	return out, rows.Err()
}

// SetQuietHours writes a rule's quiet hours in place of the ones it had.
func SetQuietHours(ctx context.Context, db *store.DB, q *QuietHours) error {
	return db.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM maintenance_quiet_hours WHERE rule_id = ?`, q.RuleID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO maintenance_quiet_hours (`+quietColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			q.RuleID, strings.Join(q.Days, ","), q.StartTime, q.EndTime, q.TimeZone, q.Summary, q.BypassSeverity, q.UpdatedBy, q.UpdatedMS)
		return err
	})
}

// DeleteQuietHours removes a rule's quiet hours; it reports whether it had
// some. Alerts recorded in them still go out in the summary.
func DeleteQuietHours(ctx context.Context, db *store.DB, ruleID int64) (bool, error) {
	res, err := db.Exec(ctx, `DELETE FROM maintenance_quiet_hours WHERE rule_id = ?`, ruleID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// quietFor is whether a rule's alert of the severity is recorded quietly
// at t.
func (s *Service) quietFor(ctx context.Context, ruleID int64, severity string, t time.Time) bool {
	qh, err := GetQuietHours(ctx, s.o.DB, ruleID)
	if err != nil || qh == nil || qh.Bypasses(severity) {
		return false
	}
	zone := s.ServerZone(ctx)
	if qh.TimeZone != "" {
		if z, err := time.LoadLocation(qh.TimeZone); err == nil {
			zone = z
		}
	}
	return qh.ActiveAt(t, zone)
}

// SummaryItem is one alert of a summary.
type SummaryItem struct {
	AlertID     int64  `json:"alert_id"`
	DeviceID    string `json:"device_id"`
	Severity    string `json:"severity"`
	Message     string `json:"message"`
	TriggeredAt string `json:"triggered_at"`
	// Reading is what the rule saw (alertreading.Stored as JSON), "" for
	// an alert from before it was kept.
	Reading string `json:"reading,omitempty"`
}

// Summary is what a rule recorded in its quiet hours, or its alerts that
// came after the ones mailed one by one (Collected).
type Summary struct {
	// Claim names the summary: the channels' event of a second try is the
	// same one.
	Claim       string
	Collected   bool
	RuleID      int64
	RuleName    string
	Description string
	// NotifyEmails are the rule's mail recipients, separated by commas.
	NotifyEmails string
	Items        []SummaryItem
}

// claimStale is how long a claim of an instance that stopped half way
// holds the marks it claimed.
const claimStale = 15 * time.Minute

// sendSummaries queues one summary per rule for the alerts its quiet hours
// recorded, once the quiet hours are over (or gone), and drops them for a
// rule that says so. Each rule's marks are claimed first, so two
// instances that sweep at once send each summary once.
func (s *Service) sendSummaries(ctx context.Context, now time.Time) {
	db := s.o.DB
	s.freeClaims(ctx, MarkQuiet, now)
	rows, err := db.Query(ctx, `SELECT DISTINCT rule_id FROM maintenance_alert_marks WHERE kind = 'quiet' AND summarized_ms = 0 AND summary_claim = ''`)
	if err != nil {
		s.logError("Quiet alerts not read:", err)
		return
	}
	var rules []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			rules = append(rules, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.logError("Quiet alerts not read:", err)
	}
	for _, ruleID := range rules {
		qh, err := GetQuietHours(ctx, db, ruleID)
		if err != nil {
			continue
		}
		if qh != nil && s.quietFor(ctx, ruleID, "", now) {
			continue // still quiet
		}
		sum, claim, ok := s.claimMarks(ctx, MarkQuiet, ruleID, now)
		if !ok {
			continue
		}
		drop := qh != nil && qh.Summary == SummaryDrop
		if !drop && len(sum.Items) > 0 && (s.o.Summary != nil || s.o.SummaryMail != nil) {
			if err := s.queueSummary(ctx, claim, sum); err != nil {
				s.logError("Summary of quiet hours not queued:", err)
			}
			continue
		}
		_, _ = db.Exec(ctx, `UPDATE maintenance_alert_marks SET summarized_ms = ? WHERE summary_claim = ?`, now.UnixMilli(), claim)
	}
}

// freeClaims frees the claims of an instance that stopped before it
// finished. (It asks on a read connection first: this runs every minute and
// almost never finds one, and the console's write connection is for work.)
func (s *Service) freeClaims(ctx context.Context, kind string, now time.Time) {
	stale := fmt.Sprintf("%013d", now.Add(-claimStale).UnixMilli())
	const claims = ` WHERE kind = ? AND summarized_ms = 0 AND summary_claim <> '' AND summary_claim < ?`
	if found, err := s.o.DB.Exists(ctx, `SELECT 1 FROM maintenance_alert_marks`+claims+` LIMIT 1`, kind, stale); err == nil && found {
		_, _ = s.o.DB.Exec(ctx, `UPDATE maintenance_alert_marks SET summary_claim = ''`+claims, kind, stale)
	}
}

// claimMarks takes the marks of a rule that wait, for this instance, and
// reads their alerts. ok is false when another instance has them or they
// can't be read; a claim that isn't finished comes free again.
func (s *Service) claimMarks(ctx context.Context, kind string, ruleID int64, now time.Time) (sum *Summary, claim string, ok bool) {
	claim = fmt.Sprintf("%013d-%s", now.UnixMilli(), NewID(""))
	res, err := s.o.DB.Exec(ctx, `UPDATE maintenance_alert_marks SET summary_claim = ? WHERE kind = ? AND rule_id = ?
		AND summarized_ms = 0 AND summary_claim = ''`, claim, kind, ruleID)
	if err != nil {
		s.logError("Alerts of a summary not claimed:", err)
		return nil, "", false
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, "", false
	}
	sum, err = s.summaryOf(ctx, ruleID, claim)
	if err != nil {
		s.logError("Alerts of a summary not read:", err)
		return nil, "", false
	}
	return sum, claim, true
}

// sendCollected queues each rule's collected alerts (MarkMail) as one list,
// once the first of them has waited integrations.CollectWindow.
func (s *Service) sendCollected(ctx context.Context, now time.Time) {
	db := s.o.DB
	s.freeClaims(ctx, MarkMail, now)
	rows, err := db.Query(ctx, `SELECT rule_id FROM maintenance_alert_marks WHERE kind = 'mail' AND summarized_ms = 0 AND summary_claim = ''
		GROUP BY rule_id HAVING MIN(created_ms) <= ?`, now.Add(-integrations.CollectWindow).UnixMilli())
	if err != nil {
		s.logError("Collected alerts not read:", err)
		return
	}
	var rules []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			rules = append(rules, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.logError("Collected alerts not read:", err)
	}
	for _, ruleID := range rules {
		sum, claim, ok := s.claimMarks(ctx, MarkMail, ruleID, now)
		if !ok {
			continue
		}
		if err := s.queueSummary(ctx, claim, sum); err != nil {
			s.logError("Collected alerts not queued:", err)
		}
	}
}

func (s *Service) summaryOf(ctx context.Context, ruleID int64, claim string) (*Summary, error) {
	sum := &Summary{RuleID: ruleID, Claim: claim}
	if err := s.o.DB.QueryRow(ctx, `SELECT COALESCE(name, ''), COALESCE(description, ''), COALESCE(notify_emails, '') FROM alert_rules WHERE id = ?`, ruleID).
		Scan(&sum.RuleName, &sum.Description, &sum.NotifyEmails); err != nil {
		return nil, err
	}
	rows, err := s.o.DB.Query(ctx, `SELECT h.id, COALESCE(h.device_id, ''), COALESCE(h.severity, ''), COALESCE(h.message, ''), CAST(h.triggered_at AS TEXT),
		COALESCE(h.reading, ''), m.kind
		FROM maintenance_alert_marks m JOIN alert_history h ON h.id = m.alert_id WHERE m.summary_claim = ? ORDER BY h.id`, claim)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var it SummaryItem
		var kind string
		if err := rows.Scan(&it.AlertID, &it.DeviceID, &it.Severity, &it.Message, &it.TriggeredAt, &it.Reading, &kind); err != nil {
			return nil, err
		}
		sum.Collected = kind == MarkMail
		sum.Items = append(sum.Items, it)
	}
	return sum, rows.Err()
}
