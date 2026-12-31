package wazuh

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The hourly alert retention with nothing past the days, the cap or the
// key time leaves the console's write connection alone, so a lock another
// connection holds on the SQLite file doesn't park it (#1123). Rows past
// their days still go.
func TestAlertRetentionWithNothingOldLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	withVar(t, &pruneBatch, 2)
	af := newAlertFleet(t, db, ScopeServer, "")
	af.exec(`UPDATE wazuh_connections SET request_budget = 300 WHERE id = ?`, af.c.ID)
	if _, _, err := af.s.UpdateAlertImport(t.Context(), af.c.ID, AlertImportInput{KeepDays: new(1)}); err != nil {
		t.Fatal(err)
	}
	af.switchOn(24)
	t0 := af.now
	for i := range 3 {
		af.idx.add(alertDoc(t0.Add(-time.Duration(20-i)*time.Hour), "master", fmt.Sprintf("18.%d", i), strconv.Itoa(100+i), 10, "5760"))
	}
	af.poll()
	if n := len(af.rows()); n != 3 {
		t.Fatalf("%d rows after the import, want 3", n)
	}

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "the alert retention", func() error { return af.s.PruneAlerts(t.Context()) })
	release()

	af.now = t0.Add(5 * time.Hour)
	if err := af.s.PruneAlerts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows := af.rows(); len(rows) != 2 || rows[0].AlertID != "18.1" {
		t.Fatalf("after the days: %d rows", len(rows))
	}
}
