package encode

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/wazuh/catalogue"
)

// withDetails is an audit entry whose details are d, about a device (as
// audit entries are once they carry their references), so custom fields
// can fill the line.
func withDetails(d string) integrations.Event {
	ev := auditEvent(integrations.AuditEntry, "role_changed", true, true, nil)
	ev.Device = dev()
	a := ev.Data["audit"].(integrations.AuditData)
	a.Details = &d
	ev.Data["audit"] = a
	return ev
}

// fill is n custom fields of size bytes of unit each, by key f00, f01...
func fill(n, size int, unit string) map[string]any {
	m := map[string]any{}
	for i := 0; i < n; i++ {
		m[fmt.Sprintf("f%02d", i)] = strings.Repeat(unit, size/len(unit))
	}
	return m
}

func withFields(f map[string]any) Input {
	in := input()
	in.SendFields, in.Fields = true, f
	return in
}

// No value is longer than MaxValue bytes: one of MaxValue goes out whole,
// one byte more is cut on a character boundary and the event marked.
func TestValueCap(t *testing.T) {
	v := leaves(t, mustEncode(t, withDetails(strings.Repeat("x", MaxValue)), input()))
	if d := v["neodesk.audit.details"].(string); len(d) != MaxValue || v["neodesk.event.truncated"] != nil {
		t.Fatalf("details of %d bytes, truncated %v", len(d), v["neodesk.event.truncated"])
	}
	for _, unit := range []string{"x", "€", "😀", `"`} {
		d := strings.Repeat(unit, MaxValue/len(unit)+1)
		v := leaves(t, mustEncode(t, withDetails(d), input()))
		got := v["neodesk.audit.details"].(string)
		if len(got) > MaxValue || len(got) < MaxValue-8 || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") ||
			v["neodesk.event.truncated"] != "yes" {
			t.Errorf("%q: details of %d bytes, truncated %v", unit, len(got), v["neodesk.event.truncated"])
		}
	}
	// a custom field and an identifying text are capped too
	ev := producerEvents()[integrations.DeviceOnline]
	ev.Device.Name = strings.Repeat("n", 20000)
	v = leaves(t, mustEncode(t, ev, withFields(map[string]any{"customer": strings.Repeat("c", 20000)})))
	if len(v["neodesk.device.name"].(string)) > MaxValue || len(v["neodesk.device.fields.customer"].(string)) > MaxValue {
		t.Error("a value over the cap went out")
	}
	// a value that is never cut is refused
	ev = producerEvents()[integrations.DeviceOnline]
	ev.ID = strings.Repeat("i", MaxValue+1)
	_, err := Encode(ev, input())
	var fe *FinalError
	if !errors.As(err, &fe) || fe.Path != "neodesk.event.id" || OutcomeOf(err) != Final {
		t.Fatalf("huge id: %v", err)
	}
}

// The line limit in bytes: a line one byte under it goes out whole, one
// byte more is cut back to just under it and marked.
func TestSizeAtTheLimit(t *testing.T) {
	in := withFields(fill(7, 7900, "c"))
	base, err := Encode(withDetails("x"), in)
	if err != nil {
		t.Fatal(err)
	}
	n := catalogue.MaxLine - 1 - (len(base) - 1)
	if n <= 0 || n > MaxValue {
		t.Fatalf("the fixture needs %d bytes of details", n)
	}
	whole := mustEncode(t, withDetails(strings.Repeat("x", n)), in)
	if len(whole) != catalogue.MaxLine-1 {
		t.Fatalf("line of %d bytes, want %d", len(whole), catalogue.MaxLine-1)
	}
	if v := leaves(t, whole); v["neodesk.event.truncated"] != nil {
		t.Fatal("a line under the limit is marked truncated")
	}
	cut := mustEncode(t, withDetails(strings.Repeat("x", n+1)), in)
	v := leaves(t, cut)
	if len(cut) != catalogue.MaxLine-1 || v["neodesk.event.truncated"] != "yes" {
		t.Fatalf("line of %d bytes, truncated %v", len(cut), v["neodesk.event.truncated"])
	}
	d := v["neodesk.audit.details"].(string)
	if !strings.HasSuffix(d, "…") || len(d) >= n {
		t.Fatalf("details of %d bytes", len(d))
	}
	for i := 0; i < 7; i++ {
		if f := v[fmt.Sprintf("neodesk.device.fields.f%02d", i)]; f == nil || len(f.(string)) != 7900 {
			t.Fatalf("custom field f%02d was cut before the details", i)
		}
	}
	for _, p := range []string{"neodesk.audit.seq", "neodesk.audit.hash", "neodesk.audit.prev_hash", "neodesk.audit.action",
		"neodesk.actor.id", "neodesk.actor.name", "neodesk.actor.ip", "neodesk.target_user.id", "neodesk.event.time"} {
		if v[p] == nil {
			t.Errorf("%s did not survive", p)
		}
	}
}

// Text where escapes make the line longer than the text is cut on a
// character boundary to just under the limit.
func TestSizeCutsOnACharacterBoundary(t *testing.T) {
	for _, unit := range []string{"€", "😀", "ä", `"`, "\\", "x\n", "é\"", "a\x01"} {
		b := mustEncode(t, withDetails("d"), withFields(fill(9, 7990, unit)))
		if len(b) >= catalogue.MaxLine || len(b) < catalogue.MaxLine-12 {
			t.Errorf("%q: line of %d bytes", unit, len(b))
		}
		v := leaves(t, b)
		var cut int
		for p, x := range v {
			if s, ok := x.(string); ok && strings.HasPrefix(p, "neodesk.device.fields.") {
				if !utf8.ValidString(s) {
					t.Errorf("%q: %s cut inside a character", unit, p)
				}
				if strings.HasSuffix(s, "…") {
					cut++
				}
			}
		}
		if cut == 0 {
			t.Errorf("%q: no field was cut", unit)
		}
	}
}

// What gives way first: the event's message before the alert's message;
// both before the custom fields; and ids, names and links never go.
func TestSizeOrderOfWhatGivesWay(t *testing.T) {
	ev := producerEvents()[integrations.WorkflowAlert]
	ev.Device = dev()                                  // for the custom fields that fill the line
	ev.Data["message"] = strings.Repeat("m", MaxValue) // event.message and alert.message
	v := leaves(t, mustEncode(t, ev, withFields(fill(6, 7900, "c"))))
	msg, _ := v["neodesk.event.message"].(string)
	if am := v["neodesk.alert.message"].(string); len(am) != MaxValue {
		t.Fatalf("the alert's message was cut to %d while the event's message was left", len(am))
	}
	for i := 0; i < 6; i++ {
		if len(v[fmt.Sprintf("neodesk.device.fields.f%02d", i)].(string)) != 7900 {
			t.Fatalf("a custom field was cut before the messages")
		}
	}
	if !strings.HasSuffix(msg, "…") || len(msg) >= MaxValue {
		t.Fatalf("event message of %d bytes", len(msg))
	}

	// more custom fields: the event's message goes, the alert's is cut
	v = leaves(t, mustEncode(t, ev, withFields(fill(7, 7900, "c"))))
	if v["neodesk.event.message"] != nil {
		t.Errorf("event message survived next to a cut alert message")
	}
	if am := v["neodesk.alert.message"].(string); !strings.HasSuffix(am, "…") {
		t.Errorf("alert message not cut")
	}

	// identifying texts too long: everything that gives way goes first,
	// then they are cut, never left out
	ev = producerEvents()[integrations.DeviceOnline]
	long := strings.Repeat("n", MaxValue)
	ev.Device.Name, ev.Link, ev.OrganizationID, ev.Subject = long, long, long, long
	in := withFields(map[string]any{"site": "Berlin"})
	in.Server = Server{Name: long, URL: long, Version: long, Instance: long}
	in.Device.OS, in.OrgName = long, long
	v = leaves(t, mustEncode(t, ev, in))
	if v["neodesk.event.truncated"] != "yes" || v["neodesk.device.id"] != "123456789" {
		t.Fatalf("%v", v)
	}
	if v["neodesk.device.fields.site"] != nil || v["neodesk.event.subject"] != nil || v["neodesk.org.name"] != nil {
		t.Errorf("site %v, subject %v and org name %v survived the cut of identifying texts",
			v["neodesk.device.fields.site"], v["neodesk.event.subject"], v["neodesk.org.name"])
	}
	for _, p := range []string{"neodesk.device.name", "neodesk.link", "neodesk.org.id", "neodesk.server.name",
		"neodesk.server.url", "neodesk.server.version", "neodesk.server.instance", "neodesk.device.os"} {
		if s, _ := v[p].(string); len(s) < keepIdentifying {
			t.Errorf("%s left with %d bytes", p, len(s))
		}
	}
}

// A name that starts with white space is trimmed before it is cut, so
// the cut to its last 256 bytes under the line limit keeps its letters.
func TestTrimBeforeCut(t *testing.T) {
	ev := producerEvents()[integrations.DeviceOnline]
	long := strings.Repeat("n", MaxValue)
	ev.Link, ev.OrganizationID = long, long
	ev.Device.Name = strings.Repeat(" ", 3000) + "pc-" + strings.Repeat("n", 4000)
	in := input()
	in.Server = Server{Name: long, URL: long, Version: long, Instance: long}
	in.Device.OS, in.Device.OSVersion = long, long
	v := leaves(t, mustEncode(t, ev, in))
	got, _ := v["neodesk.device.name"].(string)
	if !strings.HasPrefix(got, "pc-") || len(got) > 4100 || v["neodesk.event.truncated"] != "yes" {
		t.Fatalf("name of %d bytes starts %q", len(got), got[:min(10, len(got))])
	}
}

// Custom fields: at most MaxCustomFields, the first by key, and the
// event is marked when some stayed out.
func TestCustomFieldCap(t *testing.T) {
	ev := producerEvents()[integrations.DeviceOnline]
	v := leaves(t, mustEncode(t, ev, withFields(fill(MaxCustomFields, 10, "c"))))
	if v["neodesk.event.truncated"] != nil {
		t.Fatal("marked truncated with exactly the cap")
	}
	f := fill(MaxCustomFields+20, 10, "c")
	f["a_first"] = "kept"
	v = leaves(t, mustEncode(t, ev, withFields(f)))
	n := 0
	for p := range v {
		if strings.HasPrefix(p, "neodesk.device.fields.") {
			n++
		}
	}
	if n != MaxCustomFields || v["neodesk.event.truncated"] != "yes" || v["neodesk.device.fields.a_first"] != "kept" ||
		v[fmt.Sprintf("neodesk.device.fields.f%02d", MaxCustomFields-1)] != nil {
		t.Fatalf("%d fields, truncated %v, a_first %v", n, v["neodesk.event.truncated"], v["neodesk.device.fields.a_first"])
	}
}
