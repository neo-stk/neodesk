package alerts

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// dateWorld is a database the server set up first (org_devices exists),
// with the device fields service and an engine whose device list is
// devices.
type dateWorld struct {
	t       *testing.T
	db      *store.DB
	fields  *devicefields.Service
	engine  *Engine
	mailer  *fakeMailer
	devices []*goapi.Object
}

func eachDateWorld(t *testing.T, fn func(t *testing.T, w *dateWorld)) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := &dateWorld{t: t, db: db, fields: devicefields.New(db), mailer: &fakeMailer{}}
		w.engine = New(Options{
			DB: db, Mail: w.mailer, Logger: &logLines{}, Location: time.UTC, DeviceFields: w.fields,
			Devices: func(context.Context) ([]*goapi.Object, error) { return w.devices, nil },
		})
		fn(t, w)
	})
}

func (w *dateWorld) device(ids ...string) {
	for _, id := range ids {
		w.devices = append(w.devices, goapi.NewObject("id", id, "online", false))
	}
}

func (w *dateWorld) field(in devicefields.Input) *devicefields.Field {
	w.t.Helper()
	f, err := w.fields.Create(context.Background(), in)
	if err != nil {
		w.t.Fatalf("create field: %v", err)
	}
	return f
}

func (w *dateWorld) set(f *devicefields.Field, device, value string) {
	w.t.Helper()
	p, err := f.Parse(value)
	if err != nil {
		w.t.Fatalf("parse %q: %v", value, err)
	}
	if _, err := w.fields.Write(context.Background(), []devicefields.Set{{Field: f, DeviceID: device, Value: p}}, 0); err != nil {
		w.t.Fatal(err)
	}
}

// rule writes a date field rule for key with N days.
func (w *dateWorld) rule(key string, days float64, more map[string]any) int64 {
	w.t.Helper()
	id := addRule(w.t, w.db, RuleTypeDateField, "lte", days, more)
	if err := SetRuleField(context.Background(), w.db, id, key); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// check checks the rules on the day given as 2026-12-31 and returns the
// devices of the alerts it raised, sorted.
func (w *dateWorld) check(day string) []string {
	w.t.Helper()
	at, err := time.Parse("2006-01-02 15:04", day+" 09:00")
	if err != nil {
		w.t.Fatal(err)
	}
	before := len(alertsIn(w.t, w.db))
	n, err := w.engine.CheckDateFieldsAt(context.Background(), at, "")
	if err != nil {
		w.t.Fatalf("check on %s: %v", day, err)
	}
	all := alertsIn(w.t, w.db)
	var got []string
	for _, a := range all[before:] {
		got = append(got, a.deviceID)
	}
	if n != len(got) {
		w.t.Fatalf("check on %s says %d alerts, wrote %d", day, n, len(got))
	}
	sort.Strings(got)
	return got
}

func date(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// A date that comes within range raises one alert per device, not one per
// day: 40 days of checks give each device one alert. A date already past
// counts once at the first check.
func TestDateFieldRuleAlertsOncePerDate(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		until := w.field(devicefields.Input{Key: new("warranty_end"), Label: new("Warranty end"), Type: new("date")})
		w.device("A", "B", "C", "D")
		w.set(until, "A", "2026-12-20") // 20 days ahead on the first day
		w.set(until, "B", "2027-01-20") // within 30 days from 2026-12-21
		w.set(until, "C", "2026-10-01") // past
		w.rule("warranty_end", 30, nil)

		perDay := map[string][]string{}
		for d := date(t, "2026-11-30"); d.Before(date(t, "2027-01-09")); d = d.AddDate(0, 0, 1) {
			if got := w.check(d.Format("2006-01-02")); got != nil {
				perDay[d.Format("2006-01-02")] = got
			}
		}
		want := map[string][]string{"2026-11-30": {"A", "C"}, "2026-12-21": {"B"}}
		if !reflect.DeepEqual(perDay, want) {
			t.Fatalf("alerts by day: %v, want %v", perDay, want)
		}
	})
}

// A new date alerts again once it is within range; a date that leaves the
// range and comes back unchanged stays quiet.
func TestDateFieldRuleAlertsAgainForANewDate(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		until := w.field(devicefields.Input{Key: new("contract_end"), Label: new("Contract end"), Type: new("date")})
		w.device("A")
		w.set(until, "A", "2026-12-10")
		w.rule("contract_end", 14, nil)

		if got := w.check("2026-12-01"); !reflect.DeepEqual(got, []string{"A"}) {
			t.Fatalf("first check: %v", got)
		}
		// Renewed: out of range, nothing
		w.set(until, "A", "2027-12-10")
		if got := w.check("2026-12-02"); got != nil {
			t.Fatalf("a date out of range alerted: %v", got)
		}
		// Back to the date it alerted for: no second alert
		w.set(until, "A", "2026-12-10")
		if got := w.check("2026-12-03"); got != nil {
			t.Fatalf("the same date alerted twice: %v", got)
		}
		// Another date within range: one more
		w.set(until, "A", "2026-12-12")
		if got := w.check("2026-12-04"); !reflect.DeepEqual(got, []string{"A"}) {
			t.Fatalf("a new date within range: %v", got)
		}
		if got := w.check("2026-12-05"); got != nil {
			t.Fatalf("the new date alerted twice: %v", got)
		}
	})
}

// Dates compare as days, not as text, and N counts whole days in the
// engine's time zone: 0 is today and before, a date N days ahead is
// within N days, one more day is not.
func TestDateFieldRuleCountsDays(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		until := w.field(devicefields.Input{Key: new("until"), Label: new("Until"), Type: new("date")})
		w.device("today", "tomorrow", "in9", "in10", "in11", "y2k")
		w.set(until, "today", "2026-12-25")
		w.set(until, "tomorrow", "2026-12-26")
		w.set(until, "in9", "2027-01-03")
		w.set(until, "in10", "2027-01-04")
		w.set(until, "in11", "2027-01-05")
		w.set(until, "y2k", "2000-01-01")
		zero := w.rule("until", 0, map[string]any{"name": "Zero"})
		ten := w.rule("until", 10, map[string]any{"name": "Ten"})
		w.check("2026-12-25")

		got := map[int64][]string{}
		for _, a := range alertsIn(t, w.db) {
			got[a.ruleID] = append(got[a.ruleID], a.deviceID)
		}
		for _, list := range got {
			sort.Strings(list)
		}
		want := map[int64][]string{zero: {"today", "y2k"}, ten: {"in10", "in9", "today", "tomorrow", "y2k"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("alerts by rule: %v, want %v", got, want)
		}
	})
}

// Today is the day in the engine's time zone: 23:30 UTC on 30 November is
// 1 December in Berlin, where a date of 31 December is 30 days ahead.
func TestDateFieldRuleTodayIsInTheEnginesZone(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		until := w.field(devicefields.Input{Key: new("until"), Label: new("Until"), Type: new("date")})
		w.device("A")
		w.set(until, "A", "2026-12-31")
		w.rule("until", 30, nil)
		at := time.Date(2026, 11, 30, 23, 30, 0, 0, time.UTC)
		if n, err := w.engine.CheckDateFieldsAt(context.Background(), at, ""); err != nil || n != 0 {
			t.Fatalf("UTC: %d alerts, %v; 31 days ahead is out of range", n, err)
		}
		berlin, err := time.LoadLocation("Europe/Berlin")
		if err != nil {
			t.Skip(err)
		}
		w.engine.opts.Location = berlin
		if n, err := w.engine.CheckDateFieldsAt(context.Background(), at, ""); err != nil || n != 1 {
			t.Fatalf("Berlin: %d alerts, %v; want 1", n, err)
		}
	})
}

// The alert names the field and the date of an open field. Of a
// restricted field it names neither the date nor how far it is, in the
// alert history and in the mail.
func TestDateFieldRuleHidesARestrictedDate(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		open := w.field(devicefields.Input{Key: new("warranty_end"), Label: new("Warranty end"), Type: new("date")})
		secret := w.field(devicefields.Input{Key: new("lease_end"), Label: new("Lease end"), Type: new("date"), Restricted: new(true)})
		w.device("A")
		w.set(open, "A", "2026-12-20")
		w.set(secret, "A", "2026-12-19")
		w.rule("warranty_end", 30, map[string]any{"name": "Warranty", "notify_emails": "ops@example.com"})
		w.rule("lease_end", 30, map[string]any{"name": "Lease", "notify_emails": "ops@example.com"})
		w.check("2026-12-01")
		w.engine.Wait()

		var messages []string
		for _, a := range alertsIn(t, w.db) {
			messages = append(messages, a.message)
		}
		sort.Strings(messages)
		want := []string{
			"Lease: lease_end is within 30 days (restricted field)",
			"Warranty: warranty_end = 2026-12-20, in 19 days (within 30 days)",
		}
		if !reflect.DeepEqual(messages, want) {
			t.Fatalf("messages %q, want %q", messages, want)
		}
		if len(w.mailer.sent) != 2 {
			t.Fatalf("%d mails, want 2", len(w.mailer.sent))
		}
		// The mails get what the rule saw, to say it in the reader's
		// language, the restricted field's without its date (#646)
		var readings []string
		for _, m := range w.mailer.sent {
			if text := m.alert.Message.ToString(); strings.Contains(text, "2026-12-19") || strings.Contains(text, "18 days") {
				t.Errorf("a mail shows the restricted date: %q", text)
			}
			if r := m.alert.DateReading; r != nil {
				readings = append(readings, fmt.Sprintf("%s|%s|%d|%d", r.Field, r.Date, r.Left, r.Days))
			}
		}
		sort.Strings(readings)
		if want := []string{"Lease end||0|30", "Warranty end|2026-12-20|19|30"}; !reflect.DeepEqual(readings, want) {
			t.Errorf("readings %q, want %q", readings, want)
		}
	})
}

// A field of an organization counts on that organization's devices only.
// The fields of two organizations with the same key both count, each on
// its own devices.
func TestDateFieldRuleKeepsOrgFieldsToTheirDevices(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		ctx := context.Background()
		for _, q := range []string{
			`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`,
			`INSERT INTO org_devices (org_id, device_id) VALUES ('acme', 'A'), ('globex', 'G')`,
		} {
			if _, err := w.db.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		acme := w.field(devicefields.Input{OrgID: new("acme"), Key: new("renewal"), Label: new("Renewal"), Type: new("date")})
		w.device("A", "G", "S")
		w.set(acme, "A", "2026-12-05")
		// A value left on a device of another organization does not count
		w.set(acme, "G", "2026-12-05")
		w.rule("renewal", 30, nil)
		if got := w.check("2026-12-01"); !reflect.DeepEqual(got, []string{"A"}) {
			t.Fatalf("org field: alerts for %v, want [A]", got)
		}
		globex := w.field(devicefields.Input{OrgID: new("globex"), Key: new("renewal"), Label: new("Renewal"), Type: new("date")})
		w.set(globex, "G", "2026-12-06")
		w.set(globex, "S", "2026-12-06")
		if got := w.check("2026-12-02"); !reflect.DeepEqual(got, []string{"G"}) {
			t.Fatalf("another organization's field with the key: alerts for %v, want [G]", got)
		}
	})
}

// A rule for one device looks at that device only; a rule that is off,
// a deleted device, another type of field and a default value: what
// counts and what does not.
func TestDateFieldRuleScopeAndDefaults(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		until := w.field(devicefields.Input{Key: new("until"), Label: new("Until"), Type: new("date")})
		w.field(devicefields.Input{Key: new("note"), Label: new("Note"), Type: new("text")})
		withDefault := w.field(devicefields.Input{Key: new("checkup"), Label: new("Checkup"), Type: new("date"), Default: "2026-12-03", HasDefault: true})
		w.device("A", "B")
		w.devices = append(w.devices, goapi.NewObject("id", "gone", "soft_deleted", true))
		w.set(until, "A", "2026-12-02")
		w.set(until, "B", "2026-12-02")
		w.set(until, "gone", "2026-12-02")
		w.set(withDefault, "B", "2027-06-01")
		w.rule("until", 5, map[string]any{"scope_device_id": "B"})
		column := store.TypeInteger
		if w.db.IsPostgres() {
			column = store.TypeBoolean
		}
		w.rule("until", 5, map[string]any{"enabled": store.BoolArg(column, false)})
		w.rule("note", 5, nil)
		w.rule("checkup", 5, map[string]any{"name": "Checkup"})
		got := w.check("2026-12-01")
		// B for the scoped rule, A for the default of checkup (B has its own
		// value, out of range)
		if !reflect.DeepEqual(got, []string{"A", "B"}) {
			t.Fatalf("alerts for %v, want [A B]", got)
		}
		for _, a := range alertsIn(t, w.db) {
			if a.deviceID == "A" && !strings.HasPrefix(a.message, "Checkup: checkup = 2026-12-03") {
				t.Errorf("A alerted with %q, want the default date of checkup", a.message)
			}
		}
	})
}

// The job checks once a day: more ticks on the same day check nothing
// more, the first tick of the next day checks again, and a tick while the
// lease is elsewhere checks nothing.
func TestDateFieldJobChecksOnceADay(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		until := w.field(devicefields.Input{Key: new("until"), Label: new("Until"), Type: new("date")})
		w.device("A", "B")
		w.set(until, "A", "2026-12-02")
		w.rule("until", 5, nil)

		now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
		var held atomic.Bool
		held.Store(true)
		w.engine.opts.DateFieldsLease = held.Load
		ticks := make(chan time.Time)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); w.engine.dateFieldsOn(ctx, ticks) }()
		// A send returns once the loop takes the tick; the next send waits
		// until the check of the tick before has finished
		tick := func() { ticks <- now }
		devicesAlerted := func() []string {
			var out []string
			for _, a := range alertsIn(t, w.db) {
				out = append(out, a.deviceID)
			}
			return out
		}

		tick()
		tick()
		w.set(until, "B", "2026-12-03")
		tick()
		now = now.Add(10 * time.Hour)
		tick()
		if got := devicesAlerted(); !reflect.DeepEqual(got, []string{"A"}) {
			t.Fatalf("after ticks on one day: alerts for %v, want [A]", got)
		}
		now = now.Add(24 * time.Hour)
		held.Store(false)
		tick()
		tick()
		if got := devicesAlerted(); !reflect.DeepEqual(got, []string{"A"}) {
			t.Fatalf("without the lease: alerts for %v, want [A]", got)
		}
		held.Store(true)
		tick()
		tick()
		cancel()
		<-done
		if got := devicesAlerted(); !reflect.DeepEqual(got, []string{"A", "B"}) {
			t.Fatalf("on the next day: alerts for %v, want [A B]", got)
		}
	})
}

// The rows of a rule go with the rule, with its field, and with a new
// field key; ForgetDevice removes a device's.
func TestDateFieldAlertRowsGoWithTheirRuleAndField(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		ctx := context.Background()
		until := w.field(devicefields.Input{Key: new("until"), Label: new("Until"), Type: new("date")})
		other := w.field(devicefields.Input{Key: new("other"), Label: new("Other"), Type: new("date")})
		w.device("A", "B")
		for _, d := range []string{"A", "B"} {
			w.set(until, d, "2026-12-02")
			w.set(other, d, "2026-12-02")
		}
		first := w.rule("until", 5, nil)
		second := w.rule("other", 5, nil)
		w.check("2026-12-01")
		rows := func(where string, args ...any) int {
			var n int
			if err := w.db.QueryRow(ctx, "SELECT COUNT(*) FROM device_field_alerts WHERE "+where, args...).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		if n := rows("1=1"); n != 4 {
			t.Fatalf("%d rows after the check, want 4", n)
		}
		if err := w.fields.ForgetDevice(ctx, "B"); err != nil {
			t.Fatal(err)
		}
		if n := rows("device_id = ?", "B"); n != 0 {
			t.Fatalf("%d rows of a forgotten device", n)
		}
		if _, err := w.db.Exec(ctx, "DELETE FROM alert_rules WHERE id = ?", first); err != nil {
			t.Fatal(err)
		}
		if n := rows("rule_id = ?", first); n != 0 {
			t.Fatalf("%d rows of a deleted rule", n)
		}
		if _, found, _ := RuleFieldKey(ctx, w.db, first); found {
			t.Fatal("the field key of a deleted rule stays")
		}
		if err := SetRuleField(ctx, w.db, second, "until"); err != nil {
			t.Fatal(err)
		}
		if n := rows("rule_id = ?", second); n != 0 {
			t.Fatalf("%d rows of a rule whose key changed", n)
		}
		w.check("2026-12-01")
		if _, _, err := w.fields.Delete(ctx, until.ID); err != nil {
			t.Fatal(err)
		}
		if n := rows("1=1"); n != 0 {
			t.Fatalf("%d rows of a deleted field", n)
		}
	})
}

// Without a zone of its own the engine counts days in the server's time
// zone: a date 0 days ahead is reached at 11:00 UTC on the day before,
// which is already that day in Auckland.
func TestDateFieldRuleCountsDaysInTheServerZone(t *testing.T) {
	auckland, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(auckland))
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		// The engine as the console makes it, with no zone of its own
		w.engine = New(Options{
			DB: w.db, Mail: w.mailer, Logger: &logLines{}, DeviceFields: w.fields,
			Devices: func(context.Context) ([]*goapi.Object, error) { return w.devices, nil },
		})
		until := w.field(devicefields.Input{Key: new("licence_end"), Label: new("Licence end"), Type: new("date")})
		w.device("A")
		w.set(until, "A", "2026-03-15")
		w.rule("licence_end", 0, nil)
		check := func(at time.Time) int {
			n, err := w.engine.CheckDateFieldsAt(context.Background(), at, "")
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		if n := check(time.Date(2026, 3, 14, 10, 30, 0, 0, time.UTC)); n != 0 {
			t.Fatalf("at 23:30 on 14 March in Auckland: %d alerts", n)
		}
		if n := check(time.Date(2026, 3, 14, 11, 30, 0, 0, time.UTC)); n != 1 {
			t.Fatalf("at 00:30 on 15 March in Auckland: %d alerts, want 1", n)
		}
	})
}
