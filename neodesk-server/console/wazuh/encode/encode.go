package encode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

// Server is the NeoDesk server that sends the events.
type Server struct {
	Name     string
	URL      string // the console's address, for device links
	Version  string
	Instance string // the instance of a cluster
}

// Device is what the server's inventory knows of an event's device.
type Device struct {
	// Known marks a device the server has: its events get device.link.
	Known bool
	// Name is the device's name in the inventory. It wins over the name
	// the event carries.
	Name         string
	OS           string
	OSVersion    string
	IP           string
	Version      string // of the NeoDesk app
	WazuhAgentID string // of the linked Wazuh agent
}

// Input is what the target adds to an event: the server, the names of
// the event's organization and device, and the custom device fields when
// the target sends them. The wiring fills one per event.
type Input struct {
	Server  Server
	OrgName string
	Device  Device
	// SendFields switches the custom device fields on. Off by default.
	SendFields bool
	// Fields are the device's field values as the target may see them,
	// from integrations.Service.FieldsFor: never a restricted field, and
	// for a target of an organization only the fields of the server and
	// of that organization. The encoder adds its own rules on top: the
	// catalogue's key form, values that are text, numbers, yes or no, and
	// at most MaxCustomFields of them.
	Fields map[string]any
}

// MaxCustomFields is how many custom device fields one line carries at
// most, the first by key. Wazuh's JSON decoder keeps 256 fields of an
// event; more custom fields would push out the fields after them.
const MaxCustomFields = 50

// MaxValue is the longest string value a line carries, in bytes before
// JSON escaping. The Wazuh indexer maps strings as keywords, and Lucene
// refuses a term over 32766 bytes, which drops the whole document.
const MaxValue = 8000

// Outcome is what a target does with an error of Encode or of the
// FileWriter.
type Outcome int

const (
	// Retry: try the event again later. The FileWriter's errors but
	// LineError: the disk, the file, the rate.
	Retry Outcome = iota
	// Skip: the event is handled and never sent (*LoopError). Count it,
	// don't retry it.
	Skip
	// Final: the event can't be sent, and trying again gives the same
	// answer (*FinalError, *LineError). Count it and go on, so one bad
	// event can't hold up an ordered target.
	Final
)

// OutcomeOf sorts a non-nil error of Encode or of FileWriter.Write.
func OutcomeOf(err error) Outcome {
	var loop *LoopError
	switch {
	case errors.As(err, &loop):
		return Skip
	case errors.Is(err, ErrFinal), errors.Is(err, ErrNotOneLine):
		return Final
	}
	return Retry
}

// ErrLoop is what Encode returns, wrapped in a *LoopError, for an event
// whose data came from Wazuh: it never goes back.
var ErrLoop = errors.New("the event came from Wazuh and is not sent back to it")

// LoopError is the refusal of an event whose data came from Wazuh.
type LoopError struct {
	ID     string
	Source string
}

func (e *LoopError) Error() string {
	return fmt.Sprintf("event %s: source %s: %v", e.ID, e.Source, ErrLoop)
}

func (e *LoopError) Unwrap() error { return ErrLoop }

// ErrFinal marks an event that can't be encoded: an unknown type or
// source, no id or time, an audit entry without its action, a number that
// isn't a valid value of its field, a value that is never cut but too
// long, or a line the encoder made that fails catalogue.Check.
var ErrFinal = errors.New("event can't be sent to Wazuh")

// ErrOwnBug marks a line the encoder made that fails catalogue.Check: a
// bug here. It is never written anywhere; CheckFailures counts it.
var ErrOwnBug = errors.New("the encoder made a line that fails the catalogue's check")

// FinalError is an event that can't be encoded, with the field of the
// line it is about when there is one.
type FinalError struct {
	ID     string // the event's id
	Path   string // the field of the line, "" when it is the event as a whole
	Reason string
	ownBug bool
}

func (e *FinalError) Error() string {
	msg := "event " + clip(e.ID) + ": "
	if e.Path != "" {
		msg += e.Path + ": "
	}
	return msg + e.Reason
}

func (e *FinalError) Unwrap() []error {
	if e.ownBug {
		return []error{ErrFinal, ErrOwnBug}
	}
	return []error{ErrFinal}
}

func final(id, path, format string, args ...any) *FinalError {
	return &FinalError{ID: id, Path: path, Reason: fmt.Sprintf(format, args...)}
}

var checkFailures atomic.Uint64

// CheckFailures is how many lines the encoder made that failed the
// catalogue's check since the process started. The wiring exports it as
// a metric; anything above 0 is a bug here.
func CheckFailures() uint64 { return checkFailures.Load() }

// Encode turns one event of the queue into the line Wazuh gets: one JSON
// object in the catalogue's field table, without the newline. It returns
// an error instead of a line that would fail catalogue.Check; OutcomeOf
// says what to do with it.
func Encode(ev integrations.Event, in Input) ([]byte, error) {
	id := strings.TrimSpace(clean(ev.ID))
	switch ev.Source {
	case "", "neodesk":
	case integrations.SourceWazuh:
		return nil, &LoopError{ID: ev.ID, Source: ev.Source}
	default:
		return nil, final(id, "", "unknown source %q", clip(ev.Source))
	}
	m, ok := mappers[ev.Type]
	if !ok {
		return nil, final(id, "", "no mapping for the event type %q", clip(string(ev.Type)))
	}
	typeRow, ok := catalogue.Lookup(catalogue.Event, string(ev.Type))
	if !ok {
		return nil, final(id, "", "the catalogue has no row for the event type %q", ev.Type)
	}
	if id == "" {
		return nil, final(id, "neodesk.event.id", "event of type %s without an id", ev.Type)
	}
	if ev.OccurredAt.IsZero() {
		return nil, final(id, "neodesk.event.time", "no time")
	}
	at := ev.OccurredAt.UTC()
	if at.Year() < 1 || at.Year() > 9999 {
		return nil, final(id, "neodesk.event.time", "a time outside the years 1 to 9999")
	}

	e := &event{in: in, ev: ev, data: ev.ExactData(), l: newLine()}
	e.action = strings.ReplaceAll(string(ev.Type), ".", "_")
	e.category = string(typeRow.Category)
	e.level = typeRow.Level
	if err := m(e); err != nil {
		var fe *FinalError
		if errors.As(err, &fe) {
			fe.ID = id
			return nil, fe
		}
		return nil, final(id, "", "%v", err)
	}
	severity := e.severity
	if severity == "" {
		severity = catalogue.Severity(e.level)
	}

	l := e.l
	l.str("integration", "neodesk")
	l.num("neodesk.schema", 1)
	l.str("neodesk.event.id", id)
	l.str("neodesk.event.type", string(ev.Type))
	l.str("neodesk.event.category", e.category)
	l.str("neodesk.event.action", e.action)
	l.str("neodesk.event.outcome", first(e.outcome, catalogue.Outcome(string(ev.Type), e.action)))
	l.str("neodesk.event.severity", severity)
	l.str("neodesk.event.time", at.Format("2006-01-02T15:04:05.000Z"))
	l.str("neodesk.event.origin", "server")
	l.str("neodesk.event.source", "neodesk")
	l.str("neodesk.event.subject", first(e.subject, ev.Subject, typeRow.Description))
	l.str("neodesk.link", ev.Link)

	l.str("neodesk.server.name", in.Server.Name)
	l.str("neodesk.server.url", in.Server.URL)
	l.str("neodesk.server.version", in.Server.Version)
	l.str("neodesk.server.instance", in.Server.Instance)

	if !empty(ev.OrganizationID) {
		l.str("neodesk.org.id", ev.OrganizationID)
		l.str("neodesk.org.name", in.OrgName)
	}
	e.device()

	out, err := l.encode()
	if err != nil {
		var fe *FinalError
		if errors.As(err, &fe) {
			fe.ID = id
			return nil, fe
		}
		return nil, final(id, "", "%v", err)
	}
	if err := catalogue.Check(out); err != nil {
		checkFailures.Add(1)
		fe := final(id, checkPath(err), "the encoder made a line that fails the catalogue's check: %v", err)
		fe.ownBug = true
		return nil, fe
	}
	return out, nil
}

// checkPath is the field the first problem of catalogue.Check names.
func checkPath(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, ": "); i > 0 && !strings.ContainsAny(msg[:i], " \n") {
		return msg[:i]
	}
	return ""
}

// event is one event while it is encoded.
type event struct {
	in       Input
	ev       integrations.Event
	data     map[string]any // ev.ExactData()
	l        *line
	action   string // event.action
	category string // event.category
	level    int    // the rule's level, for event.severity
	severity string // event.severity when the event carries its own
	subject  string // event.subject when it isn't the event's own
	outcome  string // event.outcome when the event says it (a run's status)
	// nameNotFromInventory marks an event whose device name is what the
	// device said of itself (quick support feedback), not the inventory's
	nameNotFromInventory bool
}

// device writes the device block: the event's device, with what the
// inventory knows of it, and the custom fields when the target sends
// them.
func (e *event) device() {
	d := e.ev.Device
	if d == nil || empty(d.ID) {
		return
	}
	l, in := e.l, e.in.Device
	l.str("neodesk.device.id", d.ID)
	name := in.Name
	if !e.nameNotFromInventory {
		// Emit fills the event's device name from the inventory
		name = first(in.Name, d.Name)
	}
	l.str("neodesk.device.name", name)
	l.str("neodesk.device.os", in.OS)
	l.str("neodesk.device.os_version", in.OSVersion)
	l.str("neodesk.device.ip", in.IP)
	l.str("neodesk.device.version", in.Version)
	l.str("neodesk.device.wazuh_agent_id", in.WazuhAgentID)
	if in.Known && !empty(e.in.Server.URL) {
		l.str("neodesk.device.link", strings.TrimRight(e.in.Server.URL, "/")+integrations.DeviceLink(d.ID))
	}
	if !e.in.SendFields {
		return
	}
	fields := normalize(e.in.Fields)
	keys := make([]string, 0, len(fields))
	for k, v := range fields {
		if _, ok := fieldValue(v); ok && customKey(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	sent := 0
	for _, k := range keys {
		s, _ := fieldValue(fields[k])
		if empty(s) {
			continue
		}
		if sent == MaxCustomFields {
			l.cutSome = true
			break
		}
		l.str("neodesk.device.fields."+k, s)
		sent++
	}
}

// customKey is the catalogue's form of a custom device field's key
// (devicefields.ValidKey).
func customKey(k string) bool {
	if len(k) == 0 || len(k) > 40 || k[0] < 'a' || k[0] > 'z' {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// fieldValue is a custom field's value as text: text as it is, a number
// as its digits, true and false as yes and no. Lists and objects are left
// out.
func fieldValue(v any) (string, bool) {
	if b, ok := v.(bool); ok {
		return YesNo(b), true
	}
	return text(v)
}

// normalize gives values as JSON gives them back, numbers as json.Number:
// a value typed in the process reads the same as one decoded. A value
// JSON can't hold is left out.
func normalize(data map[string]any) map[string]any {
	out := make(map[string]any, len(data))
	for k, v := range data {
		b, err := json.Marshal(v)
		if err != nil {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		var x any
		if dec.Decode(&x) == nil {
			out[k] = x
		}
	}
	return out
}

// get reads a value of the data by its path of keys; nil when it isn't
// there.
func (e *event) get(path ...string) any {
	var v any = e.data
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// text reads a value of the data as text; "" when it is none.
func (e *event) text(path ...string) string {
	s, _ := text(e.get(path...))
	return s
}

// clip shortens what goes into an error message.
func clip(s string) string {
	s = strings.ToValidUTF8(s, "?")
	if len(s) > 64 {
		s = cutUTF8(s, 64) + "…"
	}
	return s
}

func first(s ...string) string {
	for _, x := range s {
		if !empty(x) {
			return x
		}
	}
	return ""
}

// YesNo is "yes" or "no".
func YesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
