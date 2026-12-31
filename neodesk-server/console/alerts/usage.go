package alerts

import (
	"context"
	"fmt"
	"math"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alertreading"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Usage is what a device's heartbeat says about its load. A value the
// device didn't send is nil and checks nothing.
type Usage struct {
	// CPU and Memory are in percent.
	CPU, Memory *float64
	// FullestDisk is the used part of the device's fullest disk in
	// percent, not of all its disks together.
	FullestDisk *float64
	// AllDisks is the used part of all disks together, from an app that
	// doesn't tell its fullest one. The fullest disk is at least as full,
	// so rules for "greater than" and "greater or equal" take it instead;
	// the other comparisons wait for the exact value. It is not used
	// beside FullestDisk.
	AllDisks *float64
	// IdleSeconds is the time without input.
	IdleSeconds *float64
	// IdleEnded says that the device doesn't share its idle time any more,
	// which ends the stretches of the rules on it.
	IdleEnded bool
}

// readings are the values by the condition type that watches them, rounded
// as the alert shows them.
func (u Usage) readings() map[string]float64 {
	out := map[string]float64{}
	add := func(metricType string, v *float64, scale float64) {
		if v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) {
			out[metricType] = math.Round(*v*scale) / scale
		}
	}
	add("cpu_usage", u.CPU, 10)
	add("memory_usage", u.Memory, 1)
	add("disk_usage", u.FullestDisk, 10)
	if u.FullestDisk == nil {
		add(alertreading.AllDisks, u.AllDisks, 10)
	}
	add("idle_duration", u.IdleSeconds, 1)
	return out
}

// measureFor is the reading a rule is checked with, "" for none.
func measureFor(rule Rule, readings map[string]float64) string {
	metricType := rule.ConditionType.ToString()
	if _, ok := readings[metricType]; ok && metricType != alertreading.AllDisks {
		return metricType
	}
	op := rule.ConditionOp.ToString()
	if _, ok := readings[alertreading.AllDisks]; ok && metricType == "disk_usage" && (op == "gt" || op == "gte") {
		return alertreading.AllDisks
	}
	return ""
}

// RuleTypeIdle is the condition type of the rules on idle time.
const RuleTypeIdle = "idle_duration"

// MinIdleSeconds is the shortest idle time a rule can ask for.
const MinIdleSeconds = 600

// IdleRuleRuns reports whether a rule on idle time with this comparison and
// threshold is checked with what the apps report: only "greater than", and
// ten minutes or more. Any other one would show when somebody comes and
// goes, and nobody shall build a time clock from it.
func IdleRuleRuns(op, value jsbind.Value) bool {
	return op.ToString() == "gt" && value.ToNumber() >= MinIdleSeconds
}

// EvaluateUsage checks the usage of a device's heartbeat against the
// enabled rules.
//
// Heartbeats come every few minutes for as long as a device is on, and a
// full disk stays full. So the time a condition has held without a break
// is kept (alert_over), and the cooldown is at least that long: one
// stretch over a limit raises one alert per rule, as one stretch offline
// does. A reading on the other side of the limit ends the stretch, and so
// does a change of the rule's condition or turning the rule off. A device
// a maintenance window or a mute held back raises its alert once that is
// over, if the condition still holds.
func (e *Engine) EvaluateUsage(ctx context.Context, deviceID string, usage Usage) error {
	readings := usage.readings()
	if deviceID != "" && usage.IdleEnded {
		if err := endIdleStretches(ctx, e.opts.DB, deviceID); err != nil {
			return err
		}
	}
	if deviceID == "" || len(readings) == 0 {
		return nil
	}
	var rules []Rule
	device := jsbind.String(deviceID)
	for _, rule := range e.loadRules(ctx, "") {
		if measureFor(rule, readings) == "" {
			continue
		}
		if rule.ScopeDeviceID.Truthy() && !strictEqual(rule.ScopeDeviceID, device) {
			continue
		}
		rules = append(rules, rule)
	}
	if len(rules) == 0 {
		return nil
	}
	over, err := stretches(ctx, e.opts.DB, deviceID)
	if err != nil {
		return err
	}
	for _, rule := range rules {
		metricType := rule.ConditionType.ToString()
		measure := measureFor(rule, readings)
		value := readings[measure]
		op, err := jsString(rule.ConditionOp)
		if err != nil {
			return err
		}
		holds, err := EvalCondition(jsbind.Number(value), op, rule.ConditionValue)
		if err != nil {
			return err
		}
		id := int64(rule.ID.ToNumber())
		condition := metricType + " " + op + " " + rule.ConditionValue.ToString()
		since, known := over[id]
		if !holds {
			if known {
				if err := endStretch(ctx, e.opts.DB, id, deviceID); err != nil {
					return err
				}
			}
			continue
		}
		var held float64
		if known && since.condition == condition {
			// The alert was written after the stretch began; the margin
			// covers times cut to whole seconds
			held = since.seconds + 2
		} else if err := beginStretch(ctx, e.opts.DB, id, deviceID, condition); err != nil {
			return err
		}
		if err := e.evaluateAgainst(ctx, []Rule{rule}, device, measure, value, held, true); err != nil {
			return err
		}
	}
	return nil
}

// stretch is a condition that holds for a device without a break.
type stretch struct {
	condition string
	seconds   float64
}

// nowMs is the database's clock in milliseconds, the clock the cooldown is
// checked against.
func nowMs(q store.Querier) string {
	return q.Pick(`CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)`,
		`CAST(EXTRACT(EPOCH FROM NOW()) * 1000 AS BIGINT)`)
}

// stretches reads the conditions that held at the device's last reading,
// by rule.
func stretches(ctx context.Context, db *store.DB, deviceID string) (map[int64]stretch, error) {
	rows, err := db.Query(ctx, `SELECT rule_id, condition, `+nowMs(db)+` - since_ms FROM alert_over WHERE device_id = ?`, deviceID)
	if err != nil {
		return nil, fmt.Errorf("read since when alert conditions hold: %w", err)
	}
	defer rows.Close()
	out := map[int64]stretch{}
	for rows.Next() {
		var id, ms int64
		var s stretch
		if err := rows.Scan(&id, &s.condition, &ms); err != nil {
			return nil, fmt.Errorf("read since when alert conditions hold: %w", err)
		}
		s.seconds = math.Ceil(math.Max(0, float64(ms)) / 1000)
		out[id] = s
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read since when alert conditions hold: %w", err)
	}
	return out, nil
}

// beginStretch notes that a rule's condition holds from now on. Of two
// reports that arrive together the first one's time stays.
func beginStretch(ctx context.Context, db *store.DB, ruleID int64, deviceID, condition string) error {
	_, err := db.Exec(ctx, `INSERT INTO alert_over (rule_id, device_id, condition, since_ms) VALUES (?, ?, ?, `+nowMs(db)+`)
		ON CONFLICT (rule_id, device_id) DO UPDATE SET condition = excluded.condition, since_ms = excluded.since_ms
		WHERE alert_over.condition <> excluded.condition`, ruleID, deviceID, condition)
	if err != nil {
		return fmt.Errorf("note since when an alert condition holds: %w", err)
	}
	return nil
}

func endStretch(ctx context.Context, db *store.DB, ruleID int64, deviceID string) error {
	if _, err := db.Exec(ctx, `DELETE FROM alert_over WHERE rule_id = ? AND device_id = ?`, ruleID, deviceID); err != nil {
		return fmt.Errorf("note that an alert condition no longer holds: %w", err)
	}
	return nil
}

// endIdleStretches drops since when rules on idle time hold for a device.
// Every report of a device that doesn't share comes here, so it writes only
// when there is something to drop.
func endIdleStretches(ctx context.Context, db *store.DB, deviceID string) error {
	const stretches = ` FROM alert_over WHERE device_id = ? AND rule_id IN (SELECT id FROM alert_rules WHERE condition_type = ?)`
	found, err := db.Exists(ctx, `SELECT 1`+stretches+` LIMIT 1`, deviceID, RuleTypeIdle)
	if err == nil && found {
		_, err = db.Exec(ctx, `DELETE`+stretches, deviceID, RuleTypeIdle)
	}
	if err != nil {
		return fmt.Errorf("forget since when a device is idle: %w", err)
	}
	return nil
}

// ForgetStretches drops since when a rule's condition holds, for every
// device: the rule was turned off or deleted, and checks each device anew
// when it is on again.
func ForgetStretches(ctx context.Context, db *store.DB, ruleID int64) error {
	if _, err := db.Exec(ctx, `DELETE FROM alert_over WHERE rule_id = ?`, ruleID); err != nil {
		return fmt.Errorf("forget since when the condition of alert rule %d holds: %w", ruleID, err)
	}
	return nil
}
