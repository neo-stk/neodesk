package automation

import (
	"context"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	fieldroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/devicefields"
)

// A rule of the type date_field_within (package alerts) takes the key of a
// date field as condition_field and N days, a whole number from 0 to
// alerts.MaxDateFieldDays, as condition_value; its comparison is always
// lte. The key is kept in alert_rule_fields, and the rule's answers carry
// it as condition_field. Rules of the other types take no
// condition_field.
//
// The rule reads the dates of every device, and its alerts reach whoever
// reads the alert history, the mails and the integrations. So only an
// account that sees every date field with the key (restricted ones need
// device.fields_restricted, an organization's need its membership or a
// server-level role) may write a rule about it: the create, and every
// change of such a rule. A key it doesn't see is refused like a key no
// field has. The alerts of a restricted field leave the date out.

// dateRefusal is a date field rule the request may not write: the code of
// its text customfields.err_<code>.
type dateRefusal struct{ code string }

var (
	refuseField = &dateRefusal{"alert_field"}
	refuseDays  = &dateRefusal{"alert_days"}
)

// failDate answers a refusal with the text in the request's language and
// the code device_field_<code>.
func failDate(w http.ResponseWriter, r *http.Request, ref *dateRefusal) {
	text := kit.T(r, "customfields.err_"+ref.code, kit.Vars("max", alerts.MaxDateFieldDays))
	kit.JSON(w, r, http.StatusBadRequest, map[string]any{"error": text, "code": "device_field_" + ref.code})
}

// checkDateField refuses a key that names no date field, or one with a
// date field the account doesn't see. present is whether at least one
// field has to exist: a rule whose field was deleted can still be
// changed, as long as the change leaves its key alone.
func (h *handlers) checkDateField(r *http.Request, key string, present bool) *dateRefusal {
	if h.d.DeviceFields == nil {
		return refuseField
	}
	all, err := h.d.DeviceFields.Fields(r.Context())
	if err != nil {
		h.log.Error("Device fields error:", err)
		return refuseField
	}
	v := fieldroutes.ViewerOf(h.d, r)
	found := 0
	for _, f := range all {
		if f.Key != key || f.Type != devicefields.TypeDate {
			continue
		}
		if !v.Sees(f) {
			return refuseField
		}
		found++
	}
	if present && found == 0 {
		return refuseField
	}
	return nil
}

// fieldKeyOf reads condition_field of a body: a text that is a field key.
func fieldKeyOf(body middleware.JSONObject) (string, bool) {
	v := jsbind.Of(body.Get("condition_field"))
	if !v.IsString() || !devicefields.ValidKey(v.Str()) {
		return "", false
	}
	return v.Str(), true
}

// validDays reports whether v is a number of days a date field rule
// takes.
func validDays(v jsbind.Value) bool {
	return finite(v) && alerts.ValidDateFieldDays(v.ToNumber())
}

// withFieldKeys adds condition_field to the rules of the type
// date_field_within: the key they watch, null when they have none.
func withFieldKeys(ctx context.Context, h *handlers, rules []record) ([]record, error) {
	var keys map[string]string
	for i, rule := range rules {
		if rule.number("condition_type").ToString() != alerts.RuleTypeDateField {
			continue
		}
		if keys == nil {
			var err error
			if keys, err = alerts.RuleFieldKeys(ctx, h.db); err != nil {
				return nil, err
			}
		}
		var value any
		if key, ok := keys[rule.text("id")]; ok {
			value = key
		}
		rules[i] = record{
			columns: append(append([]string{}, rule.columns...), "condition_field"),
			values:  append(append([]any{}, rule.values...), jsonValue{value}),
		}
	}
	return rules, nil
}

// checkSoon checks a date field rule beside the request, so that a new
// rule alerts for the dates in range at once instead of the next day.
func (h *handlers) checkSoon(id string) {
	engine := h.d.Alerts
	if engine == nil {
		return
	}
	engine.EvaluateInBackground(func(ctx context.Context) error {
		_, err := engine.CheckDateFieldRule(ctx, id)
		return err
	})
}

// dateUpdate is what a change of a rule does to its date field.
type dateUpdate struct {
	// isDate: the rule is of the type date_field_within after the change;
	// wasDate: before it
	isDate, wasDate bool
	id              int64
	// key is the field key the rule watches after the change, storedKey
	// the one it watched before
	key, storedKey string
}

// dateChange checks what a change does to a rule's date field and answers
// the refusal itself; ok is false when it did.
func (h *handlers) dateChange(w http.ResponseWriter, r *http.Request, rule *record, body middleware.JSONObject) (u dateUpdate, ok bool) {
	ctx := r.Context()
	u.id = int64(rule.number("id").ToNumber())
	newType := rule.text("condition_type")
	u.wasDate = newType == alerts.RuleTypeDateField
	if body.Has("condition_type") {
		newType = jsbind.Of(body.Get("condition_type")).ToString()
	}
	u.isDate = newType == alerts.RuleTypeDateField
	if !u.isDate {
		if body.Has("condition_field") && !jsbind.Of(body.Get("condition_field")).IsNull() {
			kit.FailText(w, r, http.StatusBadRequest, "Invalid condition_field")
			return u, false
		}
		return u, true
	}
	stored, has, err := alerts.RuleFieldKey(ctx, h.db, u.id)
	if err != nil {
		kit.InternalError(w, r, h.log, "Rule update error", err)
		return u, false
	}
	u.key, u.storedKey = stored, stored
	changed := !u.wasDate || !has
	if body.Has("condition_field") {
		key, ok := fieldKeyOf(body)
		if !ok {
			failDate(w, r, refuseField)
			return u, false
		}
		changed = changed || key != stored
		u.key = key
	} else if !has {
		failDate(w, r, refuseField)
		return u, false
	}
	if ref := h.checkDateField(r, u.key, changed); ref != nil {
		failDate(w, r, ref)
		return u, false
	}
	var days jsbind.Value
	if body.Has("condition_value") {
		days = jsbind.Of(body.Get("condition_value"))
	} else {
		var cell jsbind.Cell
		if err := h.db.QueryRow(ctx, `SELECT condition_value FROM alert_rules WHERE id = ?`, u.id).Scan(&cell); err != nil {
			kit.InternalError(w, r, h.log, "Rule update error", err)
			return u, false
		}
		days = cell.Value()
	}
	if !validDays(days) {
		failDate(w, r, refuseDays)
		return u, false
	}
	return u, true
}

// store writes the rule's field key after the change, or removes it when
// the rule watches a date field no more.
func (u dateUpdate) store(ctx context.Context, h *handlers) error {
	switch {
	case u.isDate:
		return alerts.SetRuleField(ctx, h.db, u.id, u.key)
	case u.wasDate:
		return alerts.ClearRuleField(ctx, h.db, u.id)
	}
	return nil
}
