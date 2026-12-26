package devicefields

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Fields an integration keeps. A field with a kept_by mark (Field.KeptBy)
// is written by the server for an integration, like the Wazuh agent's
// state that a Wazuh connection keeps. While the integration still keeps
// it (SetKeeper), nobody can change or delete the field or write its
// values by hand: the refusal is kept, with the status 409. Everything
// else works on it as on any field: lists, filters, field groups,
// reports, alert rules and webhooks. Once the integration lets it go
// (Release), its values are gone and the mark with them; the definition
// stays until an admin deletes it.
//
// Every transaction that touches kept fields locks in one order: the
// keeper's own row (its guard), then the field definitions in id order,
// then the values. A value write by anyone else reads the mark under a
// lock of the definition (lockDefsShared), so an adoption or a release
// waits for it, and it waits for them.

// SetKeeper sets what says whether an integration still keeps the fields
// of a kept_by mark: a mark of an integration that is gone keeps nothing.
// keeps reads with q, the database or the transaction that changes the
// field.
func (s *Service) SetKeeper(keeps func(ctx context.Context, q store.Querier, keptBy string) bool) {
	s.keeps = keeps
}

// kept reports whether f is kept by an integration now.
func (s *Service) kept(ctx context.Context, q store.Querier, f *Field) bool {
	if f == nil || f.KeptBy == "" {
		return false
	}
	return s.keeps == nil || s.keeps(ctx, q, f.KeptBy)
}

// Kept reports whether f is kept by an integration now.
func (s *Service) Kept(ctx context.Context, f *Field) bool { return s.kept(ctx, s.db, f) }

func keptRefusal(f *Field) *Refusal {
	r := refuse(http.StatusConflict, "kept", "The field %s is kept by an integration: only it writes the field", f.Key)
	r.Key = f.Key
	return r
}

// KeptFields lists the fields of a kept_by mark.
func (s *Service) KeptFields(ctx context.Context, keptBy string) ([]*Field, error) {
	return KeptFieldsIn(ctx, s.db, keptBy)
}

func KeptFieldsIn(ctx context.Context, q store.Querier, keptBy string) ([]*Field, error) {
	all, err := fieldsOf(ctx, q)
	if err != nil {
		return nil, err
	}
	out := []*Field{}
	for _, f := range all {
		if f.KeptBy == keptBy && keptBy != "" {
			out = append(out, f)
		}
	}
	return out, nil
}

// ErrNotKeeper is a keeper's write that found it no longer keeps the
// fields, or its guard said no.
var ErrNotKeeper = errors.New("device fields: the integration no longer keeps these fields")

// WriteKept is the keeper's own write: in one transaction, guard runs
// first (the keeper locks and checks what makes it the keeper, such as
// its sync switched on), each field must still carry the mark keptBy
// (its row is locked doing so), and then the values are stored as the
// server's. A release or a switch-off that commits first wins: the write
// then changes nothing and answers ErrNotKeeper.
func (s *Service) WriteKept(ctx context.Context, keptBy string, guard func(ctx context.Context, tx *store.Tx) error, sets []Set) ([]Changed, error) {
	var changed []Changed
	err := s.db.InTx(ctx, func(tx *store.Tx) error {
		if guard != nil {
			if err := guard(ctx, tx); err != nil {
				return err
			}
		}
		var err error
		changed, err = s.WriteKeptIn(ctx, tx, keptBy, sets)
		return err
	})
	if err != nil {
		return nil, err
	}
	return changed, nil
}

// WriteKeptIn writes values in a transaction that already locked the keeper.
func (s *Service) WriteKeptIn(ctx context.Context, tx *store.Tx, keptBy string, sets []Set) ([]Changed, error) {
	if keptBy == "" {
		return nil, ErrNotKeeper
	}
	for _, id := range fieldIDs(sets) {
		res, err := tx.Exec(ctx, `UPDATE device_field_defs SET kept_by = kept_by WHERE id = ? AND kept_by = ?`, id, keptBy)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, ErrNotKeeper
		}
	}
	return s.writeTx(ctx, tx, sets, 0)
}

// ClearValues removes every stored value of the fields.
func (s *Service) ClearValues(ctx context.Context, fields []*Field) error {
	return ClearValuesIn(ctx, s.db, fields)
}

// ClearValuesIn removes every stored value of the fields with q, a
// transaction of the caller's that locked the keeper's row first: it
// locks the definitions in id order, then deletes.
func ClearValuesIn(ctx context.Context, q store.Querier, fields []*Field) error {
	ids := make([]int64, 0, len(fields))
	for _, f := range fields {
		ids = append(ids, f.ID)
	}
	ids = sortedIDs(ids)
	for _, id := range ids {
		if _, err := q.Exec(ctx, `UPDATE device_field_defs SET kept_by = kept_by WHERE id = ?`, id); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if _, err := q.Exec(ctx, `DELETE FROM device_field_values WHERE field_id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

// fieldIDs are the fields of sets, each once, in id order.
func fieldIDs(sets []Set) []int64 {
	ids := make([]int64, 0, len(sets))
	for _, set := range sets {
		ids = append(ids, set.Field.ID)
	}
	return sortedIDs(ids)
}

func sortedIDs(ids []int64) []int64 {
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := ids[:0]
	for i, id := range ids {
		if i == 0 || id != ids[i-1] {
			out = append(out, id)
		}
	}
	return out
}

// Release lets the fields of a kept_by mark go: in one transaction,
// after guard (the keeper locks its own row, nil for none), the
// definitions are locked in id order, their values removed and then the
// mark taken off. The fields stay protected until it commits, so nobody
// edits a field whose old values are still to be cleared, and a keeper's
// write that commits first is removed with the rest. The definitions
// stay. It answers how many fields it released.
func (s *Service) Release(ctx context.Context, keptBy string, guard func(ctx context.Context, tx *store.Tx) error) (int, error) {
	if keptBy == "" {
		return 0, nil
	}
	n := 0
	err := s.db.InTx(ctx, func(tx *store.Tx) error {
		if guard != nil {
			if err := guard(ctx, tx); err != nil {
				return err
			}
		}
		var err error
		n, err = s.ReleaseKeptIn(ctx, tx, keptBy, nil)
		return err
	})
	return n, err
}

// ReleaseKeptIn clears stored values and releases selected definitions under
// the keeper's lock. A nil selection releases all definitions of that keeper.
func (s *Service) ReleaseKeptIn(ctx context.Context, tx *store.Tx, keptBy string, keys []string) (int, error) {
	if keptBy == "" {
		return 0, nil
	}
	rows, err := tx.Query(ctx, `SELECT id, field_key FROM device_field_defs WHERE kept_by = ? ORDER BY id`, keptBy)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		var key string
		if err := rows.Scan(&id, &key); err != nil {
			rows.Close()
			return 0, err
		}
		if keys == nil || slices.Contains(keys, key) {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var locked []int64
	for _, id := range ids {
		res, err := tx.Exec(ctx, `UPDATE device_field_defs SET kept_by = kept_by WHERE id = ? AND kept_by = ?`, id, keptBy)
		if err != nil {
			return 0, err
		}
		if k, _ := res.RowsAffected(); k > 0 {
			locked = append(locked, id)
		}
	}
	for _, id := range locked {
		if _, err := tx.Exec(ctx, `DELETE FROM device_field_values WHERE field_id = ?`, id); err != nil {
			return 0, err
		}
	}
	for _, id := range locked {
		if _, err := tx.Exec(ctx, `UPDATE device_field_defs SET kept_by = '', updated_ms = ? WHERE id = ?`, s.nowMS(), id); err != nil {
			return 0, err
		}
	}
	return len(locked), nil
}

// KeepField makes a field keptBy keeps, or takes one up: a field of the
// same key in the same organization that keptBy keeps already is taken
// as it is; one nobody keeps (released earlier) is adopted when its type
// fits, and for a choice field when it is a single choice with every
// value in.Choices names, so the groups and reports built on it keep
// working. Anything else is the refusal kept_taken (another integration
// keeps it) or kept_misfit (people's field, or one of another type or
// other values).
func (s *Service) KeepField(ctx context.Context, in Input, keptBy string) (*Field, error) {
	fields, err := s.KeepFields(ctx, []Input{in}, keptBy, nil)
	if err != nil {
		return nil, err
	}
	return fields[0], nil
}

// KeepFields takes up a set of definitions in one transaction. If a
// definition is refused, all changes in the set roll back.
func (s *Service) KeepFields(ctx context.Context, specs []Input, keptBy string, guard func(context.Context, *store.Tx) error) ([]*Field, error) {
	var out []*Field
	err := s.db.InTx(ctx, func(tx *store.Tx) error {
		if guard != nil {
			if err := guard(ctx, tx); err != nil {
				return err
			}
		}
		var err error
		out, err = s.KeepFieldsIn(ctx, tx, specs, keptBy)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// KeepFieldsIn takes up a set of definitions in the keeper's transaction.
func (s *Service) KeepFieldsIn(ctx context.Context, tx *store.Tx, specs []Input, keptBy string) ([]*Field, error) {
	out := make([]*Field, 0, len(specs))
	// Lock existing definitions in the same order used by value writes and release.
	all, err := fieldsOf(ctx, tx)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, f := range all {
		for _, in := range specs {
			if in.Key != nil && f.Key == strings.TrimSpace(*in.Key) {
				ids = append(ids, f.ID)
				break
			}
		}
	}
	for _, id := range sortedIDs(ids) {
		if _, err := tx.Exec(ctx, `UPDATE device_field_defs SET kept_by = kept_by WHERE id = ?`, id); err != nil {
			return nil, err
		}
	}
	for _, in := range specs {
		field, err := s.keepFieldIn(ctx, tx, in, keptBy)
		if err != nil {
			if r := IsRefusal(err); r != nil && r.Key == "" && in.Key != nil {
				r.Key = strings.TrimSpace(*in.Key)
			}
			return nil, err
		}
		out = append(out, field)
	}
	return out, nil
}

func (s *Service) keepFieldIn(ctx context.Context, tx *store.Tx, in Input, keptBy string) (*Field, error) {
	key, org := "", ""
	if in.Key != nil {
		key = strings.TrimSpace(*in.Key)
	}
	if in.OrgID != nil {
		org = strings.TrimSpace(*in.OrgID)
	}
	all, err := fieldsOf(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, f := range all {
		if f.Key != key || (f.OrgID != org && f.OrgID != "" && org != "") {
			continue
		}
		switch {
		case f.KeptBy == keptBy && f.OrgID == org:
			return f, nil
		case f.KeptBy != "":
			r := refuse(http.StatusConflict, "kept_taken", "Another integration keeps the field %s", key)
			r.Key = key
			return nil, r
		case f.OrgID != org || !fits(f, in):
			r := refuse(http.StatusConflict, "kept_misfit", "The field %s exists with another scope, type or values", key)
			r.Key = key
			return nil, r
		}
		updated := s.nowMS()
		res, err := tx.Exec(ctx, `UPDATE device_field_defs SET kept_by = ?, updated_ms = ? WHERE id = ? AND kept_by = ''`, keptBy, updated, f.ID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			r := refuse(http.StatusConflict, "kept_taken", "Another integration keeps the field %s", key)
			r.Key = key
			return nil, r
		}
		f.KeptBy = keptBy
		f.UpdatedMS = httpx.MilliTime(updated)
		return f, nil
	}
	return s.createIn(ctx, tx, in, keptBy)
}

// fits reports whether an existing field can stand for the one in
// describes: the same type; for a choice a single choice that has every
// value in names.
func fits(f *Field, in Input) bool {
	if in.Type == nil || f.Type != *in.Type {
		return false
	}
	if f.Type != TypeChoice {
		return true
	}
	if f.Multiple || in.Choices == nil {
		return false
	}
	for _, want := range *in.Choices {
		if f.choiceByLabel(want.Label) == nil {
			return false
		}
	}
	return true
}

// FieldValue is a device that has a stored value of a field.
type FieldValue struct {
	Field    *Field
	DeviceID string
}

// DevicesWithValues lists the devices with a stored value of the fields.
func (s *Service) DevicesWithValues(ctx context.Context, fields []*Field) ([]FieldValue, error) {
	if len(fields) == 0 {
		return nil, nil
	}
	byID := map[int64]*Field{}
	marks := make([]string, 0, len(fields))
	args := make([]any, 0, len(fields))
	for _, f := range fields {
		byID[f.ID] = f
		marks = append(marks, "?")
		args = append(args, f.ID)
	}
	rows, err := s.db.Query(ctx, `SELECT field_id, device_id FROM device_field_values WHERE field_id IN (`+strings.Join(marks, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FieldValue
	for rows.Next() {
		var id int64
		var dev string
		if err := rows.Scan(&id, &dev); err != nil {
			return nil, err
		}
		out = append(out, FieldValue{Field: byID[id], DeviceID: dev})
	}
	return out, rows.Err()
}
