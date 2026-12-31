package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// wazuhWorld is an engine with the integrations' queue, a gate the test
// sets, a scope resolver, a ticket door that keeps its key as the real
// one does (alert_history.ticket_id) and records, and the devices of the
// imported alerts' rows.
type wazuhWorld struct {
	t       *testing.T
	db      *store.DB
	engine  *Engine
	gate    *dateGate
	mailer  *fakeMailer
	mu      sync.Mutex
	scopes  map[string][]string
	tickets []openedTicket
	// failTickets fails that many ticket calls, -1 every one
	failTickets  int
	ticketEvents []int64
	paused       []int64
	audits       []string
	// devices are the devices of the imported alerts' rows now (DeviceNow)
	devices map[int64]string
	nextRow int64
	// responses are the rules' response actions handed to the server
	responses []RuleResponse
	// connOrgs are the connections' organizations (ConnectionOrg): absent
	// is a connection that is gone
	connOrgs map[string]string
}

// openedTicket is a ticket the door opened, on the device it was given.
type openedTicket struct {
	WazuhTicket
	DeviceID string
}

func eachWazuhWorld(t *testing.T, fn func(t *testing.T, w *wazuhWorld)) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		if err := integrations.Ensure(context.Background(), db); err != nil {
			t.Fatal(err)
		}
		w := &wazuhWorld{t: t, db: db, gate: &dateGate{}, mailer: &fakeMailer{}, scopes: map[string][]string{}, devices: map[int64]string{},
			connOrgs: map[string]string{"wzc_1": ""}}
		w.engine = New(Options{
			DB: db, Mail: w.mailer, Logger: &logLines{}, Gate: w.gate,
			Integrations: integrations.New(integrations.Options{DB: db}),
			Resolve: func(_ context.Context, scope string) ([]string, error) {
				return w.scopes[scope], nil
			},
			Ticket: func(ctx context.Context, tk WazuhTicket, device string, after func(*store.Tx, int64) error) (int64, error) {
				w.mu.Lock()
				if w.failTickets != 0 {
					w.failTickets--
					w.mu.Unlock()
					return 0, errors.New("tickets down")
				}
				w.mu.Unlock()
				// The real door's key: one ticket per alert and rule
				id := time.Now().UnixNano() % 1_000_000_000
				err := db.InTx(ctx, func(tx *store.Tx) error {
					res, err := tx.Exec(ctx, `UPDATE alert_history SET ticket_id = ? WHERE id = ? AND ticket_id IS NULL`, id, tk.AlertID)
					if err != nil {
						return err
					}
					if n, _ := res.RowsAffected(); n == 0 {
						return errTicketThere
					}
					return after(tx, id)
				})
				if errors.Is(err, errTicketThere) {
					var existing int64
					err = db.QueryRow(ctx, `SELECT ticket_id FROM alert_history WHERE id = ?`, tk.AlertID).Scan(&existing)
					return existing, err
				}
				if err != nil {
					return 0, err
				}
				w.mu.Lock()
				w.tickets = append(w.tickets, openedTicket{tk, device})
				w.mu.Unlock()
				return id, nil
			},
			TicketEvent: func(_ context.Context, id int64) error {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.ticketEvents = append(w.ticketEvents, id)
				return nil
			},
			DeviceNow: func(_ context.Context, row int64) (string, bool, error) {
				w.mu.Lock()
				defer w.mu.Unlock()
				d := w.devices[row]
				return d, d != "", nil
			},
			ConnectionOrg: func(_ context.Context, id string) (string, bool, error) {
				w.mu.Lock()
				defer w.mu.Unlock()
				org, ok := w.connOrgs[id]
				return org, ok, nil
			},
			Respond: func(_ context.Context, r RuleResponse) {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.responses = append(w.responses, r)
			},
			// A paused rule: the gate drops what it raises from then on
			Paused: func(_ context.Context, id int64) {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.paused = append(w.paused, id)
			},
			Audit: func(ctx context.Context, action, details string) error {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.audits = append(w.audits, action+" "+auditlog.SourceOf(ctx)+": "+details)
				_, err := db.Exec(ctx, `INSERT INTO audit_log (action, details) VALUES (?, ?)`, action, details)
				return err
			},
		})
		fn(t, w)
	})
}

var errTicketThere = errors.New("the alert opened its ticket before")

func (w *wazuhWorld) rule(wr WazuhRule, more map[string]any) int64 {
	w.t.Helper()
	if more == nil {
		more = map[string]any{}
	}
	if _, ok := more["severity"]; !ok {
		more["severity"] = "critical"
	}
	id := addRule(w.t, w.db, RuleTypeWazuh, "gte", float64(wr.MinLevel), more)
	if err := SetWazuhRule(context.Background(), w.db, id, wr); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// raise hands the alerts over (each gets a row of its own, whose device
// is its device unless the test named another) and does the work they
// queued.
func (w *wazuhWorld) raise(alerts ...WazuhAlert) int {
	w.t.Helper()
	for i := range alerts {
		if alerts[i].RowID == 0 {
			w.nextRow++
			alerts[i].RowID = w.nextRow
		}
		w.mu.Lock()
		if _, ok := w.devices[alerts[i].RowID]; !ok {
			w.devices[alerts[i].RowID] = alerts[i].DeviceID
		}
		w.mu.Unlock()
	}
	n, _, err := w.engine.RaiseWazuhHeld(context.Background(), alerts)
	if err != nil {
		w.t.Fatal(err)
	}
	w.work()
	w.engine.Wait()
	return n
}

// work does the queued work that is due until none is.
func (w *wazuhWorld) work() {
	w.t.Helper()
	for range 20 {
		n, _ := w.engine.RunWazuhWorkOnce(context.Background())
		if n == 0 {
			return
		}
	}
}

// queued counts the work rows: waiting and failed.
func (w *wazuhWorld) queued() (waiting, failed int64) {
	w.t.Helper()
	got, err := WazuhWorkOf(context.Background(), w.db, "wzc_1")
	if err != nil {
		w.t.Fatal(err)
	}
	return got.Waiting, got.Failed
}

// history is alert_history as "rule device source external org", oldest
// first.
func (w *wazuhWorld) history() []string {
	w.t.Helper()
	rows, err := w.db.Query(context.Background(), `SELECT rule_id, COALESCE(device_id, '-'), COALESCE(source, '-'), COALESCE(external_id, '-'),
		COALESCE(org_id, '-') FROM alert_history ORDER BY id`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var rule int64
		var device, source, ext, org string
		if err := rows.Scan(&rule, &device, &source, &ext, &org); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, strings.Join([]string{strconv.FormatInt(rule, 10), device, source, ext, org}, " "))
	}
	return out
}

// events are the queued alert.raised events.
func (w *wazuhWorld) events() []integrations.Event { return w.eventsOf("alert.raised") }

func (w *wazuhWorld) eventsOf(typ string) []integrations.Event {
	w.t.Helper()
	rows, err := w.db.Query(context.Background(), `SELECT body FROM integration_events WHERE type = ? ORDER BY created_ms, id`, typ)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []integrations.Event
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			w.t.Fatal(err)
		}
		var ev integrations.Event
		if err := json.Unmarshal([]byte(body), &ev); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func wazuhAlert(id, device string, level int, groups ...string) WazuhAlert {
	if len(groups) == 0 {
		groups = []string{"syslog", "sshd", "authentication_failures"}
	}
	return WazuhAlert{ConnectionID: "wzc_1", ConnectionName: "Wazuh", Manager: "wazuh.manager", AlertID: id, TimeMS: 1_800_000_000_000,
		AgentID: "001", AgentName: "pc-01", DeviceID: device, OrgID: "acme", Level: level, RuleID: "5763",
		Description: "sshd: brute force trying to get access to the system.", Groups: groups, MITRE: []string{"T1110.001"}}
}

// A matching alert is raised once per rule: written with source wazuh,
// its external id and the organization, sent as alert.raised with the
// source wazuh (which the Wazuh target never sends back), mailed, and a
// ticket on the device when the rule asks. Handed over again (a poll
// that ran twice), it raises nothing.
func TestWazuhAlertIsRaisedOnceWithItsSource(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		id := w.rule(WazuhRule{MinLevel: 10, Groups: []string{"authentication_failures"}, OpenTicket: true},
			map[string]any{"notify_emails": "soc@example.com"})
		a := wazuhAlert("1.1", "100000001", 10)
		if n := w.raise(a); n != 1 {
			t.Fatalf("raised %d", n)
		}
		want := []string{strconv.FormatInt(id, 10) + " 100000001 wazuh wazuh|wzc_1|001|#5763|0|wazuh.manager|1.1 acme"}
		if got := w.history(); strings.Join(got, ";") != strings.Join(want, ";") {
			t.Fatalf("history %v, want %v", got, want)
		}
		evs := w.events()
		if len(evs) != 1 || evs[0].Source != integrations.SourceWazuh || evs[0].Device == nil || evs[0].Device.ID != "100000001" ||
			evs[0].Data["source"] != "wazuh" || evs[0].OrganizationID != "acme" {
			t.Fatalf("events: %+v", evs)
		}
		wz, _ := evs[0].Data["wazuh"].(map[string]any)
		if wz["rule_id"] != "5763" || wz["alert_id"] != "1.1" || wz["agent_name"] != "pc-01" {
			t.Errorf("event's wazuh block: %v", wz)
		}
		if n := len(w.mailer.keys()); n != 1 {
			t.Errorf("%d mails", n)
		}
		if len(w.tickets) != 1 || w.tickets[0].DeviceID != "100000001" || w.tickets[0].Priority != "high" ||
			!strings.Contains(w.tickets[0].Description, "rule 5763") || len(w.ticketEvents) != 1 || len(w.audits) != 1 ||
			!strings.HasPrefix(w.audits[0], "ticket_created wazuh: ") {
			t.Errorf("tickets: %+v, events %v, audits %q", w.tickets, w.ticketEvents, w.audits)
		}
		if waiting, failed := w.queued(); waiting+failed != 0 {
			t.Errorf("work left: %d waiting, %d failed", waiting, failed)
		}
		// The same alert again: refused by its external id, even after the
		// cooldown
		w.exec(`UPDATE alert_history SET triggered_at = ?`, "2000-01-01T00:00:00.000Z")
		if n := w.raise(a); n != 0 {
			t.Fatalf("raised %d again", n)
		}
		if got := w.history(); len(got) != 1 || len(w.events()) != 1 || len(w.tickets) != 1 {
			t.Fatalf("raised again: %v", got)
		}
	})
}

func (w *wazuhWorld) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.db.Exec(context.Background(), q, args...); err != nil {
		w.t.Fatal(err)
	}
}

// The rule's parts: level, groups, rule ids, MITRE (a technique takes
// its sub-techniques), connection, devices as a scope, unlinked agents.
func TestWazuhRuleMatches(t *testing.T) {
	a := wazuhAlert("1", "D", 10)
	for _, tc := range []struct {
		name string
		rule WazuhRule
		a    WazuhAlert
		want bool
	}{
		{"level below", WazuhRule{MinLevel: 11}, a, false},
		{"level", WazuhRule{MinLevel: 10}, a, true},
		{"group", WazuhRule{Groups: []string{"web", "sshd"}}, a, true},
		{"no group", WazuhRule{Groups: []string{"web"}}, a, false},
		{"rule id", WazuhRule{RuleIDs: []string{"5763"}}, a, true},
		{"other rule id", WazuhRule{RuleIDs: []string{"5760"}}, a, false},
		{"technique takes its sub-technique", WazuhRule{MITRE: []string{"T1110"}}, a, true},
		{"sub-technique", WazuhRule{MITRE: []string{"T1110.001"}}, a, true},
		{"other technique", WazuhRule{MITRE: []string{"T1111"}}, a, false},
		{"connection", WazuhRule{ConnectionID: "wzc_1"}, a, true},
		{"other connection", WazuhRule{ConnectionID: "wzc_2"}, a, false},
		{"unlinked without the switch", WazuhRule{}, wazuhAlert("1", "", 10), false},
		{"unlinked with the switch", WazuhRule{Unlinked: true}, wazuhAlert("1", "", 10), true},
		{"about NeoDesk without the switch", WazuhRule{Unlinked: true}, func() WazuhAlert { x := a; x.AboutNeoDesk = true; return x }(), false},
		{"about NeoDesk with the switch", WazuhRule{NeoDeskEvents: true}, func() WazuhAlert { x := a; x.AboutNeoDesk = true; return x }(), true},
	} {
		if got := tc.rule.Matches(tc.a); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// An alert about another NeoDesk installation's events raises nothing
// through a rule that doesn't ask for them, also the default rule; a rule
// that asks raises an alert whose event carries the source wazuh. (This
// installation's own events never get here: the reader keeps them back.)
func TestWazuhAlertAboutNeoDeskRaisesOnlyWhenAsked(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		if _, err := EnsureDefaultWazuhRule(context.Background(), w.db); err != nil {
			t.Fatal(err)
		}
		own := wazuhAlert("2.1", "", 12, "neodesk", "neodesk_signin")
		own.AboutNeoDesk, own.RuleID, own.AgentID = true, "117900", "000"
		w.raise(own)
		if got := w.history(); len(got) != 0 {
			t.Fatalf("raised without asking: %v", got)
		}
		w.rule(WazuhRule{MinLevel: 7, NeoDeskEvents: true, Unlinked: true}, nil)
		w.raise(own)
		evs := w.events()
		if len(w.history()) != 1 || len(evs) != 1 || evs[0].Source != integrations.SourceWazuh {
			t.Fatalf("asked: %v %+v", w.history(), evs)
		}
	})
}

// An endpoint rule's alert (an unknown server, a change soon after a
// session) is no echo of NeoDesk's own events: the default rule raises it
// like any Wazuh alert of its level, and what it raises carries the
// source wazuh, which the Wazuh target never sends back.
func TestWazuhEndpointDetectionRaisesThroughTheDefaultRule(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		if _, err := EnsureDefaultWazuhRule(context.Background(), w.db); err != nil {
			t.Fatal(err)
		}
		a := wazuhAlert("3.1", "", 12, "neodesk", "neodesk_session", "neodesk_correlation", "neodesk_endpoint")
		a.RuleID, a.AgentID = "117908", "000"
		w.raise(a)
		evs := w.events()
		if len(w.history()) != 1 || len(evs) != 1 || evs[0].Source != integrations.SourceWazuh {
			t.Fatalf("history %v, events %+v", w.history(), evs)
		}
	})
}

// The gate decides as for every alert: a pause or a mute drops the
// alert, a maintenance window holds it (written, marked, sent nowhere),
// quiet hours record it for the summary. The cooldown runs per rule and
// device, and per rule and agent for an agent linked to no device, which
// no window holds.
func TestWazuhAlertGoesThroughTheGateAndTheCooldown(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		id := w.rule(WazuhRule{MinLevel: 7, Unlinked: true}, nil)
		w.gate.set(Decision{Drop: true})
		w.raise(wazuhAlert("3.1", "D1", 10))
		if len(w.history()) != 0 {
			t.Fatal("a dropped alert was written")
		}
		w.gate.set(Decision{Hold: &Hold{WindowID: "7", WindowName: "Patch night"}})
		w.raise(wazuhAlert("3.2", "D1", 10))
		if len(w.history()) != 1 || len(w.events()) != 0 || len(w.mailer.keys()) != 0 {
			t.Fatalf("held: %v", w.history())
		}
		var mark string
		_ = w.db.QueryRow(context.Background(), `SELECT kind || ' ' || window_name FROM maintenance_alert_marks`).Scan(&mark)
		if mark != "window Patch night" {
			t.Fatalf("mark %q", mark)
		}
		w.gate.set(Decision{})
		// The held alert doesn't count for the cooldown of the sent ones
		w.raise(wazuhAlert("3.3", "D1", 10))
		if len(w.events()) != 1 {
			t.Fatalf("after the window: %v", w.history())
		}
		// Within the cooldown: the same device stays quiet, another device
		// raises
		w.raise(wazuhAlert("3.4", "D1", 10), wazuhAlert("3.5", "D2", 10))
		if got := w.history(); len(got) != 3 || !strings.Contains(got[2], " D2 ") {
			t.Fatalf("cooldown per device: %v", got)
		}
		// Unlinked: per agent, the device-free alerts of agent 001 and 002
		u1, u2 := wazuhAlert("3.6", "", 10), wazuhAlert("3.7", "", 10)
		u2.AgentID = "002"
		u3 := wazuhAlert("3.8", "", 10)
		w.raise(u1, u2, u3)
		if got := w.history(); len(got) != 5 {
			t.Fatalf("cooldown per agent: %v", got)
		}
		// The gate was asked with no device for those
		last := w.gate.asked[len(w.gate.asked)-1]
		if last.DeviceID != "" || last.RuleID != strconv.FormatInt(id, 10) {
			t.Errorf("gate asked %+v", last)
		}
		// After the cooldown the device raises again
		w.exec(`UPDATE alert_history SET triggered_at = ?`, "2000-01-01T00:00:00.000Z")
		w.raise(wazuhAlert("3.9", "D1", 10))
		if got := w.history(); len(got) != 6 {
			t.Fatalf("after the cooldown: %v", got)
		}
	})
}

// A rule's devices are a scope: only alerts of those devices match,
// never an alert of an unlinked agent.
func TestWazuhRuleDevices(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		w.scopes["group:Servers"] = []string{"S1"}
		w.rule(WazuhRule{MinLevel: 7, Devices: "group:Servers", Unlinked: true}, nil)
		w.raise(wazuhAlert("4.1", "S1", 10), wazuhAlert("4.2", "W1", 10), wazuhAlert("4.3", "", 10))
		if got := w.history(); len(got) != 1 || !strings.Contains(got[0], " S1 ") {
			t.Fatalf("history: %v", got)
		}
	})
}

// The default rule is made once: deleting it doesn't bring it back.
func TestDefaultWazuhRuleIsMadeOnce(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		id, err := EnsureDefaultWazuhRule(context.Background(), w.db)
		if err != nil || id == 0 {
			t.Fatalf("first: %d %v", id, err)
		}
		parts, err := WazuhRules(context.Background(), w.db)
		if err != nil {
			t.Fatal(err)
		}
		if p := parts[strconv.FormatInt(id, 10)]; p == nil || p.MinLevel != 12 || !p.Unlinked || p.NeoDeskEvents || p.OpenTicket || p.BrakePerHour != 60 {
			t.Fatalf("its part: %+v", p)
		}
		var name, sev, typ, emails string
		var cooldown int
		_ = w.db.QueryRow(context.Background(), `SELECT name, severity, condition_type, cooldown_secs, COALESCE(notify_emails, '') FROM alert_rules WHERE id = ?`, id).
			Scan(&name, &sev, &typ, &cooldown, &emails)
		if name != DefaultWazuhRuleName || sev != "critical" || typ != RuleTypeWazuh || cooldown != 900 || emails != "" {
			t.Fatalf("rule: %s %s %s %d %q", name, sev, typ, cooldown, emails)
		}
		w.exec(`DELETE FROM alert_rules WHERE id = ?`, id)
		if again, err := EnsureDefaultWazuhRule(context.Background(), w.db); err != nil || again != 0 {
			t.Fatalf("again: %d %v", again, err)
		}
		// It raises level 12 and up
		w.raise(wazuhAlert("5.1", "D", 11))
		if len(w.history()) != 0 {
			t.Fatal("a deleted rule raised")
		}
	})
}

// open_ticket opens a ticket only for an alert with a device: an alert
// of an agent linked to none is raised and sent, and opens nothing.
func TestWazuhTicketOnlyOnADevice(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		w.rule(WazuhRule{MinLevel: 7, Unlinked: true, OpenTicket: true}, nil)
		w.raise(wazuhAlert("6.1", "", 10))
		if len(w.history()) != 1 || len(w.events()) != 1 || len(w.tickets) != 0 {
			t.Fatalf("history %v, %d events, tickets %+v", w.history(), len(w.events()), w.tickets)
		}
		w.raise(wazuhAlert("6.2", "D1", 10))
		if len(w.tickets) != 1 || w.tickets[0].DeviceID != "D1" {
			t.Fatalf("tickets %+v", w.tickets)
		}
	})
}

// What a raised alert has to send is queued with its row, each step on
// its own: a ticket that fails is tried again after a pause while the
// event went out; the ticket's event and audit entry are queued with the
// ticket and done once; a ticket step done again after a crash (the ticket
// is there, the step was not cleared) opens nothing and queues nothing.
func TestWazuhWorkIsDurable(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		ctx := context.Background()
		withWorkBackoff(t, 0)
		w.rule(WazuhRule{MinLevel: 7, OpenTicket: true}, nil)
		w.failTickets = 1
		a := wazuhAlert("7.1", "D1", 10)
		a.RowID, w.devices[1] = 1, "D1"
		if n, _, err := w.engine.RaiseWazuhHeld(ctx, []WazuhAlert{a}); n != 1 || err != nil {
			t.Fatalf("raised %d, %v", n, err)
		}
		if waiting, _ := w.queued(); waiting != 2 {
			t.Fatalf("%d steps queued, want the event and the ticket", waiting)
		}
		if _, err := w.engine.RunWazuhWorkOnce(ctx); err == nil {
			t.Fatal("the failed ticket was no error")
		}
		var tries int
		_ = w.db.QueryRow(ctx, `SELECT tries FROM alert_work WHERE kind = 'ticket'`).Scan(&tries)
		if len(w.events()) != 1 || len(w.tickets) != 0 || tries != 1 {
			t.Fatalf("after the failed ticket: %d events, %d tickets, %d tries", len(w.events()), len(w.tickets), tries)
		}
		// The retry opens it, queues its event and audit entry, does them
		var ticketStep string
		_ = w.db.QueryRow(ctx, `SELECT body FROM alert_work WHERE kind = 'ticket'`).Scan(&ticketStep)
		w.work()
		if len(w.events()) != 1 || len(w.tickets) != 1 || len(w.ticketEvents) != 1 || len(w.audits) != 1 {
			t.Fatalf("after the retry: %d events, %d tickets, %v ticket events, audits %q", len(w.events()), len(w.tickets), w.ticketEvents, w.audits)
		}
		// A crash after the ticket was opened, before its step was cleared
		var id int64
		_ = w.db.QueryRow(ctx, `SELECT id FROM alert_history`).Scan(&id)
		w.exec(`INSERT INTO alert_work (alert_id, kind, body, connection_id, created_ms) VALUES (?, 'ticket', ?, 'wzc_1', 0)`, id, ticketStep)
		w.work()
		if waiting, failed := w.queued(); len(w.tickets) != 1 || len(w.ticketEvents) != 1 || len(w.audits) != 1 || waiting+failed != 0 {
			t.Fatalf("after the crash: %d tickets, %v ticket events, audits %q, %d left", len(w.tickets), w.ticketEvents, w.audits, waiting+failed)
		}
	})
}

func withWorkBackoff(t *testing.T, d time.Duration) {
	old := workBackoff
	workBackoff = func(int) time.Duration { return d }
	t.Cleanup(func() { workBackoff = old })
}

// An audit step done again after a crash (its entry written, the step
// not cleared) writes the entry once.
func TestWazuhAuditStepWritesOnce(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		for range 2 {
			w.exec(`INSERT INTO alert_work (alert_id, kind, body, connection_id, created_ms) VALUES (1, 'audit', ?, 'wzc_1', 0)`,
				`{"action":"ticket_created","details":"Ticket #9: t (by alert #1 of rule #1 R)","source":"wazuh"}`)
		}
		w.work()
		if len(w.audits) != 1 || w.audits[0] != "ticket_created wazuh: Ticket #9: t (by alert #1 of rule #1 R)" {
			t.Fatalf("audits %q", w.audits)
		}
	})
}

// Two workers on the same work open one ticket and queue its event and
// audit entry once: each step is claimed before it is done.
func TestWazuhWorkTwoWorkersOneTicket(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		ctx := context.Background()
		w.rule(WazuhRule{MinLevel: 7, OpenTicket: true}, nil)
		if n, _, err := w.engine.RaiseWazuhHeld(ctx, []WazuhAlert{func() WazuhAlert { a := wazuhAlert("7.5", "D1", 10); a.RowID = 5; return a }()}); n != 1 || err != nil {
			t.Fatalf("raised %d, %v", n, err)
		}
		w.devices[5] = "D1"
		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 10 {
					_, _ = w.engine.RunWazuhWorkOnce(ctx)
				}
			}()
		}
		wg.Wait()
		w.work()
		var tickets int
		_ = w.db.QueryRow(ctx, `SELECT COUNT(*) FROM alert_history WHERE ticket_id IS NOT NULL`).Scan(&tickets)
		if len(w.tickets) != 1 || tickets != 1 || len(w.ticketEvents) != 1 || len(w.audits) != 1 || len(w.events()) != 1 {
			t.Fatalf("%d tickets opened (%d kept), %v ticket events, audits %q, %d events", len(w.tickets), tickets, w.ticketEvents, w.audits, len(w.events()))
		}
	})
}

// A step that keeps failing gives up after its tries: it is marked
// failed, counted, and never holds up the others, nor the raising.
func TestWazuhWorkGivesUp(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		ctx := context.Background()
		withWorkBackoff(t, 0)
		w.rule(WazuhRule{MinLevel: 7, OpenTicket: true}, nil)
		w.failTickets = -1
		if n := w.raise(wazuhAlert("7.7", "D1", 10)); n != 1 {
			t.Fatalf("raised %d", n)
		}
		for range workTries {
			_, _ = w.engine.RunWazuhWorkOnce(ctx)
		}
		if waiting, failed := w.queued(); waiting != 0 || failed != 1 {
			t.Fatalf("%d waiting, %d failed", waiting, failed)
		}
		// Another alert raises and its work goes out past the failed one
		if n := w.raise(wazuhAlert("7.8", "D2", 10)); n != 1 || len(w.events()) != 2 {
			t.Fatalf("raised %d, %d events", n, len(w.events()))
		}
	})
}

// The ticket takes the device of the imported alert's row as it is when
// it is opened: a device with a new id gets it under that id, a device
// whose link ended gets none, and the step is done.
func TestWazuhTicketTakesTheDeviceAsItIsNow(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		ctx := context.Background()
		w.rule(WazuhRule{MinLevel: 7, OpenTicket: true}, nil)
		a, b := wazuhAlert("7.9", "D1", 10), wazuhAlert("7.10", "D2", 10)
		a.RowID, b.RowID = 9, 10
		if n, _, err := w.engine.RaiseWazuhHeld(ctx, []WazuhAlert{a, b}); n != 2 || err != nil {
			t.Fatalf("raised %d, %v", n, err)
		}
		w.devices[9], w.devices[10] = "D1-renamed", ""
		w.work()
		if len(w.tickets) != 1 || w.tickets[0].DeviceID != "D1-renamed" {
			t.Fatalf("tickets %+v", w.tickets)
		}
		if waiting, failed := w.queued(); waiting+failed != 0 {
			t.Fatalf("%d steps left", waiting+failed)
		}
	})
}

// An alert of a new feed with an old feed's manager and id is a new
// alert: the feed is part of its external id.
func TestWazuhAlertOfANewFeedIsNew(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		w.rule(WazuhRule{MinLevel: 7}, nil)
		old, fresh := wazuhAlert("8.8", "D1", 10), wazuhAlert("8.8", "D2", 10)
		old.Feed, fresh.Feed = 1, 2
		if n := w.raise(old); n != 1 {
			t.Fatalf("old feed: %d", n)
		}
		if n := w.raise(fresh); n != 1 {
			t.Fatalf("new feed: raised %d", n)
		}
	})
}

// A failed read of the rules is an error, so the reader keeps its rows
// waiting instead of taking them as raised by none.
func TestWazuhRulesThatCantBeReadAreAnError(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		w.rule(WazuhRule{MinLevel: 7}, nil)
		w.exec(`DROP TABLE alert_rule_wazuh`)
		if n, _, err := w.engine.RaiseWazuhHeld(context.Background(), []WazuhAlert{wazuhAlert("8.1", "D1", 10)}); err == nil || n != 0 {
			t.Fatalf("raised %d, %v", n, err)
		}
	})
}

// The brake: a feed that hands every raised alert back as a new one (a
// loop through some other system) raises brake_per_hour_count alerts and
// one more, then the rule pauses itself with no end (by the brake, until
// a person resumes it), writes alert_rule_paused and raises one alert
// about that, which is NeoDesk's own (no source).
func TestWazuhRuleBrakes(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		id := w.rule(WazuhRule{MinLevel: 7, BrakePerHour: 3}, nil)
		raised := 0
		// each alert on a device of its own, past the cooldown per device
		next := wazuhAlert("9.0", "D0", 10)
		for i := 1; i <= 20; i++ {
			n := w.raise(next)
			if n == 0 {
				break
			}
			raised += n
			next = wazuhAlert("9."+strconv.Itoa(i), "D"+strconv.Itoa(i), 10)
		}
		if raised != 4 || len(w.paused) != 1 || w.paused[0] != id {
			t.Fatalf("raised %d, paused %v", raised, w.paused)
		}
		if len(w.audits) != 1 || !strings.HasPrefix(w.audits[0], "alert_rule_paused : ") || !strings.Contains(w.audits[0], "brake of 3") {
			t.Fatalf("audits %q", w.audits)
		}
		fromWazuh, brakes := 0, 0
		for _, ev := range w.events() {
			switch {
			case ev.Source == integrations.SourceWazuh && ev.Data["metric"] == RuleTypeWazuh:
				fromWazuh++
			case ev.Source == "" && ev.Data["metric"] == "wazuh_alert_brake":
				brakes++
			default:
				t.Errorf("event %s %v", ev.Source, ev.Data["metric"])
			}
		}
		if fromWazuh != 4 || brakes != 1 {
			t.Fatalf("%d events from Wazuh, %d of the brake", fromWazuh, brakes)
		}
		if got := w.history(); len(got) != 5 || !strings.Contains(got[4], " - - - ") {
			t.Fatalf("history %v", got)
		}
		var until int64
		var by string
		if err := w.db.QueryRow(context.Background(), `SELECT until_ms, created_by FROM maintenance_snoozes WHERE rule_id = ? AND device_id = 'wazuh|wzc_1|devices|acme'`, id).
			Scan(&until, &by); err != nil || until != 0 || by != "brake" {
			t.Fatalf("pause: until %d by %q, %v", until, by, err)
		}
	})
}

// The brake pauses a rule for one connection, and with a connection of the
// server for one organization. The rule goes on for the others and for the
// agents linked to no device, and after a resume the brake counts from
// then on.
func TestWazuhBrakePausesPerOrganization(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		ctx := context.Background()
		w.connOrgs["wzc_2"] = ""
		id := w.rule(WazuhRule{MinLevel: 7, BrakePerHour: 3, Unlinked: true}, nil)
		n := 0
		from := func(connection, org string, linked bool) int {
			n++
			a := wazuhAlert("10."+strconv.Itoa(n), "D"+strconv.Itoa(n), 15)
			a.ConnectionID, a.OrgID = connection, org
			if !linked {
				a.DeviceID, a.AgentID = "", strconv.Itoa(100+n)
			}
			return w.raise(a)
		}
		many := func(times int) (raised int) {
			for range times {
				raised += from("wzc_1", "acme", true)
			}
			return raised
		}
		if got := many(6); got != 4 {
			t.Fatalf("six alerts raised %d, want 4", got)
		}
		for name, raised := range map[string]int{"another connection": from("wzc_2", "acme", true), "another organization": from("wzc_1", "globex", true),
			"no organization": from("wzc_1", "", true), "an agent without a device": from("wzc_1", "acme", false)} {
			if raised != 1 {
				t.Errorf("%s raised %d, want 1", name, raised)
			}
		}
		if len(w.paused) != 1 || len(w.audits) != 1 || !strings.Contains(w.audits[0], "paused by the brake for Wazuh") {
			t.Errorf("paused %v, audits %q", w.paused, w.audits)
		}
		if was, err := ResumeWazuhRule(ctx, w.db, id); err != nil || !was {
			t.Fatalf("resume: %v %v", was, err)
		}
		time.Sleep(5 * time.Millisecond)
		if got := many(6); got != 4 {
			t.Errorf("after the resume six alerts raised %d, want 4", got)
		}
		if was, err := ResumeWazuhRule(ctx, w.db, id); err != nil || !was {
			t.Errorf("second resume: %v %v", was, err)
		}
		if was, err := ResumeWazuhRule(ctx, w.db, id); err != nil || was {
			t.Errorf("a rule that is not paused: %v %v", was, err)
		}
	})
}

// Two polls that brake one rule at once pause it and announce it once:
// the count, the pause and the notice are one transaction that holds the
// rule's row; the notice goes out from its queued work.
func TestWazuhBrakeAnnouncesOnce(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		ctx := context.Background()
		id := w.rule(WazuhRule{MinLevel: 7, BrakePerHour: 2}, nil)
		for i := range 3 {
			w.exec(`INSERT INTO alert_history (rule_id, device_id, severity, message, triggered_at, source, external_id, org_id)
				VALUES (?, ?, 'critical', 'm', ?, 'wazuh', ?, 'acme')`, id, "P"+strconv.Itoa(i), time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), "wazuh|wzc_1|x"+strconv.Itoa(i))
		}
		rules, err := w.engine.store.enabledRules(ctx, RuleTypeWazuh)
		if err != nil || len(rules) != 1 {
			t.Fatalf("rules %v %v", rules, err)
		}
		wr := &WazuhRule{MinLevel: 7, BrakePerHour: 2}
		var wg sync.WaitGroup
		stops := make([]bool, 4)
		for i := range stops {
			wg.Add(1)
			go func() {
				defer wg.Done()
				stop, err := w.engine.brake(ctx, rules[0], wr, wazuhAlert("9.1", "P1", 10))
				if err != nil {
					t.Error(err)
				}
				stops[i] = stop
			}()
		}
		wg.Wait()
		var notices, pauses int
		_ = w.db.QueryRow(ctx, `SELECT COUNT(*) FROM alert_history WHERE rule_id = ? AND source IS NULL`, id).Scan(&notices)
		_ = w.db.QueryRow(ctx, `SELECT COUNT(*) FROM maintenance_snoozes WHERE rule_id = ?`, id).Scan(&pauses)
		if notices != 1 || pauses != 1 || len(w.paused) != 1 {
			t.Fatalf("%d notices, %d pauses, paused hooks %v", notices, pauses, w.paused)
		}
		for i, stop := range stops {
			if !stop {
				t.Errorf("brake %d didn't stop the rule", i)
			}
		}
		// The notice goes out from the work queued with the pause
		w.work()
		if n := len(w.events()); n != 1 || len(w.audits) != 1 {
			t.Fatalf("%d events, audits %q", n, w.audits)
		}
	})
}

// Every pause of the brake has its own audit entry, also one that looks like
// the pause before.
func TestWazuhBrakeAuditsEveryPause(t *testing.T) {
	eachWazuhWorld(t, func(t *testing.T, w *wazuhWorld) {
		ctx := context.Background()
		id := w.rule(WazuhRule{MinLevel: 7, BrakePerHour: 2}, nil)
		rules, err := w.engine.store.enabledRules(ctx, RuleTypeWazuh)
		if err != nil || len(rules) != 1 {
			t.Fatalf("rules %v %v", rules, err)
		}
		for pause := 1; pause <= 2; pause++ {
			for i := range 3 {
				w.exec(`INSERT INTO alert_history (rule_id, device_id, severity, message, triggered_at, source, external_id, org_id)
					VALUES (?, 'P', 'critical', 'm', ?, 'wazuh', ?, 'acme')`, id, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), "wazuh|wzc_1|"+strconv.Itoa(pause)+"x"+strconv.Itoa(i))
			}
			if stop, err := w.engine.brake(ctx, rules[0], &WazuhRule{MinLevel: 7, BrakePerHour: 2}, wazuhAlert("9.1", "P", 10)); err != nil || !stop {
				t.Fatalf("pause %d: %v %v", pause, stop, err)
			}
			w.work()
			if len(w.audits) != pause {
				t.Fatalf("after pause %d: audits %q", pause, w.audits)
			}
			// A person resumes it, and the hour passes
			w.exec(`DELETE FROM maintenance_snoozes WHERE rule_id = ?`, id)
			w.exec(`UPDATE alert_history SET triggered_at = '2026-01-01 00:00:00' WHERE rule_id = ?`, id)
		}
	})
}

var _ = time.Second
