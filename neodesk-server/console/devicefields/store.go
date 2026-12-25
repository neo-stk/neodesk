package devicefields

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Service keeps the definitions and the values.
type Service struct {
	db  *store.DB
	now func() time.Time
	// keeps reports whether the integration a kept_by mark names still
	// keeps its fields (SetKeeper); nil: every mark keeps.
	keeps func(ctx context.Context, q store.Querier, keptBy string) bool
}

// New returns the service on a migrated database.
func New(db *store.DB) *Service {
	return &Service{db: db, now: time.Now}
}

// DB is the database the service works on.
func (s *Service) DB() *store.DB { return s.db }

func (s *Service) nowMS() int64 { return s.now().UnixMilli() }

// querier is a database or a transaction.
type querier interface {
	Query(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRow(ctx context.Context, query string, args ...any) *sql.Row
	Exec(ctx context.Context, query string, args ...any) (sql.Result, error)
}

const fieldColumns = `id, org_id, field_key, label, type, help, default_value, required, restricted, personal, multiple, choices, next_choice, position, created_ms, updated_ms, kept_by`

func scanField(scan func(dest ...any) error) (*Field, error) {
	var f Field
	var required, restricted, personal, multiple flag
	var choices string
	if err := scan(&f.ID, &f.OrgID, &f.Key, &f.Label, &f.Type, &f.Help, &f.stored,
		&required, &restricted, &personal, &multiple, &choices, &f.nextChoice, &f.Position, &f.CreatedMS, &f.UpdatedMS, &f.KeptBy); err != nil {
		return nil, err
	}
	f.Required, f.Restricted, f.Personal, f.Multiple = bool(required), bool(restricted), bool(personal), bool(multiple)
	f.Choices = []Choice{}
	if choices != "" {
		_ = json.Unmarshal([]byte(choices), &f.Choices)
	}
	f.Default = f.Value(f.stored)
	return &f, nil
}

// flag scans a flag column: 0 or 1 on SQLite, a boolean on PostgreSQL.
type flag bool

func (f *flag) Scan(src any) error {
	switch v := src.(type) {
	case bool:
		*f = flag(v)
	case int64:
		*f = v != 0
	case nil:
		*f = false
	default:
		return fmt.Errorf("device fields: flag of type %T", src)
	}
	return nil
}

// Fields returns every field: the server's, then each organization's, each
// in its order.
func (s *Service) Fields(ctx context.Context) ([]*Field, error) {
	return fieldsOf(ctx, s.db)
}

func fieldsOf(ctx context.Context, q querier) ([]*Field, error) {
	rows, err := q.Query(ctx, `SELECT `+fieldColumns+` FROM device_field_defs ORDER BY org_id, position, id`)
	if err != nil {
		return nil, fmt.Errorf("device fields: list: %w", err)
	}
	defer rows.Close()
	out := []*Field{}
	for rows.Next() {
		f, err := scanField(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("device fields: list: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Field returns one field; a field that doesn't exist is the refusal
// not_found.
func (s *Service) Field(ctx context.Context, id int64) (*Field, error) {
	return fieldOf(ctx, s.db, id)
}

func fieldOf(ctx context.Context, q querier, id int64) (*Field, error) {
	f, err := scanField(q.QueryRow(ctx, `SELECT `+fieldColumns+` FROM device_field_defs WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, refuse(http.StatusNotFound, "not_found", "No such device field")
	}
	if err != nil {
		return nil, fmt.Errorf("device fields: read %d: %w", id, err)
	}
	return f, nil
}

// Visible is the fields the viewer sees, in order.
func Visible(fields []*Field, v *Viewer) []*Field {
	out := []*Field{}
	for _, f := range fields {
		if v.Sees(f) {
			out = append(out, f)
		}
	}
	return out
}

// ByKey finds the field with the key among fields, nil for none.
func ByKey(fields []*Field, key string) *Field {
	for _, f := range fields {
		if f.Key == key {
			return f
		}
	}
	return nil
}

// ChoiceInput is a value of a choice list as a definition gives it: the id
// of a value that exists (to keep or rename it), 0 for a new one.
type ChoiceInput struct {
	ID    int64  `json:"id"`
	Label string `json:"label"`
}

// Input is a new field, or a change with only the members that are set.
type Input struct {
	OrgID      *string        `json:"org_id"`
	Key        *string        `json:"key"`
	Label      *string        `json:"label"`
	Type       *string        `json:"type"`
	Help       *string        `json:"help"`
	Default    any            `json:"-"`
	HasDefault bool           `json:"-"`
	Required   *bool          `json:"required"`
	Restricted *bool          `json:"restricted"`
	Personal   *bool          `json:"personal"`
	Multiple   *bool          `json:"multiple"`
	Choices    *[]ChoiceInput `json:"choices"`
	// Unseen says the account making the change doesn't see restricted
	// fields' values: it changes nothing of a restricted field that shows
	// them or tells something about them (tellsValues)
	Unseen bool `json:"-"`
}

// apply puts the members of in that are set on f and checks the result.
func (in Input) apply(f *Field) error {
	if in.Label != nil {
		f.Label = cleanText(*in.Label)
	}
	if f.Label == "" {
		return bad("label_required", "A field needs a label")
	}
	if chars(f.Label) > MaxLabel {
		return bad("label_too_long", "A label takes at most %d characters", MaxLabel)
	}
	if in.Type != nil {
		f.Type = strings.TrimSpace(*in.Type)
	}
	if !knownType(f.Type) {
		return bad("bad_type", "The type must be one of %s", strings.Join(Types, ", "))
	}
	if in.Help != nil {
		f.Help = cleanText(*in.Help)
	}
	if chars(f.Help) > MaxHelp {
		return bad("help_too_long", "A help text takes at most %d characters", MaxHelp)
	}
	if in.Required != nil {
		f.Required = *in.Required
	}
	if in.Restricted != nil {
		f.Restricted = *in.Restricted
	}
	if in.Personal != nil {
		f.Personal = *in.Personal
	}
	if in.Multiple != nil {
		f.Multiple = *in.Multiple
	}
	if f.Type != TypeChoice {
		f.Multiple = false
	}
	if in.Choices != nil {
		if err := f.setChoices(*in.Choices); err != nil {
			return err
		}
	}
	if f.Type != TypeChoice {
		f.Choices = []Choice{}
	} else if len(f.Choices) == 0 {
		return bad("choices_required", "A choice field needs at least one value")
	}
	return nil
}

// setChoices makes the list the given values in their order: a value with
// the id of one that exists keeps its id and takes the new label, a value
// without an id gets a new one.
func (f *Field) setChoices(list []ChoiceInput) error {
	if len(list) > MaxChoices {
		return bad("too_many_choices", "A choice field has at most %d values", MaxChoices)
	}
	seen := map[string]bool{}
	out := make([]Choice, 0, len(list))
	for _, c := range list {
		label := cleanText(c.Label)
		if label == "" {
			return bad("choice_label_required", "Every value of the list needs a label")
		}
		if chars(label) > MaxLabel {
			return bad("label_too_long", "A label takes at most %d characters", MaxLabel)
		}
		if strings.Contains(label, ChoiceSeparator) {
			return bad("choice_label_separator", "A value of the list can't contain %q", ChoiceSeparator)
		}
		if seen[strings.ToLower(label)] {
			return bad("choice_duplicate", "The list has %q twice", label)
		}
		seen[strings.ToLower(label)] = true
		id := c.ID
		if id != 0 && f.choiceByID(id) == nil {
			id = 0
		}
		for _, taken := range out {
			if taken.ID == id {
				id = 0
			}
		}
		if id == 0 {
			if f.nextChoice < 1 {
				f.nextChoice = 1
			}
			id = f.nextChoice
			f.nextChoice++
		}
		out = append(out, Choice{ID: id, Label: label})
	}
	f.Choices = out
	return nil
}

// Create stores a new field at the end of its scope's order. The viewer
// must manage the scope (checked by the caller).
func (s *Service) Create(ctx context.Context, in Input) (*Field, error) {
	return s.create(ctx, in, "")
}

func (s *Service) create(ctx context.Context, in Input, keptBy string) (*Field, error) {
	var f *Field
	err := s.db.InTx(ctx, func(tx *store.Tx) error {
		var err error
		f, err = s.createIn(ctx, tx, in, keptBy)
		return err
	})
	if err != nil && IsRefusal(err) == nil {
		return nil, fmt.Errorf("device fields: create: %w", err)
	}
	return f, err
}

func (s *Service) createIn(ctx context.Context, tx *store.Tx, in Input, keptBy string) (*Field, error) {
	f := &Field{Choices: []Choice{}, nextChoice: 1, KeptBy: keptBy}
	if in.OrgID != nil {
		f.OrgID = strings.TrimSpace(*in.OrgID)
	}
	if in.Key != nil {
		f.Key = strings.TrimSpace(*in.Key)
	}
	if !ValidKey(f.Key) {
		return nil, bad("bad_key", "A key is a lowercase letter, then lowercase letters, digits and underscores, at most %d long", MaxKey)
	}
	if in.Type == nil {
		return nil, bad("bad_type", "The type must be one of %s", strings.Join(Types, ", "))
	}
	if err := in.apply(f); err != nil {
		return nil, err
	}
	if in.HasDefault {
		if err := f.setDefault(in.Default); err != nil {
			return nil, err
		}
	}
	if err := keyFree(ctx, tx, f.OrgID, f.Key, 0); err != nil {
		return nil, err
	}
	var count, last int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*), COALESCE(MAX(position), 0) FROM device_field_defs WHERE org_id = ?`, f.OrgID).Scan(&count, &last); err != nil {
		return nil, err
	}
	if count >= MaxFields {
		return nil, refuse(http.StatusConflict, "too_many_fields", "There are %d fields already, the most there can be", MaxFields)
	}
	f.Position = last + 1
	f.CreatedMS = httpx.MilliTime(s.nowMS())
	f.UpdatedMS = f.CreatedMS
	choices, _ := json.Marshal(f.Choices)
	id, err := tx.Insert(ctx, `INSERT INTO device_field_defs (org_id, field_key, label, type, help, default_value, required, restricted, personal, multiple, choices, next_choice, position, created_ms, updated_ms, kept_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.OrgID, f.Key, f.Label, f.Type, f.Help, f.stored, dbBool(tx, f.Required), dbBool(tx, f.Restricted), dbBool(tx, f.Personal), dbBool(tx, f.Multiple),
		string(choices), f.nextChoice, f.Position, f.CreatedMS, f.UpdatedMS, f.KeptBy)
	if err != nil {
		return nil, err
	}
	f.ID = id
	f.Default = f.Value(f.stored)
	return f, nil
}

// keyFree refuses a key that a field of the same scope has, or that would
// meet another field's key on the same devices: a field of the server and
// a field of an organization can't share a key.
func keyFree(ctx context.Context, q querier, orgID, key string, except int64) error {
	query := `SELECT COUNT(*) FROM device_field_defs WHERE field_key = ? AND id <> ? AND (org_id = ? OR org_id = '' OR ? = '')`
	var n int64
	if err := q.QueryRow(ctx, query, key, except, orgID, orgID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		ref := refuse(http.StatusConflict, "key_taken", "Another field has the key %s", key)
		ref.Key = key
		return ref
	}
	return nil
}

// setDefault sets the default value, nil or "" for none.
func (f *Field) setDefault(v any) error {
	p, err := f.Parse(v)
	if err != nil {
		if r := IsRefusal(err); r != nil {
			r.Code = "bad_default"
			r.English = "The default value doesn't fit: " + r.English
		}
		return err
	}
	f.stored = p.Stored
	if p.Empty {
		f.stored = ""
	}
	return nil
}

// Change is what Update did: the field before and after, and how many
// stored values it changed to fit a new type or list.
type Change struct {
	Before, After *Field
	Converted     int
}

// Update changes a field. A new type, a choice field that now holds one
// value, or a value removed from a choice list must fit every stored
// value, else nothing changes and the refusal type_misfit (409) counts the
// values that don't fit. The key and the organization never change.
func (s *Service) Update(ctx context.Context, id int64, in Input) (*Change, error) {
	var change Change
	err := s.db.InTx(ctx, func(tx *store.Tx) error {
		before, err := fieldOf(ctx, tx, id)
		if err != nil {
			return err
		}
		if s.kept(ctx, tx, before) {
			return keptRefusal(before)
		}
		if in.Key != nil && strings.TrimSpace(*in.Key) != before.Key {
			return bad("key_fixed", "A field's key can't change")
		}
		if in.OrgID != nil && strings.TrimSpace(*in.OrgID) != before.OrgID {
			return bad("org_fixed", "A field can't move to another organization")
		}
		after := *before
		after.Choices = append([]Choice(nil), before.Choices...)
		if err := in.apply(&after); err != nil {
			return err
		}
		if in.Unseen && before.Restricted && tellsValues(before, &after) {
			return refuse(http.StatusForbidden, "restricted_change", "Only an account that sees restricted device fields can change this field's type or list, or open it to everyone")
		}
		// The default goes through the new type: kept when it fits, else
		// refused unless a new one is given
		if in.HasDefault {
			if err := after.setDefault(in.Default); err != nil {
				return err
			}
		} else if before.stored != "" {
			p, ok := after.fits(before, before.stored)
			if !ok {
				return bad("bad_default", "The default value doesn't fit the new type")
			}
			after.stored = p.Stored
		}
		converted, err := convertValues(ctx, tx, before, &after)
		if err != nil {
			return err
		}
		if err := convertPresets(ctx, tx, before, &after); err != nil {
			return err
		}
		after.UpdatedMS = httpx.MilliTime(s.nowMS())
		choices, _ := json.Marshal(after.Choices)
		if _, err := tx.Exec(ctx, `UPDATE device_field_defs SET label = ?, type = ?, help = ?, default_value = ?, required = ?, restricted = ?, personal = ?, multiple = ?,
			choices = ?, next_choice = ?, updated_ms = ? WHERE id = ?`,
			after.Label, after.Type, after.Help, after.stored, dbBool(tx, after.Required), dbBool(tx, after.Restricted), dbBool(tx, after.Personal), dbBool(tx, after.Multiple),
			string(choices), after.nextChoice, after.UpdatedMS, id); err != nil {
			return err
		}
		after.Default = after.Value(after.stored)
		change = Change{Before: before, After: &after, Converted: converted}
		return nil
	})
	if err != nil {
		if IsRefusal(err) != nil {
			return nil, err
		}
		return nil, fmt.Errorf("device fields: change %d: %w", id, err)
	}
	return &change, nil
}

// convertValues rewrites the stored values of a field whose type, list or
// number of values changed, or refuses with the count of values that
// don't fit.
func convertValues(ctx context.Context, tx *store.Tx, before, after *Field) (int, error) {
	if !needsCheck(before, after) {
		return 0, nil
	}
	rows, err := tx.Query(ctx, `SELECT device_id, value FROM device_field_values WHERE field_id = ?`, before.ID)
	if err != nil {
		return 0, err
	}
	type rewrite struct {
		device string
		p      Parsed
	}
	var rewrites []rewrite
	misfits := 0
	for rows.Next() {
		var device, stored string
		if err := rows.Scan(&device, &stored); err != nil {
			rows.Close()
			return 0, err
		}
		p, ok := after.fits(before, stored)
		if !ok || p.Empty {
			misfits++
			continue
		}
		rewrites = append(rewrites, rewrite{device, p})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if misfits > 0 {
		r := refuse(http.StatusConflict, "type_misfit", "%d stored values don't fit the change", misfits)
		r.Count = misfits
		return 0, r
	}
	for _, w := range rewrites {
		if _, err := tx.Exec(ctx, `UPDATE device_field_values SET value = ?, value_num = ? WHERE field_id = ? AND device_id = ?`,
			w.p.Stored, numArg(w.p.Num), before.ID, w.device); err != nil {
			return 0, err
		}
	}
	return len(rewrites), nil
}

// convertPresets rewrites the presets of enrollment tokens for a field
// whose type, list or number of values changed: a preset that fits the
// new field takes its stored form, one that doesn't fit goes (presets
// don't hold a change back the way values do).
func convertPresets(ctx context.Context, tx *store.Tx, before, after *Field) error {
	if !needsCheck(before, after) {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT token_id, value FROM device_field_presets WHERE field_id = ?`, before.ID)
	if err != nil {
		return err
	}
	type rewrite struct {
		token int64
		p     Parsed
		ok    bool
	}
	var rewrites []rewrite
	for rows.Next() {
		var token int64
		var stored string
		if err := rows.Scan(&token, &stored); err != nil {
			rows.Close()
			return err
		}
		p, ok := after.fits(before, stored)
		rewrites = append(rewrites, rewrite{token, p, ok && !p.Empty})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, w := range rewrites {
		if !w.ok {
			if _, err := tx.Exec(ctx, `DELETE FROM device_field_presets WHERE field_id = ? AND token_id = ?`, before.ID, w.token); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE device_field_presets SET value = ? WHERE field_id = ? AND token_id = ?`, w.p.Stored, before.ID, w.token); err != nil {
			return err
		}
	}
	return nil
}

// tellsValues reports whether a change of a restricted field gives its
// values away: opening it shows them, and another type or list is refused
// with how many of them don't fit, so trying lists would find them out.
func tellsValues(before, after *Field) bool {
	return !after.Restricted || before.Type != after.Type || before.Multiple != after.Multiple || !slices.Equal(before.Choices, after.Choices)
}

// needsCheck reports whether a change of a field can make stored values
// misfit: another type, one value instead of several, or a value gone
// from the list.
func needsCheck(before, after *Field) bool {
	if before.Type != after.Type || (before.Multiple && !after.Multiple) {
		return true
	}
	if after.Type == TypeChoice {
		for _, c := range before.Choices {
			if after.choiceByID(c.ID) == nil {
				return true
			}
		}
	}
	return false
}

// Delete removes a field with its values and returns how many devices had
// a value of it.
func (s *Service) Delete(ctx context.Context, id int64) (*Field, int, error) {
	var f *Field
	var n int
	err := s.db.InTx(ctx, func(tx *store.Tx) error {
		var err error
		if f, err = fieldOf(ctx, tx, id); err != nil {
			return err
		}
		if s.kept(ctx, tx, f) {
			return keptRefusal(f)
		}
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM device_field_values WHERE field_id = ?`, id).Scan(&n); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM device_field_values WHERE field_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM device_field_presets WHERE field_id = ?`, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM device_field_defs WHERE id = ?`, id)
		return err
	})
	if err != nil {
		if IsRefusal(err) != nil {
			return nil, 0, err
		}
		return nil, 0, fmt.Errorf("device fields: delete %d: %w", id, err)
	}
	return f, n, nil
}

// CountValues is how many devices have a stored value of the field.
func (s *Service) CountValues(ctx context.Context, id int64) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM device_field_values WHERE field_id = ?`, id).Scan(&n)
	return n, err
}

// Reorder puts the fields of a scope in the order of ids. ids must name
// every field of the scope once.
func (s *Service) Reorder(ctx context.Context, orgID string, ids []int64) error {
	return s.db.InTx(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM device_field_defs WHERE org_id = ?`, orgID)
		if err != nil {
			return err
		}
		have := map[int64]bool{}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			have[id] = true
		}
		rows.Close()
		seen := map[int64]bool{}
		for _, id := range ids {
			if !have[id] || seen[id] {
				return bad("bad_order", "The order must name every field of the scope once")
			}
			seen[id] = true
		}
		if len(seen) != len(have) {
			return bad("bad_order", "The order must name every field of the scope once")
		}
		now := s.nowMS()
		for i, id := range ids {
			if _, err := tx.Exec(ctx, `UPDATE device_field_defs SET position = ?, updated_ms = ? WHERE id = ?`, i+1, now, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// Stored is one stored value.
type Stored struct {
	Value     string
	UpdatedMS int64
	UpdatedBy int64
}

// StoredValues reads the stored values of fields for devices: deviceIDs
// nil reads every device. The answer maps device, then field id.
func (s *Service) StoredValues(ctx context.Context, fields []*Field, deviceIDs []string) (map[string]map[int64]Stored, error) {
	out := map[string]map[int64]Stored{}
	err := s.readValues(ctx, `device_id, field_id, value, updated_ms, updated_by_id`, fields, deviceIDs, func(rows *sql.Rows) (string, error) {
		var device string
		var field int64
		var v Stored
		var by sql.NullInt64
		if err := rows.Scan(&device, &field, &v.Value, &v.UpdatedMS, &by); err != nil {
			return "", err
		}
		v.UpdatedBy = by.Int64
		m := out[device]
		if m == nil {
			m = map[int64]Stored{}
			out[device] = m
		}
		m[field] = v
		return device, nil
	}, func(device string) { delete(out, device) })
	return out, err
}

// storedText reads the stored values of fields for devices as text, by
// device and then field id: StoredValues without who changed them when.
func (s *Service) storedText(ctx context.Context, fields []*Field, deviceIDs []string) (map[string]map[int64]string, error) {
	out := make(map[string]map[int64]string, len(deviceIDs))
	err := s.readValues(ctx, `device_id, field_id, value`, fields, deviceIDs, func(rows *sql.Rows) (string, error) {
		var device, value string
		var field int64
		if err := rows.Scan(&device, &field, &value); err != nil {
			return "", err
		}
		m := out[device]
		if m == nil {
			m = make(map[int64]string, len(fields))
			out[device] = m
		}
		m[field] = value
		return device, nil
	}, func(device string) { delete(out, device) })
	return out, err
}

// Reading the values of a list of devices: up to inBatch device ids go
// into one query, a longer list into several; a list of more than
// readAll ids reads every value of the fields and keeps those of the
// devices of the list (one scan is quicker then than many lookups).
const (
	inBatch = 500
	readAll = 4000
)

// readValues runs scan on every row of device_field_values (the columns
// given) of fields and deviceIDs (nil for every device). scan returns the
// row's device; forget takes out what scan kept of a device that a read
// of every value found but the list doesn't name.
func (s *Service) readValues(ctx context.Context, columns string, fields []*Field, deviceIDs []string, scan func(*sql.Rows) (string, error), forget func(string)) error {
	if len(fields) == 0 || (deviceIDs != nil && len(deviceIDs) == 0) {
		return nil
	}
	fieldIDs := make([]any, 0, len(fields))
	for _, f := range fields {
		fieldIDs = append(fieldIDs, f.ID)
	}
	base := `SELECT ` + columns + ` FROM device_field_values WHERE field_id IN (` + placeholders(len(fieldIDs)) + `)`
	run := func(query string, args []any, want map[string]bool) error {
		rows, err := s.db.Query(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("device fields: read values: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			device, err := scan(rows)
			if err != nil {
				return fmt.Errorf("device fields: read values: %w", err)
			}
			if want != nil && !want[device] {
				forget(device)
			}
		}
		return rows.Err()
	}
	if deviceIDs == nil {
		return run(base, fieldIDs, nil)
	}
	if len(deviceIDs) > readAll {
		want := make(map[string]bool, len(deviceIDs))
		for _, d := range deviceIDs {
			want[d] = true
		}
		return run(base, fieldIDs, want)
	}
	for start := 0; start < len(deviceIDs); start += inBatch {
		batch := deviceIDs[start:min(start+inBatch, len(deviceIDs))]
		args := append(make([]any, 0, len(fieldIDs)+len(batch)), fieldIDs...)
		for _, d := range batch {
			args = append(args, d)
		}
		if err := run(base+` AND device_id IN (`+placeholders(len(batch))+`)`, args, nil); err != nil {
			return err
		}
	}
	return nil
}

// Values are the values of the fields the viewer sees for devices, by
// device and then key, as JSON gives them (Field.Value). A device without
// a stored value has the field's default; a field of an organization only
// shows on that organization's devices. Empty values are left out.
func (s *Service) Values(ctx context.Context, v *Viewer, deviceIDs []string) (map[string]map[string]any, []*Field, error) {
	return s.values(ctx, v, deviceIDs, false)
}

// values is Values; orgNulls keeps an organization's field without a
// value as nil on the organization's devices (ListValues).
func (s *Service) values(ctx context.Context, v *Viewer, deviceIDs []string, orgNulls bool) (map[string]map[string]any, []*Field, error) {
	all, err := s.Fields(ctx)
	if err != nil {
		return nil, nil, err
	}
	fields := Visible(all, v)
	out := make(map[string]map[string]any, len(deviceIDs))
	if len(fields) == 0 {
		return out, fields, nil
	}
	stored, err := s.storedText(ctx, fields, deviceIDs)
	if err != nil {
		return nil, nil, err
	}
	var orgs map[string]map[string]bool
	if hasOrgFields(fields) {
		orgs = DeviceOrgs(ctx, s.db, deviceIDs)
	}
	for _, id := range deviceIDs {
		row := stored[id]
		var m map[string]any
		for _, f := range fields {
			if !applies(f, orgs[id]) {
				continue
			}
			value := f.stored
			if sv, ok := row[f.ID]; ok {
				value = sv
			}
			if shown := f.Value(value); shown != nil || (orgNulls && f.OrgID != "") {
				if m == nil {
					m = make(map[string]any, len(fields))
				}
				m[f.Key] = shown
			}
		}
		if m != nil {
			out[id] = m
		}
	}
	return out, fields, nil
}

func hasOrgFields(fields []*Field) bool {
	for _, f := range fields {
		if f.OrgID != "" {
			return true
		}
	}
	return false
}

// Set is one value to set on one device: Parsed from Field.Parse.
type Set struct {
	Field    *Field
	DeviceID string
	Value    Parsed
}

// Changed is a value that Write changed: the stored values before and
// after ("" for none).
type Changed struct {
	Field    *Field
	DeviceID string
	Old, New string
}

// Write stores values in one transaction and returns those that changed.
// An empty value deletes the stored one. by is the account, 0 for the
// server.
func (s *Service) Write(ctx context.Context, sets []Set, by int64) ([]Changed, error) {
	var changed []Changed
	err := s.db.InTx(ctx, func(tx *store.Tx) error {
		// A field an integration keeps is written by the integration only
		// (WriteKept): not by a person, a preset, an import or the server
		// on anyone else's behalf. Checked on the stored definition, which
		// may have become kept since the caller read it, under a shared
		// lock of it taken in id order: an adoption or a release waits for
		// this write, and this write for them. A mark refuses until its
		// release commits, also when the keeper is gone: the release
		// clears the values, and would take what was written meanwhile
		byID := map[int64]*Field{}
		for _, set := range sets {
			byID[set.Field.ID] = set.Field
		}
		for _, id := range fieldIDs(sets) {
			var keptBy string
			if err := tx.QueryRow(ctx, `SELECT kept_by FROM device_field_defs WHERE id = ?`+s.db.Pick("", " FOR SHARE"), id).Scan(&keptBy); err != nil &&
				!errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if keptBy != "" {
				return keptRefusal(byID[id])
			}
		}
		var err error
		changed, err = s.writeTx(ctx, tx, sets, by)
		return err
	})
	if err != nil {
		if IsRefusal(err) != nil {
			return nil, err
		}
		return nil, fmt.Errorf("device fields: write values: %w", err)
	}
	return changed, nil
}

// writeTx stores values in tx and returns those that changed.
func (s *Service) writeTx(ctx context.Context, tx *store.Tx, sets []Set, by int64) ([]Changed, error) {
	var changed []Changed
	now := s.nowMS()
	for _, set := range sets {
		var old string
		err := tx.QueryRow(ctx, `SELECT value FROM device_field_values WHERE field_id = ? AND device_id = ?`, set.Field.ID, set.DeviceID).Scan(&old)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if set.Value.Empty {
			if old == "" {
				continue
			}
			if _, err := tx.Exec(ctx, `DELETE FROM device_field_values WHERE field_id = ? AND device_id = ?`, set.Field.ID, set.DeviceID); err != nil {
				return nil, err
			}
			changed = append(changed, Changed{Field: set.Field, DeviceID: set.DeviceID, Old: old})
			continue
		}
		if old == set.Value.Stored {
			continue
		}
		var byArg any
		if by > 0 {
			byArg = by
		}
		if _, err := tx.Exec(ctx, `INSERT INTO device_field_values (field_id, device_id, value, value_num, updated_ms, updated_by_id) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (field_id, device_id) DO UPDATE SET value = excluded.value, value_num = excluded.value_num, updated_ms = excluded.updated_ms, updated_by_id = excluded.updated_by_id`,
			set.Field.ID, set.DeviceID, set.Value.Stored, numArg(set.Value.Num), now, byArg); err != nil {
			return nil, err
		}
		changed = append(changed, Changed{Field: set.Field, DeviceID: set.DeviceID, Old: old, New: set.Value.Stored})
	}
	return changed, nil
}

// ForgetDevice removes the stored values of a device deleted for good, and
// the dates the date field rules alerted for on it.
func (s *Service) ForgetDevice(ctx context.Context, deviceID string) error {
	for _, query := range []string{
		`DELETE FROM device_field_values WHERE device_id = ?`,
		`DELETE FROM device_field_alerts WHERE device_id = ?`,
	} {
		if _, err := s.db.Exec(ctx, query, deviceID); err != nil {
			return err
		}
	}
	return nil
}

func numArg(n *float64) any {
	if n == nil {
		return nil
	}
	return *n
}

// dbBool is a flag as the database's column takes it.
func dbBool(tx *store.Tx, b bool) any {
	if tx.Dialect() == store.Postgres {
		return b
	}
	if b {
		return 1
	}
	return 0
}

// SortFields orders fields as the console lists them: the server's first,
// then by organization, each by position.
func SortFields(fields []*Field) {
	sort.SliceStable(fields, func(i, j int) bool {
		a, b := fields[i], fields[j]
		if (a.OrgID == "") != (b.OrgID == "") {
			return a.OrgID == ""
		}
		if a.OrgID != b.OrgID {
			return a.OrgID < b.OrgID
		}
		if a.Position != b.Position {
			return a.Position < b.Position
		}
		return a.ID < b.ID
	})
}
