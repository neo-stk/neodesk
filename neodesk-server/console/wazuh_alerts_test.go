package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/maintenance"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// wazuhConsole is a console on a migrated database.
func wazuhConsole(t *testing.T) (*Server, *store.DB) {
	t.Helper()
	cfg := &config.Config{
		Host: "127.0.0.1", DataDir: t.TempDir(), UploadsDir: t.TempDir(),
		LangDir: "static/files/lang", WebUIDir: t.TempDir(), DefaultLanguage: "en",
		Getenv: func(key string) string {
			if key == "SESSION_SECRET" {
				return testSecret
			}
			return ""
		},
	}
	db := storetest.Migrated(t)
	s, err := New(context.Background(), Options{Config: cfg, Store: db, API: http.NotFoundHandler()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	return s, db
}

// sourcesOf are the sources of the queued events of a type, by subject.
func sourcesOf(t *testing.T, db *store.DB, typ string) map[string]string {
	t.Helper()
	rows, err := db.Query(context.Background(), `SELECT body FROM integration_events WHERE type = ?`, typ)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		var ev struct {
			Subject string `json:"subject"`
			Source  string `json:"source"`
		}
		_ = json.Unmarshal([]byte(body), &ev)
		out[ev.Subject] = ev.Source
	}
	return out
}

func addAlertRule(t *testing.T, db *store.DB, name, kind string) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Exec(ctx, `INSERT INTO alert_rules (name, condition_type) VALUES (?, ?)`, name, kind); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.QueryRow(ctx, `SELECT MAX(id) FROM alert_rules WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// addAlert writes an alert of a rule, raised from Wazuh or NeoDesk's own
// (source ""), and answers its id.
func addAlert(t *testing.T, db *store.DB, rule int64, source string) int64 {
	t.Helper()
	ctx := context.Background()
	var src, ext any
	if source != "" {
		src, ext = source, "wazuh|c|001|0|m|"+strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	if _, err := db.Exec(ctx, `INSERT INTO alert_history (rule_id, device_id, severity, message, triggered_at, source, external_id)
		VALUES (?, 'D1', 'critical', 'm', '2026-01-01T00:00:00.000Z', ?, ?)`, rule, src, ext); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.QueryRow(ctx, `SELECT MAX(id) FROM alert_history`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// A quiet-hour summary takes its source from the alerts it sums up, not
// from its rule's type, which may have changed since: a summary of alerts
// raised from Wazuh carries the source wazuh (the Wazuh event target skips
// it), one of NeoDesk's own alerts none.
func TestQuietSummaryTakesItsSourceFromItsAlerts(t *testing.T) {
	s, db := wazuhConsole(t)
	ctx := context.Background()
	// a rule made a custom one since its quiet hours began, and the other
	// way round
	was := addAlertRule(t, db, "was wazuh", "custom")
	now := addAlertRule(t, db, "is wazuh", alerts.RuleTypeWazuh)
	fromWazuh, own := addAlert(t, db, was, alerts.SourceWazuh), addAlert(t, db, now, "")
	s.sendQuietSummary(ctx, &maintenance.Summary{RuleID: was, RuleName: "was wazuh", Items: []maintenance.SummaryItem{{AlertID: fromWazuh, Message: "m"}}})
	s.sendQuietSummary(ctx, &maintenance.Summary{RuleID: now, RuleName: "is wazuh", Items: []maintenance.SummaryItem{{AlertID: own, Message: "m"}}})
	got := sourcesOf(t, db, "alert.summary")
	if len(got) != 2 || got["was wazuh"] != "wazuh" || got["is wazuh"] != "" {
		t.Fatalf("summaries' sources %v", got)
	}
}

// The ticket door opens one ticket per alert and rule, by the key
// alert_history.ticket_id, also when two workers open it at once; after
// (which queues the ticket's event and audit entry) runs in the ticket's
// transaction, once. A step done again after a crash gets the ticket that
// is there and queues nothing.
func TestAlertTicketIsOpenedOncePerAlert(t *testing.T) {
	s, db := wazuhConsole(t)
	ctx := auditlog.WithSource(context.Background(), alerts.SourceWazuh)
	rule := addAlertRule(t, db, "Rule", alerts.RuleTypeWazuh)
	alert := addAlert(t, db, rule, alerts.SourceWazuh)
	tk := alerts.WazuhTicket{AlertID: alert, RuleID: strconv.FormatInt(rule, 10), RuleName: "Rule", Title: "Wazuh: sshd", Description: "d", Priority: "high"}
	var afters atomic.Int32
	after := func(tx *store.Tx, id int64) error {
		afters.Add(1)
		return nil
	}
	ids := make([]int64, 4)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := s.openAlertTicket(ctx, tk, "D1", after)
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		}()
	}
	wg.Wait()
	var n int
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM tickets`).Scan(&n)
	if n != 1 || afters.Load() != 1 {
		t.Fatalf("%d tickets, after ran %d times", n, afters.Load())
	}
	for _, id := range ids {
		if id != ids[0] || id == 0 {
			t.Fatalf("ids %v", ids)
		}
	}
	// after the crash: the ticket is there
	if again, err := s.openAlertTicket(ctx, tk, "D1", after); err != nil || again != ids[0] || afters.Load() != 1 {
		t.Fatalf("again: %d, %v, after ran %d times", again, err, afters.Load())
	}
	// an after that fails leaves no ticket: it is all one transaction
	other := addAlert(t, db, rule, alerts.SourceWazuh)
	if _, err := s.openAlertTicket(ctx, alerts.WazuhTicket{AlertID: other, Title: "t"}, "D1", func(*store.Tx, int64) error { return errors.New("crash") }); err == nil {
		t.Fatal("no error")
	}
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM tickets`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d tickets after a failed after", n)
	}
	// The ticket's event goes out once, with the source of the context
	for range 2 {
		if err := s.alertTicketEvent(ctx, ids[0]); err != nil {
			t.Fatal(err)
		}
	}
	var events int
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM integration_events WHERE type = 'ticket.created'`).Scan(&events)
	if got := sourcesOf(t, db, "ticket.created"); events != 1 || got["Wazuh: sshd"] != "wazuh" {
		t.Fatalf("%d ticket events: %v", events, got)
	}
}

// The work of raised alerts is done by a job of its own, also when no
// import runs: switching the last one off strands nothing.
func TestWazuhWorkRunsWithoutAnImport(t *testing.T) {
	s, db := wazuhConsole(t)
	rule := addAlertRule(t, db, "Rule", alerts.RuleTypeWazuh)
	alert := addAlert(t, db, rule, alerts.SourceWazuh)
	if _, err := db.Exec(context.Background(), `INSERT INTO alert_work (alert_id, kind, body, connection_id, created_ms) VALUES (?, 'event', ?, 'wzc_1', 0)`,
		alert, `{"event":{"type":"alert.raised","subject":"queued","data":{}},"key":"alert.raised:`+strconv.FormatInt(alert, 10)+`","source":"wazuh"}`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { s.deps.Alerts.RunWazuhWork(ctx, 50*time.Millisecond, func() bool { return true }); close(done) }()
	// the event is sent first and its step removed after that
	left := 1
	for ctx.Err() == nil && left != 0 {
		time.Sleep(20 * time.Millisecond)
		_ = db.QueryRow(context.Background(), `SELECT COUNT(*) FROM alert_work`).Scan(&left)
	}
	cancel()
	<-done
	if got := sourcesOf(t, db, "alert.raised"); got["queued"] != "wazuh" || left != 0 {
		t.Fatalf("events %v, %d steps left", got, left)
	}
}

// A stopped rollout raises its alert under its hidden rule, in the
// connection's organization, with the reason in words and never the
// code; a stop for the account says so.
func TestWazuhRolloutStopRaisesAnAlertInWords(t *testing.T) {
	s, db := wazuhConsole(t)
	ctx := context.Background()
	notice := wazuhRolloutNotice(s)
	at := httpx.MilliTime(time.Now().UnixMilli())
	if err := notice(ctx, wazuh.RolloutNotice{ConnectionName: "Lab", OrgID: "acme", Stop: wazuh.RolloutStop{At: at, Failed: 6,
		Finished: 50, Code: "queue_failed", CodeCount: 6}}); err != nil {
		t.Fatal(err)
	}
	if err := notice(ctx, wazuh.RolloutNotice{ConnectionName: "Lab", Stop: wazuh.RolloutStop{At: at, Code: "account_no_fleet"}}); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(ctx, `SELECT message, COALESCE(org_id, '') FROM alert_history ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got [][2]string
	for rows.Next() {
		var m, org string
		if err := rows.Scan(&m, &org); err != nil {
			t.Fatal(err)
		}
		got = append(got, [2]string{m, org})
	}
	if len(got) != 2 {
		t.Fatalf("alerts %q", got)
	}
	if got[0][1] != "acme" || !strings.Contains(got[0][0], "6 of the last 50") || !strings.Contains(got[0][0], "NeoDesk couldn't hand the job to the device.") ||
		strings.Contains(got[0][0], "queue_failed") {
		t.Errorf("stop: %q", got[0])
	}
	if got[1][1] != "" || !strings.Contains(got[1][0], "can no longer manage devices") || strings.Contains(got[1][0], "account_no_fleet") {
		t.Errorf("account stop: %q", got[1])
	}
}
