package securityalerts

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/brandmail"
	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// TestQuickSupportDevicesAreNoNewDevices: the temporary device a quick
// support session admits is the helpdesk's own work and raises no new
// device alert; a device that joins on its own beside it does.
func TestQuickSupportDevicesAreNoNewDevices(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		prepare(t, db)
		peersTable(t, db)
		c := &clock{t: start}
		m := &fakeMail{ready: true}
		s := newService(db, c, m, nil, func(o *Options) { o.NewDevices = PeersSince(db) })
		addPeerOfType(t, db, "700000001", "CUSTOMER-LAPTOP", "quick_support", start)
		addPeerOfType(t, db, "700000002", "OFFICE-PC", "neodesk", start)
		sweepUntil(s, c, start.Add(2*time.Hour))
		got := m.to("root@example.com")
		if len(got) != 1 || strings.Join(factLabels(got[0]), ",") != "OFFICE-PC" {
			t.Fatalf("mails %d, rows %v: want one mail naming OFFICE-PC alone", len(got), labelsOf(got))
		}
	})
}

// TestApprovedJoinsAreNoNewDevices: a device an admin approved under Join
// requests (from the enrollment queue or a LAN registration) raises no new
// device alert afterwards; a device that got in without a click does, and
// so does one whose request was rejected and that got in by a token later.
func TestApprovedJoinsAreNoNewDevices(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		prepare(t, db)
		peersTable(t, db)
		ctx := context.Background()
		if _, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		for key, value := range map[string]string{
			"enrollment_decision_710000001": `{"device_id":"710000001","status":"approved","actor":"root"}`,
			"enrollment_decision_710000004": `{"device_id":"710000004","status":"rejected","actor":"root"}`,
		} {
			if _, err := db.Exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?)`, key, value); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(ctx, `INSERT INTO pending_registrations (device_id, hostname, status) VALUES ('710000002', 'LAN-PC', 'approved'), ('710000005', 'LAN-WAIT', 'pending')`); err != nil {
			t.Fatal(err)
		}
		c := &clock{t: start}
		m := &fakeMail{ready: true}
		s := newService(db, c, m, nil, func(o *Options) {
			o.NewDevices = PeersSince(db)
			o.ApprovedJoin = ApprovedJoins(db)
		})
		addPeer(t, db, "710000001", "APPROVED-PC", start)
		addPeer(t, db, "710000002", "LAN-PC", start)
		addPeer(t, db, "710000003", "TOKEN-PC", start)
		addPeer(t, db, "710000004", "REJECTED-THEN-TOKEN", start)
		addPeer(t, db, "710000005", "LAN-WAIT", start)
		sweepUntil(s, c, start.Add(2*time.Hour))
		got := m.to("root@example.com")
		if len(got) != 1 || strings.Join(factLabels(got[0]), ",") != "TOKEN-PC,REJECTED-THEN-TOKEN,LAN-WAIT" {
			t.Fatalf("mails %d, rows %v", len(got), labelsOf(got))
		}
	})
}

// TestNothingFromBeforeTheFirstStart: the first start with the alerts
// keeps its time, and a later start keeps the first one. Devices
// registered and join requests made before it raise nothing; those after
// it do.
func TestNothingFromBeforeTheFirstStart(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		prepare(t, db)
		peersTable(t, db)
		ctx := context.Background()
		first := Started(ctx, db, start)
		if !first.Equal(start) {
			t.Fatalf("first start: %v", first)
		}
		if again := Started(ctx, db, start.Add(3*time.Hour)); !again.Equal(start) {
			t.Fatalf("a later start moved the beginning to %v", again)
		}

		c := &clock{t: start}
		m := &fakeMail{ready: true}
		requests := []*goapi.Object{
			goapi.NewObject("id", "registration:enrollment:720000001", "device_id", "720000001", "hostname", "WAITING-OLD",
				"created_at", start.Add(-20*time.Minute).Format(time.RFC3339Nano)),
		}
		s := newService(db, c, m, nil, func(o *Options) {
			o.Since = first
			o.NewDevices = PeersSince(db)
			o.JoinRequests = JoinRequestsOf(func(context.Context) []*goapi.Object { return requests })
		})
		addPeer(t, db, "720000010", "REGISTERED-BEFORE", start.Add(-10*time.Minute))
		sweepUntil(s, c, start.Add(30*time.Minute))
		if n := m.count(); n != 0 {
			t.Fatalf("%d mails about what came before the first start", n)
		}

		addPeer(t, db, "720000011", "REGISTERED-AFTER", start.Add(31*time.Minute))
		requests = append(requests, goapi.NewObject("id", "registration:enrollment:720000002", "device_id", "720000002",
			"hostname", "WAITING-NEW", "created_at", start.Add(31*time.Minute).Format(time.RFC3339Nano)))
		sweepUntil(s, c, start.Add(40*time.Minute))
		got := m.to("root@example.com")
		if len(got) != 2 {
			t.Fatalf("%d mails after the first start, want one for the device and one for the request", len(got))
		}
		if strings.Join(labelsOf(got), ";") != "REGISTERED-AFTER;WAITING-NEW" {
			t.Errorf("rows %v", labelsOf(got))
		}
	})
}

// labelsOf is the rows of each mail, comma-joined.
func labelsOf(mails []brandmail.Mail) []string {
	var out []string
	for _, m := range mails {
		out = append(out, strings.Join(factLabels(m), ","))
	}
	return out
}
