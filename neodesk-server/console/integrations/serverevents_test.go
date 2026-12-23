package integrations

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// What the ID, relay and API server logs to its server events goes out as
// audit.entry (#973): with the account, the device and its organization
// where the row names one, once, in order, without a place in the hash
// chain and with secrets masked. An action another event type sends stays
// out, as do the events from before the first pass and those recorded
// while no target wanted any.
func TestServerEventsGoOutAsAuditEntries(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		ctx := context.Background()
		c := &clock{t: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)}
		s := newService(t, sdb, c, &audit{})
		log := func(events ...*db.ServerEvent) {
			t.Helper()
			for _, e := range events {
				e.Time = c.now()
			}
			if err := gdb.AddServerEvents(events); err != nil {
				t.Fatal(err)
			}
		}
		pass := func() {
			t.Helper()
			if _, err := s.ForwardServerEvents(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if err := gdb.CreateUser(&db.User{Username: "olga", PasswordHash: "x", Role: "admin"}); err != nil {
			t.Fatal(err)
		}
		mustExec(t, sdb, `INSERT INTO peers (id, hostname) VALUES ('123456789', 'pc-01')`)
		if err := gdb.CreateOrganization(&db.Organization{ID: "acme", Name: "Acme", Slug: "acme", Settings: "{}"}); err != nil {
			t.Fatal(err)
		}
		if err := gdb.AssignDeviceToOrg(&db.OrgDevice{OrgID: "acme", DeviceID: "123456789"}); err != nil {
			t.Fatal(err)
		}
		log(&db.ServerEvent{Action: "peer_banned", Actor: "olga", Target: "123456789"})
		pass() // the cursor starts at the end
		log(&db.ServerEvent{Action: "peer_unbanned", Actor: "olga", Target: "123456789"})
		c.t = c.t.Add(2 * idleAdvance)
		pass() // nobody wants it: passed over
		webhook(t, s, newReceiver(t, 200).srv.URL, AuditEntry)
		log(&db.ServerEvent{Action: "peer_banned", Actor: "olga", Target: "123456789", Details: map[string]string{"reason": "lost", "api_key": "s3cret"}},
			&db.ServerEvent{Action: "connection_denied", Actor: "198.51.100.7", Target: "123456789"},
			&db.ServerEvent{Action: "auth_login_failed", Actor: "198.51.100.7", Target: "olga", Details: map[string]string{"reason": "bad_password"}},
			&db.ServerEvent{Action: "blocklist_add", Actor: "api", Target: "203.0.113.0/24"})
		pass()
		pass()
		var events []Event
		for _, ev := range queued(t, sdb) {
			events = append(events, ev)
		}
		if len(events) != 3 {
			t.Fatalf("queued %v, want the ban, the failed sign-in and the block", keysOf(queued(t, sdb)))
		}
		by := map[string]Event{}
		for _, ev := range events {
			a := auditOf(t, ev)
			if ev.Type != AuditEntry || a.Seq != 0 || a.Hash != "" || a.Log != ServerEventsLog || !strings.HasSuffix(ev.Link, ServerEventsLink()) {
				t.Errorf("%s: %+v", a.Action, ev)
			}
			by[a.Action] = ev
		}
		ban := auditOf(t, by["peer_banned"])
		if ban.Username != "olga" || ban.UserID == nil || ban.DeviceID != "123456789" || ban.OrgID != "acme" || by["peer_banned"].Device == nil ||
			by["peer_banned"].OrganizationID != "acme" || *ban.Details != "actor=olga; target=123456789; api_key=***; reason=lost" {
			t.Errorf("the ban: %+v, details %q", ban, *ban.Details)
		}
		failed := auditOf(t, by["auth_login_failed"])
		if failed.UserID != nil || failed.TargetUsername != "olga" || failed.IP == nil || *failed.IP != "198.51.100.7" || failed.DeviceID != "" {
			t.Errorf("the failed sign-in: %+v", failed)
		}
		block := auditOf(t, by["blocklist_add"])
		if block.UserID != nil || *block.Details != "actor=api; target=203.0.113.0/24" || block.OrgID != "" {
			t.Errorf("the block: %+v", block)
		}
		if by["peer_banned"].ID >= by["auth_login_failed"].ID || by["auth_login_failed"].ID >= by["blocklist_add"].ID {
			t.Error("the events' ids don't follow the order they were recorded in")
		}
	})
}
