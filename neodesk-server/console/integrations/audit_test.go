package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// eachAudited is each with the audit log's chain.
func eachAudited(t *testing.T, fn func(t *testing.T, db *store.DB, log *auditlog.Log)) {
	each(t, func(t *testing.T, db *store.DB) {
		if err := auditlog.Ensure(context.Background(), db); err != nil {
			t.Fatal(err)
		}
		fn(t, db, auditlog.New(db))
	})
}

// payloads are the events a receiver got, in order.
func (r *receiver) events(t *testing.T) []Event {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Event
	for _, b := range r.bodies {
		var p Payload
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatalf("not a payload: %s", b)
		}
		out = append(out, p.Event)
	}
	return out
}

func auditOf(t *testing.T, ev Event) AuditData {
	t.Helper()
	raw, _ := json.Marshal(ev.Data["audit"])
	var a AuditData
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	return a
}

func forward(t *testing.T, s *Service) {
	t.Helper()
	if _, err := s.ForwardAudit(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAuditEntriesAndSignInsReachAWebhookInOrderAndMasked(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		// an entry before the feed's first pass is not sent
		if err := log.Write(ctx, 0, "server_started", "before", ""); err != nil {
			t.Fatal(err)
		}
		forward(t, s)
		rcv := newReceiver(t, 200)
		webhook(t, s, rcv.srv.URL, AuditEntry, SignInFailed, SignInSucceeded)
		must := func(action, details string) {
			if err := log.Write(ctx, 0, action, details, "203.0.113.9"); err != nil {
				t.Fatal(err)
			}
		}
		must("integration_created", "webhook created; token=s3cr3t-value")
		must("login_failed", "Username: alice; ip=203.0.113.9")
		must("login_blocked", "Account/IP locked") // nobody subscribed to signin.blocked
		must("login", "User logged in via SAML; ip=203.0.113.9")
		forward(t, s)
		step(s)
		got := rcv.events(t)
		var types []string
		for _, ev := range got {
			types = append(types, string(ev.Type))
		}
		if strings.Join(types, ",") != "audit.entry,signin.failed,signin.succeeded" {
			t.Fatalf("events %v", types)
		}
		first := auditOf(t, got[0])
		if first.Details == nil || strings.Contains(*first.Details, "s3cr3t") || !strings.Contains(*first.Details, "token=***") {
			t.Fatalf("the secret arrived: %v", first.Details)
		}
		failed := auditOf(t, got[1])
		if failed.Details == nil || strings.Contains(*failed.Details, "alice") || failed.Action != "login_failed" {
			t.Fatalf("the failed sign-in's name arrived unmasked: %+v", failed)
		}
		if first.Seq+1 != failed.Seq || failed.PrevHash != first.Hash || len(first.Hash) != 64 {
			t.Fatalf("chain links: %+v then %+v", first, failed)
		}
		var in SignIn
		raw, _ := json.Marshal(got[2].Data["signin"])
		_ = json.Unmarshal(raw, &in)
		if in.Method != "saml" || in.Channel != "console" {
			t.Fatalf("sign-in %+v", in)
		}
		// a second pass sends nothing again
		forward(t, s)
		step(s)
		if rcv.count() != 3 {
			t.Fatalf("%d deliveries after a second pass", rcv.count())
		}
	})
}

func TestTwoInstancesForwardEveryEntryOnce(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		a, b := newService(t, db, c, &audit{}), newService(t, db, c, &audit{})
		forward(t, a)
		rcv := newReceiver(t, 200)
		webhook(t, a, rcv.srv.URL, AuditEntry)
		for i := 0; i < 40; i++ {
			if err := log.Write(ctx, 0, "test_action", "entry", ""); err != nil {
				t.Fatal(err)
			}
		}
		// both run the feed and the dispatcher at once, as two instances
		// do while the lease moves
		var wg sync.WaitGroup
		for _, s := range []*Service{a, b, a, b} {
			wg.Add(1)
			go func(s *Service) {
				defer wg.Done()
				for i := 0; i < 3; i++ {
					if _, err := s.ForwardAudit(ctx); err != nil {
						t.Error(err)
					}
					step(s)
				}
			}(s)
		}
		wg.Wait()
		step(a)
		step(b)
		seen := map[int64]int{}
		for _, ev := range rcv.events(t) {
			seen[auditOf(t, ev).Seq]++
		}
		if len(seen) != 40 {
			t.Fatalf("%d entries arrived, want 40", len(seen))
		}
		for seq, n := range seen {
			if n != 1 {
				t.Fatalf("entry %d arrived %d times", seq, n)
			}
		}
	})
}

// An entry that can't be queued holds up the feed, which says so and goes on
// with it later. Without that a SIEM would get nothing more and nobody knew.
func TestTheAuditFeedSaysWhenAnEntryCannotBeQueued(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		forward(t, s)
		webhook(t, s, newReceiver(t, 200).srv.URL, AuditEntry)
		if err := log.Write(ctx, 0, "test_action", "entry", ""); err != nil {
			t.Fatal(err)
		}
		rename := func(from, to string) {
			t.Helper()
			if _, err := db.Exec(ctx, "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
				t.Fatal(err)
			}
		}
		rename("integration_events", "integration_events_away")
		if n, err := s.ForwardAudit(ctx); err == nil || n != 0 {
			t.Errorf("with no queue: %d entries, error %v; want none and an error", n, err)
		}
		rename("integration_events_away", "integration_events")
		if n, err := s.ForwardAudit(ctx); err != nil || n == 0 {
			t.Errorf("with the queue back: %d entries, error %v", n, err)
		}
	})
}

// logLines are the lines a service logs.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) Info(args ...any) { l.Error(args...) }
func (l *logLines) Error(args ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprint(args...))
	l.mu.Unlock()
}

// A feed that is stuck says so once, not with every pass, and once more
// when it works again.
func TestAStuckAuditFeedIsLoggedOnce(t *testing.T) {
	db := storetest.Migrated(t)
	if err := Ensure(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
	said := &logLines{}
	s.o.Logger = said
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	rename := func(from, to string) {
		t.Helper()
		if _, err := db.Exec(context.Background(), "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
			t.Error(err)
		}
	}
	rename("integration_cursors", "away")
	passes := 0
	s.RunAuditFeed(ctx, func() bool {
		passes++
		switch passes {
		case 6:
			rename("away", "integration_cursors")
		case 9:
			stop()
			return false
		}
		s.PokeAudit() // the next pass follows at once
		return true
	})
	want := []string{
		"Forwarding the audit log: ", "Forwarding the audit log: works again after 5 failed tries",
	}
	var got []string
	for _, line := range said.lines {
		if strings.HasPrefix(line, want[0]) {
			got = append(got, line)
		}
	}
	if len(got) != 2 || !strings.Contains(got[0], "integration_cursors") || got[1] != want[1] {
		t.Errorf("the log of five failed passes and three good ones: %q", got)
	}
}

func TestSignInOf(t *testing.T) {
	for _, tc := range []struct {
		action, details, provider string
		want                      SignIn
	}{
		{"login", "User logged in; ip=1.2.3.4; ua=x; fingerprint=none", "", SignIn{Method: "password", Channel: "console"}},
		{"login", "User logged in; ip=1.2.3.4", "ldap", SignIn{Method: "ldap", Channel: "console"}},
		{"login", "User logged in (2FA: totp); ip=1.2.3.4", "", SignIn{Method: "password", SecondFactor: "totp", Channel: "console"}},
		{"login", "User logged in (2FA: recovery); ip=1.2.3.4", "ldap", SignIn{Method: "ldap", SecondFactor: "recovery", Channel: "console"}},
		{"login", "User logged in (2FA: passkey); ip=1.2.3.4", "", SignIn{Method: "password", SecondFactor: "passkey", Channel: "console"}},
		{"login", "User logged in via OIDC; ip=1.2.3.4", "oidc", SignIn{Method: "oidc", Channel: "console"}},
		{"login", "User logged in via SAML; ip=1.2.3.4", "saml", SignIn{Method: "saml", Channel: "console"}},
		{"login", "User logged in (passkey: YubiKey); ip=1.2.3.4", "", SignIn{Method: "passkey", Channel: "console"}},
		{"login_failed", "Passkey not accepted; ip=1.2.3.4", "", SignIn{Method: "passkey", Channel: "console"}},
		{"login_failed", "SAML: no account for a***e; ip=1.2.3.4", "", SignIn{Method: "saml", Channel: "console"}},
		{"login_failed", "Directory timeout: a***e; ip=1.2.3.4", "", SignIn{Method: "ldap", Channel: "console"}},
		{"login_failed", "Account disabled (OIDC): a***e; ip=1.2.3.4", "", SignIn{Method: "oidc", Channel: "console"}},
		{"totp_failed", "Method: recovery", "", SignIn{Method: "password", SecondFactor: "recovery", Channel: "console"}},
		{"totp_failed", "Method: passkey", "", SignIn{Method: "password", SecondFactor: "passkey", Channel: "console"}},
		{"totp_failed", "Go server rejected TOTP", "", SignIn{Method: "password", SecondFactor: "totp", Channel: "console"}},
		{"api_tfa_failed", "Client: abc", "", SignIn{Method: "password", SecondFactor: "totp", Channel: "client"}},
		{"api_login_failed", "Client: abc", "", SignIn{Method: "password", Channel: "client"}},
		{"api_login_success_totp_bypassed", "Client: abc (RUSTDESK_API_DISABLE_TOTP=true)", "", SignIn{Method: "password", Channel: "client"}},
		{"operator_login", "Operator login from NeoDesk Desktop (x)", "", SignIn{Method: "password", Channel: "operator"}},
		// a user name, address or browser that holds the letters names no method
		{"api_login_failed", "User: samlee", "", SignIn{Method: "password", Channel: "client"}},
		{"api_login_failed", "Account disabled: oidcfan", "", SignIn{Method: "password", Channel: "client"}},
		{"login_failed", "Username collision: passkeyuser; ip=1.2.3.4", "", SignIn{Method: "password", Channel: "console"}},
		{"login", "User logged in; ip=1.2.3.4; ua=SAMLBrowser/1.0 oidc", "", SignIn{Method: "password", Channel: "console"}},
	} {
		if got := signInOf(tc.action, tc.details, tc.provider); got != tc.want {
			t.Errorf("%s %q %q: %+v, want %+v", tc.action, tc.details, tc.provider, got, tc.want)
		}
	}
	for action, want := range map[string]Type{"login": SignInSucceeded, "login_failed": SignInFailed, "login_locked_out": SignInLockedOut,
		"login_blocked": SignInBlocked, "login_second_factor": SignInSecondFactorRequired, "totp_failed": SignInSecondFactorFailed,
		"api_tfa_failed":      SignInSecondFactorFailed,
		"integration_created": AuditEntry, "logout": AuditEntry,
		// a client sign-in on a server that skips TOTP (RUSTDESK_API_DISABLE_TOTP)
		"api_login_success_totp_bypassed": SignInSucceeded} {
		if got := AuditType(action); got != want {
			t.Errorf("%s: %s, want %s", action, got, want)
		}
	}
}

// The events of audit entries queue in the chain's order whichever
// instance queued which entry: two instances that forward the same entries
// at once each win some of them, and the ordered sinks deliver by event
// id. Here the second instance queues the even entries first, then the
// first instance all of them (its copies of the even ones are dropped);
// the queue still holds them in the order of the chain, with the same id
// for an entry from either instance.
func TestAuditEventsQueueInTheChainsOrderFromEveryInstance(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		a, b := newService(t, db, c, &audit{}), newService(t, db, c, &audit{})
		for i := 0; i < 20; i++ {
			if err := log.Write(ctx, 0, "test_action", "entry "+strconv.Itoa(i), ""); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := auditlog.Seal(ctx, db); err != nil {
			t.Fatal(err)
		}
		entries, err := auditlog.Entries(ctx, db, 0, 100)
		if err != nil || len(entries) != 20 {
			t.Fatalf("%d entries, %v", len(entries), err)
		}
		for i, e := range entries {
			if i%2 == 0 {
				if _, err := b.emit(ctx, b.AuditEvent(ctx, e)); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, e := range entries {
			if a.AuditEvent(ctx, e).ID != b.AuditEvent(ctx, e).ID {
				t.Fatalf("entry %d has two ids", e.Seq)
			}
			if _, err := a.emit(ctx, a.AuditEvent(ctx, e)); err != nil {
				t.Fatal(err)
			}
		}
		var got []string
		for _, ev := range queuedEvents(t, db) {
			if d := auditOf(t, ev).Details; d != nil {
				got = append(got, *d)
			}
		}
		want := make([]string, 20)
		for i := range want {
			want[i] = "entry " + strconv.Itoa(i)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("queued in the order\n%s\nwant\n%s", strings.Join(got, ","), strings.Join(want, ","))
		}
	})
}

// TestAuditEventsCarryTheirDeviceAndOrganization: an audit entry about a
// device goes out with the device and its organization, in the event and
// in its audit block; an entry about nothing has neither. A target scoped
// to that organization still gets no audit entries.
func TestAuditEventsCarryTheirDeviceAndOrganization(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		forward(t, s)
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`)
		mustExec(t, db, `INSERT INTO org_devices (org_id, device_id) VALUES ('org-a', '111111111')`)
		all, _ := webhook(t, s, "https://siem.example/all", AuditEntry)
		if err := log.ForDevice("111111111").Write(ctx, 0, "recording_started", "Recording r1 of device 111111111 started", ""); err != nil {
			t.Fatal(err)
		}
		if err := log.Write(ctx, 0, "settings_update", "Settings changed", ""); err != nil {
			t.Fatal(err)
		}
		forward(t, s)
		evs := queuedEvents(t, db)
		if len(evs) != 2 {
			t.Fatalf("queued %d events", len(evs))
		}
		dev, plain := evs[0], evs[1]
		if dev.Device == nil || dev.Device.ID != "111111111" || dev.OrganizationID != "org-a" {
			t.Errorf("entry about the device: device %+v, organization %q", dev.Device, dev.OrganizationID)
		}
		if a := auditOf(t, dev); a.DeviceID != "111111111" || a.OrgID != "org-a" || a.Action != "recording_started" {
			t.Errorf("audit block: %+v", a)
		}
		if plain.Device != nil || plain.OrganizationID != "" {
			t.Errorf("entry about nothing: %+v %q", plain.Device, plain.OrganizationID)
		}
		if a := auditOf(t, plain); a.DeviceID != "" || a.OrgID != "" {
			t.Errorf("audit block of the plain entry: %+v", a)
		}
		whole, err := s.InScope(ctx, all.ScopeType, all.ScopeID, dev)
		if err != nil {
			t.Fatal(err)
		}
		org, err := s.InScope(ctx, ScopeOrganization, "org-a", dev)
		if err != nil {
			t.Fatal(err)
		}
		if !whole || org {
			t.Error("an audit entry of org-a must reach only the target without a scope")
		}
	})
}

// A target an event names gets it whatever its scope, except an audit
// entry or a sign-in: the webhook sink hands those to targets of the whole
// console only, also when a router names a scoped one.
func TestNamedTargetsGetAuditEntriesOnlyWithoutAScope(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		mustExec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('org1', 'Org 1', 'org1')`)
		r := newReceiver(t, 200)
		create := func(name string, scope *string, scopeID *string) string {
			t.Helper()
			tg, _, err := s.Create(ctx, Input{Kind: KindWebhook, Name: new(name), URL: new(r.srv.URL), Events: &[]Type{DeviceOffline},
				ScopeType: scope, ScopeID: scopeID}, "a")
			if err != nil {
				t.Fatal(err)
			}
			return tg.ID
		}
		whole, scoped := create("whole", nil, nil), create("org", new(ScopeOrganization), new("org1"))
		s.AddRouter(func(context.Context, Event) ([]string, error) { return []string{whole, scoped}, nil })
		sink := &endpoints{s: s}
		for ty, want := range map[Type]string{
			AuditEntry:      whole,
			SignInFailed:    whole,
			WorkflowMessage: whole + "," + scoped,
		} {
			got, err := sink.Targets(ctx, Event{Type: ty, OrganizationID: "org1"})
			if err != nil {
				t.Fatal(err)
			}
			sort.Strings(got)
			w := strings.Split(want, ",")
			sort.Strings(w)
			if strings.Join(got, ",") != strings.Join(w, ",") {
				t.Errorf("%s goes to %v, want %v", ty, got, w)
			}
		}
	})
}

// An audit entry queued while a target took the whole console doesn't
// reach it once it is limited to an organization: the rule is checked
// again as each delivery goes out, for webhooks and syslog targets, and a
// redelivery is refused the same way.
func TestAuditScopeIsCheckedAsDeliveriesGoOut(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		forward(t, s)
		r := newReceiver(t, 500, 200, 200)
		hook, _ := webhook(t, s, r.srv.URL, AuditEntry)
		// a syslog receiver that is down at first
		down := listenSyslog(t, "tcp", nil, "")
		addr := down.addr
		down.ln.Close()
		sys := syslogTarget(t, s, "tcp://"+addr, map[string]any{}, AuditEntry)
		if err := log.Write(ctx, 0, "settings_update", "Settings changed", ""); err != nil {
			t.Fatal(err)
		}
		forward(t, s)
		step(s)           // both attempts fail: the deliveries wait
		sent := r.count() // the failed first attempt
		// both targets are limited after the entry was queued for them
		mustExec(t, db, `UPDATE integration_targets SET scope_type = 'organization', scope_id = 'org-a'`)
		l := listenSyslog(t, "tcp", nil, addr)
		c.add(time.Hour)
		step(s)
		time.Sleep(200 * time.Millisecond)
		if r.count() != sent || len(l.messages()) != 0 {
			t.Fatalf("a limited target got the audit entry: webhook %d, syslog %d", r.count()-sent, len(l.messages()))
		}
		for _, tg := range []*Target{hook, sys} {
			ds, err := s.Deliveries(ctx, tg.ID, 5)
			if err != nil || len(ds) != 1 || ds[0].Status != "failed" || !strings.Contains(ds[0].LastError, "gets no audit entries") {
				t.Fatalf("delivery to %s: %+v %v", tg.Kind, ds, err)
			}
			if _, err := s.Redeliver(ctx, ds[0].ID); err != nil {
				t.Fatal(err)
			}
		}
		c.add(time.Hour)
		step(s)
		time.Sleep(200 * time.Millisecond)
		if r.count() != sent || len(l.messages()) != 0 {
			t.Errorf("a redelivery reached a limited target: webhook %d, syslog %d", r.count()-sent, len(l.messages()))
		}
	})
}

// An entry's organization is the one its sealed reference names: a device
// that joins an organization later doesn't move its older entries there.
func TestAuditEventsKeepTheOrganizationTheyWereSealedWith(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		forward(t, s)
		webhook(t, s, "https://siem.example/all", AuditEntry)
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`)
		if err := log.ForDevice("111111111").Write(ctx, 0, "recording_started", "Recording r1 of device 111111111 started", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := auditlog.Seal(ctx, db); err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `INSERT INTO org_devices (org_id, device_id) VALUES ('org-b', '111111111')`)
		forward(t, s)
		var body string
		if err := db.QueryRow(ctx, `SELECT body FROM integration_events`).Scan(&body); err != nil {
			t.Fatal(err)
		}
		ev, _ := unmarshalEvent([]byte(body))
		if ev.Device == nil || ev.Device.ID != "111111111" || ev.OrganizationID != "" {
			t.Errorf("entry about a device of no organization when sealed: device %+v, organization %q", ev.Device, ev.OrganizationID)
		}
	})
}

// What follows from data of another system (auditlog.WithSource) keeps
// the source: an audit entry written with it (kept in audit_refs) and an
// event emitted with it go out with Source set, so the Wazuh target skips
// them; the same without it are NeoDesk's own.
func TestEventsFromWazuhDataKeepTheirSource(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		forward(t, s)
		webhook(t, s, "https://siem.example/all", AuditEntry)
		wz := auditlog.WithSource(ctx, SourceWazuh)
		if err := log.Write(wz, 0, "ticket_created", "Ticket #1 by alert #1", ""); err != nil {
			t.Fatal(err)
		}
		if err := log.Write(ctx, 0, "settings_update", "Settings changed", ""); err != nil {
			t.Fatal(err)
		}
		s.Emit(wz, Event{Type: TicketCreated, Subject: "from wazuh", Key: "t1"})
		s.Emit(ctx, Event{Type: TicketCreated, Subject: "own", Key: "t2"})
		forward(t, s)
		got := map[string]string{}
		for _, ev := range queuedEvents(t, db) {
			name := ev.Subject
			if IsAuditType(ev.Type) {
				name = auditOf(t, ev).Action
			}
			got[name] = ev.Source
		}
		want := map[string]string{"ticket_created": SourceWazuh, "settings_update": "", "from wazuh": SourceWazuh, "own": ""}
		if len(got) != len(want) {
			t.Fatalf("events %v", got)
		}
		for name, source := range want {
			if src, ok := got[name]; !ok || src != source {
				t.Errorf("%s: source %q, want %q", name, src, source)
			}
		}
	})
}

// A rule names its channels (a Router), and a named target gets an alert
// only within its scope, NeoDesk's own as well as one from another system's
// data (a Wazuh alert), so one organization's alert never reaches another's
// channel. An alert about no device goes by the organization it names.
func TestNamedTargetsGetAlertsOnlyInTheirScope(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		mustExec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('org1', 'Org 1', 'org1'), ('org2', 'Org 2', 'org2')`)
		r := newReceiver(t, 200)
		create := func(name string, scope *string, scopeID *string) string {
			t.Helper()
			tg, _, err := s.Create(ctx, Input{Kind: KindWebhook, Name: new(name), URL: new(r.srv.URL), Events: &[]Type{DeviceOffline},
				ScopeType: scope, ScopeID: scopeID}, "a")
			if err != nil {
				t.Fatal(err)
			}
			return tg.ID
		}
		whole, scoped := create("whole", nil, nil), create("org", new(ScopeOrganization), new("org1"))
		s.AddRouter(func(context.Context, Event) ([]string, error) { return []string{whole, scoped}, nil })
		sink := &endpoints{s: s}
		for _, tc := range []struct {
			name string
			ev   Event
			want string
		}{
			{"from Wazuh, the target's organization", Event{Type: AlertRaised, OrganizationID: "org1", Source: SourceWazuh}, whole + "," + scoped},
			{"from Wazuh, another organization", Event{Type: AlertRaised, OrganizationID: "org2", Source: SourceWazuh}, whole},
			{"from Wazuh, no organization", Event{Type: AlertRaised, Source: SourceWazuh}, whole},
			{"NeoDesk's own, the target's organization", Event{Type: AlertRaised, OrganizationID: "org1"}, whole + "," + scoped},
			{"NeoDesk's own, another organization", Event{Type: AlertRaised, OrganizationID: "org2"}, whole},
			{"NeoDesk's own, no organization", Event{Type: AlertRaised}, whole},
		} {
			got, err := sink.Targets(ctx, tc.ev)
			if err != nil {
				t.Fatal(err)
			}
			sort.Strings(got)
			w := strings.Split(tc.want, ",")
			sort.Strings(w)
			if strings.Join(got, ",") != strings.Join(w, ",") {
				t.Errorf("%s goes to %v, want %v", tc.name, got, w)
			}
		}
	})
}

// An alert, NeoDesk's own or from another system's data (a Wazuh alert), is
// checked against the target's scope again as its delivery goes out, with
// the device's organization read again: a device that moved to another
// organization after the event was queued takes it out of an organization's
// target. Targets of the whole console go on as before.
func TestAlertsAreScopedAsTheyGoOut(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		mustExec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('org1', 'Org 1', 'org1'), ('org2', 'Org 2', 'org2')`)
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`)
		mustExec(t, db, `INSERT INTO org_devices (org_id, device_id) VALUES ('org1', 'D1')`)
		scoped, whole := newReceiver(t, 200, 200, 200), newReceiver(t, 200, 200, 200)
		for _, tc := range []struct {
			r     *receiver
			scope *string
		}{{scoped, new(ScopeOrganization)}, {whole, nil}} {
			in := Input{Kind: KindWebhook, Name: new("Hook"), URL: new(tc.r.srv.URL), Events: &[]Type{AlertRaised}, ScopeType: tc.scope}
			if tc.scope != nil {
				in.ScopeID = new("org1")
			}
			if _, _, err := s.Create(ctx, in, "a"); err != nil {
				t.Fatal(err)
			}
		}
		s.Emit(ctx, Event{Type: AlertRaised, Subject: "from wazuh", Source: SourceWazuh, OrganizationID: "org1", Device: &Device{ID: "D1"}, Key: "k1"})
		s.Emit(ctx, Event{Type: AlertRaised, Subject: "own", OrganizationID: "org1", Device: &Device{ID: "D1"}, Key: "k2"})
		if _, err := s.FanOut(ctx); err != nil {
			t.Fatal(err)
		}
		// D1 moves to org2 before the deliveries go out
		mustExec(t, db, `UPDATE org_devices SET org_id = 'org2' WHERE device_id = 'D1'`)
		step(s)
		subjects := func(r *receiver) []string {
			var out []string
			for _, ev := range r.events(t) {
				out = append(out, ev.Subject)
			}
			sort.Strings(out)
			return out
		}
		if got := subjects(scoped); len(got) != 0 {
			t.Errorf("the organization's target got %v", got)
		}
		if got := subjects(whole); strings.Join(got, ",") != "from wazuh,own" {
			t.Errorf("the whole console's target got %v", got)
		}
	})
}
