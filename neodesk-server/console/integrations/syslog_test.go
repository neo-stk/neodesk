package integrations

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// syslogListener is a syslog receiver on loopback: TCP (optionally with
// TLS) with octet counting, or UDP. It keeps every message it got.
type syslogListener struct {
	t    *testing.T
	ln   net.Listener
	pc   net.PacketConn
	mu   sync.Mutex
	msgs []string
	// conns are the messages of each connection, in its order
	conns [][]string
	addr  string
}

func listenSyslog(t *testing.T, network string, cfg *tls.Config, addr string) *syslogListener {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	l := &syslogListener{t: t}
	if network == "udp" {
		pc, err := net.ListenPacket("udp", addr)
		if err != nil {
			t.Fatal(err)
		}
		l.pc, l.addr = pc, pc.LocalAddr().String()
		go func() {
			buf := make([]byte, 70000)
			for {
				n, _, err := pc.ReadFrom(buf)
				if err != nil {
					return
				}
				l.add(string(buf[:n]))
			}
		}()
		t.Cleanup(func() { pc.Close() })
		return l
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if cfg != nil {
		ln = tls.NewListener(ln, cfg)
	}
	l.ln, l.addr = ln, ln.Addr().String()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go l.serve(c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return l
}

// serve reads octet-counted frames: "LEN SP MSG".
func (l *syslogListener) serve(c net.Conn) {
	defer c.Close()
	l.mu.Lock()
	n := len(l.conns)
	l.conns = append(l.conns, nil)
	l.mu.Unlock()
	add := func(m string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.msgs = append(l.msgs, m)
		l.conns[n] = append(l.conns[n], m)
	}
	r := bufio.NewReader(c)
	for {
		head, err := r.ReadString(' ')
		if err != nil {
			return
		}
		n, err := strconv.Atoi(strings.TrimSpace(head))
		if err != nil {
			add("BAD FRAME " + head)
			return
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			return
		}
		add(string(buf))
	}
}

func (l *syslogListener) add(m string) { l.mu.Lock(); l.msgs = append(l.msgs, m); l.mu.Unlock() }

func (l *syslogListener) messages() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.msgs...)
}

// wait waits until n messages arrived.
func (l *syslogListener) wait(n int) []string {
	l.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m := l.messages(); len(m) >= n {
			return m
		}
		time.Sleep(10 * time.Millisecond)
	}
	l.t.Fatalf("%d messages arrived, want %d: %q", len(l.messages()), n, l.messages())
	return nil
}

var header5424 = regexp.MustCompile(`^<(\d+)>1 (\S+) (\S+) (\S+) - (\S+) - (.*)$`)

type parsed struct {
	pri                   int
	stamp, host, app, msg string
	body                  string
}

func parse5424(t *testing.T, m string) parsed {
	t.Helper()
	g := header5424.FindStringSubmatch(m)
	if g == nil {
		t.Fatalf("not RFC 5424: %q", m)
	}
	pri, _ := strconv.Atoi(g[1])
	if _, err := time.Parse(time.RFC3339Nano, g[2]); err != nil {
		t.Fatalf("timestamp %q: %v", g[2], err)
	}
	return parsed{pri: pri, stamp: g[2], host: g[3], app: g[4], msg: g[5], body: g[6]}
}

func syslogTarget(t *testing.T, s *Service, url string, settings map[string]any, events ...Type) *Target {
	t.Helper()
	tg, _, err := s.Create(context.Background(), Input{Kind: KindSyslog, Name: ptr("SIEM"), URL: ptr(url), Events: &events, Settings: &settings}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	return tg
}

func TestAuditEntryAndFailedSignInReachSyslogInOrder(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		forward(t, s)
		l := listenSyslog(t, "tcp", nil, "")
		syslogTarget(t, s, "tcp://"+l.addr, map[string]any{"facility": float64(10)}, AuditEntry, SignInFailed)
		// an event of another kind waits in the queue too
		s.Emit(ctx, Event{Type: DeviceOnline, Device: &Device{ID: "d1"}})
		want := []string{"audit.entry", "signin.failed", "audit.entry", "signin.failed", "audit.entry"}
		for i, ty := range want {
			action, details := "user_updated", "Changed user "+strconv.Itoa(i)+"; password=hunter2"
			if ty == "signin.failed" {
				action, details = "login_failed", "Username: mallory; ip=198.51.100.7"
			}
			if err := log.Write(ctx, 0, action, details, "198.51.100.7"); err != nil {
				t.Fatal(err)
			}
		}
		forward(t, s)
		step(s)
		msgs := l.wait(len(want))
		var prevSeq int64
		for i, m := range msgs {
			p := parse5424(t, m)
			if p.msg != want[i] {
				t.Fatalf("message %d is %s, want %s (all: %q)", i, p.msg, want[i], msgs)
			}
			sev := 6
			if want[i] == "signin.failed" {
				sev = 5
			}
			if p.pri != 10*8+sev || p.app != "neodesk" || p.host != "NeoDesk" {
				t.Fatalf("header %+v", p)
			}
			var pl Payload
			if err := json.Unmarshal([]byte(p.body), &pl); err != nil {
				t.Fatalf("body is no JSON: %q", p.body)
			}
			a := auditOf(t, pl.Event)
			if a.Details == nil || strings.Contains(*a.Details, "hunter2") || strings.Contains(*a.Details, "mallory") {
				t.Fatalf("message %d carries a secret or a name: %v", i, *a.Details)
			}
			if a.Seq <= prevSeq {
				t.Fatalf("message %d has chain number %d after %d", i, a.Seq, prevSeq)
			}
			prevSeq = a.Seq
		}
		if strings.Contains(strings.Join(msgs, "\n"), "device.online") {
			t.Fatal("an event the target didn't subscribe to arrived")
		}
		// the webhooks' sink leaves the syslog target alone
		var n int
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM integration_deliveries WHERE sink = 'endpoints'`).Scan(&n)
		if n != 0 {
			t.Fatalf("%d deliveries of the webhooks' sink to a syslog target", n)
		}
	})
}

func TestSyslogTargetThatWasDownGetsWhatItMissedInOrder(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		forward(t, s)
		// a port nothing listens on
		probe, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := probe.Addr().String()
		probe.Close()
		tg := syslogTarget(t, s, "tcp://"+addr, nil, AuditEntry, SignInFailed)
		for i := 0; i < 12; i++ {
			action := "user_updated"
			if i%3 == 1 {
				action = "login_failed"
			}
			if err := log.Write(ctx, 0, action, "entry "+strconv.Itoa(i), ""); err != nil {
				t.Fatal(err)
			}
		}
		forward(t, s)
		// a round right after a failed try waits for the backoff
		step(s)
		step(s)
		var tries int
		_ = db.QueryRow(ctx, `SELECT COALESCE(SUM(attempts), 0) FROM integration_deliveries WHERE target_id = ?`, tg.ID).Scan(&tries)
		if tries != 1 {
			t.Fatalf("%d tries before the backoff ran out, want 1", tries)
		}
		// down for many rounds, longer than webhooks would try
		for i := 0; i < 30; i++ {
			step(s)
			c.add(10 * time.Minute)
		}
		var pending, failed int
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM integration_deliveries WHERE target_id = ? AND status = 'pending'`, tg.ID).Scan(&pending)
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM integration_deliveries WHERE target_id = ? AND status = 'failed'`, tg.ID).Scan(&failed)
		if pending != 12 || failed != 0 {
			t.Fatalf("while down: %d pending, %d failed, want all 12 waiting", pending, failed)
		}
		var attemptsAfterHead int
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM integration_deliveries WHERE target_id = ? AND attempts > 0`, tg.ID).Scan(&attemptsAfterHead)
		if attemptsAfterHead != 1 {
			t.Fatalf("%d deliveries were tried, want only the oldest", attemptsAfterHead)
		}
		if got, _ := s.Target(ctx, tg.ID); !got.Enabled || got.Failures == 0 {
			t.Fatalf("target after failures: enabled %v failures %d, want still on and counting", got.Enabled, got.Failures)
		}
		// back
		l := listenSyslog(t, "tcp", nil, addr)
		c.add(10 * time.Minute)
		step(s)
		msgs := l.wait(12)
		for i, m := range msgs {
			var pl Payload
			_ = json.Unmarshal([]byte(parse5424(t, m).body), &pl)
			if d := auditOf(t, pl.Event).Details; d == nil || *d != "entry "+strconv.Itoa(i) {
				t.Fatalf("message %d is %v", i, d)
			}
		}
		if got, _ := s.Target(ctx, tg.ID); got.Failures != 0 || got.LastSuccess == 0 {
			t.Fatalf("target after catching up: %+v", got)
		}
	})
}

// watchedSyslog is an instance's syslog sink that notes, in a log two
// instances share, the entries of each batch as its sending starts and
// whether another batch was still going out.
type watchedSyslog struct {
	*syslogSink
	log *sentLog
}

type sentLog struct {
	mu       sync.Mutex
	sending  int
	overlaps int
	entries  []string
}

func (k *watchedSyslog) SendOrdered(ctx context.Context, id string, evs []Event, ds []*Delivery) []Attempt {
	k.log.mu.Lock()
	k.log.sending++
	if k.log.sending > 1 {
		k.log.overlaps++
	}
	for _, ev := range evs {
		k.log.entries = append(k.log.entries, ev.ID)
	}
	k.log.mu.Unlock()
	defer func() {
		k.log.mu.Lock()
		k.log.sending--
		k.log.mu.Unlock()
	}()
	return k.syslogSink.SendOrdered(ctx, id, evs, ds)
}

// Another instance still routes an older event: the newer one, ready first,
// waits for it, or the target would get them the wrong way round (#1227).
func TestSyslogWaitsForAnOlderEventThatIsStillRouted(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		sent := &sentLog{}
		s.AddSink(&watchedSyslog{syslogSink: &syslogSink{s: s}, log: sent})
		forward(t, s)
		l := listenSyslog(t, "tcp", nil, "")
		syslogTarget(t, s, "tcp://"+l.addr, nil, AuditEntry)
		for i := range 3 {
			if err := log.Write(ctx, 0, "test_action", "entry "+strconv.Itoa(i), ""); err != nil {
				t.Fatal(err)
			}
		}
		forward(t, s)
		rows, err := db.Query(ctx, `SELECT id FROM integration_events ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		rows.Close()
		if len(ids) != 3 {
			t.Fatalf("%d events, want 3", len(ids))
		}
		if _, err := db.Exec(ctx, `UPDATE integration_events SET state = 1, claimed_ms = ? WHERE id = ?`, ms(c.now()), ids[1]); err != nil {
			t.Fatal(err)
		}
		step(s)
		step(s)
		if want := ids[:1]; !slices.Equal(sent.entries, want) {
			t.Fatalf("sent %q while the second is routed, want %q", sent.entries, want)
		}
		if _, err := db.Exec(ctx, `UPDATE integration_events SET state = 0 WHERE id = ?`, ids[1]); err != nil {
			t.Fatal(err)
		}
		step(s)
		if !slices.Equal(sent.entries, ids) {
			t.Fatalf("sent %q, want %q", sent.entries, ids)
		}
	})
}

// Two instances share a target: one sends at a time, each entry once and in
// the order of the log. Each has a connection of its own, and a receiver
// can read what came later on one before what came earlier on the other, so
// the order over both is checked where they send, and at the receiver the
// order on each connection.
func TestTwoInstancesSendEverySyslogEntryOnceAndInOrder(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		a, b := newService(t, db, c, &audit{}), newService(t, db, c, &audit{})
		sent := &sentLog{}
		for _, s := range []*Service{a, b} {
			s.AddSink(&watchedSyslog{syslogSink: &syslogSink{s: s}, log: sent})
		}
		forward(t, a)
		l := listenSyslog(t, "tcp", nil, "")
		syslogTarget(t, a, "tcp://"+l.addr, nil, AuditEntry)
		for i := 0; i < 60; i++ {
			if err := log.Write(ctx, 0, "test_action", "entry "+strconv.Itoa(i), ""); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		for _, s := range []*Service{a, b, a, b} {
			wg.Add(1)
			go func(s *Service) {
				defer wg.Done()
				for i := 0; i < 4; i++ {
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
		msgs := l.wait(60)
		time.Sleep(100 * time.Millisecond)
		msgs = l.messages()
		if len(msgs) != 60 {
			t.Fatalf("%d messages for 60 entries", len(msgs))
		}
		// entry is the number of the audit entry a message carries
		entries := map[string]int{}
		entry := func(m string) int {
			var pl Payload
			_ = json.Unmarshal([]byte(parse5424(t, m).body), &pl)
			d := auditOf(t, pl.Event).Details
			if d == nil {
				t.Fatalf("no audit entry: %s", m)
			}
			n, err := strconv.Atoi(strings.TrimPrefix(*d, "entry "))
			if err != nil {
				t.Fatalf("audit entry %q", *d)
			}
			entries[pl.Event.ID] = n
			return n
		}
		l.mu.Lock()
		conns := l.conns
		l.mu.Unlock()
		for c, got := range conns {
			last := -1
			for i, m := range got {
				n := entry(m)
				if n <= last {
					t.Fatalf("connection %d: message %d is entry %d after entry %d", c, i, n, last)
				}
				last = n
			}
		}
		if len(entries) != 60 {
			t.Fatalf("%d of 60 entries arrived", len(entries))
		}
		sent.mu.Lock()
		defer sent.mu.Unlock()
		if sent.overlaps > 0 {
			t.Fatalf("%d batches went out while another one did", sent.overlaps)
		}
		if len(sent.entries) != 60 {
			t.Fatalf("the instances sent %d entries, want 60", len(sent.entries))
		}
		for i, id := range sent.entries {
			if entries[id] != i {
				t.Fatalf("sent as number %d: entry %d", i, entries[id])
			}
		}
	})
}

func TestSyslogOverTLSWithCEF(t *testing.T) {
	eachAudited(t, func(t *testing.T, db *store.DB, log *auditlog.Log) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		forward(t, s)
		caPEM, serverCfg := testTLS(t, "siem.test")
		l := listenSyslog(t, "tcp", serverCfg, "")
		_, port, _ := net.SplitHostPort(l.addr)
		// the address names 127.0.0.1; the certificate siem.test
		syslogTarget(t, s, "tls://127.0.0.1:"+port, map[string]any{"format": "cef", "ca_pem": caPEM, "tls_server_name": "siem.test",
			"app_name": "nd", "hostname": "desk01"}, SignInFailed, SignInSucceeded)
		mustExec(t, db, `INSERT INTO users (username, password_hash, role) VALUES ('carol', 'x', 'admin')`)
		var carol int64
		_ = db.QueryRow(ctx, `SELECT id FROM users WHERE username = 'carol'`).Scan(&carol)
		if err := log.Write(ctx, 0, "login_failed", "Username: mallory; ip=198.51.100.7 | from a|b", "198.51.100.7"); err != nil {
			t.Fatal(err)
		}
		if err := log.Write(ctx, carol, "login", "User logged in (2FA: totp); ip=198.51.100.8", "198.51.100.8"); err != nil {
			t.Fatal(err)
		}
		forward(t, s)
		step(s)
		msgs := l.wait(2)
		p := parse5424(t, msgs[0])
		if p.host != "desk01" || p.app != "nd" || p.msg != "signin.failed" {
			t.Fatalf("header %+v", p)
		}
		if !strings.HasPrefix(p.body, "CEF:0|NeoDesk|NeoDesk Server|") || !strings.Contains(p.body, "|signin.failed|Sign-in failed|5|") ||
			!strings.Contains(p.body, "act=login_failed") || !strings.Contains(p.body, "src=198.51.100.7") ||
			!strings.Contains(p.body, "outcome=failure") || !strings.Contains(p.body, "cs1Label=entryHash cs1=") {
			t.Fatalf("CEF %q", p.body)
		}
		if strings.Contains(p.body, "mallory") || !strings.Contains(p.body, `ip\=198.51.100.7 | from a|b`) {
			t.Fatalf("CEF masking and escaping %q", p.body)
		}
		ok := parse5424(t, msgs[1]).body
		if !strings.Contains(ok, "suser=carol") || !strings.Contains(ok, "cs5Label=secondFactor cs5=totp") || !strings.Contains(ok, "outcome=success") {
			t.Fatalf("CEF of the sign-in %q", ok)
		}
	})
}

func TestSyslogRefusesAnUntrustedCertificate(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		_, serverCfg := testTLS(t, "siem.test")
		l := listenSyslog(t, "tcp", serverCfg, "")
		tg := syslogTarget(t, s, "tls://"+l.addr, nil, AuditEntry)
		d, err := s.Test(context.Background(), tg.ID, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if d.Status != StatusFailed || !strings.Contains(d.LastError, "TLS") {
			t.Fatalf("test against an unknown certificate: %+v", d)
		}
	})
}

func TestSyslogOverUDPAndTheTestButton(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		l := listenSyslog(t, "udp", nil, "")
		tg := syslogTarget(t, s, "udp://"+l.addr, nil, DeviceOnline)
		d, err := s.Test(context.Background(), tg.ID, "admin")
		if err != nil || d.Status != StatusSucceeded {
			t.Fatalf("test %+v %v", d, err)
		}
		s.Emit(context.Background(), Event{Type: DeviceOnline, Device: &Device{ID: "d1"}})
		step(s)
		msgs := l.wait(2)
		if parse5424(t, msgs[0]).msg != "webhook.test" || parse5424(t, msgs[1]).msg != "device.online" {
			t.Fatalf("%q", msgs)
		}
	})
}

func TestSyslogAddressesAndSettings(t *testing.T) {
	g := &Guard{}
	for raw, want := range map[string]string{
		"tls://siem.example.com":         "tls://siem.example.com:6514",
		"tcp://10.0.0.5":                 "tcp://10.0.0.5:514",
		"udp://[2001:db8::1]:5514":       "udp://[2001:db8::1]:5514",
		" tls://siem.example.com:6514/ ": "tls://siem.example.com:6514",
	} {
		if got, err := (syslogPreset{}).CheckAddress(g, raw); err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"https://siem.example.com", "siem.example.com:514", "tcp://127.0.0.1:514",
		"udp://169.254.169.254:514", "tcp://user:pw@siem.example.com", "tls://siem.example.com/path", "tcp://siem.example.com:70000"} {
		if got, err := (syslogPreset{}).CheckAddress(g, raw); err == nil {
			t.Errorf("%q taken as %q", raw, got)
		}
	}
	each(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		for _, bad := range []map[string]any{
			{"format": "xml"}, {"facility": float64(24)}, {"facility": 1.5}, {"app_name": "with space"},
			{"ca_pem": "not a certificate"},
		} {
			_, _, err := s.Create(context.Background(), Input{Kind: KindSyslog, Name: ptr("x"), URL: ptr("tls://siem.example.com"),
				Events: &[]Type{AuditEntry}, Settings: &bad}, "admin")
			if _, ok := IsInvalid(err); !ok {
				t.Errorf("%v: %v", bad, err)
			}
		}
		_, _, err := s.Create(context.Background(), Input{Kind: KindSyslog, Name: ptr("x"), URL: ptr("tcp://siem.example.com"),
			Events: &[]Type{AuditEntry}, Settings: &map[string]any{"tls_server_name": "siem"}}, "admin")
		if _, ok := IsInvalid(err); !ok {
			t.Errorf("a certificate name for tcp:// taken: %v", err)
		}
	})
}

// testTLS makes a CA and a server certificate for name, and answers the
// CA as PEM and the server's TLS config.
func testTLS(t *testing.T, name string) (string, *tls.Config) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})),
		&tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: key}}}
}

// TestCEFOfASessionEnd: a session's end in CEF names the operator's
// address, computer and account, the session, its kind, relay, recording,
// how long it ran and why it ended.
func TestCEFOfASessionEnd(t *testing.T) {
	// as the queue gives the event back: numbers are float64
	ev := Event{ID: "evt_1", Type: SessionEnded, OccurredAt: httpx.TimeOf(time.Unix(1_800_000_000, 0)), Device: &Device{ID: "111111111", Name: "PC-7"},
		Data: map[string]any{"session_id": "42", "from_id": "222222222", "from_name": "OPS-PC", "from_ip": "198.51.100.7", "username": "alice",
			"transport": "request_relay", "kind": "port_forward", "relay": "node:n1", "unattended": "yes", "recording_id": "rec-1",
			"target": "127.0.0.1:3389", "connections": float64(12), "duration_seconds": float64(95), "reason": "host_offline"}}
	line := cefLine(ev, "4.0.1", severityOf(ev))
	for _, want := range []string{"|session.ended|session.ended|3|", "src=198.51.100.7", "shost=OPS-PC", "suser=alice",
		"cs1Label=sessionId cs1=42", "cs2Label=sourceDeviceId cs2=222222222", "cs3Label=transport cs3=request_relay", "cs4Label=deviceId cs4=111111111",
		"cs5Label=sessionKind cs5=port_forward", "destinationServiceName=127.0.0.1:3389", "cn2Label=tunnelConnections cn2=12", "cs6Label=relay cs6=node:n1", "flexString1Label=recordingId flexString1=rec-1", "flexString2Label=unattended flexString2=yes",
		"cn1Label=durationSeconds cn1=95", "reason=host_offline"} {
		if !strings.Contains(line, want) {
			t.Errorf("%q lacks %q", line, want)
		}
	}
}

// TestCEFOfActivityEvents: a refused session and a device's task run in
// CEF carry the address, the reason, the script's hash and the exit code.
func TestCEFOfActivityEvents(t *testing.T) {
	line := func(ev Event) string { return cefLine(ev, "4.0.1", severityOf(ev)) }
	refused := line(Event{ID: "evt_2", Type: SessionRefused, Device: &Device{ID: "111111111"},
		Data: map[string]any{"from_id": "222222222", "from_ip": "198.51.100.7", "reason": "initiator_feature_off", "feature": "file_transfer", "suppressed": float64(4)}})
	for _, want := range []string{"|session.refused|session.refused|5|", "src=198.51.100.7", "cs2Label=sourceDeviceId cs2=222222222",
		"reason=initiator_feature_off", "cs3Label=feature cs3=file_transfer", "cn2Label=suppressed cn2=4", "outcome=failure"} {
		if !strings.Contains(refused, want) {
			t.Errorf("%q lacks %q", refused, want)
		}
	}
	run := line(Event{ID: "evt_3", Type: FleetRunFinished, Device: &Device{ID: "111111111"},
		Data: map[string]any{"task_id": "7", "task": "Disk", "type": "script", "run_id": "41", "status": "failed", "exit_code": float64(2), "script_sha256": "abc123"}})
	for _, want := range []string{"cs1Label=taskId cs1=7", "cs3Label=runId cs3=41", "cs5Label=task cs5=Disk", "fileHash=abc123", "cn3Label=exitCode cn3=2",
		"cs6Label=status cs6=failed", "outcome=failure"} {
		if !strings.Contains(run, want) {
			t.Errorf("%q lacks %q", run, want)
		}
	}
	alarm := line(Event{ID: "evt_4", Type: SessionAlarm, Data: map[string]any{"alarm": "ip_not_allowed", "from_ip": "203.0.113.9", "reported_by": "device"}})
	if !strings.Contains(alarm, "|7|") || !strings.Contains(alarm, "act=ip_not_allowed") || !strings.Contains(alarm, "src=203.0.113.9") ||
		!strings.Contains(alarm, "cs5Label=reportedBy cs5=device") {
		t.Errorf("alarm %q", alarm)
	}
}

// TestCEFOfSecurityEvents: a refusal is a failure with notice severity,
// a key that doesn't match and refused device tokens are warnings, a new
// device and a waiting join request are informational and no failure; the
// claimed ID, a relay node and the counts have their own keys.
func TestCEFOfSecurityEvents(t *testing.T) {
	line := func(ty Type, data map[string]any) string {
		ev := Event{ID: "evt_9", Type: ty, Subject: "s", Data: data}
		return cefLine(ev, "4.0.1", severityOf(ev))
	}
	for _, c := range []struct {
		ty      Type
		data    map[string]any
		sev     string
		failure bool
		want    []string
	}{
		{SecurityAddressBlocked, map[string]any{"from_ip": "198.51.100.7", "reason": "ip_blocked", "claimed_id": "111111111", "suppressed": float64(3)}, "5", true,
			[]string{"src=198.51.100.7", "reason=ip_blocked", "cs2Label=claimedDeviceId cs2=111111111", "cn2Label=suppressed cn2=3"}},
		{SecurityRelayRefused, map[string]any{"from_ip": "", "reason": "node_no_ticket", "claimed_id": "", "node_id": "n1", "count": float64(4)}, "5", true,
			[]string{"cs3Label=relayNode cs3=n1", "cn1Label=count cn1=4"}},
		{SecurityKeyMismatch, map[string]any{"from_ip": "203.0.113.9", "reason": "uuid_mismatch", "claimed_id": "111111111"}, "7", true, nil},
		{SecurityDeviceTokenRefused, map[string]any{"from_ip": "203.0.113.9", "reason": "limit_reached", "claimed_id": "", "count": float64(10)}, "7", true, []string{"cn1Label=count cn1=10"}},
		{SecurityNewDevice, map[string]any{"from_ip": "", "reason": "new_device", "claimed_id": ""}, "3", false, nil},
		{SecurityJoinRequestWaiting, map[string]any{"from_ip": "", "reason": "join_request", "claimed_id": "333333333", "waiting_seconds": float64(3720)}, "3", false,
			[]string{"cn3Label=waitingSeconds cn3=3720"}},
	} {
		got := line(c.ty, c.data)
		if !strings.Contains(got, "|"+string(c.ty)+"|s|"+c.sev+"|") {
			t.Errorf("%s: severity of %q, want %s", c.ty, got, c.sev)
		}
		if strings.Contains(got, "outcome=failure") != c.failure {
			t.Errorf("%s: %q, failure %v", c.ty, got, c.failure)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", c.ty, got, w)
			}
		}
	}
}
