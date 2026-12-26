package devicefields_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A field an integration keeps can't be preset on an enrollment token,
// and a preset made before it was kept is skipped when a device joins:
// the integration is the only writer.
func TestPresetsNeverWriteAKeptField(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, db *store.DB) {
		ctx := context.Background()
		s.SetKeeper(func(context.Context, store.Querier, string) bool { return true })
		text, choice := "text", "choice"
		state, err := s.Create(ctx, devicefields.Input{Key: ptrS("agent_state"), Label: ptrS("Agent"), Type: &choice,
			Choices: &[]devicefields.ChoiceInput{{Label: "Active"}, {Label: "Gone"}}})
		if err != nil {
			t.Fatal(err)
		}
		other, err := s.Create(ctx, devicefields.Input{Key: ptrS("note"), Label: ptrS("Note"), Type: &text})
		if err != nil {
			t.Fatal(err)
		}
		// Presets made while nobody kept the field
		checked, err := s.CheckPresets(ctx, devicefields.System, "", map[string]any{"agent_state": "Active", "note": "hello"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SetPresets(ctx, 7, "", checked); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `UPDATE device_field_defs SET kept_by = 'wazuh:x' WHERE id = ?`, state.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CheckPresets(ctx, devicefields.System, "", map[string]any{"agent_state": "Gone"}); devicefields.IsRefusal(err) == nil ||
			devicefields.IsRefusal(err).Code != "kept" {
			t.Errorf("a kept field was preset: %v", err)
		}
		changed, err := s.ApplyPresets(ctx, 7, "dev-1", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(changed) != 1 || changed[0].Field.ID != other.ID {
			t.Errorf("applied: %+v", changed)
		}
		if n, _ := s.CountValues(ctx, state.ID); n != 0 {
			t.Errorf("a preset wrote the kept field: %d values", n)
		}
	})
}

func ptrS(s string) *string { return &s }

// The keeper's write, a release and a person's write run against each
// other on PostgreSQL, the keeper and the person naming the fields in
// opposite orders: one lock order (keeper, definitions by id, values)
// means no deadlock, and a release leaves no value of the keeper behind.
// SQLite runs one writer at a time.
func TestKeptWriteReleaseAndPeopleNeverDeadlock(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, db *store.DB) {
		if db.Pick("sqlite", "postgres") == "sqlite" {
			t.Skip("SQLite runs one writer at a time")
		}
		ctx := context.Background()
		s.SetKeeper(func(context.Context, store.Querier, string) bool { return true })
		text := "text"
		a := create(t, s, devicefields.Input{Key: ptrS("kept_a"), Label: ptrS("A"), Type: &text})
		b := create(t, s, devicefields.Input{Key: ptrS("kept_b"), Label: ptrS("B"), Type: &text})
		sets := func(v string, fields ...*devicefields.Field) []devicefields.Set {
			var out []devicefields.Set
			for _, f := range fields {
				for _, d := range []string{"dev-1", "dev-2", "dev-3"} {
					p, err := f.Parse(v)
					if err != nil {
						t.Fatal(err)
					}
					out = append(out, devicefields.Set{Field: f, DeviceID: d, Value: p})
				}
			}
			return out
		}
		for round := 0; round < 80; round++ {
			if _, err := db.Exec(ctx, `UPDATE device_field_defs SET kept_by = 'wazuh:x' WHERE id IN (?, ?)`, a.ID, b.ID); err != nil {
				t.Fatal(err)
			}
			start := make(chan struct{})
			errs := make(chan error, 3)
			var wg sync.WaitGroup
			run := func(name string, fn func() error) {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					if err := fn(); err != nil {
						errs <- fmt.Errorf("%s: %w", name, err)
					}
				}()
			}
			run("keeper", func() error {
				_, err := s.WriteKept(ctx, "wazuh:x", nil, sets(fmt.Sprint("k", round), b, a))
				if errors.Is(err, devicefields.ErrNotKeeper) {
					return nil
				}
				return err
			})
			run("release", func() error {
				_, err := s.Release(ctx, "wazuh:x", nil)
				return err
			})
			run("person", func() error {
				_, err := s.Write(ctx, sets(fmt.Sprint("p", round), a, b), 1)
				if devicefields.IsRefusal(err) != nil {
					return nil
				}
				return err
			})
			close(start)
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatalf("round %d: %v", round, err)
			}
			var left int
			if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM device_field_values WHERE field_id IN (?, ?) AND updated_by_id IS NULL`,
				a.ID, b.ID).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if left != 0 {
				t.Fatalf("round %d: %d values of the keeper left after the release", round, left)
			}
			if _, err := db.Exec(ctx, `DELETE FROM device_field_values WHERE field_id IN (?, ?)`, a.ID, b.ID); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// A person's write reads the mark under a lock of the definition: one
// that runs while an adoption is under way waits for it and is refused,
// instead of writing into the field the integration takes up.
func TestAPersonsWriteWaitsForAnAdoption(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, db *store.DB) {
		if db.Pick("sqlite", "postgres") == "sqlite" {
			t.Skip("SQLite runs one writer at a time")
		}
		ctx := context.Background()
		text := "text"
		f := create(t, s, devicefields.Input{Key: ptrS("adopted"), Label: ptrS("Adopted"), Type: &text})
		locked, commit, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			done <- db.InTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE device_field_defs SET kept_by = 'wazuh:x' WHERE id = ? AND kept_by = ''`, f.ID); err != nil {
					return err
				}
				close(locked)
				<-commit
				return nil
			})
		}()
		<-locked
		p, _ := f.Parse("mine")
		wrote := make(chan error, 1)
		go func() {
			_, err := s.Write(ctx, []devicefields.Set{{Field: f, DeviceID: "dev-1", Value: p}}, 1)
			wrote <- err
		}()
		var early error
		waited := true
		select {
		case early = <-wrote:
			waited = false
		case <-time.After(300 * time.Millisecond):
		}
		close(commit)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !waited {
			t.Errorf("the write didn't wait for the adoption: %v", early)
		} else if err := <-wrote; devicefields.IsRefusal(err) == nil || devicefields.IsRefusal(err).Code != "kept" {
			t.Errorf("a write into the adopted field: %v", err)
		}
		if n, _ := s.CountValues(ctx, f.ID); n != 0 {
			t.Errorf("%d values in the adopted field", n)
		}
	})
}
