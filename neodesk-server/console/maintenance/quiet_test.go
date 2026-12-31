package maintenance

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// In a rule's quiet hours its alerts are written and nothing is sent;
// when the quiet hours end the recipients get one summary of all of them,
// not one mail per alert, also when two instances sweep at once.
func TestQuietHoursSendOneSummaryAtTheirEnd(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		rule := addOfflineRule(t, db)
		now := time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC) // a Tuesday night
		c := &clock{t: now}
		f := &fleet{}
		f.set(offlineSince("PC000001", now.Add(-time.Hour)), offlineSince("PC000002", now.Add(-time.Hour)))
		r := newRig(t, db, c, f)
		var mu sync.Mutex
		var summaries []*Summary
		r.svc.o.Summary = func(_ context.Context, s *Summary) error {
			mu.Lock()
			summaries = append(summaries, s)
			mu.Unlock()
			return nil
		}
		if err := SetQuietHours(context.Background(), db, &QuietHours{RuleID: rule, Days: []string{"tue"}, StartTime: "22:00", EndTime: "07:00", Summary: SummarySend}); err != nil {
			t.Fatal(err)
		}
		r.sweep(t)
		if n := r.mail.n.Load(); n != 0 {
			t.Fatalf("%d mails in the quiet hours", n)
		}
		if got := alertRows(t, db); len(got) != 2 {
			t.Fatalf("alerts %+v, want both written", got)
		}
		r.svc.Sweep(context.Background())
		if len(summaries) != 0 {
			t.Fatalf("a summary while the quiet hours last: %+v", summaries)
		}

		c.set(time.Date(2026, 12, 2, 7, 5, 0, 0, time.UTC))
		other := newRig(t, db, c, f)
		other.svc.o.Summary = r.svc.o.Summary
		var wg sync.WaitGroup
		for _, s := range []*Service{r.svc, other.svc} {
			wg.Add(1)
			go func(s *Service) { defer wg.Done(); s.Sweep(context.Background()) }(s)
		}
		wg.Wait()
		r.svc.Sweep(context.Background())
		if len(summaries) != 1 || len(summaries[0].Items) != 2 || summaries[0].NotifyEmails != "ops@example.com" {
			t.Fatalf("summaries %+v, want one with both alerts", summaries)
		}
		if n := r.mail.n.Load() + other.mail.n.Load(); n != 0 {
			t.Fatalf("%d alert mails besides the summary", n)
		}
	})
}

// A severity at or above the rule's bypass is sent at once in the quiet
// hours; a rule that drops its summary sends nothing at their end.
func TestQuietHoursBypassAndDrop(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		rule := addOfflineRule(t, db)
		if _, err := db.Exec(context.Background(), `UPDATE alert_rules SET severity = 'critical' WHERE id = ?`, rule); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC)
		c := &clock{t: now}
		f := &fleet{}
		f.set(offlineSince("PC000001", now.Add(-time.Hour)))
		r := newRig(t, db, c, f)
		if err := SetQuietHours(context.Background(), db, &QuietHours{RuleID: rule, Days: []string{"tue"}, StartTime: "22:00", EndTime: "07:00",
			Summary: SummaryDrop, BypassSeverity: "critical"}); err != nil {
			t.Fatal(err)
		}
		r.sweep(t)
		if n := r.mail.n.Load(); n != 1 {
			t.Fatalf("%d mails, want the critical alert sent at once", n)
		}

		if _, err := db.Exec(context.Background(), `UPDATE alert_rules SET severity = 'warning' WHERE id = ?`, rule); err != nil {
			t.Fatal(err)
		}
		f.set(offlineSince("PC000002", now.Add(-time.Hour)))
		r.sweep(t)
		called := 0
		r.svc.o.Summary = func(context.Context, *Summary) error { called++; return nil }
		c.set(time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC))
		r.svc.Sweep(context.Background())
		if called != 0 || r.mail.n.Load() != 1 {
			t.Fatalf("a dropped summary went out: %d summaries, %d mails", called, r.mail.n.Load())
		}
		var left int
		_ = db.QueryRow(context.Background(), `SELECT COUNT(*) FROM maintenance_alert_marks WHERE kind = 'quiet' AND summarized_ms = 0`).Scan(&left)
		if left != 0 {
			t.Fatalf("%d quiet alerts left unsummarized", left)
		}
	})
}

// A summary of quiet hours and a list of collected alerts reach every
// recipient once: one the mail server refuses is tried again, later each
// time, and the others and the channels get nothing twice. After three days
// it is given up.
func TestARefusedSummaryIsTriedAgainForThatRecipientOnly(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		for kind, channels := range map[string]int{MarkQuiet: 1, MarkMail: 0} {
			ctx := t.Context()
			rule := addOfflineRule(t, db)
			if _, err := db.Exec(ctx, `UPDATE alert_rules SET notify_emails = 'one@example.org, two@example.org, never@example.org' WHERE id = ?`, rule); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			c := &clock{t: now}
			for i := 0; i < 2; i++ {
				alert := 900 + 10*channels + i
				if _, err := db.Exec(ctx, `INSERT INTO alert_history (id, rule_id, device_id, message, severity, triggered_at) VALUES (?, ?, 'PC1', 'M', 'warning', '2026-12-01T11:00:00Z')`, alert, rule); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(ctx, `INSERT INTO maintenance_alert_marks (alert_id, kind, rule_id, created_ms) VALUES (?, ?, ?, ?)`,
					alert, kind, rule, now.Add(-time.Hour).UnixMilli()); err != nil {
					t.Fatal(err)
				}
			}
			sent := map[string]int{}
			svc := New(Options{DB: db, Now: c.now,
				Summary: func(context.Context, *Summary) error { sent["channels"]++; return nil },
				SummaryMail: func(_ context.Context, sum *Summary, addr string) error {
					if len(sum.Items) != 2 || sum.Collected != (kind == MarkMail) {
						t.Errorf("%s: %s gets %+v", kind, addr, sum)
					}
					sent[addr]++
					if addr == "never@example.org" || addr == "two@example.org" && sent[addr] < 3 {
						return errors.New("SMTP offline")
					}
					return nil
				}})
			open := func() (waiting, marks int) {
				if err := db.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM maintenance_summary_queue), (SELECT COUNT(*) FROM maintenance_alert_marks WHERE summarized_ms = 0)`).Scan(&waiting, &marks); err != nil {
					t.Fatal(err)
				}
				return waiting, marks
			}
			svc.Sweep(ctx)
			svc.Sweep(ctx)
			if waiting, marks := open(); sent["one@example.org"] != 1 || sent["two@example.org"] != 1 || waiting != 2 || marks != 2 {
				t.Errorf("%s: at first sent %v, %d destinations and %d alerts wait, want one try each, 2 and 2", kind, sent, waiting, marks)
			}
			for ; c.now().Before(now.Add(4 * 24 * time.Hour)); c.set(c.now().Add(time.Minute * 5)) {
				svc.Sweep(ctx)
			}
			if waiting, marks := open(); sent["one@example.org"] != 1 || sent["two@example.org"] != 3 || sent["channels"] != channels || waiting != 0 || marks != 0 {
				t.Errorf("%s: sent %v, %d destinations and %d alerts wait", kind, sent, waiting, marks)
			}
			if n := sent["never@example.org"]; n < 10 || n > 40 {
				t.Errorf("%s: %d tries in three days for the one that never works", kind, n)
			}
		}
	})
}
