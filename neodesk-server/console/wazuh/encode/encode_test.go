package encode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

func mustEncode(t *testing.T, ev integrations.Event, in Input) []byte {
	t.Helper()
	b, err := Encode(ev, in)
	if err != nil {
		t.Fatalf("%s: %v", ev.Type, err)
	}
	if err := catalogue.Check(b); err != nil {
		t.Fatalf("%s: the line fails the check: %v\n%s", ev.Type, err, b)
	}
	return b
}

// leaves decodes a line to its values by dotted path.
func leaves(t *testing.T, b []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	out := map[string]any{}
	var walk func(prefix string, v map[string]any)
	walk = func(prefix string, v map[string]any) {
		for k, x := range v {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			if o, ok := x.(map[string]any); ok {
				walk(p, o)
			} else {
				out[p] = x
			}
		}
	}
	walk("", m)
	return out
}

// A new event type in integrations fails here until mappers has it, so
// a type can't reach the Wazuh target without its mapping.
func TestEveryTypeHasAMapping(t *testing.T) {
	events := producerEvents()
	for _, ty := range allTypes() {
		if _, ok := mappers[ty]; !ok {
			t.Errorf("event type %s has no entry in mappers (mappers.go)", ty)
		}
		if _, ok := events[ty]; !ok {
			t.Errorf("event type %s has no event in producerEvents (producers_test.go)", ty)
		}
	}
	for ty := range mappers {
		if !integrations.KnownType(ty) && ty != integrations.WebhookTest && ty != integrations.IntegrationHeartbeat {
			t.Errorf("mappers has %s, which integrations doesn't know", ty)
		}
	}
}

// The encoder refuses a type it has no mapping for, also when the
// catalogue knows it.
func TestTypeWithoutMappingIsRefused(t *testing.T) {
	ev := producerEvents()[integrations.DeviceOnline]
	saved := mappers[ev.Type]
	delete(mappers, ev.Type)
	defer func() { mappers[ev.Type] = saved }()
	if _, err := Encode(ev, input()); !errors.Is(err, ErrFinal) || !strings.Contains(err.Error(), "no mapping") {
		t.Fatalf("got %v", err)
	}
}

// Every producer's event, as the queue hands it out, makes a line that
// passes the check and reaches the catalogue rule of its type, or for an
// audit entry or sign-in the rule of its action.
func TestEveryEventReachesItsRule(t *testing.T) {
	for ty, ev := range producerEvents() {
		b := mustEncode(t, queued(t, ev), inputFor(ty))
		v := leaves(t, b)
		want, _ := catalogue.Lookup(catalogue.Event, string(ty))
		action := strings.ReplaceAll(string(ty), ".", "_")
		if ty == integrations.AuditEntry || strings.HasPrefix(string(ty), "signin.") {
			a := ev.Data["audit"].(integrations.AuditData).Action
			row, ok := catalogue.Lookup(catalogue.AuditAction, a)
			if !ok {
				t.Fatalf("%s: the test's action %s has no row", ty, a)
			}
			want, action = row, a
			if v["neodesk.audit.action"] != a {
				t.Errorf("%s: audit.action %v, want %s", ty, v["neodesk.audit.action"], a)
			}
		}
		if v["neodesk.event.type"] != string(ty) || v["neodesk.event.category"] != string(want.Category) || v["neodesk.event.action"] != action {
			t.Errorf("%s: type %v, category %v, action %v; want %s, %s, %s", ty, v["neodesk.event.type"],
				v["neodesk.event.category"], v["neodesk.event.action"], ty, want.Category, action)
		}
		got, err := catalogue.Reach(b)
		if err != nil {
			t.Fatalf("%s: %v", ty, err)
		}
		if got != want.Offset {
			r, _ := catalogue.RowAt(got)
			t.Errorf("%s: reaches rule %d (%s %s), want %d (%s %s)", ty, got, r.Kind, r.Key, want.Offset, want.Kind, want.Key)
		}
		if v["neodesk.event.source"] != "neodesk" || v["neodesk.event.origin"] != "server" {
			t.Errorf("%s: source %v, origin %v", ty, v["neodesk.event.source"], v["neodesk.event.origin"])
		}
	}
}

// An event straight from its producer and the same event read back from
// the queue give the same bytes, and so does every further run.
func TestSameEventSameBytes(t *testing.T) {
	for ty, ev := range producerEvents() {
		in := input()
		in.SendFields = true
		in.Fields = map[string]any{"zeta": "z", "customer": "Acme", "warranty_until": "2027-01-31", "rack": 4}
		direct := mustEncode(t, ev, in)
		for i := 0; i < 20; i++ {
			if again := mustEncode(t, queued(t, ev), in); !bytes.Equal(direct, again) {
				t.Fatalf("%s: run %d differs:\n%s\n%s", ty, i, direct, again)
			}
		}
	}
}

// The key order is the field table's: blocks and fields in the table's
// order, custom fields by key.
func TestKeysFollowTheFieldTable(t *testing.T) {
	in := input()
	in.SendFields = true
	in.Fields = map[string]any{"zeta": "z", "alpha": "a"}
	b := mustEncode(t, producerEvents()[integrations.SessionStarted], in)
	want := `{"integration":"neodesk","neodesk":{"schema":1,"event":{"id":"evt_0193a5b0-7e1c-7000-8000-000000000001",` +
		`"type":"session.started","category":"session","action":"session_started","outcome":"success","severity":"info",` +
		`"time":"2026-12-05T10:15:00.123Z","origin":"server","source":"neodesk","subject":"Remote session started"},` +
		`"server":{"name":"NeoDesk","url":"https://desk.example.com","version":"4.0.0","instance":"nd-1"},` +
		`"org":{"id":"3","name":"Acme"},"actor":{"name":"olga","kind":"account"},` +
		`"device":{"id":"123456789","name":"pc-01","os":"windows","link":"https://desk.example.com/devices?open=123456789",` +
		`"fields":{"alpha":"a","zeta":"z"}},` +
		`"session":{"id":"5501","kind":"remote","transport":"request_relay","relay":"central","unattended":"no","from_id":"987654321","from_name":"OPS-PC","from_ip":"198.51.100.7","recording_id":"rec-0193a5b0"},` +
		`"link":"https://desk.example.com/devices?open=123456789"}}`
	if string(b) != want {
		t.Fatalf("got\n%s\nwant\n%s", b, want)
	}
}

// What the encoder makes of a producer's event has the fields of the
// catalogue's sample of that type, and the sample has the fields the
// encoder makes: a difference is a bug in one of the two.
func TestLinesHaveTheSamplesFields(t *testing.T) {
	for ty, ev := range producerEvents() {
		row, _ := catalogue.Lookup(catalogue.Event, string(ty))
		if ty == integrations.AuditEntry || strings.HasPrefix(string(ty), "signin.") {
			a := ev.Data["audit"].(integrations.AuditData).Action
			row, _ = catalogue.Lookup(catalogue.AuditAction, a)
		}
		if row.Kind == catalogue.AuditAction {
			// the audit entry in the shape the row says its writes have
			d := ev.Data["audit"].(integrations.AuditData)
			ev = auditEvent(ty, d.Action, !row.Anonymous, row.About, nil)
			if s, ok := producerEvents()[ty].Data["signin"]; ok {
				ev.Data["signin"] = s
			}
		}
		sample := leaves(t, catalogue.Sample(row))
		got := leaves(t, mustEncode(t, queued(t, ev), inputFor(ty)))
		var missing, extra []string
		for p := range sample {
			if _, ok := got[p]; !ok {
				missing = append(missing, p)
			}
		}
		for p := range got {
			if _, ok := sample[p]; !ok {
				extra = append(extra, p)
			}
		}
		sort.Strings(missing)
		sort.Strings(extra)
		if len(missing)+len(extra) > 0 {
			t.Errorf("%s: the sample has %v that the line lacks, the line has %v that the sample lacks", ty, missing, extra)
		}
		for _, p := range []string{"neodesk.event.outcome", "neodesk.event.severity", "neodesk.event.category",
			"neodesk.event.action", "neodesk.event.type", "neodesk.audit.action"} {
			if got[p] != sample[p] {
				t.Errorf("%s: %s is %v, the sample says %v", ty, p, got[p], sample[p])
			}
		}
	}
}

// An action the catalogue doesn't know (a newer server, an older pack)
// still goes out, with its type's category, and reaches its type's rule.
func TestUnknownAuditActionGoesOut(t *testing.T) {
	for _, ty := range []integrations.Type{integrations.AuditEntry, integrations.SignInFailed} {
		ev := auditEvent(ty, "something_new_happened", true, false, &integrations.SignIn{Method: "password", Channel: "console"})
		b := mustEncode(t, ev, input())
		v := leaves(t, b)
		row, _ := catalogue.Lookup(catalogue.Event, string(ty))
		if v["neodesk.event.category"] != string(row.Category) || v["neodesk.event.action"] != "something_new_happened" ||
			v["neodesk.audit.action"] != "something_new_happened" {
			t.Errorf("%s: %v", ty, v)
		}
		if got, err := catalogue.Reach(b); err != nil || got != row.Offset {
			t.Errorf("%s: reaches %d (%v), want %d", ty, got, err, row.Offset)
		}
	}
	// a known action takes its own category, not its type's
	b := mustEncode(t, auditEvent(integrations.AuditEntry, "api_token_refused", true, false, nil), input())
	if v := leaves(t, b); v["neodesk.event.category"] != "security" || v["neodesk.event.outcome"] != "failure" {
		t.Errorf("api_token_refused: %v", v)
	}
}

// An action of the server events, as their feed sends it, has no place in
// the hash chain, reaches its own rule and has the sample's fields (#973).
func TestAServerEventReachesItsRule(t *testing.T) {
	user, details := int64(7), "actor=olga; target=node-1"
	ev := auditEvent(integrations.AuditEntry, "blocklist_add", true, false, nil)
	ev.Data["audit"] = integrations.AuditData{ID: 3, Log: integrations.ServerEventsLog, Action: "blocklist_add", Details: &details,
		CreatedAt: "2026-12-05T10:15:00.123000Z", UserID: &user, Username: "olga"}
	b := mustEncode(t, queued(t, ev), input())
	row, _ := catalogue.Lookup(catalogue.AuditAction, "blocklist_add")
	if got, err := catalogue.Reach(b); err != nil || got != row.Offset {
		t.Errorf("reaches %d (%v), want %d", got, err, row.Offset)
	}
	v, sample := leaves(t, b), leaves(t, catalogue.Sample(row))
	for p := range sample {
		if _, ok := v[p]; !ok {
			t.Errorf("the line lacks %s", p)
		}
	}
	for p := range v {
		if _, ok := sample[p]; !ok {
			t.Errorf("the sample lacks %s", p)
		}
	}
}

// A failed sign-in the server events feed sorted by its reason reaches the
// rule of its type, with that type's words: a wrong password and a wrong
// code count as failed sign-ins, a code asked for doesn't.
func TestAFailedSignInOfTheServerEventsReachesItsTypesRule(t *testing.T) {
	for ty, failed := range map[integrations.Type]bool{integrations.SignInFailed: true, integrations.SignInSecondFactorFailed: true,
		integrations.SignInSecondFactorRequired: false} {
		ev := auditEvent(ty, "auth_login_failed", false, true, &integrations.SignIn{Method: "password", Channel: "client"})
		ip, details := "198.51.100.7", "target=o***a"
		ev.Subject = "the type's words"
		ev.Data["audit"] = integrations.AuditData{ID: 3, Log: integrations.ServerEventsLog, Action: "auth_login_failed", Details: &details,
			IP: &ip, CreatedAt: "2026-12-05T10:15:00.123000Z"}
		b := mustEncode(t, queued(t, ev), input())
		row, _ := catalogue.Lookup(catalogue.Event, string(ty))
		if got, err := catalogue.Reach(b); err != nil || got != row.Offset {
			t.Errorf("%s: reaches %d (%v), want %d", ty, got, err, row.Offset)
		}
		if slices.Contains(row.Groups, "authentication_failed") != failed {
			t.Errorf("%s: groups %v", ty, row.Groups)
		}
		v := leaves(t, b)
		if v["neodesk.event.subject"] != "the type's words" || v["neodesk.event.severity"] != catalogue.Severity(row.Level) || v["neodesk.actor.ip"] != ip {
			t.Errorf("%s: %v", ty, v)
		}
	}
}

// A response action's end says how it went: a lock the device can't
// confirm is unknown, neither a failure nor a success.
func TestResponseActionsEndHasItsOutcome(t *testing.T) {
	for status, want := range map[string]string{"done": "success", "not_known": "unknown", "failed": "failure",
		"refused": "failure", "expired": "failure", "withdrawn": "success"} {
		ev := producerEvents()[integrations.AuditEntry]
		details := "Response action lock_screen on 900100001 ended; action=lock_screen; status=" + status + "; code=x"
		ev.Data["audit"] = integrations.AuditData{ID: 3, Seq: 3, Action: "device_response_finished", Details: &details,
			CreatedAt: "2026-12-05T10:15:00.123456Z"}
		if got := leaves(t, mustEncode(t, ev, input()))["neodesk.event.outcome"]; got != want {
			t.Errorf("status %s: outcome %v, want %s", status, got, want)
		}
	}
}

// Severity: the alert's own where the event has one, the rule's level
// otherwise; an acknowledgement stays at its level.
func TestSeverity(t *testing.T) {
	evs := producerEvents()
	sev := func(ev integrations.Event) any {
		return leaves(t, mustEncode(t, ev, input()))["neodesk.event.severity"]
	}
	raised := evs[integrations.AlertRaised]
	raised.Data = map[string]any{"rule_id": "3", "severity": "Critical", "message": "x"}
	if s := sev(raised); s != "critical" {
		t.Errorf("raised: %v", s)
	}
	raised.Data["severity"] = "dramatic"
	if s := sev(raised); s != "info" {
		t.Errorf("raised with an unknown severity: %v", s)
	}
	ack := evs[integrations.AlertAcknowledged]
	ack.Data["severity"] = "critical"
	if s, v := sev(ack), leaves(t, mustEncode(t, ack, input())); s != "info" || v["neodesk.alert.severity"] != "critical" {
		t.Errorf("acknowledged: %v, alert.severity %v", s, v["neodesk.alert.severity"])
	}
	sum := queued(t, evs[integrations.AlertSummary])
	sum.Data["alerts"] = []any{map[string]any{"severity": "warning"}, map[string]any{"severity": "critical"}, map[string]any{"severity": 3}}
	if s := sev(sum); s != "critical" {
		t.Errorf("summary: %v", s)
	}
	if s := sev(evs[integrations.SignInLockedOut]); s != "critical" {
		t.Errorf("locked out: %v", s)
	}
	wf := evs[integrations.WorkflowAlert]
	wf.Data["severity"] = "critical"
	if s := sev(wf); s != "critical" {
		t.Errorf("workflow alert: %v", s)
	}
}

func TestLoopIsRefused(t *testing.T) {
	ev := producerEvents()[integrations.AlertRaised]
	ev.Source = integrations.SourceWazuh
	b, err := Encode(queued(t, ev), input())
	var loop *LoopError
	if b != nil || !errors.As(err, &loop) || !errors.Is(err, ErrLoop) || loop.ID != ev.ID {
		t.Fatalf("got %s, %v", b, err)
	}
	ev.Source = "neodesk"
	mustEncode(t, ev, input())
	ev.Source = "elsewhere"
	if _, err := Encode(ev, input()); !errors.Is(err, ErrFinal) || errors.Is(err, ErrLoop) {
		t.Fatalf("unknown source: %v", err)
	}
}

func TestRefusals(t *testing.T) {
	evs := producerEvents()
	for name, change := range map[string]func(*integrations.Event){
		"no id":       func(e *integrations.Event) { e.ID = " " },
		"no time":     func(e *integrations.Event) { e.OccurredAt = integrations.Event{}.OccurredAt },
		"no type":     func(e *integrations.Event) { e.Type = "" },
		"newer type":  func(e *integrations.Event) { e.Type = "device.teleported" },
		"no action":   func(e *integrations.Event) { e.Data = map[string]any{"audit": map[string]any{"seq": 1}} },
		"action list": func(e *integrations.Event) { e.Data = map[string]any{"audit": map[string]any{"action": []any{"x"}}} },
	} {
		ev := evs[integrations.AuditEntry]
		change(&ev)
		b, err := Encode(ev, input())
		if b != nil || !errors.Is(err, ErrFinal) {
			t.Errorf("%s: %s, %v", name, b, err)
		}
	}
	if CheckFailures() != 0 {
		t.Fatalf("%d lines failed the check", CheckFailures())
	}
}

// Yes and no are strings, nothing empty goes out, unknown numbers are
// left out, numbers given as text become numbers.
func TestValues(t *testing.T) {
	ev := producerEvents()[integrations.SessionEnded]
	ev.Data = map[string]any{"session_id": "5501", "from_id": "", "from_name": "   ", "username": "olga",
		"unattended": true, "duration_seconds": "754", "kind": map[string]any{"x": 1}, "relay": []any{"a"}, "from_ip": 12}
	v := leaves(t, mustEncode(t, ev, input()))
	if v["neodesk.session.unattended"] != "yes" || v["neodesk.session.duration_s"] != json.Number("754") ||
		v["neodesk.session.from_ip"] != "12" {
		t.Errorf("%v", v)
	}
	for _, p := range []string{"neodesk.session.from_id", "neodesk.session.from_name", "neodesk.session.kind", "neodesk.session.relay"} {
		if _, ok := v[p]; ok {
			t.Errorf("%s went out: %v", p, v[p])
		}
	}
	for _, bad := range []any{7.5, -3, "1.5", "9007199254740993", json.Number("1.0000000000000001")} {
		ev.Data = map[string]any{"session_id": "5501", "duration_seconds": bad}
		_, err := Encode(ev, input())
		var fe *FinalError
		if !errors.As(err, &fe) || fe.Path != "neodesk.session.duration_s" || OutcomeOf(err) != Final {
			t.Errorf("duration %v: %v", bad, err)
		}
	}
	for _, bad := range []any{"unknown", "x", nil, false, map[string]any{}} {
		ev.Data = map[string]any{"session_id": "5501", "duration_seconds": bad, "unattended": bad}
		v := leaves(t, mustEncode(t, ev, input()))
		if _, ok := v["neodesk.session.duration_s"]; ok {
			t.Errorf("duration %v went out as %v", bad, v["neodesk.session.duration_s"])
		}
		if u, ok := v["neodesk.session.unattended"]; ok && bad != false {
			t.Errorf("unattended %v went out as %v", bad, u)
		}
	}
	// no organization: no org block, and no empty block anywhere
	ev = producerEvents()[integrations.DeviceDeleted]
	b := mustEncode(t, ev, Input{})
	if strings.Contains(string(b), `"org"`) || strings.Contains(string(b), `"server":`) || strings.Contains(string(b), "{}") {
		t.Errorf("%s", b)
	}
}

// Control characters the agent or Wazuh trips on are replaced; line
// feeds and tabs stay, escaped, so the line stays one line.
func TestControlBytes(t *testing.T) {
	ev := producerEvents()[integrations.ChatWaiting]
	ev.Subject = "a\x00b\x1bc\x7fd\u0085e\r"
	ev.Data = map[string]any{"message": "line one\nline two\tend\xff\xfe"}
	b := mustEncode(t, ev, input())
	v := leaves(t, b)
	if v["neodesk.event.subject"] != "a b c d e" {
		t.Errorf("subject %q", v["neodesk.event.subject"])
	}
	if v["neodesk.event.message"] != "line one\nline two\tend��" {
		t.Errorf("message %q", v["neodesk.event.message"])
	}
	if bytes.ContainsAny(b, "\x00\r\n\x1b") || bytes.Contains(b, []byte(`\u0000`)) {
		t.Errorf("raw control bytes or a NUL escape in %q", b)
	}
}

// Custom device fields go out only when the target switches them on, as
// strings, with keys of the catalogue's form.
func TestCustomFields(t *testing.T) {
	ev := producerEvents()[integrations.DeviceOnline]
	in := input()
	in.Fields = map[string]any{"customer": "Acme", "rack": 4, "insured": true, "warranty": 2.5,
		"Bad": "x", "with.dot": "x", "9lives": "x", strings.Repeat("k", 41): "x", "tags": []any{"a"}, "nested": map[string]any{"a": 1},
		"blank": "", "nothing": nil}
	v := leaves(t, mustEncode(t, ev, in))
	for p := range v {
		if strings.HasPrefix(p, "neodesk.device.fields.") {
			t.Errorf("fields switched off, but %s went out", p)
		}
	}
	in.SendFields = true
	v = leaves(t, mustEncode(t, ev, in))
	var got []string
	for p, x := range v {
		if k, ok := strings.CutPrefix(p, "neodesk.device.fields."); ok {
			got = append(got, fmt.Sprintf("%s=%v", k, x))
		}
	}
	sort.Strings(got)
	if want := "customer=Acme insured=yes rack=4 warranty=2.5"; strings.Join(got, " ") != want {
		t.Errorf("got %v, want %s", got, want)
	}
	// an event without a device carries no fields
	b := mustEncode(t, producerEvents()[integrations.WorkflowMessage], in)
	if strings.Contains(string(b), `"fields"`) {
		t.Errorf("%s", b)
	}
}

// Who acted: an account only where the producer names one.
func TestActorKinds(t *testing.T) {
	evs := producerEvents()
	actor := func(ev integrations.Event) (any, any) {
		v := leaves(t, mustEncode(t, queued(t, ev), input()))
		return v["neodesk.actor.kind"], v["neodesk.actor.name"]
	}
	wf := evs[integrations.WorkflowMessage]
	if k, n := actor(wf); k != "account" || n != "olga" {
		t.Errorf("manual run: %v %v", k, n)
	}
	wf.Data["started_by"] = "schedule:olga"
	if k, n := actor(wf); k != "schedule" || n != "olga" {
		t.Errorf("scheduled run: %v %v", k, n)
	}
	s := evs[integrations.SessionStarted]
	s.Data["username"] = "web_remote"
	if k, n := actor(s); k != "system" || n != "web_remote" {
		t.Errorf("Web Remote session: %v %v", k, n)
	}
	// a join request's address is the requester's, not a known device's
	v := leaves(t, mustEncode(t, evs[integrations.JoinRequested], inputFor(integrations.JoinRequested)))
	if v["neodesk.actor.kind"] != "device" || v["neodesk.actor.ip"] != "203.0.113.20" || v["neodesk.device.ip"] != nil {
		t.Errorf("join request: %v", v)
	}
}

// device.name comes from the inventory only: not from a help request's
// host name, not from the name quick support's app gives itself.
func TestDeviceNameFromTheInventory(t *testing.T) {
	evs := producerEvents()
	hr := evs[integrations.HelpRequestOpened]
	hr.Device = &integrations.Device{ID: "123456789"}
	hr.Data["hostname"] = "my-own-name"
	in := input()
	if v := leaves(t, mustEncode(t, hr, in)); v["neodesk.device.name"] != nil {
		t.Errorf("help request's host name went out as device.name: %v", v["neodesk.device.name"])
	}
	in.Device.Name = "pc-01"
	if v := leaves(t, mustEncode(t, hr, in)); v["neodesk.device.name"] != "pc-01" {
		t.Errorf("inventory name: %v", v["neodesk.device.name"])
	}
	qs := evs[integrations.QuickSupportFeedback]
	qs.Device = &integrations.Device{ID: "123456789", Name: "what-the-app-says"}
	if v := leaves(t, mustEncode(t, qs, input())); v["neodesk.device.name"] != nil {
		t.Errorf("quick support's own name went out: %v", v["neodesk.device.name"])
	}
	if v := leaves(t, mustEncode(t, qs, in)); v["neodesk.device.name"] != "pc-01" {
		t.Errorf("quick support with an inventory name: %v", v["neodesk.device.name"])
	}
}

// Numbers go out exactly or the event is refused: never a changed number.
func TestNumbersAreExact(t *testing.T) {
	body := func(seq string) integrations.Event {
		b := []byte(`{"id":"evt_1","type":"audit.entry","occurred_at":"2026-12-05T10:15:00.123Z",` +
			`"data":{"audit":{"action":"role_changed","seq":` + seq + `,"user_id":7}}}`)
		var ev integrations.Event
		if err := json.Unmarshal(b, &ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}
	v := leaves(t, mustEncode(t, body("9007199254740992"), input()))
	if v["neodesk.audit.seq"] != json.Number("9007199254740992") {
		t.Errorf("2^53: %v", v["neodesk.audit.seq"])
	}
	for _, bad := range []string{"9007199254740993", "-1", "0", "1.5", "1.0000000000000001", `"abc"`, "true", "1e3"} {
		_, err := Encode(body(bad), input())
		var fe *FinalError
		if !errors.As(err, &fe) || fe.Path != "neodesk.audit.seq" || OutcomeOf(err) != Final || fe.ID != "evt_1" {
			t.Errorf("seq %s: %v", bad, err)
		}
	}
	ev := body("5")
	ev.Data = map[string]any{"audit": map[string]any{"action": "role_changed", "seq": 5, "user_id": json.Number("7.5")}}
	if _, err := Encode(ev, input()); OutcomeOf(err) != Final || !strings.Contains(err.Error(), "neodesk.actor.id") {
		t.Errorf("user id 7.5: %v", err)
	}
	// an id beyond 2^53 keeps its digits: it is a string in the line
	ev = body(`5,"target_user_id":12345678901234567890`)
	if v := leaves(t, mustEncode(t, ev, input())); v["neodesk.target_user.id"] != "12345678901234567890" {
		t.Errorf("big id %v", v["neodesk.target_user.id"])
	}
}

func TestOutcomeOf(t *testing.T) {
	for _, c := range []struct {
		err  error
		want Outcome
	}{
		{&LoopError{ID: "e"}, Skip},
		{fmt.Errorf("wrapped: %w", &LoopError{ID: "e"}), Skip},
		{final("e", "neodesk.audit.seq", "bad"), Final},
		{&LineError{Index: 3, Err: ErrNotOneLine}, Final},
		{ErrFull, Retry},
		{errors.New("disk on fire"), Retry},
	} {
		if got := OutcomeOf(c.err); got != c.want {
			t.Errorf("%v: %v, want %v", c.err, got, c.want)
		}
	}
	// the encoder's own bug is final and says so
	fe := final("e", "neodesk.x", "y")
	fe.ownBug = true
	if !errors.Is(fe, ErrOwnBug) || OutcomeOf(fe) != Final {
		t.Error("own bug")
	}
}
