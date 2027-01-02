package billing

import (
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// A work report that is too long ends with a whole letter: PostgreSQL refuses
// half a one, and the session stays open.
func TestALongWorkReportEndsWithAWholeLetter(t *testing.T) {
	started := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	eachDatabase(t, func(t *testing.T, database db.Database) {
		svc, _ := startAmountSession(t, database, "EUR", 60, 0, 6000, started, started.Add(time.Hour))
		// Two bytes each, and one letter in front shifts them over the limit
		long := "x" + strings.Repeat("ж", 5000)
		if err := svc.SubmitWorkReport("s1", "OP1", long, long, long); err != nil {
			t.Fatal(err)
		}
		report, err := database.GetBillingWorkReportBySession("s1")
		if err != nil {
			t.Fatal(err)
		}
		if report.Summary != long[:7999] || report.Category != long[:127] || report.TicketRef != long[:127] {
			t.Errorf("%d, %d and %d bytes, want whole letters up to 8000, 128 and 128", len(report.Summary), len(report.Category), len(report.TicketRef))
		}
	})
}

// A report written while its session runs is kept: the session goes on, is
// billed at its end and doesn't wait for a second report.
func TestAReportWrittenWhileTheSessionRuns(t *testing.T) {
	started := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	eachDatabase(t, func(t *testing.T, database db.Database) {
		svc, a := startAmountSession(t, database, "EUR", 60, 1200, 6000, started, started.Add(time.Hour))
		svc.requireReport = true
		if err := svc.SubmitWorkReport("s1", "OP1", "done", "", ""); err != nil {
			t.Fatal(err)
		}
		if sess, err := database.GetBillingSession("s1"); err != nil || sess.Status != StatusActive {
			t.Fatalf("with a report while it runs: %+v %v", sess, err)
		}
		svc.finalizeSession(a)
		if sess := finished(t, database); sess.Status != StatusClosed || sess.BilledMinutes != 60 || sess.AmountIncludedMinor != 1200 {
			t.Errorf("after its end: %s with %d minutes and %d, want closed with 60 and 1200", sess.Status, sess.BilledMinutes, sess.AmountIncludedMinor)
		}

		// Without one it waits, and the report closes it with its minutes
		b := anotherSession(t, database, a, "s2", started)
		svc.finalizeSession(b)
		if sess, err := database.GetBillingSession("s2"); err != nil || sess.Status != StatusPendingReport {
			t.Fatalf("without a report: %+v %v", sess, err)
		}
		if err := svc.SubmitWorkReport("s2", "OP1", "done", "", ""); err != nil {
			t.Fatal(err)
		}
		if sess, err := database.GetBillingSession("s2"); err != nil || sess.Status != StatusClosed || sess.BilledMinutes != 60 {
			t.Errorf("with its report: %+v %v", sess, err)
		}
	})
}

// A report of white space alone says nothing and is refused; the session
// keeps waiting.
func TestABlankWorkReportIsRefused(t *testing.T) {
	started := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	eachDatabase(t, func(t *testing.T, database db.Database) {
		svc, a := startAmountSession(t, database, "EUR", 60, 0, 6000, started, started.Add(time.Hour))
		svc.requireReport = true
		svc.finalizeSession(a)
		if err := svc.SubmitWorkReport("s1", "OP1", " \n\t ", "", ""); err == nil || err.Error() != "summary required" {
			t.Errorf("a blank report: %v, want summary required", err)
		}
		if sess := finished(t, database); sess.Status != StatusPendingReport {
			t.Errorf("the session is %s, want it waiting for its report", sess.Status)
		}
	})
}
