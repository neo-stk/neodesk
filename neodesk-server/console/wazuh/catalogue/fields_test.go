package catalogue

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// The numbers of the field table are the fixed list of the plan (A1), the
// counts the A2 events added (left out when not known), the count of
// events the device audit file lost and the schema version; every other
// field is a string.
func TestOnlyTheFixedListIsNumbers(t *testing.T) {
	var numbers []string
	for _, f := range Fields() {
		if f.Type == Number {
			numbers = append(numbers, f.Path)
		}
	}
	sort.Strings(numbers)
	want := []string{"neodesk.audit.seq", "neodesk.event.lost", "neodesk.event.suppressed", "neodesk.file.count", "neodesk.file.size", "neodesk.schema",
		"neodesk.security.count", "neodesk.security.waiting_s", "neodesk.session.connections", "neodesk.session.duration_s", "neodesk.task.attempt", "neodesk.task.device_count", "neodesk.task.exit_code", "neodesk.task.skipped_count"}
	if strings.Join(numbers, " ") != strings.Join(want, " ") {
		t.Fatalf("numbers %v, want %v", numbers, want)
	}
}

func TestFieldTableIsWellFormed(t *testing.T) {
	paths := map[string]bool{}
	ecs := map[string]string{}
	blocks := map[string]bool{}
	for _, f := range Fields() {
		if paths[f.Path] {
			t.Errorf("%s twice", f.Path)
		}
		paths[f.Path] = true
		if f.Path != "integration" && !strings.HasPrefix(f.Path, "neodesk.") {
			t.Errorf("%s: outside the neodesk object", f.Path)
		}
		if f.Type != String && f.Type != Number {
			t.Errorf("%s: type %q", f.Path, f.Type)
		}
		if f.Time && f.Type != String {
			t.Errorf("%s: a time that is a number", f.Path)
		}
		if f.ECSWhen != "" && (f.ECS == "" || fieldByPath[strings.SplitN(f.ECSWhen, "=", 2)[0]] == nil) {
			t.Errorf("%s: ECSWhen %q without ECS or on an unknown field", f.Path, f.ECSWhen)
		}
		if f.Description == "" || !strings.HasSuffix(f.Description, ".") {
			t.Errorf("%s: description %q is not a sentence", f.Path, f.Description)
		}
		if f.ECS != "" {
			if other, dup := ecs[f.ECS]; dup {
				t.Errorf("%s and %s both map to ECS %s", other, f.Path, f.ECS)
			}
			ecs[f.ECS] = f.Path
		}
		if i := strings.LastIndex(f.Path, "."); i > 0 {
			blocks[f.Path[:i]] = true
		}
	}
	// A block is never a field itself, or one of them would be dropped by
	// the indexer for being an object where a value was seen.
	for b := range blocks {
		if paths[b] {
			t.Errorf("%s is a field and a block", b)
		}
	}
	// The blocks the plan names are all there.
	for _, b := range []string{"event", "server", "org", "actor", "device", "session", "target_user", "alert",
		"ticket", "audit", "task", "signin", "file"} {
		if !blocks["neodesk."+b] {
			t.Errorf("block %s missing", b)
		}
	}
	if !paths["neodesk.link"] {
		t.Error("neodesk.link missing")
	}
}

// good is an event that passes; each case below breaks one thing of it.
func good() map[string]any {
	return map[string]any{
		"integration": "neodesk",
		"neodesk": map[string]any{
			"schema": 1,
			"event": map[string]any{"id": "e1", "type": "session.ended", "category": "session", "action": "session_ended",
				"outcome": "success", "severity": "info", "time": "2026-12-05T10:15:00.123Z", "origin": "server", "source": "neodesk"},
			"device":  map[string]any{"id": "123456789", "fields": map[string]any{"customer": "Acme", "warranty_until": "2027-01-31"}},
			"session": map[string]any{"id": "s1", "unattended": "no", "duration_s": 754},
			"link":    "https://desk.example.com/devices?open=123456789",
		},
	}
}

func line(t *testing.T, ev map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func nd(ev map[string]any) map[string]any { return ev["neodesk"].(map[string]any) }

func TestCheck(t *testing.T) {
	if err := Check(line(t, good())); err != nil {
		t.Fatalf("good event refused: %v", err)
	}
	long := good()
	nd(long)["device"].(map[string]any)["fields"].(map[string]any)[strings.Repeat("k", 40)] = "x"
	if err := Check(line(t, long)); err != nil {
		t.Fatalf("custom field key of 40 bytes refused: %v", err)
	}
	cases := []struct {
		name  string
		spoil func(ev map[string]any)
		want  string
	}{
		{"unknown field", func(ev map[string]any) { nd(ev)["device"].(map[string]any)["colour"] = "red" },
			"neodesk.device.colour: not in the field table"},
		{"unknown block", func(ev map[string]any) { nd(ev)["printer"] = map[string]any{"id": "1"} },
			"neodesk.printer: not a block"},
		{"unknown top-level key", func(ev map[string]any) { ev["timestamp"] = "x" }, "timestamp: not in the field table"},
		{"number as a string", func(ev map[string]any) { nd(ev)["session"].(map[string]any)["duration_s"] = "754" },
			"neodesk.session.duration_s: a string where a number belongs"},
		{"string as a number", func(ev map[string]any) { nd(ev)["device"].(map[string]any)["id"] = 123456789 },
			"neodesk.device.id: a number where a string belongs"},
		{"fraction", func(ev map[string]any) { nd(ev)["session"].(map[string]any)["duration_s"] = 1.5 },
			"neodesk.session.duration_s: 1.5 is not a whole number"},
		{"true for yes", func(ev map[string]any) { nd(ev)["session"].(map[string]any)["unattended"] = true },
			"neodesk.session.unattended: true or false where a string belongs"},
		{"other word for yes", func(ev map[string]any) { nd(ev)["session"].(map[string]any)["unattended"] = "true" },
			`neodesk.session.unattended: "true" is not one of yes, no`},
		{"null", func(ev map[string]any) { nd(ev)["link"] = nil }, "neodesk.link: null where a string belongs"},
		{"list", func(ev map[string]any) { nd(ev)["link"] = []string{"a"} }, "neodesk.link: a list"},
		{"block as a value", func(ev map[string]any) { nd(ev)["device"] = "pc-01" },
			"neodesk.device: a value where a block belongs"},
		{"value as a block", func(ev map[string]any) { nd(ev)["link"] = map[string]any{"href": "x"} },
			"neodesk.link: an object where a value belongs"},
		{"schema 2", func(ev map[string]any) { nd(ev)["schema"] = 2 }, "neodesk.schema: 2 is not one of 1"},
		{"dotted key next to the nested field", func(ev map[string]any) { ev["neodesk.session.duration_s"] = 10 },
			`neodesk.session.duration_s: "neodesk.session.duration_s" is not a key`},
		{"dotted key inside a block", func(ev map[string]any) { nd(ev)["session.duration_s"] = 10 },
			`"session.duration_s" is not a key`},
		{"empty known block", func(ev map[string]any) { nd(ev)["org"] = map[string]any{} },
			"neodesk.org: empty block: leave it out"},
		{"empty unknown block", func(ev map[string]any) { nd(ev)["printer"] = map[string]any{} },
			"neodesk.printer: not a block"},
		{"custom field key of 41 bytes", func(ev map[string]any) {
			nd(ev)["device"].(map[string]any)["fields"].(map[string]any)[strings.Repeat("k", 41)] = "x"
		}, "neodesk.device.fields." + strings.Repeat("k", 41) + ": not in the field table"},
		{"time with a one-digit hour and a comma", func(ev map[string]any) {
			nd(ev)["event"].(map[string]any)["time"] = "2026-12-05T1:15:00,123Z"
		}, "is not a time like"},
		{"time without milliseconds", func(ev map[string]any) {
			nd(ev)["event"].(map[string]any)["time"] = "2026-12-05T10:15:00Z"
		}, "is not a time like"},
		{"time that doesn't exist", func(ev map[string]any) {
			nd(ev)["event"].(map[string]any)["time"] = "2026-13-05T10:15:00.123Z"
		}, "is not a time like"},
		{"missing required field", func(ev map[string]any) { delete(nd(ev)["event"].(map[string]any), "time") },
			"neodesk.event.time: missing"},
		{"missing schema", func(ev map[string]any) { delete(nd(ev), "schema") }, "neodesk.schema: missing"},
		{"other integration", func(ev map[string]any) { ev["integration"] = "github" },
			`integration: "github" is not one of neodesk`},
		{"time without zone", func(ev map[string]any) { nd(ev)["event"].(map[string]any)["time"] = "2026-12-05 10:15:00" },
			"is not a time like"},
		{"time not in UTC", func(ev map[string]any) {
			nd(ev)["event"].(map[string]any)["time"] = "2026-12-05T11:15:00.123+01:00"
		}, "is not a time like"},
		{"custom field key not a key", func(ev map[string]any) {
			nd(ev)["device"].(map[string]any)["fields"].(map[string]any)["Bad-Key"] = "x"
		}, `"Bad-Key" is not a key`},
		{"custom field as a number", func(ev map[string]any) {
			nd(ev)["device"].(map[string]any)["fields"].(map[string]any)["seats"] = 12
		}, "neodesk.device.fields.seats: a number where a string belongs"},
		{"line too long", func(ev map[string]any) {
			nd(ev)["event"].(map[string]any)["subject"] = strings.Repeat("x", MaxLine)
		}, "the limit is under 60000"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ev := good()
			c.spoil(ev)
			err := Check(line(t, ev))
			if err == nil {
				t.Fatal("passed")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q, want it to say %q", err, c.want)
			}
		})
	}
}

func TestCheckLineLimit(t *testing.T) {
	ev := good()
	base := len(line(t, ev))
	// A line of MaxLine-1 bytes passes, one of MaxLine bytes doesn't.
	nd(ev)["event"].(map[string]any)["subject"] = ""
	pad := MaxLine - 1 - len(line(t, ev))
	if pad <= 0 || base <= 0 {
		t.Fatal("bad padding")
	}
	nd(ev)["event"].(map[string]any)["subject"] = strings.Repeat("x", pad)
	if b := line(t, ev); len(b) != MaxLine-1 || Check(b) != nil {
		t.Fatalf("line of %d bytes: %v", len(b), Check(b))
	}
	nd(ev)["event"].(map[string]any)["subject"] = strings.Repeat("x", pad+1)
	if b := line(t, ev); len(b) != MaxLine || Check(b) == nil {
		t.Fatalf("line of %d bytes passed", len(b))
	}
}

func TestCheckRefusesWhatIsNotOneLine(t *testing.T) {
	ok := line(t, good())
	inner := strings.Replace(string(ok), `"duration_s":754`, `"duration_s":754,"duration_s":"x"`, 1)
	top := strings.Replace(string(ok), `{"integration":"neodesk",`, `{"integration":"neodesk","integration":"neodesk",`, 1)
	if inner == string(ok) || top == string(ok) {
		t.Fatal("test lines not built")
	}
	for want, b := range map[string]string{
		"neodesk.session.duration_s: written twice": inner,
		"integration: written twice":                top,
		"more after the object":                     string(ok) + "}",
	} {
		err := Check([]byte(b))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	if err := Check(append(append([]byte{}, ok...), ']')); err == nil {
		t.Error("a ] after the object passed")
	}
	for name, b := range map[string]string{
		"a byte that is not UTF-8":   strings.Replace(string(ok), `"id":"e1"`, "\"id\":\"e\xff1\"", 1),
		"a lone high surrogate":      strings.Replace(string(ok), `"id":"e1"`, `"id":"e\uD800"`, 1),
		"a lone low surrogate":       strings.Replace(string(ok), `"id":"e1"`, `"id":"e\udc00x"`, 1),
		"a short escape":             strings.Replace(string(ok), `"id":"e1"`, `"id":"e\u12"`, 1),
		"white space before":         " " + string(ok),
		"white space after":          string(ok) + " ",
		"a key written with escapes": strings.Replace(string(ok), `"integration":`, `"\u0069ntegration":`, 1),
		"-0":                         strings.Replace(string(ok), `"duration_s":754`, `"duration_s":-0`, 1),
	} {
		if b == string(ok) {
			t.Fatalf("%s: test line not built", name)
		}
		if err := Check([]byte(b)); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	pair := strings.Replace(string(ok), `"id":"e1"`, `"id":"e\ud83d\ude00 \"x\" \\u"`, 1)
	if err := Check([]byte(pair)); err != nil {
		t.Errorf("a surrogate pair and escaped quotes refused: %v", err)
	}
	for name, b := range map[string][]byte{
		"two lines":   append(append(append([]byte{}, ok...), '\n'), ok...),
		"two objects": append(append([]byte{}, ok...), ok...),
		"a list":      []byte(`[1,2]`),
		"not JSON":    []byte(`neodesk: hello`),
		"null":        []byte(`null`),
		"empty":       []byte(`{}`),
	} {
		if err := Check(b); err == nil {
			t.Errorf("%s passed", name)
		}
	}
}

func TestCompareFields(t *testing.T) {
	older := Fields()
	if p := CompareFields(older, Fields()); len(p) > 0 {
		t.Fatalf("the table against itself: %v", p)
	}
	newer := Fields()
	for i := range newer {
		switch newer[i].Path {
		case "neodesk.audit.seq":
			newer[i].Type = String
		case "neodesk.event.outcome":
			newer[i].Values = []string{"success", "failure"}
		case "neodesk.event.time":
			newer[i].Time = false
		}
	}
	newer = append(newer[:2], newer[3:]...) // neodesk.event.id gone
	got := strings.Join(CompareFields(older, newer), "\n")
	for _, want := range []string{"neodesk.audit.seq: type string, was number", `neodesk.event.outcome: value "unknown" no longer allowed`,
		"neodesk.event.time: time form changed", "neodesk.event.id: gone"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in %s", want, got)
		}
	}
	added := append(Fields(), Field{Path: "neodesk.event.new", Type: String, Description: "New."})
	if p := CompareFields(older, added); len(p) > 0 {
		t.Fatalf("an added field: %v", p)
	}
	breaking := map[string][]Field{
		"neodesk.device.fields.seats: type number, but custom device fields were string": append(Fields(),
			Field{Path: "neodesk.device.fields.seats", Type: Number, Description: "Seats."}),
		"neodesk.event.new: a new field can't be required": append(Fields(),
			Field{Path: "neodesk.event.new", Type: String, Required: true, Description: "New."}),
	}
	required := Fields()
	for i := range required {
		if required[i].Path == "neodesk.event.subject" {
			required[i].Required = true
		}
	}
	breaking["neodesk.event.subject: now required"] = required
	for want, newer := range breaking {
		if got := strings.Join(CompareFields(older, newer), "\n"); !strings.Contains(got, want) {
			t.Errorf("want %q, got %q", want, got)
		}
	}
}
