package maintenance

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	serverdb "github.com/neodeskapp/neodesk/neodesk-server/db"
)

// countingMail counts the alert mails.
type countingMail struct{ n atomic.Int32 }

func (m *countingMail) SendAlertEmail(context.Context, mail.Alert, mail.AlertRule) (bool, error) {
	m.n.Add(1)
	return true, nil
}

type quiet struct{}

func (quiet) Info(...any)  {}
func (quiet) Error(...any) {}

// clock is a time the test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time) { c.mu.Lock(); c.t = t; c.mu.Unlock() }

func addOfflineRule(t *testing.T, db *store.DB) int64 {
	t.Helper()
	enabled := store.BoolArg(store.TypeInteger, true)
	if db.IsPostgres() {
		enabled = store.BoolArg(store.TypeBoolean, true)
	}
	id, err := db.Insert(context.Background(), `INSERT INTO alert_rules (name, enabled, condition_type, condition_op, condition_value, cooldown_secs, notify_emails)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, "Offline", enabled, "offline_duration", "gte", 300, 300, "ops@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// fleet is a device list the test changes.
type fleet struct {
	mu      sync.Mutex
	devices []*goapi.Object
}

func (f *fleet) set(devices ...*goapi.Object) { f.mu.Lock(); f.devices = devices; f.mu.Unlock() }
func (f *fleet) list(context.Context) ([]*goapi.Object, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.devices, nil
}

func offlineSince(id string, t time.Time) *goapi.Object {
	return goapi.NewObject("id", id, "online", false, "last_online", t.UTC().Format(time.RFC3339))
}

func online(id string) *goapi.Object {
	return goapi.NewObject("id", id, "online", true, "last_online", time.Now().UTC().Format(time.RFC3339))
}

type sent struct {
	device string
	held   string
}

// alertRows are the alerts written, with the window that held each.
func alertRows(t *testing.T, db *store.DB) []sent {
	t.Helper()
	rows, err := db.Query(context.Background(), `SELECT h.device_id, COALESCE(m.window_name, '') FROM alert_history h
		LEFT JOIN maintenance_alert_marks m ON m.alert_id = h.id ORDER BY h.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []sent
	for rows.Next() {
		var s sent
		if err := rows.Scan(&s.device, &s.held); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

type rig struct {
	db     *store.DB
	clock  *clock
	fleet  *fleet
	mail   *countingMail
	svc    *Service
	engine *alerts.Engine
}

// newRig is an alert engine with the maintenance service as its gate.
// The window's scope names devices by id; a resolver stands in for the
// API server.
func newRig(t *testing.T, db *store.DB, c *clock, f *fleet) *rig {
	r := &rig{db: db, clock: c, fleet: f, mail: &countingMail{}}
	r.svc = New(Options{DB: db, Now: c.now, Logger: quiet{}, RefreshEvery: time.Nanosecond,
		Resolve: func(_ context.Context, scope string) ([]string, error) { return serverdb.SplitFleetTargets(scope), nil }})
	r.engine = alerts.New(alerts.Options{DB: db, Mail: r.mail, Logger: quiet{}, Now: c.now, Devices: f.list, Gate: r.svc})
	return r
}

func (r *rig) sweep(t *testing.T) {
	t.Helper()
	if err := r.engine.PeriodicCheckAt(context.Background(), r.clock.now()); err != nil {
		t.Fatal(err)
	}
	r.engine.Wait()
}

func addWindow(t *testing.T, db *store.DB, w *Window) {
	t.Helper()
	if w.Days == nil {
		w.Days = []string{}
	}
	if err := InsertWindow(context.Background(), db, w); err != nil {
		t.Fatal(err)
	}
}

// A device that goes offline inside a window raises no alert that is
// sent: the alert is written, marked as held by the window, and no mail
// goes out. A device outside the window's scope alerts as before.
func TestADeviceOfflineInAWindowIsHeld(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		addOfflineRule(t, db)
		now := time.Now().Truncate(time.Second)
		c := &clock{t: now}
		f := &fleet{}
		f.set(offlineSince("PATCHED1", now.Add(-10*time.Minute)), offlineSince("OTHER001", now.Add(-10*time.Minute)))
		r := newRig(t, db, c, f)
		addWindow(t, db, &Window{ID: "mw_patch", Name: "Patch night", Scope: "PATCHED1", Schedule: Once,
			StartMS: httpx.MilliTime(now.Add(-30 * time.Minute).UnixMilli()), EndMS: httpx.MilliTime(now.Add(time.Hour).UnixMilli()), GraceMin: 15, CreatedMS: 1})

		r.sweep(t)
		got := alertRows(t, db)
		if len(got) != 2 || got[0] != (sent{"PATCHED1", "Patch night"}) || got[1] != (sent{"OTHER001", ""}) {
			t.Fatalf("alerts %+v, want PATCHED1 held by Patch night and OTHER001 sent", got)
		}
		if n := r.mail.n.Load(); n != 1 {
			t.Fatalf("%d mails, want 1 (OTHER001's)", n)
		}
		// The next sweeps in the window hold nothing more: the held alert
		// has its cooldown
		c.set(now.Add(5 * time.Minute))
		r.sweep(t)
		if got := alertRows(t, db); len(got) != 2 {
			t.Fatalf("a second sweep in the window wrote %+v", got)
		}
	})
}

// After the window and its grace time a device still offline raises its
// alert once; one that came back raises none. In the grace time nothing
// is sent.
func TestAfterTheWindowAStillOfflineDeviceAlertsOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		addOfflineRule(t, db)
		now := time.Now().Truncate(time.Second)
		c := &clock{t: now}
		f := &fleet{}
		f.set(offlineSince("STUCK001", now.Add(-10*time.Minute)), offlineSince("BACK0001", now.Add(-10*time.Minute)))
		r := newRig(t, db, c, f)
		end := now.Add(10 * time.Minute)
		addWindow(t, db, &Window{ID: "mw_upd", Name: "Updates", Scope: "STUCK001, BACK0001", Schedule: Once,
			StartMS: httpx.MilliTime(now.Add(-20 * time.Minute).UnixMilli()), EndMS: httpx.MilliTime(end.UnixMilli()), GraceMin: 15, CreatedMS: 1})

		r.sweep(t) // both held
		f.set(offlineSince("STUCK001", now.Add(-10*time.Minute)), online("BACK0001"))

		c.set(end.Add(10 * time.Minute)) // in the grace time
		r.sweep(t)
		if n := r.mail.n.Load(); n != 0 {
			t.Fatalf("%d mails in the grace time", n)
		}
		c.set(end.Add(16 * time.Minute)) // past it
		r.sweep(t)
		c.set(end.Add(17 * time.Minute))
		r.sweep(t)
		got := alertRows(t, db)
		want := []sent{{"STUCK001", "Updates"}, {"BACK0001", "Updates"}, {"STUCK001", ""}}
		if len(got) != len(want) {
			t.Fatalf("alerts %+v, want %+v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("alerts %+v, want %+v", got, want)
			}
		}
		if n := r.mail.n.Load(); n != 1 {
			t.Fatalf("%d mails, want 1 for STUCK001", n)
		}
	})
}

// Two instances of a cluster that sweep at the same time after the window
// raise the end-of-window alert once.
func TestTwoInstancesRaiseTheAlertAfterTheWindowOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		addOfflineRule(t, db)
		now := time.Now().Truncate(time.Second)
		end := now.Add(-20 * time.Minute)
		f := &fleet{}
		f.set(offlineSince("STUCK001", now.Add(-time.Hour)))
		addWindow(t, db, &Window{ID: "mw_upd", Name: "Updates", Scope: "STUCK001", Schedule: Once,
			StartMS: httpx.MilliTime(now.Add(-2 * time.Hour).UnixMilli()), EndMS: httpx.MilliTime(end.UnixMilli()), GraceMin: 15, CreatedMS: 1})
		// The alert the window held while it ran
		c := &clock{t: end.Add(-time.Minute)}
		first := newRig(t, db, c, f)
		first.sweep(t)

		c.set(now)
		second := newRig(t, db, c, f)
		var wg sync.WaitGroup
		for _, r := range []*rig{first, second} {
			wg.Add(1)
			go func(r *rig) {
				defer wg.Done()
				if err := r.engine.PeriodicCheckAt(context.Background(), c.now()); err != nil {
					t.Error(err)
				}
				r.engine.Wait()
			}(r)
		}
		wg.Wait()
		got := alertRows(t, db)
		if len(got) != 2 || got[0].held != "Updates" || got[1] != (sent{"STUCK001", ""}) {
			t.Fatalf("alerts %+v, want the held one and one sent", got)
		}
		if n := first.mail.n.Load() + second.mail.n.Load(); n != 1 {
			t.Fatalf("%d mails, want 1", n)
		}
	})
}

// Two instances that sweep at once announce a window's start and end once.
func TestStartAndEndAreAnnouncedOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		now := time.Now().Truncate(time.Second)
		c := &clock{t: now}
		var mu sync.Mutex
		var entries []string
		audit := func(_ context.Context, action, details string) {
			mu.Lock()
			entries = append(entries, action)
			mu.Unlock()
		}
		mk := func() *Service { return New(Options{DB: db, Now: c.now, Audit: audit, Logger: quiet{}}) }
		a, b := mk(), mk()
		addWindow(t, db, &Window{ID: "mw_x", Name: "X", Scope: "D1", Schedule: Once,
			StartMS: httpx.MilliTime(now.Add(-time.Minute).UnixMilli()), EndMS: httpx.MilliTime(now.Add(time.Hour).UnixMilli()), CreatedMS: 1})
		run := func() {
			var wg sync.WaitGroup
			for _, s := range []*Service{a, b} {
				wg.Add(1)
				go func(s *Service) { defer wg.Done(); s.Sweep(context.Background()) }(s)
			}
			wg.Wait()
		}
		run()
		run()
		c.set(now.Add(2 * time.Hour))
		run()
		run()
		if got := strings.Join(entries, ","); got != "maintenance_window_started,maintenance_window_ended" {
			t.Fatalf("audit entries %s", got)
		}
	})
}

// The metrics name each window with the alerts it held, and count the
// windows that hold alerts now.
func TestMetricsCountHeldAlertsPerWindow(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		addOfflineRule(t, db)
		now := time.Now().Truncate(time.Second)
		c := &clock{t: now}
		f := &fleet{}
		f.set(offlineSince("PATCHED1", now.Add(-10*time.Minute)))
		r := newRig(t, db, c, f)
		addWindow(t, db, &Window{ID: "mw_patch", Name: "Patch night", Scope: "PATCHED1", Schedule: Once,
			StartMS: httpx.MilliTime(now.Add(-30 * time.Minute).UnixMilli()), EndMS: httpx.MilliTime(now.Add(time.Hour).UnixMilli()), GraceMin: 15, CreatedMS: 1})
		r.sweep(t)
		reg := prometheus.NewRegistry()
		reg.MustRegister(r.svc.Collector())
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, fam := range families {
			for _, m := range fam.GetMetric() {
				key := fam.GetName()
				for _, l := range m.GetLabel() {
					key += "," + l.GetName() + "=" + l.GetValue()
				}
				got[key] = fmt.Sprint(m.GetGauge().GetValue())
			}
		}
		if got["neodesk_maintenance_held_alerts,window=Patch night,window_id=mw_patch"] != "1" || got["neodesk_maintenance_windows_running"] != "1" {
			t.Fatalf("metrics %v", got)
		}
	})
}
