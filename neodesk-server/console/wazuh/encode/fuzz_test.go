package encode

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"math/rand"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/wazuh/catalogue"
)

// junk makes values of every shape the data of an event could hold by
// mistake: wrong types, nested objects and lists, huge text, bytes that
// are not UTF-8, control bytes, numbers as text and text as numbers.
type junk struct{ r *rand.Rand }

var junkStrings = []string{"", " ", "yes", "no", "unknown", "754", "-0", "1e3", "12.5", "true", "null",
	"\x00", "\x1b[31m", "a\r\nb", "\xff\xfe", "\xed\xa0\x80", "😀", "€uro", `"quoted"`, `back\slash`,
	"role_changed", "signin.failed", "neodesk", "wazuh", " ", "\u0085", "<script>"}

func (j junk) str() string {
	switch j.r.Intn(6) {
	case 0:
		return strings.Repeat(junkStrings[j.r.Intn(len(junkStrings))], 1+j.r.Intn(4000))
	case 1:
		b := make([]byte, j.r.Intn(64))
		j.r.Read(b)
		return string(b)
	}
	return junkStrings[j.r.Intn(len(junkStrings))]
}

func (j junk) value(depth int) any {
	switch n := j.r.Intn(12); {
	case n < 4:
		return j.str()
	case n == 4:
		return j.r.Int63() - j.r.Int63()
	case n == 5:
		return []float64{0.5, -1, 1e300, math.MaxInt64, -0.0, 754}[j.r.Intn(6)]
	case n == 6:
		return j.r.Intn(2) == 0
	case n == 7:
		return nil
	case n == 8 && depth < 3:
		l := make([]any, j.r.Intn(4))
		for i := range l {
			l[i] = j.value(depth + 1)
		}
		return l
	case n >= 9 && depth < 3:
		return j.object(depth + 1)
	}
	return json.Number([]string{"1", "1.5", "-7", "99999999999999999999"}[j.r.Intn(4)])
}

// keys the producers use, and keys no producer has
var junkKeys = []string{"audit", "signin", "action", "seq", "hash", "prev_hash", "details", "user_id", "username",
	"target_user_id", "target_username", "ip_address", "method", "second_factor", "channel", "session_id", "from_id",
	"from_name", "from_ip", "transport", "kind", "relay", "unattended", "duration_seconds", "recording_id", "reason",
	"rule_id", "rule_name", "severity", "message", "alert_id", "acknowledged_by", "alerts", "text", "source", "ip",
	"hostname", "status", "handled_by", "id", "title", "previous_status", "priority", "origin", "changed", "comment",
	"body", "internal", "helper_name", "answers", "value", "started_by", "sent_by", "with.dot", "UPPER", "", "\x00"}

func (j junk) object(depth int) map[string]any {
	m := map[string]any{}
	for i := j.r.Intn(8); i > 0; i-- {
		m[junkKeys[j.r.Intn(len(junkKeys))]] = j.value(depth)
	}
	return m
}

// event is a random event of a random type with junk everywhere.
func (j junk) event() (integrations.Event, Input) {
	types := allTypes()
	ev := producerEvents()[types[j.r.Intn(len(types))]]
	if j.r.Intn(3) > 0 {
		ev.Data = j.object(0)
		if j.r.Intn(2) == 0 {
			ev.Data["audit"] = j.object(1)
			ev.Data["audit"].(map[string]any)["action"] = j.str()
		}
	}
	if j.r.Intn(4) == 0 {
		ev.Subject, ev.Link, ev.OrganizationID = j.str(), j.str(), j.str()
	}
	if j.r.Intn(4) == 0 {
		// one long text past the limit, where the producers put long texts
		unit := junkStrings[1+j.r.Intn(len(junkStrings)-1)]
		big := strings.Repeat(unit, 1+(50000+j.r.Intn(40000))/len(unit))
		if ev.Data == nil {
			ev.Data = map[string]any{}
		}
		if a, ok := ev.Data["audit"].(map[string]any); ok {
			a["details"] = big
		}
		ev.Data["message"], ev.Data["text"] = big, big
	}
	if j.r.Intn(4) == 0 {
		ev.Device = &integrations.Device{ID: j.str(), Name: j.str()}
	}
	in := input()
	if j.r.Intn(2) == 0 {
		in.Server.Name, in.OrgName, in.Device.OS, in.Device.WazuhAgentID = j.str(), j.str(), j.str(), j.str()
	}
	in.SendFields = j.r.Intn(2) == 0
	in.Fields = j.object(1)
	for i := j.r.Intn(40); i > 0; i-- {
		in.Fields["f"+string(rune('a'+j.r.Intn(26)))+junkStrings[j.r.Intn(4)]] = j.value(2)
	}
	return ev, in
}

// encodeJunk encodes one random event and fails the test for a panic, a
// line that fails the check or an error that isn't a refusal.
func encodeJunk(t *testing.T, ev integrations.Event, in Input) []byte {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic on %s: %v", ev.Type, r)
		}
	}()
	b, err := Encode(ev, in)
	if err != nil {
		var loop *LoopError
		if !errors.Is(err, ErrFinal) && !errors.As(err, &loop) {
			t.Fatalf("%s: %v", ev.Type, err)
		}
		return nil
	}
	if err := catalogue.Check(b); err != nil {
		t.Fatalf("%s: line fails the check: %v", ev.Type, err)
	}
	if again, _ := Encode(ev, in); !bytes.Equal(b, again) {
		t.Fatalf("%s: two runs differ", ev.Type)
	}
	return b
}

func TestJunkNeverMakesABadLine(t *testing.T) {
	j := junk{rand.New(rand.NewSource(1))}
	runs, lines, cut := 400, 0, 0
	if testing.Short() || raceOn {
		runs = 100
	}
	for i := 0; i < runs; i++ {
		ev, in := j.event()
		if b := encodeJunk(t, ev, in); b != nil {
			lines++
			if bytes.Contains(b, []byte(`"truncated":"yes"`)) {
				cut++
			}
		}
		if _, err := Encode(queued(t, ev), in); err != nil && !errors.Is(err, ErrFinal) {
			t.Fatalf("queued %s: %v", ev.Type, err)
		}
	}
	if lines < runs/3 || cut < runs/20 {
		t.Fatalf("only %d of %d junk events made a line, %d of them cut: the test proves little", lines, runs, cut)
	}
	if CheckFailures() != 0 {
		t.Fatalf("%d lines failed the check", CheckFailures())
	}
}

// FuzzEncode feeds arbitrary JSON as an event's data, and arbitrary
// text as its subject and a custom field.
func FuzzEncode(f *testing.F) {
	f.Add(uint8(0), `{"audit":{"action":"role_changed","seq":"5","details":"x"}}`, "subject", "value")
	f.Add(uint8(13), `{"session_id":5501,"unattended":"unknown","duration_seconds":-1}`, "\x00", "\xff")
	f.Add(uint8(20), `{"audit":{"action":["x"]},"signin":"password"}`, "", "")
	f.Add(uint8(2), `{"alerts":[{"severity":{}},null,"x"],"text":1e400}`, strings.Repeat("€", 30000), "a\nb")
	types := allTypes()
	f.Fuzz(func(t *testing.T, ti uint8, data, subject, field string) {
		ev := producerEvents()[types[int(ti)%len(types)]]
		var m map[string]any
		dec := json.NewDecoder(strings.NewReader(data))
		dec.UseNumber()
		if dec.Decode(&m) == nil {
			ev.Data = m
		} else {
			ev.Data = map[string]any{"message": data, "audit": map[string]any{"action": data}}
		}
		ev.Subject = subject
		in := input()
		in.SendFields = true
		in.Fields = map[string]any{"customer": field, field: subject}
		encodeJunk(t, ev, in)
	})
}

// Every field has one JSON type in every line, the field table's: a
// value of another type would make Wazuh's indexer drop the document.
func TestOneTypePerField(t *testing.T) {
	types := map[string]catalogue.FieldType{}
	for _, f := range catalogue.Fields() {
		types[f.Path] = f.Type
	}
	var all [][]byte
	for ty, ev := range producerEvents() {
		in := inputFor(ty)
		in.SendFields = true
		in.Fields = map[string]any{"rack": 4, "insured": false, "customer": "Acme"}
		all = append(all, mustEncode(t, ev, in))
	}
	j := junk{rand.New(rand.NewSource(2))}
	runs := 300
	if testing.Short() || raceOn {
		runs = 60
	}
	for i := 0; i < runs; i++ {
		ev, in := j.event()
		if b := encodeJunk(t, ev, in); b != nil {
			all = append(all, b)
		}
	}
	seen := map[string]string{}
	for _, b := range all {
		for p, v := range leaves(t, b) {
			kind := "string"
			if _, ok := v.(json.Number); ok {
				kind = "number"
			} else if _, ok := v.(string); !ok {
				t.Fatalf("%s is %T", p, v)
			}
			want := types[p]
			if strings.HasPrefix(p, "neodesk.device.fields.") {
				want = types[catalogue.FieldsWildcard]
			}
			if kind != string(want) {
				t.Errorf("%s is a %s, the field table says %s", p, kind, want)
			}
			if k, ok := seen[p]; ok && k != kind {
				t.Errorf("%s is a %s in one line and a %s in another", p, k, kind)
			}
			seen[p] = kind
		}
	}
	if len(seen) < 60 {
		t.Fatalf("only %d fields seen", len(seen))
	}
}
