package integrations

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

var wireAt = time.Date(2026, 12, 5, 23, 12, 13, 123000000, time.FixedZone("CET", 3600))

// captureSyslog listens for raw bytes, without interpreting a header or
// stripping any framing. Stream senders close after their last write.
func captureSyslog(t *testing.T, scheme string) (string, map[string]any, func() string) {
	t.Helper()
	settings := map[string]any{"hostname": "loghost", "app_name": "custom", "format": "cef"}
	if scheme == "udp" {
		l, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return "udp://" + l.LocalAddr().String(), settings, func() string {
			_ = l.SetReadDeadline(time.Now().Add(time.Second))
			buf := make([]byte, 65536)
			n, err := l.Read(buf)
			if err != nil {
				t.Fatal(err)
			}
			return string(buf[:n])
		}
	}
	tcp, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tcp.Close() })
	var l net.Listener = tcp
	if scheme == "tls" {
		ca, cfg := testTLS(t, "siem.test")
		settings["ca_pem"], settings["tls_server_name"] = ca, "siem.test"
		l = tls.NewListener(l, cfg)
	}
	type result struct {
		b   []byte
		err error
	}
	got := make(chan result, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			got <- result{err: err}
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		b, err := io.ReadAll(c)
		got <- result{b: b, err: err}
	}()
	return scheme + "://" + l.Addr().String(), settings, func() string {
		select {
		case read := <-got:
			if read.err != nil {
				t.Fatal(read.err)
			}
			return string(read.b)
		case <-time.After(15 * time.Second):
			t.Fatal("no syslog stream received")
			return ""
		}
	}
}

func wireCEF() string {
	return fmt.Sprintf("CEF:0|NeoDesk|NeoDesk Server|-|device.online|Prüfung|3|rt=%d externalId=e1", wireAt.UnixMilli())
}

func TestSyslogWireSettings(t *testing.T) {
	s := &Service{o: Options{Guard: &Guard{AllowLoopback: true},
		ServerName: func() string { return "NeoDesk" }, BaseURL: func() string { return "" }, Version: func() string { return "" }}}
	ev := Event{ID: "e1", Type: DeviceOnline, Subject: "Prüfung", OccurredAt: httpx.TimeOf(wireAt)}
	for _, scheme := range []string{"tcp", "tls", "udp"} {
		for _, framing := range []string{"octet", "newline"} {
			for _, header := range []string{"rfc5424", "rfc3164"} {
				t.Run(scheme+"/"+framing+"/"+header, func(t *testing.T) {
					url, settings, read := captureSyslog(t, scheme)
					settings["framing"], settings["header"] = framing, header
					target := &Target{URL: url, Settings: settings}
					if a := (syslogPreset{}).Send(t.Context(), s, target, Opened{}, "d1", ev); !a.OK {
						t.Fatalf("send: %+v", a)
					}
					head := "<110>1 2026-12-05T22:12:13.123000Z loghost custom - device.online - "
					if header == "rfc3164" {
						head = "<110>Dec  5 22:12:13 loghost neodesk: "
					}
					want := head + wireCEF()
					if scheme != "udp" {
						if framing == "octet" {
							want = fmt.Sprintf("%d %s", len(want), want)
						} else {
							want += "\n"
						}
					}
					if got := read(); got != want {
						t.Errorf("wire bytes = %q, want %q", got, want)
					}
				})
			}
		}
	}
}

func TestSyslogNewlineBatch(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db, &clock{t: wireAt}, &audit{})
		for _, format := range []string{"json", "cef"} {
			t.Run(format, func(t *testing.T) {
				url, settings, read := captureSyslog(t, "tcp")
				settings["header"], settings["framing"], settings["format"] = "rfc3164", "newline", format
				target := syslogTarget(t, s, url, settings, AlertRaised)
				sink := &syslogSink{s: s}
				ev := Event{ID: "e1", Type: AlertRaised, Subject: "Subject\r\nOther", OccurredAt: httpx.TimeOf(wireAt),
					Data: map[string]any{"message": "first\r\nsecond\nthird\u0085fourth"}}
				n, a := sink.DeliverBatch(t.Context(), target.ID, []*Delivery{{ID: "d1"}, {ID: "d2"}}, []Event{ev, ev})
				sink.drop(target.ID)
				if n != 2 || !a.OK {
					t.Fatalf("send: %d, %+v", n, a)
				}
				got := read()
				lines := strings.Split(got, "\n")
				if len(lines) != 3 || lines[2] != "" || strings.ContainsAny(got, "\r\u0085") {
					t.Fatalf("expected two complete LF-delimited messages, got %q", got)
				}
				const prefix = "<108>Dec  5 22:12:13 loghost neodesk: "
				for _, line := range lines[:2] {
					body, ok := strings.CutPrefix(line, prefix)
					if !ok {
						t.Fatalf("header in %q", line)
					}
					if format == "json" {
						var p Payload
						if err := json.Unmarshal([]byte(body), &p); err != nil || p.Event.Data["message"] != ev.Data["message"] {
							t.Errorf("message did not round-trip: %q, %v", body, err)
						}
					} else if !strings.Contains(body, `msg=first  second third fourth`) {
						t.Errorf("message not escaped: %q", body)
					}
				}
			})
		}
	})
}

func TestSyslogPreExistingTarget(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db, &clock{t: wireAt}, &audit{})
		for _, scheme := range []string{"tcp", "tls", "udp"} {
			t.Run(scheme, func(t *testing.T) {
				url, settings, read := captureSyslog(t, scheme)
				delete(settings, "format") // The old JSON default was implicit.
				target := syslogTarget(t, s, url, settings, DeviceOnline)
				sink := &syslogSink{s: s}
				ev := Event{ID: "e1", Type: DeviceOnline, Subject: "Prüfung", OccurredAt: httpx.TimeOf(wireAt)}
				n, a := sink.DeliverBatch(t.Context(), target.ID, []*Delivery{{ID: "d1"}}, []Event{ev})
				sink.drop(target.ID)
				if n != 1 || !a.OK {
					t.Fatalf("send: %d, %+v", n, a)
				}
				msg := "<110>1 2026-12-05T22:12:13.123000Z loghost custom - device.online - " +
					`{"version":1,"delivery_id":"d1","event":{"id":"e1","type":"device.online","occurred_at":"2026-12-05T22:12:13.123Z","subject":"Prüfung"},"server":{"name":"NeoDesk","url":"https://console.example"}}`
				if scheme != "udp" {
					msg = fmt.Sprintf("%d %s", len(msg), msg)
				}
				if got := read(); got != msg {
					t.Errorf("legacy wire bytes = %q, want %q", got, msg)
				}
			})
		}
	})
}

func TestSyslogEventSeverity(t *testing.T) {
	cases := []struct {
		level string
		pri   int
		cef   string
	}{
		{"info", 110, "3"},
		{"warning", 108, "7"},
		{"critical", 106, "10"},
	}
	for _, ty := range []Type{AlertRaised, AlertAcknowledged, AlertSummary, WorkflowAlert} {
		for _, tt := range cases {
			t.Run(string(ty)+"/"+tt.level, func(t *testing.T) {
				data := map[string]any{"severity": tt.level}
				if ty == AlertSummary {
					// The summary producer stores severities on each item.
					data = map[string]any{"severity": "info", "alerts": []map[string]any{{"severity": "info"}, {"severity": tt.level}}}
				}
				ev := Event{Type: ty, Data: data, OccurredAt: httpx.TimeOf(wireAt)}
				for _, format := range []string{"json", "cef"} {
					settings, err := syslogSettings(&Target{Settings: map[string]any{"format": format}})
					if err != nil {
						t.Fatal(err)
					}
					msg, err := syslogMessage(context.Background(), nil, nil, settings, "", ev)
					if err != nil {
						t.Fatal(err)
					}
					p := parse5424(t, string(msg))
					wantPRI, wantCEF := tt.pri, tt.cef
					if ty == AlertAcknowledged {
						wantPRI, wantCEF = 110, "3"
						if format == "cef" && !strings.Contains(p.body, "cs6Label=alertSeverity cs6="+tt.level) {
							t.Errorf("missing acknowledged alert severity: %q", p.body)
						}
						if format == "json" {
							var payload Payload
							if err := json.Unmarshal([]byte(p.body), &payload); err != nil || payload.Event.Data["severity"] != tt.level {
								t.Errorf("missing acknowledged alert severity in JSON: %q", p.body)
							}
						}
					}
					if p.pri != wantPRI {
						t.Errorf("%s PRI = %d, want %d", format, p.pri, wantPRI)
					}
					if format == "cef" && strings.Split(p.body, "|")[6] != wantCEF {
						t.Errorf("CEF severity = %q, want %q", p.body, wantCEF)
					}
				}
			})
		}
	}
}

func TestSyslogCEFEventDetails(t *testing.T) {
	cases := []struct {
		ty   Type
		data map[string]any
		want []string
	}{
		{AlertRaised, map[string]any{"rule_id": "4", "metric": "cpu", "message": "CPU=x|y\\z\r\nnext", "value": 93.5, "threshold": 90},
			[]string{`msg=CPU\=x|y\\z  next`, "cs1Label=ruleId cs1=4", "cs3Label=metric cs3=cpu", `"threshold":90`, `"value":93.5`}},
		{AlertAcknowledged, map[string]any{"alert_id": "9", "acknowledged_by": "alice", "message": "Still hot"},
			[]string{"cs2Label=alertId cs2=9", "suser=alice", "msg=Still hot"}},
		{AlertSummary, map[string]any{"count": 2, "text": "first\nsecond", "alerts": []map[string]any{{"alert_id": 1}, {"alert_id": 2}}},
			[]string{`msg=first second`, "cnt=2", `cs2Label=alerts cs2=[{"alert_id":1},{"alert_id":2}]`}},
		{TicketCommented, map[string]any{"id": "T42", "status": "open", "priority": "high", "assigned_to": "ops",
			"comment": map[string]any{"author": "sam", "body": "Found x=y\nSecond line", "internal": true}},
			[]string{"cs1Label=ticketId cs1=T42", "cs2Label=status cs2=open", "cs3Label=priority cs3=high", "duser=ops", "suser=sam", `msg=Found x\=y Second line`}},
		{TicketCreated, map[string]any{"id": "T42", "description": "Broken", "category": "Printer"},
			[]string{"msg=Broken", "cs5Label=category cs5=Printer"}},
		{SessionStarted, map[string]any{"session_id": "S42", "from_id": "d2", "from_name": "station", "username": "tech", "transport": "relay"},
			[]string{"cs1Label=sessionId cs1=S42", "cs2Label=sourceDeviceId cs2=d2", "shost=station", "suser=tech", "cs3Label=transport cs3=relay"}},
		{SessionEnded, map[string]any{"session_id": "S42", "from_id": "d2", "username": "tech"},
			[]string{"cs1Label=sessionId cs1=S42", "cs2Label=sourceDeviceId cs2=d2", "suser=tech"}},
	}
	for _, tt := range cases {
		t.Run(string(tt.ty), func(t *testing.T) {
			ev := Event{Type: tt.ty, Subject: "A|B\\C\r\nD", Data: tt.data, OccurredAt: httpx.TimeOf(wireAt)}
			line := cefLine(ev, "", 6)
			if !strings.Contains(line, `|A\|B\\C  D|`) || strings.ContainsAny(line, "\r\n") {
				t.Errorf("header or line breaks: %q", line)
			}
			for _, want := range tt.want {
				if !strings.Contains(line, want) {
					t.Errorf("missing %q in %q", want, line)
				}
			}
		})
	}
}

func TestSyslogNewlineOversize(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db, &clock{t: wireAt}, &audit{})
		url, settings, read := captureSyslog(t, "tcp")
		settings["header"], settings["framing"], settings["format"] = "rfc3164", "newline", "json"
		target := syslogTarget(t, s, url, settings, TicketCreated)
		sink := s.sink(syslogSinkName).(*syslogSink)
		defer sink.drop(target.ID)

		s.Emit(t.Context(), Event{Type: TicketCreated, Subject: "Oversized",
			Data: map[string]any{"description": strings.Repeat("a", 70_000)}})
		s.Emit(t.Context(), Event{Type: TicketCreated, Subject: "Next ticket"})
		step(s)
		step(s)
		deliveries, err := s.Deliveries(t.Context(), target.ID, 10)
		if err != nil || len(deliveries) != 2 {
			t.Fatalf("delivery log: %v, %v", deliveries, err)
		}
		sink.drop(target.ID)
		next, oversized := deliveries[0], deliveries[1]
		if oversized.Status != StatusFailed || oversized.Attempts != 1 || !strings.Contains(oversized.LastError, "65000") {
			t.Errorf("oversized event should fail once with a size error: %+v", oversized)
		}
		if next.Status != StatusSucceeded {
			t.Errorf("next event: %+v", next)
		}
		got := read()
		if strings.Count(got, "\n") != 1 || !strings.Contains(got, `"subject":"Next ticket"`) ||
			strings.Contains(got, "Oversized") {
			t.Errorf("expected only the next event on the wire, received %d bytes in %d lines", len(got), strings.Count(got, "\n"))
		}
	})
}

func TestSyslogCEFValueLimits(t *testing.T) {
	// The message contains multibyte runes, and backslashes in a custom
	// field double in the encoded value. The limits apply on the wire.
	ev := Event{Type: TicketCreated, Data: map[string]any{
		"id": "x" + strings.Repeat("\\", 2000), "description": strings.Repeat("界", 500),
	}, OccurredAt: httpx.TimeOf(wireAt)}
	line := cefLine(ev, "", 6)
	_, extension, hasMessage := strings.Cut(line, "msg=")
	message, rest, hasTicketID := strings.Cut(extension, " cs1Label=ticketId cs1=")
	if !hasMessage || !hasTicketID {
		t.Fatal("message or ticket ID missing from CEF")
	}
	if message != strings.Repeat("界", 340)+"…" || len(message) > 1023 || !utf8.ValidString(message) {
		t.Errorf("invalid CEF message cut at %d bytes", len(message))
	}
	if rest != "x"+strings.Repeat("\\\\", 1998)+"…" || len(rest) > 4000 {
		t.Errorf("invalid CEF custom field cut at %d bytes", len(rest))
	}

	// A cut that would land between a backslash and the character it
	// escapes takes the whole escape away, so no value ends on a lone one.
	ev.Data = map[string]any{"id": "7", "description": strings.Repeat("a", 1019) + "=bbbb"}
	_, extension, _ = strings.Cut(cefLine(ev, "", 6), "msg=")
	message, _, _ = strings.Cut(extension, " cs1Label=ticketId cs1=")
	if message != strings.Repeat("a", 1019)+"…" {
		t.Errorf("a cut inside an escape should drop the escape, got the end %q", message[len(message)-8:])
	}

	ev.Type = AlertSummary
	ev.Data = map[string]any{"alerts": []map[string]string{{"message": strings.Repeat("界", 3000)}}}
	line = cefLine(ev, "", 6)
	_, summary, _ := strings.Cut(line, "cs2Label=alerts cs2=")
	if len(summary) > 4000 || !strings.HasSuffix(summary, "…") || !utf8.ValidString(summary) {
		t.Errorf("invalid CEF summary cut at %d bytes", len(summary))
	}
}

func TestSyslogCEFCommentBodyOnce(t *testing.T) {
	ev := Event{Type: TicketCommented, OccurredAt: httpx.TimeOf(wireAt),
		Data: map[string]any{"comment": map[string]any{"body": "The original comment", "author": "sam", "internal": true}}}
	line := cefLine(ev, "", 6)
	if strings.Count(line, "The original comment") != 1 || !strings.Contains(line, "msg=The original comment") ||
		!strings.Contains(line, `"internal":true`) {
		t.Errorf("CEF should send the body once and keep the comment metadata: %q", line)
	}
	// The same event goes to JSON targets afterwards and must be whole.
	if body := ev.Data["comment"].(map[string]any)["body"]; body != "The original comment" {
		t.Errorf("building the CEF line changed the event's comment body to %v", body)
	}
}

func TestSyslogNewlineControls(t *testing.T) {
	var controls strings.Builder
	for c := byte(0); c < 0x20; c++ {
		controls.WriteByte(c)
	}
	controls.WriteByte(0x7f)
	value := "begin" + controls.String() + "end"
	// The default hostname is derived from the console name, which can
	// contain raw control bytes. JSON must escape the same bytes in both
	// the console name and event payload, preserving them after decode.
	s := newService(t, nil, &clock{t: wireAt}, &audit{})
	s.o.ServerName = func() string { return value }

	for _, format := range []string{"json", "cef"} {
		t.Run(format, func(t *testing.T) {
			url, settings, read := captureSyslog(t, "tcp")
			delete(settings, "hostname")
			settings["header"], settings["framing"], settings["format"] = "rfc3164", "newline", format
			ev := Event{Type: TicketCreated, Subject: value, Data: map[string]any{"description": value},
				OccurredAt: httpx.TimeOf(wireAt)}
			target := &Target{URL: url, Settings: settings}
			if a := (syslogPreset{}).Send(t.Context(), s, target, Opened{}, "d1", ev); !a.OK {
				t.Fatalf("send: %+v", a)
			}
			wire := read()
			line, ok := strings.CutSuffix(wire, "\n")
			if !ok {
				t.Fatal("missing LF delimiter")
			}
			for _, c := range []byte(line) {
				if (c < 0x20 && c != '\t') || c == 0x7f || (format == "json" && c == '\t') {
					t.Errorf("raw control byte %#02x in %s", c, format)
				}
			}
			body, ok := strings.CutPrefix(line, "<110>Dec  5 22:12:13 beginend neodesk: ")
			if !ok {
				t.Fatalf("hostname contains controls: %q", line)
			}
			if format == "json" {
				var payload Payload
				if err := json.Unmarshal([]byte(body), &payload); err != nil || payload.Server.Name != value ||
					payload.Event.Subject != value || payload.Event.Data["description"] != value {
					t.Errorf("JSON should escape and preserve controls: %q, %v", body, err)
				}
			} else {
				clean := "begin" + strings.Repeat(" ", 9) + "\t" + strings.Repeat(" ", 23) + "end"
				if !strings.Contains(body, "|"+clean+"|") || !strings.HasSuffix(body, "msg="+clean) {
					t.Errorf("CEF header and extension should replace controls with spaces: %q", body)
				}
			}
		})
	}
}

func TestSyslogNewlineByteLimit(t *testing.T) {
	const header = "<110>Dec  5 22:12:13 loghost neodesk: "
	const max = 65000
	cases := []struct {
		name, body string
		oversized  bool
	}{
		{"at the limit", strings.Repeat("x", max-len(header)), false},
		{"one byte over including the header", strings.Repeat("x", max-len(header)+1), true},
		{"one byte over after escaping DEL", strings.Repeat("x", max-len(header)-5) + "\x7f", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader, writer := net.Pipe()
			t.Cleanup(func() { reader.Close() })
			conn := &syslogConn{w: writer, stream: true}
			t.Cleanup(conn.Close)
			got := make(chan []byte, 1)
			go func() {
				line, _ := io.ReadAll(reader)
				got <- line
			}()
			err := conn.write([]byte(header+tc.body), "newline")
			conn.Close()
			line := <-got
			if tc.oversized {
				if err == nil || len(line) != 0 {
					t.Errorf("oversized line wrote %d bytes with error %v", len(line), err)
				}
			} else if err != nil || len(line) != max+1 || line[max] != '\n' {
				t.Errorf("maximum length line wrote %d bytes with error %v", len(line), err)
			}
		})
	}
}
