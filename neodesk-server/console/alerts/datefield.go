package alerts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alertreading"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jobs"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
	"strings"
)

// A rule of the type date_field_within watches a date field of the
// devices: a warranty or a contract that runs out. It names the field by
// its key (table alert_rule_fields) and holds N days as its
// condition_value, 0 to MaxDateFieldDays, with the operator lte. It holds
// for a device whose date is at most N days after today, and for a date
// that has passed: the date minus today is at most N.
//
// The key names the date field of the server with that key, or the date
// fields of organizations with that key (a key is the server's or the
// organizations'); a field of an organization only counts on that
// organization's devices. A device without a value of its own has the
// field's default. The rule reads the values as devicefields.System, but
// its alerts go to people: the alert text, the mail and the integration
// event of a restricted field say that the date is within N days and
// leave the date out. Only accounts that see every date field with the
// key may save a rule about it (package routes/automation).
//
// A device raises one alert per date, not one per day: device_field_alerts
// keeps the date each rule last alerted for, per device and field.
//
// The alerts go through the Gate like every other condition. A paused
// rule, or one muted for the device, writes nothing and notes nothing, so
// the date alerts once after the pause. A maintenance window holds the
// alert: it is written marked as held, sent nowhere, and noted as held
// (device_field_alerts.held), so the window holds it once. A held alert
// doesn't count as raised: the first check after the window and its grace
// time sends it, once, and the job checks every hour while such a date
// waits. Quiet hours write the alert marked for their summary, and it
// counts as raised. A
// device alerts again when its date changes to another date that is
// within range; a date that leaves the range and comes back unchanged
// stays quiet. A rule that is checked the first time alerts once for
// every date already in range, also the ones in the past.
//
// The console checks these rules once a day (RunDateFields), and a rule
// right after it is saved; in a cluster the instance with the lease
// checks. Whichever instance checks, the state row and the alert are
// written in one transaction, so a date alerts once.

// RuleTypeDateField is the condition type of the rules that watch a date
// field.
const RuleTypeDateField = "date_field_within"

// MaxDateFieldDays is the most days ahead a date field rule looks.
const MaxDateFieldDays = 3650

// DateFieldCheckEvery is how often the job looks whether the day has
// changed since its last check.
const DateFieldCheckEvery = time.Hour

// RuleFieldKey returns the field key of a date field rule; found is false
// when the rule has none.
func RuleFieldKey(ctx context.Context, q store.Querier, ruleID int64) (key string, found bool, err error) {
	err = q.QueryRow(ctx, `SELECT field_key FROM alert_rule_fields WHERE rule_id = ?`, ruleID).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the field of alert rule %d: %w", ruleID, err)
	}
	return key, true, nil
}

// RuleFieldKeys returns the field key of every date field rule, by rule
// id as text.
func RuleFieldKeys(ctx context.Context, q store.Querier) (map[string]string, error) {
	rows, err := q.Query(ctx, `SELECT rule_id, field_key FROM alert_rule_fields`)
	if err != nil {
		return nil, fmt.Errorf("read the fields of the alert rules: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id int64
		var key string
		if err := rows.Scan(&id, &key); err != nil {
			return nil, fmt.Errorf("read the fields of the alert rules: %w", err)
		}
		out[strconv.FormatInt(id, 10)] = key
	}
	return out, rows.Err()
}

// SetRuleField sets the field key of a date field rule. A new key forgets
// the dates the rule alerted for.
func SetRuleField(ctx context.Context, q store.Querier, ruleID int64, key string) error {
	old, found, err := RuleFieldKey(ctx, q, ruleID)
	if err != nil {
		return err
	}
	if found && old == key {
		return nil
	}
	if _, err := q.Exec(ctx, `INSERT INTO alert_rule_fields (rule_id, field_key) VALUES (?, ?)
		ON CONFLICT (rule_id) DO UPDATE SET field_key = excluded.field_key`, ruleID, key); err != nil {
		return fmt.Errorf("set the field of alert rule %d: %w", ruleID, err)
	}
	if _, err := q.Exec(ctx, `DELETE FROM device_field_alerts WHERE rule_id = ?`, ruleID); err != nil {
		return fmt.Errorf("forget the alerts of alert rule %d: %w", ruleID, err)
	}
	return nil
}

// ClearRuleField removes the field key of a rule and the dates it alerted
// for: the rule watches a date field no more.
func ClearRuleField(ctx context.Context, q store.Querier, ruleID int64) error {
	for _, query := range []string{
		`DELETE FROM alert_rule_fields WHERE rule_id = ?`,
		`DELETE FROM device_field_alerts WHERE rule_id = ?`,
	} {
		if _, err := q.Exec(ctx, query, ruleID); err != nil {
			return fmt.Errorf("clear the field of alert rule %d: %w", ruleID, err)
		}
	}
	return nil
}

// ValidDateFieldDays reports whether v is a number of days a date field
// rule takes: a whole number from 0 to MaxDateFieldDays.
func ValidDateFieldDays(v float64) bool {
	return v >= 0 && v <= MaxDateFieldDays && v == math.Trunc(v)
}

// zone is the zone date field rules count days in: Options.Location, else
// the server's time zone.
func (e *Engine) zone() *time.Location {
	if e.opts.Location != nil {
		return e.opts.Location
	}
	return serverzone.Location()
}

// dayOf is the calendar day of t in loc as days since 1970.
func dayOf(t time.Time, loc *time.Location) int64 {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400
}

// CheckDateFields checks the date field rules that are on, today by the
// engine's clock, and returns how many alerts it raised.
func (e *Engine) CheckDateFields(ctx context.Context) (int, error) {
	return e.CheckDateFieldsAt(ctx, e.now(), "")
}

// CheckDateFieldRule checks one date field rule, today by the engine's
// clock: right after the rule was saved.
func (e *Engine) CheckDateFieldRule(ctx context.Context, ruleID string) (int, error) {
	return e.CheckDateFieldsAt(ctx, e.now(), ruleID)
}

// CheckDateFieldsAt checks the date field rules at the time at: only the
// rule with the id ruleID, or all of them for "". Today is at's day in
// the server's time zone (or Options.Location).
func (e *Engine) CheckDateFieldsAt(ctx context.Context, at time.Time, ruleID string) (int, error) {
	rules, err := e.store.enabledRules(ctx, RuleTypeDateField)
	if err != nil {
		return 0, fmt.Errorf("load the rules: %w", err)
	}
	if ruleID != "" {
		kept := rules[:0:0]
		for _, r := range rules {
			if r.ID.ToString() == ruleID {
				kept = append(kept, r)
			}
		}
		rules = kept
	}
	if len(rules) == 0 {
		return 0, nil
	}
	if e.opts.DeviceFields == nil {
		e.log.Error("Date field check failed: no device fields")
		return 0, nil
	}
	keys, err := RuleFieldKeys(ctx, e.opts.DB)
	if err != nil {
		return 0, err
	}
	all, err := e.opts.DeviceFields.Fields(ctx)
	if err != nil {
		return 0, err
	}
	byKey := map[string][]*devicefields.Field{}
	var used []*devicefields.Field
	wanted := map[string]bool{}
	for _, r := range rules {
		wanted[keys[r.ID.ToString()]] = true
	}
	orgFields := false
	for _, f := range all {
		if f.Type == devicefields.TypeDate && wanted[f.Key] {
			byKey[f.Key] = append(byKey[f.Key], f)
			used = append(used, f)
			orgFields = orgFields || f.OrgID != ""
		}
	}
	if len(used) == 0 {
		return 0, nil
	}

	devices, err := e.dateFieldDevices(ctx)
	if err != nil {
		return 0, err
	}
	stored, err := e.opts.DeviceFields.StoredValues(ctx, used, devices)
	if err != nil {
		return 0, err
	}
	if devices == nil {
		// Without a device list: the devices that have a value
		for id := range stored {
			devices = append(devices, id)
		}
		sort.Strings(devices)
	}
	var orgs map[string]map[string]bool
	if orgFields {
		orgs = devicefields.DeviceOrgs(ctx, e.opts.DB, devices)
	}

	today := dayOf(at, e.zone())
	raised := 0
	for _, rule := range rules {
		days, err := jsNumber(rule.ConditionValue)
		if err != nil || !ValidDateFieldDays(days) {
			continue
		}
		for _, f := range byKey[keys[rule.ID.ToString()]] {
			for _, device := range devices {
				if err := ctx.Err(); err != nil {
					return raised, err
				}
				if rule.ScopeDeviceID.Truthy() && rule.ScopeDeviceID.ToString() != device {
					continue
				}
				if f.OrgID != "" && !orgs[device][f.OrgID] {
					continue
				}
				value := f.DefaultStored()
				if sv, ok := stored[device][f.ID]; ok {
					value = sv.Value
				}
				day, ok := devicefields.ParseDate(value)
				if !ok || day-today > int64(days) {
					continue
				}
				ok, err := e.raiseDateAlert(ctx, rule, f, device, devicefields.DateOfDay(day), day-today, int64(days), at)
				if err != nil {
					e.log.Error("Failed to create alert: " + err.Error())
					continue
				}
				if ok {
					raised++
				}
			}
		}
	}
	return raised, nil
}

// dateFieldDevices is the ids of the devices a date field rule looks at:
// the device list without the deleted ones. nil, without a device list,
// means the devices that have a value.
func (e *Engine) dateFieldDevices(ctx context.Context) ([]string, error) {
	if e.opts.Devices == nil {
		return nil, nil
	}
	list, err := e.opts.Devices(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the device list: %w", err)
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, d := range list {
		if d == nil || d.Bool("soft_deleted") {
			continue
		}
		id := d.Str("id")
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, nil
}

// raiseDateAlert raises the alert of a date field rule for a device,
// unless the rule alerted for this date of the field on the device
// before. left is the date minus today in days. ok is false when it
// raised none.
func (e *Engine) raiseDateAlert(ctx context.Context, rule Rule, f *devicefields.Field, device, date string, left, days int64, at time.Time) (ok bool, err error) {
	var t texts
	name := t.of(rule.Name)
	if t.err != nil {
		return false, t.err
	}
	message := DateFieldMessage(name, f, date, left, days)
	// The mails and channel messages say it in their reader's language;
	// the stored message stays English (#646)
	label := f.Label
	if strings.TrimSpace(label) == "" {
		label = f.Key
	}
	reading := &alertreading.DateReading{Field: label, Days: days}
	if !f.Restricted {
		reading.Date, reading.Left = date, left
	}
	severity := rule.Severity.Or(jsbind.String("warning"))
	ruleID := int64(rule.ID.ToNumber())

	// The Gate first, as for every other condition: a paused or muted rule
	// writes nothing (the date alerts once after the pause), a maintenance
	// window holds the alert, quiet hours record it for their summary
	var decision Decision
	if e.opts.Gate != nil {
		sev, _ := jsString(severity)
		decision = e.opts.Gate.Decide(ctx, Due{RuleID: rule.ID.ToString(), DeviceID: device, Severity: sev, At: at})
	}
	if decision.Drop {
		return false, nil
	}
	held, newer := 0, "device_field_alerts.date_value <> excluded.date_value"
	if decision.Hold != nil {
		held = 1
	} else {
		// A date that was held is sent once the window is over
		newer += " OR device_field_alerts.held = 1"
	}

	var triggeredAt string
	mailWaits := false
	err = e.opts.DB.InTx(ctx, func(tx *store.Tx) error {
		// The row and the alert are one step: of two instances that check
		// at once, one writes the row and the other finds it
		res, err := tx.Exec(ctx, `INSERT INTO device_field_alerts (rule_id, device_id, field_id, date_value, held, alerted_ms)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (rule_id, device_id, field_id) DO UPDATE SET date_value = excluded.date_value, held = excluded.held, alerted_ms = excluded.alerted_ms
			WHERE `+newer,
			ruleID, device, f.ID, date, held, at.UnixMilli())
		if err != nil {
			return fmt.Errorf("note the alert of a date field: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		ok = true
		triggeredAt, err = CreateAlert(ctx, tx, NewAlert{RuleID: rule.ID, DeviceID: jsbind.String(device), Severity: severity, Message: jsbind.String(message), Reading: reading.Store()})
		if err != nil {
			return err
		}
		if decision.Hold == nil && !decision.Quiet {
			if rule.NotifyEmails.Truthy() && e.opts.Mail != nil {
				mailWaits, err = txStore{tx: tx}.collectMail(ctx, rule.ID, jsbind.String(device))
			}
			return err
		}
		return txStore{tx: tx}.markAlert(ctx, rule.ID, jsbind.String(device), decision)
	})
	if err != nil || !ok {
		return false, err
	}
	if decision.Hold != nil {
		e.log.Info("ALERT held by maintenance window " + decision.Hold.WindowName + ": " + message + " for " + device)
		return true, nil
	}
	if decision.Quiet {
		e.log.Info("ALERT recorded in quiet hours: " + message + " for " + device)
		return true, nil
	}
	e.log.Info("ALERT fired: " + message + " for " + device)
	if e.opts.Integrations != nil {
		sev, _ := jsString(severity)
		data := map[string]any{
			"rule_id": rule.ID.ToString(), "rule_name": name, "severity": sev, "message": message,
			"metric": RuleTypeDateField, "field": f.Key, "field_label": label, "days": days, "triggered_at": triggeredAt,
		}
		if !f.Restricted {
			data["date"], data["days_left"] = date, left
		}
		e.opts.Integrations.Emit(ctx, integrations.Event{
			Type: integrations.AlertRaised, Device: &integrations.Device{ID: device}, Subject: name,
			Link: integrations.DeviceLink(device), Data: data,
		})
	}
	if rule.NotifyEmails.Truthy() && e.opts.Mail != nil && !mailWaits {
		e.mailAlert(ctx, rule.ID,
			mail.Alert{Severity: severity, DeviceID: jsbind.String(device), Message: jsbind.String(message), TriggeredAt: jsbind.String(triggeredAt), DateReading: reading},
			mail.AlertRule{
				Name: rule.Name, Description: rule.Description, ConditionType: rule.ConditionType,
				ConditionOp: rule.ConditionOp, ConditionValue: rule.ConditionValue, NotifyEmails: rule.NotifyEmails,
			})
	}
	return true, nil
}

// DateFieldMessage is the text of a date field alert: the rule's name,
// the field's key, its date and how far it is from today. A restricted
// field's date stays out: the alert history, the mail and the
// integrations reach people who may not see it.
func DateFieldMessage(rule string, f *devicefields.Field, date string, left, days int64) string {
	within := "within " + plural(days, "day")
	if days == 0 {
		within = "today or before"
	}
	if f.Restricted {
		return rule + ": " + f.Key + " is " + within + " (restricted field)"
	}
	when := "today"
	switch {
	case left > 0:
		when = "in " + plural(left, "day")
	case left < 0:
		when = plural(-left, "day") + " ago"
	}
	return rule + ": " + f.Key + " = " + date + ", " + when + " (" + within + ")"
}

func plural(n int64, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.FormatInt(n, 10) + " " + word + "s"
}

// RunDateFields is the console's "date field alerts" job: once an hour it
// looks whether the day has changed since its last check (by the engine's
// clock, in its time zone) and checks the date field rules when it has,
// the first time an hour after the start, and every hour while a held
// date waits to be sent. A tick while the lease is
// elsewhere checks nothing; a check that fails is tried again an hour
// later.
func (e *Engine) RunDateFields(ctx context.Context) {
	ticker := time.NewTicker(e.opts.DateFieldsEvery)
	defer ticker.Stop()
	// Each tick carries the engine's clock
	times := make(chan time.Time)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			select {
			case times <- e.now():
			case <-ctx.Done():
				return
			}
		}
	}()
	e.dateFieldsOn(ctx, times)
}

// heldDates reports whether a maintenance window held the alert of a date
// that has not been sent since.
func (e *Engine) heldDates(ctx context.Context) bool {
	var one int
	err := e.opts.DB.QueryRow(ctx, `SELECT 1 FROM device_field_alerts WHERE held = 1 LIMIT 1`).Scan(&one)
	return err == nil
}

// dateFieldsOn runs the job until ctx ends: a tick is the time to check
// at.
func (e *Engine) dateFieldsOn(ctx context.Context, ticks <-chan time.Time) {
	last := int64(math.MinInt64)
	var now time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case now = <-ticks:
		}
		if e.opts.DateFieldsLease != nil && !e.opts.DateFieldsLease() {
			continue
		}
		day := dayOf(now, e.zone())
		// Once a day, and every tick while a maintenance window held a
		// date: it goes out with the first tick after the window
		if day == last && !e.heldDates(ctx) {
			continue
		}
		n, err := e.CheckDateFieldsAt(ctx, now, "")
		if ctx.Err() != nil {
			return
		}
		if n > 0 || err != nil {
			jobs.Ran(ctx, err)
		}
		if err != nil {
			e.log.Error("Date field check failed: " + err.Error())
			continue
		}
		last = day
	}
}
