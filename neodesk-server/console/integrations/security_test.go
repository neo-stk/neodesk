package integrations

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

func countType(t *testing.T, sdb *store.DB, ty Type) int {
	t.Helper()
	var n int
	if err := sdb.QueryRow(context.Background(), `SELECT COUNT(*) FROM integration_events WHERE type = ?`, string(ty)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ofType are the events of a type in the queue, in their order.
func ofType(t *testing.T, sdb *store.DB, ty Type) []Event {
	t.Helper()
	rows, err := sdb.Query(context.Background(), `SELECT body FROM integration_events WHERE type = ? ORDER BY id`, string(ty))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var body string
		_ = rows.Scan(&body)
		ev, _ := unmarshalEvent([]byte(body))
		out = append(out, ev)
	}
	return out
}

// TestSecurityEventsAreCappedPerTypeReasonAndAddress: a flood of one type
// and reason from one address queues one event a minute; another reason or
// type from it, or another address, isn't held back; an IPv6 address
// counts with its /64; the next event says how many were left out, and a
// key whose window ends with some left out and nothing after them sends a
// summary; many addresses together queue at most SecurityBudget a minute.
func TestSecurityEventsAreCappedPerTypeReasonAndAddress(t *testing.T) {
	each(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, sdb, c, &audit{})
		emit := func(ty Type, ip, reason string) bool {
			ok, err := s.EmitSecurity(ctx, Security{Type: ty, Address: ip, ClaimedID: "111111111", Reason: reason})
			if err != nil {
				t.Fatal(err)
			}
			return ok
		}
		queuedNow := 0
		for i := 0; i < 50; i++ {
			if emit(SecurityKeyMismatch, "198.51.100.7", "uuid_mismatch") {
				queuedNow++
			}
		}
		if queuedNow != 1 {
			t.Fatalf("50 from one address and reason queued %d, want 1", queuedNow)
		}
		if !emit(SecurityKeyMismatch, "198.51.100.7", "key_mismatch") {
			t.Error("another reason from the address was held back")
		}
		if !emit(SecurityRateLimited, "198.51.100.7", "registration") {
			t.Error("another type from the address was held back")
		}
		if !emit(SecurityKeyMismatch, "203.0.113.9", "uuid_mismatch") {
			t.Error("another address was held back")
		}
		if !emit(SecurityAddressBlocked, "2001:db8:1:2::1", "ip_blocked") || emit(SecurityAddressBlocked, "2001:db8:1:2:ffff::9", "ip_blocked") {
			t.Error("two addresses of one /64 were not held together")
		}
		if !emit(SecurityAddressBlocked, "2001:db8:1:3::1", "ip_blocked") {
			t.Error("another /64 was held back")
		}
		// relay nodes count without an address: each node is its own key
		for _, node := range []string{"n1", "n2"} {
			if ok, _ := s.EmitSecurity(ctx, Security{Type: SecurityRelayRefused, NodeID: node, Reason: "node_no_ticket", Count: 3}); !ok {
				t.Errorf("the refusals of node %s were held back", node)
			}
		}
		// what nodes say of an address holds back neither each other nor
		// what this server saw of it
		for _, node := range []string{"n1", "n2", ""} {
			if ok, _ := s.EmitSecurity(ctx, Security{Type: SecurityRelayRefused, Address: "192.0.2.77", NodeID: node, Reason: "unknown_session"}); !ok {
				t.Errorf("the refusal of 192.0.2.77 by node %q was held back", node)
			}
		}
		// the next window: the key's next event says how many were left out
		c.add(SecurityWindow)
		if !emit(SecurityKeyMismatch, "198.51.100.7", "uuid_mismatch") {
			t.Fatal("the next window queued nothing")
		}
		evs := ofType(t, sdb, SecurityKeyMismatch)
		last := evs[len(evs)-1]
		if last.Data["suppressed"] != float64(49) || last.Data["from_ip"] != "198.51.100.7" || last.Data["claimed_id"] != "111111111" {
			t.Errorf("the next event of the key: %v, want suppressed 49", last.Data)
		}
		if last.Device != nil {
			t.Errorf("a claimed ID became the event's device: %+v", last.Device)
		}
		if _, has := evs[0].Data["suppressed"]; has {
			t.Errorf("the first event says something was left out: %v", evs[0].Data)
		}
		if _, has := evs[0].Data["count"]; has {
			t.Errorf("a count nobody counted: %v", evs[0].Data)
		}
		// the /64 had one left out and nothing came after: its summary
		// after its window
		c.add(SecurityWindow)
		s.FlushSecurity(ctx, false)
		blocked := ofType(t, sdb, SecurityAddressBlocked)
		if len(blocked) != 3 || blocked[2].Data["suppressed"] != float64(1) || blocked[2].Data["reason"] != "ip_blocked" ||
			blocked[2].Data["summary"] != "yes" || blocked[2].Data["from_ip"] != "" || blocked[2].Data["claimed_id"] != "" {
			t.Errorf("the summary of the /64: %+v, want its count and reason, no address of one source and no claimed ID", blocked)
		}
		for _, ev := range blocked[:2] {
			if _, has := ev.Data["summary"]; has {
				t.Errorf("an ordinary event says summary: %v", ev.Data)
			}
		}
		// many addresses: the budget of the window
		c.add(SecurityWindow)
		for i := 0; i < SecurityBudget+100; i++ {
			emit(SecurityRelayRefused, "10.0."+strconv.Itoa(i/250)+"."+strconv.Itoa(i%250), "unknown_session")
		}
		if n := countType(t, sdb, SecurityRelayRefused); n != SecurityBudget+5 {
			t.Errorf("%d addresses queued %d, want the budget of %d", SecurityBudget+100, n-5, SecurityBudget)
		}
		// the ones left out by the budget go out as summaries later, within
		// the next window's budget
		c.add(SecurityWindow)
		s.FlushSecurity(ctx, false)
		if n := countType(t, sdb, SecurityRelayRefused); n != SecurityBudget+105 {
			t.Errorf("after the summaries %d, want %d", n-5, SecurityBudget+100)
		}
	})
}

// TestLeftOutReportsKeepTheirCount: a relay node's report stands for as
// many refused connections as it counts, also when the cap leaves it out;
// a report a moment early must not turn thousands into one (#888).
func TestLeftOutReportsKeepTheirCount(t *testing.T) {
	c := &securityCap{}
	now := time.Now()
	report := func(at time.Duration, count int64) (bool, int) {
		return c.note(Security{Type: SecurityRelayRefused, Address: "203.0.113.9", NodeID: "n1", Reason: "unknown_session", Count: count}, now.Add(at))
	}
	total := 0
	for _, r := range []struct {
		at    time.Duration
		count int64
	}{{0, 1}, {SecurityWindow - 5*time.Millisecond, 5000}, {2 * SecurityWindow, 5000}} {
		if ok, suppressed := report(r.at, r.count); ok {
			total += int(r.count) + suppressed
		}
	}
	if total != 10001 {
		t.Errorf("1, 5000 and 5000 refusals came out as %d", total)
	}
	// left out with nothing after it: the summary has the count
	report(2*SecurityWindow+time.Second, 700)
	if due, _ := c.due(now.Add(4*SecurityWindow), false); len(due) != 1 || due[0].count != 700 {
		t.Errorf("the summary: %+v, want 700", due)
	}
}

// TestOneShotSecurityEventsAreNotCapped: a new device and a waiting join
// request go out each time, also past the budget, and once per key.
func TestOneShotSecurityEventsAreNotCapped(t *testing.T) {
	each(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		s := newService(t, sdb, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		for i := 0; i < SecurityBudget+10; i++ {
			s.EmitSecurity(ctx, Security{Type: SecurityRelayRefused, Address: "10.1." + strconv.Itoa(i/250) + "." + strconv.Itoa(i%250), Reason: "x"})
		}
		for i := 0; i < 3; i++ {
			ok, err := s.EmitSecurity(ctx, Security{Type: SecurityNewDevice, DeviceID: "22222222" + strconv.Itoa(i), Key: "security.new_device:" + strconv.Itoa(i)})
			if !ok || err != nil {
				t.Fatalf("new device %d past the budget: %v %v", i, ok, err)
			}
		}
		s.EmitSecurity(ctx, Security{Type: SecurityNewDevice, DeviceID: "222222220", Key: "security.new_device:0"})
		if n := countType(t, sdb, SecurityNewDevice); n != 3 {
			t.Errorf("%d new device events, want 3 (one per key)", n)
		}
	})
}

// TestSecurityEventsAsTheQueueHoldsThem: what the signal and relay servers
// publish becomes security.* with every field, the IDs they name claimed;
// events of a kind the integrations don't know are dropped; a new device
// carries its device, a waiting join request how long it waited.
func TestSecurityEventsAsTheQueueHoldsThem(t *testing.T) {
	each(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		s := newService(t, sdb, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		for _, kind := range []string{"address_blocked", "banned_device", "key_mismatch", "rate_limited", "relay_refused"} {
			out, ok := s.translate(ctx, events.Event{Type: events.EventSecurity, Data: map[string]string{
				"kind": kind, "ip": "198.51.100.7", "device_id": "111111111", "reason": "why_" + kind}})
			if !ok {
				t.Fatalf("%s was not taken", kind)
			}
			s.Emit(ctx, out)
		}
		if _, ok := s.translate(ctx, events.Event{Type: events.EventSecurity, Data: map[string]string{"kind": "something_new", "ip": "1.2.3.4"}}); ok {
			t.Error("an unknown kind was taken")
		}
		node, ok := s.translate(ctx, events.Event{Type: events.EventSecurity, Data: map[string]string{
			"kind": "relay_refused", "reason": "node_no_ticket", "node_id": "n1", "count": "4", "reported_by": "node"}})
		if !ok || node.Data["count"] != int64(4) || node.Data["from_ip"] != "" || node.Data["node_id"] != "n1" || node.Data["reported_by"] != "node" {
			t.Errorf("a relay node's refusals: %v %v", ok, node.Data)
		}
		s.EmitSecurity(ctx, Security{Type: SecurityNewDevice, DeviceID: "222222222", Subject: "OFFICE-PC", Reason: "new_device", Key: "k1"})
		s.EmitSecurity(ctx, Security{Type: SecurityJoinRequestWaiting, ClaimedID: "333333333", Subject: "LAN-PC", Reason: "join_request", WaitingS: 3720, Key: "k2"})
		s.EmitSecurity(ctx, Security{Type: SecurityDeviceTokenRefused, Address: "203.0.113.9", Count: 10, Reason: "limit_reached"})

		got := byType(t, sdb)
		for _, ty := range []Type{SecurityAddressBlocked, SecurityBannedDevice, SecurityKeyMismatch, SecurityRateLimited, SecurityRelayRefused} {
			ev, ok := got[ty]
			if !ok || ev.Device != nil {
				t.Errorf("%s: %+v", ty, ev)
				continue
			}
			want := map[string]any{"from_ip": "198.51.100.7", "reason": "why_" + string(ty)[len("security."):], "claimed_id": "111111111"}
			if ty == SecurityRelayRefused {
				want["node_id"], want["reported_by"] = "", "server"
			}
			wantData(t, ev, want)
		}
		dev := got[SecurityNewDevice]
		if dev.Device == nil || dev.Device.ID != "222222222" || dev.Subject != "OFFICE-PC" {
			t.Errorf("new device: %+v", dev)
		}
		wantData(t, dev, map[string]any{"from_ip": "", "reason": "new_device", "claimed_id": ""})
		join := got[SecurityJoinRequestWaiting]
		if join.Device != nil {
			t.Errorf("a join request's ID became the event's device: %+v", join.Device)
		}
		wantData(t, join, map[string]any{"from_ip": "", "reason": "join_request", "claimed_id": "333333333", "waiting_seconds": 3720})
		wantData(t, got[SecurityDeviceTokenRefused], map[string]any{"from_ip": "203.0.113.9", "reason": "limit_reached", "claimed_id": "", "count": 10})
	})
}

// TestSecuritySummariesKeepTheirCounts: a summary that can't be queued
// keeps its count in the cap and goes out whole later; the counts past the
// keys the cap tells apart go out as one summary of the type without an
// address; the flush at the stop keeps to the budget.
func TestSecuritySummariesKeepTheirCounts(t *testing.T) {
	each(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, sdb, c, &audit{})
		for i := 0; i < 4; i++ {
			s.EmitSecurity(ctx, Security{Type: SecurityRateLimited, Address: "198.51.100.7", ClaimedID: "11111111" + strconv.Itoa(i), Reason: "registration"})
		}
		c.add(SecurityWindow)
		// the queue can't be written for this flush
		mustExec(t, sdb, `ALTER TABLE integration_events RENAME TO integration_events_away`)
		s.FlushSecurity(ctx, false)
		mustExec(t, sdb, `ALTER TABLE integration_events_away RENAME TO integration_events`)
		if n := countType(t, sdb, SecurityRateLimited); n != 1 {
			t.Fatalf("%d events after a flush that couldn't queue, want the first alone", n)
		}
		s.FlushSecurity(ctx, false)
		evs := ofType(t, sdb, SecurityRateLimited)
		if len(evs) != 2 || evs[1].Data["suppressed"] != float64(3) || evs[1].Data["from_ip"] != "198.51.100.7" || evs[1].Data["claimed_id"] != "" {
			t.Fatalf("after the failed flush: %+v, want one summary of 3 for the address", evs)
		}
		// the overflow key: no address
		over := Security{Type: SecurityKeyMismatch, Address: "203.0.113.9", ClaimedID: "222222222", Reason: "uuid_mismatch"}
		s.secCap.mu.Lock()
		s.secCap.byKey[overflowKey(over)] = &capWindow{start: c.now().Add(-SecurityWindow), suppressed: 5, tmpl: summaryOf(over, true)}
		s.secCap.mu.Unlock()
		s.FlushSecurity(ctx, false)
		km := ofType(t, sdb, SecurityKeyMismatch)
		if len(km) != 1 || km[0].Data["suppressed"] != float64(5) || km[0].Data["from_ip"] != "" || km[0].Data["claimed_id"] != "" || km[0].Data["summary"] != "yes" {
			t.Fatalf("the overflow summary: %+v", km)
		}
		// the stop: within the budget
		c.add(SecurityWindow)
		for i := 0; i < SecurityBudget+20; i++ {
			ip := "10.2." + strconv.Itoa(i/250) + "." + strconv.Itoa(i%250)
			s.EmitSecurity(ctx, Security{Type: SecurityRelayRefused, Address: ip, Reason: "unknown_session"})
			s.EmitSecurity(ctx, Security{Type: SecurityRelayRefused, Address: ip, Reason: "unknown_session"})
		}
		before := countType(t, sdb, SecurityRelayRefused)
		s.FlushSecurity(ctx, true)
		if n := countType(t, sdb, SecurityRelayRefused); n != before {
			t.Errorf("the stop sent %d summaries past the budget", n-before)
		}
	})
}

// TestASecurityEventNeedsOnlyTheCallersTransaction: an event queued in a
// transaction names the device and its organization, and finds them out
// without a second connection.
func TestASecurityEventNeedsOnlyTheCallersTransaction(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		storetest.OneConnection(t, db)
		mustExec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme')`)
		mustExec(t, db, `INSERT INTO org_devices (org_id, device_id) VALUES ('acme', '222222220')`)
		mustExec(t, db, `INSERT INTO peers (id, hostname) VALUES ('222222220', 'OFFICE-PC')`)
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		if err := db.InTx(ctx, func(tx *store.Tx) error {
			ok, err := s.EmitSecurityIn(ctx, tx, Security{Type: SecurityNewDevice, DeviceID: "222222220", Key: "new:222222220"})
			if err == nil && !ok {
				t.Error("not queued")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var org, body string
		if err := db.QueryRow(ctx, `SELECT org_id, body FROM integration_events WHERE type = 'security.new_device'`).Scan(&org, &body); err != nil {
			t.Fatal(err)
		}
		if org != "acme" || !strings.Contains(body, "OFFICE-PC") {
			t.Errorf("queued for %q: %s", org, body)
		}
	})
}
