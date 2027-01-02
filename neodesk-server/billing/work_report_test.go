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
