package securityalerts

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/authn"
	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// TestItemsAreToldOnceTheirEventIsQueued: a new device is told to the
// integrations once, and again on the next sweep when telling failed; a
// join request only once it has waited an hour and still waits, with how
// long; a request decided before that, and a failed sign-in, never.
func TestItemsAreToldOnceTheirEventIsQueued(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		prepare(t, db)
		peersTable(t, db)
		c := &clock{t: start}
		var mu sync.Mutex
		var told []integrations.Security
		fail := true
		waiting := []Item{{Key: "req-1", Label: "LAN-WAIT", Detail: "720000002", At: start}, {Key: "req-2", Label: "LAN-GONE", Detail: "720000003", At: start}}
		s := newService(db, c, &fakeMail{ready: true}, nil, func(o *Options) {
			o.NewDevices = PeersSince(db)
			o.JoinRequests = func(context.Context) ([]Item, error) {
				mu.Lock()
				defer mu.Unlock()
				return append([]Item(nil), waiting...), nil
			}
			o.Tell = func(_ context.Context, _ *store.Tx, kind string, it Item, waited time.Duration) error {
				sec, ok := Security(kind, it, waited)
				if !ok {
					t.Errorf("kind %s told", kind)
				}
				mu.Lock()
				defer mu.Unlock()
				if fail && kind == KindNewDevice {
					fail = false
					return errors.New("the queue is down")
				}
				told = append(told, sec)
				return nil
			}
		})
		addPeer(t, db, "720000001", "OFFICE-PC", start)
		s.Sweep(context.Background()) // telling the device fails
		c.set(start.Add(time.Minute))
		s.Sweep(context.Background())
		ctx := context.Background()
		for i := 0; i < 3; i++ {
			s.FailedSignIns(ctx, authn.FailureLimit{Address: "198.51.100.7", Failures: int64(10 + i), WindowMinutes: 15})
		}
		mu.Lock()
		if len(told) != 1 || told[0].Type != integrations.SecurityNewDevice || told[0].DeviceID != "720000001" || told[0].Subject != "OFFICE-PC" {
			t.Fatalf("after two sweeps: %+v, want the device once", told)
		}
		// the second request is decided before its hour is up
		waiting = waiting[:1]
		mu.Unlock()
		c.set(start.Add(59 * time.Minute))
		s.Sweep(ctx)
		mu.Lock()
		if len(told) != 1 {
			t.Fatalf("a join request was told before its hour: %+v", told)
		}
		mu.Unlock()
		c.set(start.Add(62 * time.Minute))
		s.Sweep(ctx)
		s.Sweep(ctx)
		mu.Lock()
		defer mu.Unlock()
		if len(told) != 2 {
			t.Fatalf("told %+v, want the device and the waiting request once each", told)
		}
		j := told[1]
		if j.Type != integrations.SecurityJoinRequestWaiting || j.ClaimedID != "720000002" || j.DeviceID != "" || j.WaitingS != 62*60 {
			t.Errorf("join request: %+v", j)
		}
	})
}

// TestWaitingRequestsAreToldPastDecidedOnes: a request that waits is told
// also when more than a batch of decided requests were never told; the
// event and the item's mark go in one transaction, so a failure leaves
// neither.
func TestWaitingRequestsAreToldPastDecidedOnes(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		prepare(t, db)
		ctx := context.Background()
		mustExec(t, db, `CREATE TABLE told_events (item_key TEXT NOT NULL)`)
		for i := 0; i < 600; i++ {
			mustExec(t, db, `INSERT INTO security_alert_items (kind, item_key, label, detail, created_ms) VALUES ('join_request', ?, 'GONE', '7', ?)`,
				"gone-"+strconv.Itoa(i), start.UnixMilli())
		}
		c := &clock{t: start}
		fail := true
		s := newService(db, c, &fakeMail{ready: true}, nil, func(o *Options) {
			o.JoinRequests = func(context.Context) ([]Item, error) {
				return []Item{{Key: "req-wait", Label: "LAN-WAIT", Detail: "720000002", At: start}}, nil
			}
			o.Tell = func(ctx context.Context, tx *store.Tx, kind string, it Item, waited time.Duration) error {
				if _, err := tx.Exec(ctx, `INSERT INTO told_events (item_key) VALUES (?)`, it.Key); err != nil {
					return err
				}
				if fail {
					return errors.New("the queue is down")
				}
				return nil
			}
		})
		s.Sweep(ctx) // notes the request
		c.set(start.Add(61 * time.Minute))
		s.Sweep(ctx) // telling fails after the event was written
		count := func(q string) int {
			var n int
			if err := db.QueryRow(ctx, q).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		if n := count(`SELECT COUNT(*) FROM told_events`); n != 0 {
			t.Fatalf("a failed telling left %d events", n)
		}
		fail = false
		c.set(start.Add(62 * time.Minute))
		s.Sweep(ctx)
		if n := count(`SELECT COUNT(*) FROM told_events WHERE item_key = 'req-wait'`); n != 1 {
			t.Fatalf("the waiting request was told %d times past 600 decided ones", n)
		}
		if n := count(`SELECT COUNT(*) FROM security_alert_items WHERE item_key = 'req-wait' AND told_ms IS NOT NULL`); n != 1 {
			t.Errorf("the waiting request isn't marked told")
		}
	})
}

// TestItemsFromBeforeTheColumnAreNotTold: items noted before the told
// column existed count as told.
func TestItemsFromBeforeTheColumnAreNotTold(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		mustExec(t, db, `CREATE TABLE security_alert_items (id `+db.Pick("INTEGER PRIMARY KEY AUTOINCREMENT", "BIGSERIAL PRIMARY KEY")+`,
			kind TEXT NOT NULL, item_key TEXT NOT NULL, label TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '',
			created_ms `+db.Pick("INTEGER", "BIGINT")+` NOT NULL, sent_ms `+db.Pick("INTEGER", "BIGINT")+`)`)
		mustExec(t, db, `INSERT INTO security_alert_items (kind, item_key, label, detail, created_ms) VALUES ('new_device', 'old', 'OLD-PC', '700000009', 1)`)
		if err := Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		var told int64
		if err := db.QueryRow(ctx, `SELECT told_ms FROM security_alert_items WHERE item_key = 'old'`).Scan(&told); err != nil || told != 1 {
			t.Fatalf("told_ms %d %v, want the created time", told, err)
		}
	})
}

func mustExec(t *testing.T, db *store.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}
