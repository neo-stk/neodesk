package maintenance

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Snooze is a row of maintenance_snoozes: an alert rule paused until a
// time (DeviceID "") or muted for one device. UntilMS 0 is a pause with
// no end, which lasts until a person resumes the rule (the brake of a
// Wazuh alert rule, created by "brake"); ends_at is null then. The brake
// pauses a rule for one Wazuh connection and organization, which DeviceID
// names in the table (alerts.BrakedPart) and PausedFor in an answer.
type Snooze struct {
	ID          string          `json:"id"`
	RuleID      int64           `json:"rule_id"`
	DeviceID    string          `json:"device_id"`
	UntilMS     httpx.MilliTime `json:"ends_at"`
	CreatedBy   string          `json:"created_by"`
	CreatedByID int64           `json:"-"`
	CreatedMS   httpx.MilliTime `json:"created_at"`
	// RuleName is the rule's name, when it was read with it.
	RuleName string `json:"rule_name,omitempty"`
	// PausedFor names what of the rule is paused, "" for the whole rule.
	PausedFor string `json:"paused_for,omitempty"`
}

// MaxSnooze is the longest a rule can be paused or muted.
const MaxSnooze = 366 * 24 * time.Hour

const snoozeColumns = `s.id, s.rule_id, s.device_id, s.until_ms, s.created_by, s.created_by_id, s.created_ms`

func scanSnooze(row interface{ Scan(...any) error }, withName bool) (*Snooze, error) {
	var s Snooze
	dest := []any{&s.ID, &s.RuleID, &s.DeviceID, &s.UntilMS, &s.CreatedBy, &s.CreatedByID, &s.CreatedMS}
	var name *string
	if withName {
		dest = append(dest, &name)
	}
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	if name != nil {
		s.RuleName = *name
	}
	return &s, nil
}

// ActiveSnoozes are the pauses and mutes that last past now, with their
// rules' names, the ones that end first first and those without an end
// last.
func ActiveSnoozes(ctx context.Context, q store.Querier, now time.Time) ([]*Snooze, error) {
	rows, err := q.Query(ctx, `SELECT `+snoozeColumns+`, r.name FROM maintenance_snoozes s
		LEFT JOIN alert_rules r ON r.id = s.rule_id WHERE s.until_ms = 0 OR s.until_ms > ?
		ORDER BY CASE WHEN s.until_ms = 0 THEN 1 ELSE 0 END, s.until_ms, s.id`, now.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("read the paused rules: %w", err)
	}
	defer rows.Close()
	out := []*Snooze{}
	for rows.Next() {
		s, err := scanSnooze(rows, true)
		if err != nil {
			return nil, fmt.Errorf("read a paused rule: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SetSnooze pauses a rule (deviceID "") or mutes it for a device until a
// time, in place of a pause or mute of the same rule and device.
func SetSnooze(ctx context.Context, db *store.DB, s *Snooze) error {
	if s.ID == "" {
		s.ID = NewID("sz_")
	}
	return db.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM maintenance_snoozes WHERE rule_id = ? AND device_id = ?`, s.RuleID, s.DeviceID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO maintenance_snoozes (id, rule_id, device_id, until_ms, created_by, created_by_id, created_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, s.ID, s.RuleID, s.DeviceID, s.UntilMS, s.CreatedBy, s.CreatedByID, s.CreatedMS)
		return err
	})
}

// ClearSnooze ends the pause (deviceID "") or the mute of a rule now. It
// reports whether there was one that lasted.
func ClearSnooze(ctx context.Context, db *store.DB, ruleID int64, deviceID string, now time.Time) (bool, error) {
	res, err := db.Exec(ctx, `DELETE FROM maintenance_snoozes WHERE rule_id = ? AND device_id = ? AND (until_ms = 0 OR until_ms > ?)`,
		ruleID, deviceID, now.UnixMilli())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	// one that ran out already goes too; the sweep would write it as
	// resumed by itself
	_, _ = db.Exec(ctx, `DELETE FROM maintenance_snoozes WHERE rule_id = ? AND device_id = ?`, ruleID, deviceID)
	return n > 0, nil
}

// snoozed reports whether a rule is paused, or muted for the device, at t.
func (s *Service) snoozed(ctx context.Context, ruleID, deviceID string, t time.Time) bool {
	rule, err := strconv.ParseInt(ruleID, 10, 64)
	if err != nil {
		return false
	}
	var n int
	err = s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM maintenance_snoozes WHERE rule_id = ? AND (device_id = '' OR device_id = ?)
		AND (until_ms = 0 OR until_ms > ?)`,
		rule, deviceID, t.UnixMilli()).Scan(&n)
	return err == nil && n > 0
}

// resumeSnoozes removes the pauses and mutes that ran out, each with an
// audit entry. Each row is claimed by its delete, so of two instances
// that sweep at once one writes the entry.
func (s *Service) resumeSnoozes(ctx context.Context, now time.Time) {
	rows, err := s.o.DB.Query(ctx, `SELECT `+snoozeColumns+`, r.name FROM maintenance_snoozes s
		LEFT JOIN alert_rules r ON r.id = s.rule_id WHERE s.until_ms <> 0 AND s.until_ms <= ?`, now.UnixMilli())
	if err != nil {
		s.logError("Paused rules not read:", err)
		return
	}
	var due []*Snooze
	for rows.Next() {
		if sz, err := scanSnooze(rows, true); err == nil {
			due = append(due, sz)
		}
	}
	rows.Close()
	for _, sz := range due {
		res, err := s.o.DB.Exec(ctx, `DELETE FROM maintenance_snoozes WHERE id = ?`, sz.ID)
		if err != nil {
			s.logError("Paused rule not resumed:", err)
			continue
		}
		if n, _ := res.RowsAffected(); n != 1 {
			continue
		}
		rule := "Rule #" + strconv.FormatInt(sz.RuleID, 10) + ": " + sz.RuleName
		if sz.DeviceID == "" {
			s.audit(ctx, "alert_rule_resumed_automatically", rule+", paused by "+sz.CreatedBy)
		} else {
			s.audit(ctx, "alert_rule_unmuted_automatically", rule+", device "+sz.DeviceID+", muted by "+sz.CreatedBy)
		}
	}
}
