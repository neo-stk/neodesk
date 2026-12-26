package alerts

import (
	"context"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
)

// dateGate is a Gate whose decision the test sets, or decides by the
// time of the alert when holdUntil is set: held before, sent after.
type dateGate struct {
	mu        sync.Mutex
	decision  Decision
	holdUntil time.Time
	asked     []Due
}

func (g *dateGate) Decide(_ context.Context, due Due) Decision {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, due)
	if !g.holdUntil.IsZero() {
		if due.At.Before(g.holdUntil) {
			return Decision{Hold: &Hold{WindowID: "1", WindowName: "W"}}
		}
		return Decision{}
	}
	return g.decision
}

func (g *dateGate) set(d Decision) {
	g.mu.Lock()
	g.decision = d
	g.mu.Unlock()
}

// marks are the marks of the alerts that were not sent, as "kind window"
// in the order of the alerts.
func (w *dateWorld) marks() []string {
	w.t.Helper()
	rows, err := w.db.Query(context.Background(), `SELECT kind, window_name FROM maintenance_alert_marks ORDER BY alert_id`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var kind, window string
		if err := rows.Scan(&kind, &window); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, kind+" "+window)
	}
	return out
}

func (w *dateWorld) mails() int {
	w.engine.Wait()
	w.mailer.mu.Lock()
	defer w.mailer.mu.Unlock()
	return len(w.mailer.sent)
}

// A maintenance window holds a date alert like any other: it is written
// marked as held and mailed to nobody, once however many days the window
// lasts. A held alert doesn't count as raised: the first check after the
// window sends it, once, and the days after stay quiet.
func TestDateFieldRuleGoesThroughMaintenanceWindows(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		gate := &dateGate{}
		w.engine.opts.Gate = gate
		until := w.field(devicefields.Input{Key: ptrTo("warranty_end"), Label: ptrTo("Warranty end"), Type: ptrTo("date")})
		w.device("A")
		w.set(until, "A", "2026-12-20")
		id := w.rule("warranty_end", 30, map[string]any{"notify_emails": "ops@example.com", "severity": "critical"})

		gate.set(Decision{Hold: &Hold{WindowID: "7", WindowName: "Patch night"}})
		if got := w.check("2026-12-01"); !reflect.DeepEqual(got, []string{"A"}) {
			t.Fatalf("first day in the window: alerts for %v, want the held one for A", got)
		}
		if got := w.check("2026-12-02"); got != nil {
			t.Fatalf("second day in the window: alerts for %v, want none", got)
		}
		if n := w.mails(); n != 0 {
			t.Fatalf("%d mails while the window holds the device", n)
		}
		if got := w.marks(); !reflect.DeepEqual(got, []string{"window Patch night"}) {
			t.Fatalf("marks %v, want the one held alert", got)
		}
		if len(gate.asked) == 0 || gate.asked[0] != (Due{RuleID: strconv.FormatInt(id, 10), DeviceID: "A", Severity: "critical", At: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}) {
			t.Fatalf("the gate was asked %v", gate.asked)
		}

		gate.set(Decision{})
		if got := w.check("2026-12-03"); !reflect.DeepEqual(got, []string{"A"}) {
			t.Fatalf("first day after the window: alerts for %v, want A", got)
		}
		if n := w.mails(); n != 1 {
			t.Fatalf("%d mails after the window, want 1", n)
		}
		for _, day := range []string{"2026-12-04", "2026-12-05"} {
			if got := w.check(day); got != nil {
				t.Fatalf("%s: alerts for %v, want none", day, got)
			}
		}
		// A window over a date that was sent already holds nothing
		gate.set(Decision{Hold: &Hold{WindowID: "8", WindowName: "Later"}})
		if got := w.check("2026-12-06"); got != nil {
			t.Fatalf("a window after the alert: alerts for %v", got)
		}
		if n := w.mails(); n != 1 {
			t.Fatalf("%d mails in the end, want 1", n)
		}
	})
}

// A paused or muted rule writes nothing and notes nothing, so the date
// alerts once after the pause. Quiet hours write the alert marked for
// their summary, send it nowhere, and it counts as raised.
func TestDateFieldRuleDropsAndQuietHours(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		gate := &dateGate{}
		w.engine.opts.Gate = gate
		until := w.field(devicefields.Input{Key: ptrTo("until"), Label: ptrTo("Until"), Type: ptrTo("date")})
		w.device("A")
		w.set(until, "A", "2026-12-10")
		w.rule("until", 30, map[string]any{"notify_emails": "ops@example.com"})

		gate.set(Decision{Drop: true})
		if got := w.check("2026-12-01"); got != nil {
			t.Fatalf("paused rule: alerts for %v", got)
		}
		gate.set(Decision{})
		if got := w.check("2026-12-02"); !reflect.DeepEqual(got, []string{"A"}) {
			t.Fatalf("after the pause: alerts for %v, want A", got)
		}
		if n := w.mails(); n != 1 {
			t.Fatalf("%d mails after the pause, want 1", n)
		}

		w.set(until, "A", "2026-12-12")
		gate.set(Decision{Quiet: true})
		if got := w.check("2026-12-03"); !reflect.DeepEqual(got, []string{"A"}) {
			t.Fatalf("quiet hours: alerts for %v, want the recorded one", got)
		}
		gate.set(Decision{})
		if got := w.check("2026-12-04"); got != nil {
			t.Fatalf("after quiet hours: alerts for %v, want none (the quiet one counts)", got)
		}
		if n := w.mails(); n != 1 {
			t.Fatalf("%d mails, want 1: the quiet alert goes to the summary", n)
		}
		if got := w.marks(); !reflect.DeepEqual(got, []string{"quiet "}) {
			t.Fatalf("marks %v, want one quiet mark", got)
		}
	})
}

// While a held date waits, the job checks every tick, not once a day, so
// the alert goes out with the first tick after the window.
func TestDateFieldJobSendsAHeldDateAfterTheWindow(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
		gate := &dateGate{holdUntil: now.Add(time.Hour)}
		w.engine.opts.Gate = gate
		until := w.field(devicefields.Input{Key: ptrTo("until"), Label: ptrTo("Until"), Type: ptrTo("date")})
		w.device("A")
		w.set(until, "A", "2026-12-02")
		w.rule("until", 5, map[string]any{"notify_emails": "ops@example.com"})

		ticks := make(chan time.Time)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); w.engine.dateFieldsOn(ctx, ticks) }()
		tick := func() { ticks <- now }
		tick()
		tick()
		now = now.Add(2 * time.Hour)
		tick()
		tick()
		cancel()
		<-done
		if got := len(alertsIn(t, w.db)); got != 2 {
			t.Fatalf("%d alerts, want the held one and the sent one", got)
		}
		if n := w.mails(); n != 1 {
			t.Fatalf("%d mails on the same day after the window, want 1", n)
		}
	})
}

// A check that can't read the rules fails, so that the job tries again with
// its next tick instead of the next day.
func TestDateFieldCheckFailsWhenTheRulesCantBeRead(t *testing.T) {
	eachDateWorld(t, func(t *testing.T, w *dateWorld) {
		now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
		until := w.field(devicefields.Input{Key: ptrTo("until"), Label: ptrTo("Until"), Type: ptrTo("date")})
		w.device("A")
		w.set(until, "A", "2026-12-02")
		w.rule("until", 5, nil)

		exec := func(query string) {
			t.Helper()
			if _, err := w.db.Exec(context.Background(), query); err != nil {
				t.Fatal(err)
			}
		}
		exec("ALTER TABLE alert_rules RENAME COLUMN condition_type TO condition_gone")
		if n, err := w.engine.CheckDateFieldsAt(context.Background(), now, ""); err == nil {
			t.Fatalf("a check that can't read the rules: %d alerts and no error", n)
		}
		exec("ALTER TABLE alert_rules RENAME COLUMN condition_gone TO condition_type")
		if n, err := w.engine.CheckDateFieldsAt(context.Background(), now.Add(time.Hour), ""); err != nil || n != 1 {
			t.Fatalf("the next check: %d alerts, %v; want 1", n, err)
		}
	})
}
