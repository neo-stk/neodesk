package pack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

// NoRule is the offset of a vector that must reach none of the pack's
// rules.
const NoRule = -1

// The cases of the vectors.
const (
	CaseRow      = "row"        // a catalogue row's sample
	CaseNearMiss = "near_miss"  // a key changed by one byte or its case: the parent's rule
	CaseRegex    = "regex"      // a value with regex characters: the parent's rule
	CaseNoAction = "no_action"  // an audit entry or sign-in without an action: its type's rule
	CaseNoType   = "no_type"    // an event without event.type: the root rule only
	CaseForeign  = "foreign"    // another integration's event: none of the pack's rules
	CaseTag      = "syslog_tag" // a syslog program name other than neodesk, or with a pid
	CaseNUL      = "nul"        // a value with a NUL in it, which Wazuh's decoder cuts there
	CaseForged   = "forged"     // a device line that didn't come from the device audit file: its category's rule
)

// The ways a vector is sent: as the JSON line, and in an RFC 3164 frame.
const (
	ModeJSON   = "json"
	ModeSyslog = "syslog"
)

// Vector is one test event and the rule Wazuh must raise for it. The
// compliance and MITRE fields are named as in Wazuh's alerts.
type Vector struct {
	Name string `json:"name"`
	Case string `json:"case"`
	// Offset is the rule's offset from the base, NoRule for none of the
	// pack's rules.
	Offset    int      `json:"offset"`
	Level     int      `json:"level"`
	Groups    []string `json:"groups"`
	PCIDSS    []string `json:"pci_dss,omitempty"`
	GDPR      []string `json:"gdpr,omitempty"`
	HIPAA     []string `json:"hipaa,omitempty"`
	NIST80053 []string `json:"nist_800_53,omitempty"`
	TSC       []string `json:"tsc,omitempty"`
	MITRE     []string `json:"mitre,omitempty"`
	// Modes are the ways the vector is sent; empty for both.
	Modes []string `json:"modes,omitempty"`
	// Program is the program name of the syslog frame; empty for neodesk.
	Program string `json:"program,omitempty"`
	// AnyDecoder: the decoder that takes the line is not checked, for a
	// line no decoder of the pack is meant to take.
	AnyDecoder bool `json:"any_decoder,omitempty"`
	// Location is where the line comes from when sent as JSON, when not
	// NeoDesk's own event file: the device audit file for a line of it.
	Location string `json:"location,omitempty"`
	// Decoder is the decoder that takes the line sent as JSON when it is
	// not Wazuh's JSON decoder: neodesk-device for a line of a device
	// audit file. In a syslog frame the pack's decoder neodesk takes
	// every line.
	Decoder string `json:"decoder,omitempty"`
	// Event is the line to send, JSON without the newline.
	Event string `json:"event"`
}

// expect fills what a vector expects from the rule it must reach.
func expect(v Vector, r rule) Vector {
	v.Offset, v.Level = r.offset, r.level
	v.Groups = append([]string(nil), r.groups...)
	c := r.compliance
	v.PCIDSS, v.GDPR, v.HIPAA, v.NIST80053, v.TSC = c.PCIDSS, c.GDPR, c.HIPAA, c.NIST80053, c.TSC
	v.MITRE = r.mitre
	return v
}

// rulesByOffset finds the rule at an offset; what names the user in the
// error of an offset without one.
func rulesByOffset(rules []rule, what string) func(offset int) (rule, error) {
	byOffset := map[int]rule{}
	for _, r := range rules {
		byOffset[r.offset] = r
	}
	return func(offset int) (rule, error) {
		r, ok := byOffset[offset]
		if !ok {
			return rule{}, fmt.Errorf("%s: no rule at offset %d", what, offset)
		}
		return r, nil
	}
}

// buildVectors makes the vectors from the catalogue and the rules.
func buildVectors(rules []rule) ([]Vector, error) {
	at := rulesByOffset(rules, "vectors")
	var out []Vector

	// The catalogue's own vectors: each row's sample reaches its rule.
	// The rows of audit.entry and the signin.* types carry an action the
	// pack has no rule for, so they are the fallbacks.
	for _, cv := range catalogue.Vectors() {
		r, err := at(cv.Offset)
		if err != nil {
			return nil, err
		}
		if r.level != cv.Level || strings.Join(r.groups, ",") != strings.Join(cv.Groups, ",") {
			return nil, fmt.Errorf("vectors: %s %s expects level %d and groups %v, its rule has %d and %v",
				cv.Kind, cv.Key, cv.Level, cv.Groups, r.level, r.groups)
		}
		out = append(out, expect(Vector{Name: string(cv.Kind) + " " + cv.Key, Case: CaseRow, Event: string(cv.Event)}, r))
	}

	rows := catalogue.Rows()
	keys := map[catalogue.Kind]map[string]bool{catalogue.Event: {}, catalogue.AuditAction: {}}
	for _, r := range rows {
		keys[r.Kind][r.Key] = true
	}
	categoryRule := map[catalogue.Category]int{}
	for _, c := range catalogue.Categories() {
		categoryRule[c.Category] = c.Offset
	}

	// Near misses: a key one byte short, one byte longer, with the case
	// of its first letter flipped, a dot as another character. None is a
	// key of the catalogue, so each must fall back to the rule above the
	// row's own: the category rule for an event type, the type's rule for
	// an audit action.
	for _, row := range rows {
		if row.Parent == catalogue.NoParent {
			continue
		}
		field, fallback := "neodesk.audit.action", row.Parent
		if row.Kind == catalogue.Event {
			field, fallback = "neodesk.event.type", categoryRule[row.Category]
		}
		r, err := at(fallback)
		if err != nil {
			return nil, err
		}
		for _, variant := range nearMisses(row.Key) {
			if keys[row.Kind][variant] {
				continue
			}
			ev, err := withField(catalogue.Sample(row), field, variant)
			if err != nil {
				return nil, err
			}
			out = append(out, expect(Vector{Name: fmt.Sprintf("%s %s as %q", row.Kind, row.Key, variant),
				Case: CaseNearMiss, Event: ev}, r))
		}
	}

	// Values with regex characters, on the first audit action of
	// audit.entry, the first of a sign-in type and the first event type of
	// a category: an unescaped pattern would let them through to the
	// row's rule.
	picked := map[string]bool{}
	for _, row := range rows {
		var field string
		var fallback int
		var group string
		switch {
		case row.Parent == catalogue.NoParent:
			continue
		case row.Kind == catalogue.AuditAction && row.Type == "audit.entry":
			group, field, fallback = "audit.entry", "neodesk.audit.action", row.Parent
		case row.Kind == catalogue.AuditAction:
			group, field, fallback = "signin", "neodesk.audit.action", row.Parent
		case row.Key != "audit.entry":
			group, field, fallback = "event", "neodesk.event.type", categoryRule[row.Category]
		default:
			continue
		}
		if picked[group] {
			continue
		}
		picked[group] = true
		r, err := at(fallback)
		if err != nil {
			return nil, err
		}
		for _, value := range regexValues(row.Key) {
			ev, err := withField(catalogue.Sample(row), field, value)
			if err != nil {
				return nil, err
			}
			out = append(out, expect(Vector{Name: fmt.Sprintf("%s %s as %q", row.Kind, row.Key, value),
				Case: CaseRegex, Event: ev}, r))
		}
	}

	// An audit entry and a sign-in without an action reach their type's
	// rule; an event without a type only the root rule (the category
	// rules' negated type match fails on a missing field); another
	// integration's event none of the pack's rules.
	for _, typ := range []string{"audit.entry", "signin.failed"} {
		row, ok := catalogue.Lookup(catalogue.Event, typ)
		if !ok {
			return nil, fmt.Errorf("vectors: no row for %s", typ)
		}
		r, err := at(row.Offset)
		if err != nil {
			return nil, err
		}
		ev, err := withField(catalogue.Sample(row), "neodesk.audit.action", "")
		if err != nil {
			return nil, err
		}
		out = append(out, expect(Vector{Name: "event " + typ + " without an action", Case: CaseNoAction, Event: ev}, r))
	}
	root, err := at(catalogue.RootOffset)
	if err != nil {
		return nil, err
	}
	for _, row := range []catalogue.Row{firstOf(rows, catalogue.Event), firstOf(rows, catalogue.AuditAction)} {
		ev, err := withField(catalogue.Sample(row), "neodesk.event.type", "")
		if err != nil {
			return nil, err
		}
		out = append(out, expect(Vector{Name: fmt.Sprintf("%s %s without a type", row.Kind, row.Key), Case: CaseNoType, Event: ev}, root))
		ev, err = withField(catalogue.Sample(row), "integration", "github")
		if err != nil {
			return nil, err
		}
		out = append(out, Vector{Name: fmt.Sprintf("%s %s from another integration", row.Kind, row.Key), Case: CaseForeign,
			Offset: NoRule, Groups: []string{}, Event: ev})
	}

	// The syslog program name: the pack's decoder takes neodesk with a
	// pid, as the pre-decoder drops it, and not NeoDesk, which Wazuh's
	// default matcher would take.
	audit := firstOf(rows, catalogue.AuditAction)
	r, err := at(audit.Offset)
	if err != nil {
		return nil, err
	}
	sample := string(catalogue.Sample(audit))
	out = append(out, expect(Vector{Name: fmt.Sprintf("%s %s from program neodesk[47]", audit.Kind, audit.Key), Case: CaseTag,
		Modes: []string{ModeSyslog}, Program: "neodesk[47]", Event: sample}, r))
	out = append(out, Vector{Name: fmt.Sprintf("%s %s from program NeoDesk", audit.Kind, audit.Key), Case: CaseTag,
		Offset: NoRule, Groups: []string{}, Modes: []string{ModeSyslog}, Program: "NeoDesk", AnyDecoder: true, Event: sample})

	// A NUL in a value: Wazuh's JSON decoder keeps the part before it, so
	// the action reaches its exact rule. NeoDesk never sends one (the
	// field table refuses control bytes); the vector notices when Wazuh
	// changes how it reads one.
	ev, err := withField(catalogue.Sample(audit), "neodesk.audit.action", audit.Key+"\x00tail")
	if err != nil {
		return nil, err
	}
	out = append(out, expect(Vector{Name: fmt.Sprintf("%s %s with a NUL and more after it", audit.Kind, audit.Key), Case: CaseNUL,
		Event: ev}, r))

	// A device line that didn't come from the device audit file reaches
	// its category's rule and no device row: a local user can send one
	// to syslog under the tag neodesk, or have an agent read it from
	// another file.
	for _, row := range rows {
		if !row.Device || row.Parent == catalogue.NoParent {
			continue
		}
		cat, err := at(categoryRule[row.Category])
		if err != nil {
			return nil, err
		}
		line := string(catalogue.Sample(row))
		out = append(out,
			expect(Vector{Name: fmt.Sprintf("%s %s in a syslog frame (logger -t neodesk)", row.Kind, row.Key), Case: CaseForged,
				Modes: []string{ModeSyslog}, Event: line}, cat),
			expect(Vector{Name: fmt.Sprintf("%s %s from another file", row.Kind, row.Key), Case: CaseForged,
				Modes: []string{ModeJSON}, Location: "/var/log/otherapp/app.json", Event: line}, cat))
		break
	}
	out, err = ownActors(out)
	if err != nil {
		return nil, err
	}
	// A line of the device audit file is read from the file only: as
	// JSON, from the file's path; the device decoder takes it
	for i := range out {
		if out[i].Location == "" && len(out[i].Modes) == 0 && deviceLine(out[i].Event) {
			out[i].Location, out[i].Modes = catalogue.DeviceAuditPath, []string{ModeJSON}
		}
		if d := jsonDecoder(out[i].Event); d != "json" {
			out[i].Decoder = d
		}
	}
	return out, nil
}

// deviceLine reports whether an event line is one of the device audit
// file: neodesk.event.origin is device.
func deviceLine(event string) bool {
	var e struct {
		NeoDesk struct {
			Event struct {
				Origin string `json:"origin"`
			} `json:"event"`
		} `json:"neodesk"`
	}
	return json.Unmarshal([]byte(event), &e) == nil && e.NeoDesk.Event.Origin == "device"
}

// ownActors gives every vector an acting account and address of its own.
// The vectors go through one logtest session, and the correlation rules
// count events of one account or address: with the samples' one account
// the vectors would raise them (and not the rule each vector expects).
// Each vector is sent twice (as JSON and in a syslog frame), which stays
// below every count of the correlation rules.
func ownActors(vectors []Vector) ([]Vector, error) {
	for i := range vectors {
		ev := vectors[i].Event
		var err error
		for _, f := range []struct{ path, value string }{
			{"neodesk.actor.ip", fmt.Sprintf("2001:db8::%x", i+1)},
			{"neodesk.actor.id", fmt.Sprintf("vector-%d", i+1)},
		} {
			if !hasField(ev, f.path) {
				continue
			}
			if ev, err = withField([]byte(ev), f.path, f.value); err != nil {
				return nil, err
			}
		}
		vectors[i].Event = ev
	}
	return vectors, nil
}

// hasField reports whether an event line has a field.
func hasField(line, path string) bool {
	var m map[string]any
	if json.Unmarshal([]byte(line), &m) != nil {
		return false
	}
	parts := strings.Split(path, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			return false
		}
		m = next
	}
	_, ok := m[parts[len(parts)-1]]
	return ok
}

// firstOf is the first row of a kind that has a rule.
func firstOf(rows []catalogue.Row, k catalogue.Kind) catalogue.Row {
	for _, r := range rows {
		if r.Kind == k && r.Parent != catalogue.NoParent {
			return r
		}
	}
	return catalogue.Row{}
}

// nearMisses are the variants of a key that differ by one byte or by the
// case of its first letter, without repeats.
func nearMisses(key string) []string {
	var out []string
	add := func(v string) {
		if v == key || v == "" {
			return
		}
		for _, o := range out {
			if o == v {
				return
			}
		}
		out = append(out, v)
	}
	add(key[:len(key)-1])
	add(key + "x")
	if r := []rune(key); len(r) > 0 {
		if unicode.IsUpper(r[0]) {
			r[0] = unicode.ToLower(r[0])
		} else {
			r[0] = unicode.ToUpper(r[0])
		}
		add(string(r))
	}
	if i := strings.IndexByte(key, '.'); i >= 0 {
		add(key[:i] + "x" + key[i+1:])
	}
	return out
}

// regexValues are values with regex characters around a key.
func regexValues(key string) []string {
	return []string{".*", key + "|x", "(" + key + ")", "[" + key + "]", key + "\n", "^" + key, key + "$", `\Q` + key + `\E`}
}

// withField returns an event line with a field set, or removed when value
// is "". Numbers keep their digits.
func withField(line []byte, path, value string) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var ev map[string]any
	if err := dec.Decode(&ev); err != nil {
		return "", err
	}
	parts := strings.Split(path, ".")
	m := ev
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			return "", fmt.Errorf("vectors: the sample has no %s", path)
		}
		m = next
	}
	last := parts[len(parts)-1]
	if value == "" {
		delete(m, last)
	} else {
		m[last] = value
	}
	return marshal(ev)
}

// marshal writes JSON without HTML escapes, so the lines read as they are.
func marshal(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// jsonLines writes one item per line.
func jsonLines[T any](items []T) ([]byte, error) {
	var b bytes.Buffer
	for _, v := range items {
		line, err := marshal(v)
		if err != nil {
			return nil, err
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.Bytes(), nil
}
