package backup

import (
	"context"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
)

// A full backup carries the device fields and their values: a restore of
// the console data puts both back as they were, with the account that set
// each value, and the next new field gets a free id.
func TestFullBackupCarriesDeviceFields(t *testing.T) {
	dialects(t, func(t *testing.T, dialect string) {
		ctx := context.Background()
		in := newInstall(t, dialect)
		in.seed(t)
		fields := devicefields.New(in.db)
		contract, err := fields.Create(ctx, devicefields.Input{Key: new("contract"), Label: new("Contract"), Type: new("choice"),
			Multiple: new(true), Personal: new(true), Choices: &[]devicefields.ChoiceInput{{Label: "Gold"}, {Label: "Silver"}}})
		if err != nil {
			t.Fatal(err)
		}
		seats, err := fields.Create(ctx, devicefields.Input{Key: new("seats"), Label: new("Seats"), Type: new("number")})
		if err != nil {
			t.Fatal(err)
		}
		set := func(f *devicefields.Field, device string, v any, by int64) {
			t.Helper()
			p, err := f.Parse(v)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fields.Write(ctx, []devicefields.Set{{Field: f, DeviceID: device, Value: p}}, by); err != nil {
				t.Fatal(err)
			}
		}
		set(contract, "900100001", []any{"Gold", "Silver"}, 50)
		set(seats, "900100001", 12, 51)
		set(seats, "900100002", 3.5, 0)
		before := snapshot(t, in.db)
		for _, table := range []string{"device_field_defs", "device_field_values"} {
			if len(before[table]) == 0 {
				t.Fatalf("%s is empty before the backup", table)
			}
		}

		s := in.service(t, "x")
		archive, _, err := s.CreateFullBackup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// changes after the backup that the restore takes back
		if _, _, err := fields.Delete(ctx, contract.ID); err != nil {
			t.Fatal(err)
		}
		set(seats, "900100001", 99, 50)
		if _, err := fields.Create(ctx, devicefields.Input{Key: new("later"), Label: new("Later"), Type: new("text")}); err != nil {
			t.Fatal(err)
		}

		res, err := s.RestoreFullBackup(ctx, archive, RestoreOptions{Database: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Warnings) != 0 {
			t.Errorf("warnings %q", res.Warnings)
		}
		after := snapshot(t, in.db)
		for _, table := range []string{"device_field_defs", "device_field_values"} {
			if strings.Join(after[table], "\n") != strings.Join(before[table], "\n") {
				t.Errorf("%s after the restore:\n  %q\nwant\n  %q", table, after[table], before[table])
			}
		}
		values, _, err := fields.Values(ctx, devicefields.System, []string{"900100001", "900100002"})
		if err != nil {
			t.Fatal(err)
		}
		if got := values["900100001"]["contract"]; !strings.Contains(strings.Join(anyStrings(got), ","), "Gold") {
			t.Errorf("contract on 900100001: %#v", got)
		}
		if got := values["900100001"]["seats"]; got != float64(12) {
			t.Errorf("seats on 900100001: %#v", got)
		}

		// into a new install: the restored ids are taken, a new field gets
		// the next one
		dst := newInstall(t, dialect)
		if res, err := dst.service(t, "x").RestoreFullBackup(ctx, archive, RestoreOptions{Database: true}); err != nil || len(res.Warnings) != 0 {
			t.Fatalf("restore into a new install: %+v %v", res, err)
		}
		fresh := snapshot(t, dst.db)
		for _, table := range []string{"device_field_defs", "device_field_values"} {
			if strings.Join(fresh[table], "\n") != strings.Join(before[table], "\n") {
				t.Errorf("%s in the new install:\n  %q\nwant\n  %q", table, fresh[table], before[table])
			}
		}
		next, err := devicefields.New(dst.db).Create(ctx, devicefields.Input{Key: new("next"), Label: new("Next"), Type: new("text")})
		if err != nil {
			t.Fatalf("new field after the restore: %v", err)
		}
		if next.ID <= seats.ID {
			t.Errorf("new field got id %d, restored fields go up to %d", next.ID, seats.ID)
		}
		// the values still go with their field
		if _, _, err := fields.Delete(ctx, seats.ID); err != nil {
			t.Fatal(err)
		}
		if rows := snapshot(t, in.db)["device_field_values"]; len(rows) != 1 {
			t.Errorf("values after deleting seats: %q", rows)
		}
	})
}

func anyStrings(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = x
	case string:
		out = []string{x}
	}
	return out
}
