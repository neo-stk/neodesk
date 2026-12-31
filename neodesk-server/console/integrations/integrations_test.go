package integrations

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// each runs fn on SQLite and PostgreSQL with the console's tables and the
// integrations' tables.
func each(t *testing.T, fn func(t *testing.T, db *store.DB)) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		if err := Ensure(context.Background(), db); err != nil {
			t.Fatal(err)
		}
		fn(t, db)
	})
}

// eachWithServer is each with the signal server's tables too
// (organizations, peers), which take long to make.
func eachWithServer(t *testing.T, fn func(t *testing.T, db *store.DB)) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		if err := Ensure(context.Background(), db); err != nil {
			t.Fatal(err)
		}
		fn(t, db)
	})
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type audit struct {
	mu      sync.Mutex
	entries []string
}

func (a *audit) write(_ context.Context, action, details string) {
	a.mu.Lock()
	a.entries = append(a.entries, action+"|"+details)
	a.mu.Unlock()
}

func newService(t *testing.T, db *store.DB, c *clock, a *audit) *Service {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	box, err := BoxFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Options{DB: db, Box: box, Guard: &Guard{AllowLoopback: true}, Now: c.now, Audit: a.write,
		BaseURL: func() string { return "https://console.example" }})
	s.jitter = func() float64 { return 0 }
	return s
}

// receiver is a webhook receiver that answers with the next status of its
// list (the last one again when the list ends) and keeps what it got.
type receiver struct {
	srv      *httptest.Server
	mu       sync.Mutex
	statuses []int
	got      []*http.Request
	bodies   [][]byte
}

func newReceiver(t *testing.T, statuses ...int) *receiver {
	r := &receiver{statuses: statuses}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got = append(r.got, req)
		r.bodies = append(r.bodies, body)
		status := r.statuses[0]
		if len(r.statuses) > 1 {
			r.statuses = r.statuses[1:]
		}
		r.mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"answer":"` + http.StatusText(status) + `"}`))
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.got) }

func ptr[T any](v T) *T { return &v }

func webhook(t *testing.T, s *Service, url string, events ...Type) (*Target, string) {
	t.Helper()
	tg, secret, err := s.Create(context.Background(), Input{Kind: KindWebhook, Name: ptr("Hook"), URL: ptr(url), Events: &events,
		Headers: &map[string]string{"Authorization": "Bearer abc"}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	return tg, secret
}

func step(s *Service) { s.Step(context.Background(), nil, nil) }

func TestSignatureIsHMACOverTimestampAndBody(t *testing.T) {
	body := []byte(`{"a":1}`)
	mac := hmac.New(sha256.New, []byte("whsec_test"))
	mac.Write([]byte(`1700000000.{"a":1}`))
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	got := Sign("whsec_test", 1700000000, body)
	if got != want {
		t.Fatalf("signature %q, want %q", got, want)
	}
	now := time.Unix(1700000000, 0)
	if !Verify("whsec_test", got, 1700000000, body, now, 5*time.Minute) {
		t.Fatal("own signature does not verify")
	}
	for name, ok := range map[string]bool{
		"other body":      Verify("whsec_test", got, 1700000000, []byte(`{"a":2}`), now, 5*time.Minute),
		"other timestamp": Verify("whsec_test", got, 1700000001, body, now, 5*time.Minute),
		"other secret":    Verify("whsec_other", got, 1700000000, body, now, 5*time.Minute),
		"too old":         Verify("whsec_test", got, 1700000000, body, now.Add(6*time.Minute), 5*time.Minute),
	} {
		if ok {
			t.Errorf("%s verifies", name)
		}
	}
	// the timestamp is part of what is signed: the same body at another
	// time has another signature
	if Sign("whsec_test", 1700000001, body) == got {
		t.Error("the timestamp is not signed")
	}
}

func TestBackoffDoublesFromThirtySecondsUpToSixHours(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
	for i, w := range want {
		if got := Backoff(i+1, 0); got != w {
			t.Errorf("attempt %d: %v, want %v", i+1, got, w)
		}
	}
	if got := Backoff(30, 0); got != 6*time.Hour {
		t.Errorf("attempt 30: %v", got)
	}
	if got := Backoff(1, 1); got != 36*time.Second {
		t.Errorf("full jitter up: %v", got)
	}
	if got := Backoff(1, -1); got != 24*time.Second {
		t.Errorf("full jitter down: %v", got)
	}
}

func TestGuardRefusesLoopbackLinkLocalMulticastUnspecifiedAndMetadata(t *testing.T) {
	g := &Guard{}
	for _, a := range []string{
		"127.0.0.1", "127.8.9.1", "::1", "0.0.0.0", "0.1.2.3", "::", "169.254.169.254", "169.254.1.1",
		"fe80::1", "224.0.0.1", "239.255.255.250", "ff02::1", "255.255.255.255", "100.100.100.200",
		"fd00:ec2::254", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "64:ff9b::7f00:1", "2002:7f00:1::",
		"::127.0.0.1", "64:ff9b:1::a9fe:a9fe", "::ffff:0:127.0.0.1",
	} {
		if !g.BlockedAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s is let through", a)
		}
	}
	for _, a := range []string{"10.0.0.5", "192.168.1.10", "172.16.0.1", "8.8.8.8", "2001:db8::1", "fd12::1", "64:ff9b:1::a00:5"} {
		if g.BlockedAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s is refused", a)
		}
	}
	for _, u := range []string{
		"http://localhost/x", "http://127.0.0.1:8080/", "http://[::1]/", "http://169.254.169.254/latest",
		"http://metadata.google.internal/", "ftp://example.com/", "file:///etc/passwd", "https://user:pw@example.com/",
		"example.com/hook", "http://foo.localhost/",
	} {
		if _, err := g.CheckURL(u); err == nil {
			t.Errorf("%s is accepted", u)
		}
	}
	if _, err := g.CheckURL("https://hooks.example.com/in?token=1"); err != nil {
		t.Errorf("a plain address is refused: %v", err)
	}
}

// A name that resolves to a blocked address is refused when the
// connection is made, also behind a redirect.
func TestGuardChecksTheAddressItConnectsTo(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer target.Close()
	g := &Guard{}
	// the test server listens on 127.0.0.1; the name check passes for a
	// name, the dialer refuses the address
	addr := strings.Replace(target.URL, "127.0.0.1", "loopback.test.invalid", 1)
	c := g.HTTPClient(2 * time.Second)
	c.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return g.Dialer(time.Second).DialContext(ctx, network, strings.TrimPrefix(target.URL, "http://"))
	}
	if _, err := c.Get(addr); err == nil || !IsBlocked(err) {
		t.Fatalf("a connection to loopback went through: %v", err)
	}
	// a redirect to a blocked address is refused
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
	}))
	defer redirect.Close()
	lg := &Guard{AllowLoopback: true}
	if _, err := lg.HTTPClient(2 * time.Second).Get(redirect.URL); err == nil || !IsBlocked(err) {
		t.Fatalf("a redirect to the metadata service went through: %v", err)
	}
}

func TestSecretsAreSealedPerTargetAndMasked(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		tg, secret, err := s.Create(context.Background(), Input{Kind: KindWebhook, Name: ptr("A"), URL: ptr("https://a.example/h"),
			Events: &[]Type{AlertRaised}, Headers: &map[string]string{"x-api-key": "k-123"}}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(secret, "whsec_") {
			t.Fatalf("new secret %q", secret)
		}
		var sealedSecret, sealedHeaders string
		if err := db.QueryRow(context.Background(), `SELECT secret_sealed, headers_sealed FROM integration_targets WHERE id = ?`, tg.ID).Scan(&sealedSecret, &sealedHeaders); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(sealedSecret, secret) || strings.Contains(sealedHeaders, "k-123") || !strings.HasPrefix(sealedSecret, "s1:") {
			t.Fatalf("stored in clear: %q %q", sealedSecret, sealedHeaders)
		}
		v := s.ViewOf(tg)
		if v.Secret != Mask || v.Headers["X-Api-Key"] != Mask {
			t.Fatalf("view: %+v", v)
		}
		// a sealed value copied to another target does not open there
		other, _, _ := s.Create(context.Background(), Input{Kind: KindWebhook, Name: ptr("B"), URL: ptr("https://b.example/h"), Events: &[]Type{AlertRaised}}, "admin")
		if _, err := s.o.Box.Open(KindWebhook, other.ID, "secret", sealedSecret); err == nil {
			t.Fatal("a secret opens for another target")
		}
		// sending the mask back keeps the stored values
		upd, changes, err := s.Update(context.Background(), tg.ID, Input{Name: ptr("A2"), Secret: ptr(Mask), Headers: &map[string]string{"X-Api-Key": Mask}})
		if err != nil {
			t.Fatal(err)
		}
		o, _ := s.Open(upd)
		if o.Secret != secret || o.Headers["X-Api-Key"] != "k-123" {
			t.Fatalf("mask did not keep the values: %+v", o)
		}
		if strings.Join(changes, ",") != "name" {
			t.Fatalf("changes %v", changes)
		}
	})
}

func TestDeliverySignsRetriesWithBackoffAndLogs(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		rcv := newReceiver(t, 500, 503, 200)
		tg, secret := webhook(t, s, rcv.srv.URL+"/hook", AlertRaised)
		ctx := context.Background()
		s.Emit(ctx, Event{Type: AlertRaised, Subject: "CPU above 90 %", Device: &Device{ID: "123456789"}, Link: DeviceLink("123456789")})
		s.Emit(ctx, Event{Type: DeviceOnline, Device: &Device{ID: "123456789"}}) // not subscribed

		step(s)
		if rcv.count() != 1 {
			t.Fatalf("%d requests after the first step", rcv.count())
		}
		ds, _ := s.Deliveries(ctx, tg.ID, 10)
		if len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 1 || ds[0].LastStatus != 500 ||
			!strings.Contains(ds[0].ResponseExcerpt, "Internal Server Error") {
			t.Fatalf("after one failure: %+v", ds[0])
		}
		if int64(ds[0].Next) != ms(c.now().Add(30*time.Second)) {
			t.Fatalf("next attempt at %d, want 30 s later", ds[0].Next)
		}
		// not due yet: nothing is sent
		c.add(29 * time.Second)
		step(s)
		if rcv.count() != 1 {
			t.Fatal("sent before the backoff ended")
		}
		c.add(time.Second)
		step(s)
		if rcv.count() != 2 {
			t.Fatalf("%d requests after the backoff", rcv.count())
		}
		ds, _ = s.Deliveries(ctx, tg.ID, 10)
		if int64(ds[0].Next) != ms(c.now().Add(time.Minute)) {
			t.Fatal("the second wait is not a minute")
		}
		c.add(time.Minute)
		step(s)
		ds, _ = s.Deliveries(ctx, tg.ID, 10)
		if ds[0].Status != StatusSucceeded || ds[0].Attempts != 3 {
			t.Fatalf("after success: %+v", ds[0])
		}

		// what was sent: signed, versioned, with the delivery id
		req, body := rcv.got[2], rcv.bodies[2]
		ts := req.Header.Get(HeaderTimestamp)
		var at int64
		_ = json.Unmarshal([]byte(ts), &at)
		if !Verify(secret, req.Header.Get(HeaderSignature), at, body, c.now(), 5*time.Minute) {
			t.Fatal("the signature does not verify")
		}
		if req.Header.Get(HeaderDelivery) != ds[0].ID || req.Header.Get(HeaderEvent) != "alert.raised" ||
			req.Header.Get("Authorization") != "Bearer abc" || req.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("headers: %v", req.Header)
		}
		var p Payload
		if err := json.Unmarshal(body, &p); err != nil {
			t.Fatal(err)
		}
		if p.Version != 1 || p.DeliveryID != ds[0].ID || p.Event.Type != AlertRaised || p.Event.Subject != "CPU above 90 %" ||
			p.Event.Link != "https://console.example/devices?open=123456789" || !strings.HasPrefix(p.Event.ID, "evt_") {
			t.Fatalf("payload: %+v", p)
		}
		// one subscription, one delivery: the online event went nowhere
		if n := rcv.count(); n != 3 {
			t.Fatalf("%d requests", n)
		}
	})
}

func TestDeliveryGivesUpAfterTheLastAttempt(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		rcv := newReceiver(t, 500)
		tg, _ := webhook(t, s, rcv.srv.URL, AlertRaised)
		s.Emit(context.Background(), Event{Type: AlertRaised})
		for i := 0; i < MaxAttempts+3; i++ {
			step(s)
			c.add(7 * time.Hour)
		}
		ds, _ := s.Deliveries(context.Background(), tg.ID, 10)
		if rcv.count() != MaxAttempts || ds[0].Status != StatusFailed || ds[0].Attempts != MaxAttempts {
			t.Fatalf("%d requests, %+v", rcv.count(), ds[0])
		}
		// redeliver starts it again
		if _, err := s.Redeliver(context.Background(), ds[0].ID); err != nil {
			t.Fatal(err)
		}
		step(s)
		if rcv.count() != MaxAttempts+1 {
			t.Fatal("redeliver sent nothing")
		}
	})
}

func TestTargetSwitchesOffAfterFailingForLong(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		a := &audit{}
		s := newService(t, db, c, a)
		rcv := newReceiver(t, 502)
		tg, _ := webhook(t, s, rcv.srv.URL, DeviceOffline)
		ctx := context.Background()
		// a burst of failures in a minute doesn't switch it off
		for i := 0; i < DisableAfterFailures+5; i++ {
			s.Emit(ctx, Event{Type: DeviceOffline, Device: &Device{ID: "d"}, Key: string(rune('a' + i))})
		}
		step(s)
		step(s)
		got, _ := s.Target(ctx, tg.ID)
		if !got.Enabled || got.Failures < DisableAfterFailures {
			t.Fatalf("after the burst: enabled %v failures %d", got.Enabled, got.Failures)
		}
		// still failing hours later: off, with an audit entry and a notice
		c.add(DisableAfterTime)
		s.Emit(ctx, Event{Type: DeviceOffline, Device: &Device{ID: "d"}, Key: "late"})
		step(s)
		got, _ = s.Target(ctx, tg.ID)
		if got.Enabled || got.DisabledReason != "failures" || s.ViewOf(got).Notice != "failures" {
			t.Fatalf("not switched off: %+v", got)
		}
		if len(a.entries) != 1 || !strings.HasPrefix(a.entries[0], "integration_disabled|") {
			t.Fatalf("audit %v", a.entries)
		}
		// nothing waits for it any more, and new events don't go to it
		var pending int
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM integration_deliveries WHERE target_id = ? AND status = 'pending'`, tg.ID).Scan(&pending)
		if pending != 0 {
			t.Fatalf("%d deliveries still pending", pending)
		}
		before := rcv.count()
		s.Emit(ctx, Event{Type: DeviceOffline, Device: &Device{ID: "d"}, Key: "after"})
		c.add(7 * time.Hour)
		step(s)
		if rcv.count() != before {
			t.Fatal("a switched-off target got an event")
		}
		// switching it on again starts fresh
		on, _, err := s.Update(ctx, tg.ID, Input{Enabled: ptr(true)})
		if err != nil || !on.Enabled || on.Failures != 0 || on.DisabledReason != "" {
			t.Fatalf("switched on: %+v %v", on, err)
		}
	})
}

func TestGoneSwitchesOffAtOnce(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		rcv := newReceiver(t, 410)
		tg, _ := webhook(t, s, rcv.srv.URL, AlertRaised)
		s.Emit(context.Background(), Event{Type: AlertRaised})
		step(s)
		got, _ := s.Target(context.Background(), tg.ID)
		if got.Enabled || got.DisabledReason != "gone" {
			t.Fatalf("%+v", got)
		}
	})
}

// The queue is in the database: events emitted before a restart are
// delivered by the next start.
func TestQueueSurvivesARestart(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		first := newService(t, db, c, &audit{})
		rcv := newReceiver(t, 200)
		webhook(t, first, rcv.srv.URL, TicketCreated)
		first.Emit(context.Background(), Event{Type: TicketCreated, Subject: "Printer"})
		// first goes away before it runs; a new service on the same
		// database delivers
		second := newService(t, db, c, &audit{})
		step(second)
		if rcv.count() != 1 {
			t.Fatalf("%d requests after the restart", rcv.count())
		}
		// and only once, also with a third instance stepping
		third := newService(t, db, c, &audit{})
		step(third)
		step(second)
		if rcv.count() != 1 {
			t.Fatalf("%d requests: delivered twice", rcv.count())
		}
	})
}

// Two instances on one database deliver each event once.
func TestTwoInstancesDeliverOnce(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		a, b := newService(t, db, c, &audit{}), newService(t, db, c, &audit{})
		rcv := newReceiver(t, 200)
		webhook(t, a, rcv.srv.URL, DeviceOnline)
		for i := 0; i < 30; i++ {
			a.Emit(context.Background(), Event{Type: DeviceOnline, Device: &Device{ID: "d"}, Key: string(rune('A' + i))})
		}
		var wg sync.WaitGroup
		for _, s := range []*Service{a, b, a, b} {
			wg.Add(1)
			go func(s *Service) { defer wg.Done(); step(s) }(s)
		}
		wg.Wait()
		step(a)
		step(b)
		if rcv.count() != 30 {
			t.Fatalf("%d requests for 30 events", rcv.count())
		}
	})
}

func TestScope(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		mustExec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('org1', 'Org 1', 'org1')`)
		mustExec(t, db, `INSERT INTO org_devices (org_id, device_id) VALUES ('org1', 'in-org')`)
		gid, err := db.Insert(ctx, `INSERT INTO device_groups (guid, name, note) VALUES ('g-1', 'Lab', '')`)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `INSERT INTO device_group_members (device_group_id, peer_id) VALUES (?, 'in-group')`, gid)
		rOrg, rGroup := newReceiver(t, 200), newReceiver(t, 200)
		if _, _, err := s.Create(ctx, Input{Kind: KindWebhook, Name: ptr("org"), URL: ptr(rOrg.srv.URL), Events: &[]Type{DeviceOffline},
			ScopeType: ptr(ScopeOrganization), ScopeID: ptr("org1")}, "a"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Create(ctx, Input{Kind: KindWebhook, Name: ptr("grp"), URL: ptr(rGroup.srv.URL), Events: &[]Type{DeviceOffline},
			ScopeType: ptr(ScopeDeviceGroup), ScopeID: ptr(itoa(gid))}, "a"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Create(ctx, Input{Kind: KindWebhook, Name: ptr("bad"), URL: ptr(rOrg.srv.URL), Events: &[]Type{DeviceOffline},
			ScopeType: ptr(ScopeOrganization), ScopeID: ptr("nope")}, "a"); err == nil {
			t.Fatal("a scope that doesn't exist was accepted")
		}
		for _, id := range []string{"in-org", "in-group", "elsewhere"} {
			s.Emit(ctx, Event{Type: DeviceOffline, Device: &Device{ID: id}})
		}
		step(s)
		if rOrg.count() != 1 || rGroup.count() != 1 {
			t.Fatalf("org got %d, group got %d", rOrg.count(), rGroup.count())
		}
		var p Payload
		_ = json.Unmarshal(rOrg.bodies[0], &p)
		if p.Event.Device.ID != "in-org" || p.Event.OrganizationID != "org1" {
			t.Fatalf("org got %+v", p.Event)
		}
	})
}

func TestEmitDropsARepeatedKey(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		rcv := newReceiver(t, 200)
		webhook(t, s, rcv.srv.URL, SessionStarted)
		for i := 0; i < 3; i++ {
			s.Emit(context.Background(), Event{Type: SessionStarted, Device: &Device{ID: "d"}, Key: "session.started:7"})
		}
		step(s)
		if rcv.count() != 1 {
			t.Fatalf("%d deliveries for one session", rcv.count())
		}
	})
}

func TestTestButtonDeliversOnceAndIsNotRetried(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		rcv := newReceiver(t, 500)
		tg, _ := webhook(t, s, rcv.srv.URL, AlertRaised)
		d, err := s.Test(context.Background(), tg.ID, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if d.Status != StatusFailed || d.LastStatus != 500 || rcv.count() != 1 {
			t.Fatalf("%+v, %d requests", d, rcv.count())
		}
		var p Payload
		if err := json.Unmarshal(rcv.bodies[0], &p); err != nil {
			t.Fatal(err)
		}
		if p.Event.Type != WebhookTest || p.Event.Link != "https://console.example/settings?tab=integrations" {
			t.Fatalf("test event %s links to %q", p.Event.Type, p.Event.Link)
		}
		c.add(time.Hour)
		step(s)
		got, _ := s.Target(context.Background(), tg.ID)
		if rcv.count() != 1 || got.Failures != 0 {
			t.Fatalf("the test was retried or counted: %d requests, %d failures", rcv.count(), got.Failures)
		}
	})
}

func TestBridgeQueuesServerEvents(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		bus := events.NewBus()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { s.Bridge(ctx, bus); close(done) }()
		for bus.Count() == 0 {
			time.Sleep(time.Millisecond)
		}
		bus.Publish(events.Event{Type: events.EventPeerOffline, Data: map[string]string{"id": "111"}})
		bus.Publish(events.Event{Type: "help_request", Data: map[string]string{"id": "5", "device_id": "111", "status": "pending", "message": "Printer"}})
		bus.Publish(events.Event{Type: "help_request", Data: map[string]string{"id": "5", "device_id": "111", "status": "resolved"}})
		bus.Publish(events.Event{Type: events.EventServerStats})
		var types []string
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			types = nil
			rows, err := db.Query(context.Background(), `SELECT type FROM integration_events ORDER BY created_ms, type`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var ty string
				_ = rows.Scan(&ty)
				types = append(types, ty)
			}
			rows.Close()
			if len(types) >= 3 {
				break
			}
		}
		cancel()
		<-done
		got := strings.Join(types, ",")
		for _, want := range []string{"device.offline", "help_request.opened", "help_request.closed"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s missing from %s", want, got)
			}
		}
		if len(types) != 3 {
			t.Errorf("queued %v", types)
		}
	})
}

// TestBridgeQueuesWorkflowNotices: the "Send alert" and "Send message"
// steps of a workflow become workflow.alert and workflow.message, with the
// channels the step names as a list.
func TestBridgeQueuesWorkflowNotices(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		alert, ok := s.translate(context.Background(), events.Event{Type: events.EventWorkflowAlert, Data: map[string]string{
			"workflow_id": "7", "workflow": "Disk watch", "step": "Tell ops", "message": "Disk nearly full", "severity": "critical",
			"devices": "A, B", "channels": "ch_1,ch_2", "org_id": "org-a", "started_by": "alice"}})
		if !ok || alert.Type != WorkflowAlert || alert.Subject != "Disk watch" || alert.OrganizationID != "org-a" || alert.Link != "/fleet?tab=builder" {
			t.Fatalf("alert: %v %+v", ok, alert)
		}
		if ch, _ := alert.Data["channels"].([]string); len(ch) != 2 || ch[1] != "ch_2" || alert.Data["severity"] != "critical" || alert.Data["message"] != "Disk nearly full" {
			t.Errorf("alert data: %+v", alert.Data)
		}
		msg, ok := s.translate(context.Background(), events.Event{Type: events.EventWorkflowMessage, Data: map[string]string{"workflow": "Disk watch", "message": "Done"}})
		if _, has := msg.Data["severity"]; !ok || msg.Type != WorkflowMessage || has {
			t.Fatalf("message: %v %+v", ok, msg)
		}
		if ch, _ := msg.Data["channels"].([]string); ch == nil || len(ch) != 0 {
			t.Errorf("no pick should be an empty list: %#v", msg.Data["channels"])
		}
	})
}

func TestPruneKeepsWhatWaits(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		ok, failing := newReceiver(t, 200), newReceiver(t, 500)
		webhook(t, s, ok.srv.URL, AlertRaised)
		webhook(t, s, failing.srv.URL, AlertAcknowledged)
		s.Emit(context.Background(), Event{Type: AlertRaised})
		s.Emit(context.Background(), Event{Type: AlertAcknowledged})
		step(s)
		c.add(31 * 24 * time.Hour)
		s.Prune(context.Background())
		var deliveries, evs int
		_ = db.QueryRow(context.Background(), `SELECT COUNT(*) FROM integration_deliveries`).Scan(&deliveries)
		_ = db.QueryRow(context.Background(), `SELECT COUNT(*) FROM integration_events`).Scan(&evs)
		if deliveries != 1 || evs != 1 {
			t.Fatalf("%d deliveries, %d events left; want the pending one and its event", deliveries, evs)
		}
	})
}

func mustExec(t *testing.T, db *store.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestWebhookRetriesEventReadErrors(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		rcv := newReceiver(t, 200)
		target, _ := webhook(t, s, rcv.srv.URL, AlertRaised)
		s.Emit(ctx, Event{Type: AlertRaised, Subject: "CPU"})
		// Interrupt just the body read. Claiming and recording still work.
		body := func(from, to string) {
			t.Helper()
			if _, err := db.Exec(ctx, "ALTER TABLE integration_events RENAME COLUMN "+from+" TO "+to); err != nil {
				t.Fatal(err)
			}
		}
		body("body", "unavailable")
		if _, err := s.FanOut(ctx); err != nil {
			t.Fatal(err)
		}
		body("unavailable", "body")
		c.add(claimStale + time.Second)
		if n, err := s.FanOut(ctx); err != nil || n != 1 {
			t.Fatalf("reclaim: %d %v", n, err)
		}
		body("body", "unavailable")
		step(s)
		body("unavailable", "body")
		// A local database read failure must not blame the webhook target.
		got, err := loadTarget(ctx, db, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Failures != 0 {
			t.Fatalf("target failures after local event read error = %d, want 0", got.Failures)
		}
		c.add(time.Minute)
		step(s)
		if rcv.count() != 1 {
			t.Fatalf("deliveries after recovery: %d", rcv.count())
		}
	})
}
