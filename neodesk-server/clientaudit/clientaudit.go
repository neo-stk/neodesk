// Package clientaudit reads what a device reports about a remote session
// (POST /api/audit/file and /api/audit/alarm): one parser for both
// listeners, the server's API and the console's own port, so the same
// report is taken or refused the same way, and one event for the bus.
//
// A report is a claim: the listener checks the device's ID and uuid, not
// a signature. The events say so (reported_by device), and an address in
// them is one the device named, never the address the report came from.
//
// The NeoDesk and stock RustDesk clients post a file transfer as id,
// uuid, peer_id, type (0 the device sent files, 1 it got them), path,
// is_file (a boolean) and info, a JSON text with ip, name (the
// controller's), num and files as [name, size] pairs of the ten largest
// (src/server/connection.rs post_file_audit), and an alarm as id, uuid,
// typ and info (post_alarm_audit). The older form with host_id,
// direction, num_files, files, ip, peer_name, alarm_type and details is
// read too. A field the body names itself wins.
package clientaudit

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// Limits of what a report carries.
const (
	MaxIDLen       = 32
	MaxHostnameLen = 256
	MaxPathLen     = 1024
	MaxFiles       = 100
	MaxNumFiles    = 10000
	MaxDetailsLen  = 4096
	// eventDetailsLen is the most of an alarm's details an event carries.
	eventDetailsLen = 1024
)

// FileEntry is one file a report names.
type FileEntry struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	// sizeKnown says whether the report gave the size as a whole number
	// of bytes; Size is 0 when it didn't
	sizeKnown bool
}

// File is a device's report of a file transfer.
type File struct {
	HostID, HostUUID string
	PeerID, PeerName string
	// IP is the controller's address as the device named it, "" for none.
	IP   string
	Path string
	// Direction is 0 when the device sent the files, 1 when it got them.
	Direction int
	IsFile    bool
	// NumFiles is how many files the transfer had; NumKnown says whether
	// the report said.
	NumFiles int
	NumKnown bool
	Files    []FileEntry
	// listed is how many files the report listed, also past MaxFiles
	listed int
	// At is when it happened, for a report the app held back (HeldFor); the
	// listener sets it.
	At time.Time
}

// Alarm is a device's report of an alarm.
type Alarm struct {
	HostID, PeerID string
	Type           int
	// Details are what the device added, as text.
	Details string
	// At is as in File.
	At time.Time
}

// alarmNames are the alarm types a device may report, by the names the
// session.alarm event gives them (the client's AlarmAuditType); 3 to 5 are
// from older clients.
var alarmNames = map[int]string{
	0: "ip_not_allowed", 1: "too_many_attempts", 2: "attempts_in_a_minute",
	3: "too_many_login_attempts", 4: "login_attempts_in_a_minute", 5: "login_attempts_in_an_hour",
	6: "ipv6_prefix_attempts", 7: "terminal_login_backoff", 8: "terminal_login_concurrency",
	9: "session_scope_violation", 10: "id_not_allowed", 11: "ip_blocked",
}

// AlarmName is the name of an alarm type, "" for one no device reports.
func AlarmName(t int) string { return alarmNames[t] }

// Text is a JSON scalar as text, the way the listeners take IDs: a
// number without a fraction it doesn't have.
func Text(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1<<53 {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	}
	return fmt.Sprint(v)
}

// Cut is s with at most max characters, never inside a letter.
func Cut(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

func wholeNumber(v any) (int, bool) {
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || math.Abs(f) > 1<<31 {
		return 0, false
	}
	return int(f), true
}

// first is the first value that is there: the body's own field, then the
// client's.
func first(vs ...any) any {
	for _, v := range vs {
		if v != nil && v != "" {
			return v
		}
	}
	return nil
}

// ParseFile reads a file transfer report; the second result is why it is
// refused (a 400 answer), "" when it is taken.
func ParseFile(body map[string]any) (File, string) {
	if body == nil {
		body = map[string]any{}
	}
	var info struct {
		IP    string  `json:"ip"`
		Name  string  `json:"name"`
		Num   *int    `json:"num"`
		Files [][]any `json:"files"`
	}
	if text, ok := body["info"].(string); ok {
		_ = json.Unmarshal([]byte(text), &info)
	}
	f := File{
		HostID:   Cut(Text(first(body["host_id"], body["id"])), MaxIDLen),
		HostUUID: Cut(Text(body["host_uuid"]), MaxIDLen),
		PeerID:   Cut(Text(body["peer_id"]), MaxIDLen),
		PeerName: Cut(Text(first(body["peer_name"], info.Name)), MaxHostnameLen),
		IP:       Cut(Text(first(body["ip"], info.IP)), 64),
		Path:     Cut(Text(body["path"]), MaxPathLen),
		IsFile:   true,
	}
	if f.HostID == "" {
		return f, "host_id is required"
	}
	// a value that is no number counts as none, as both listeners always
	// took it; a number that is no direction is refused
	if v, isNumber := first(body["direction"], body["type"]).(float64); isNumber {
		d, ok := wholeNumber(v)
		if !ok || (d != 0 && d != 1) {
			return f, "Invalid direction"
		}
		f.Direction = d
	}
	switch v := body["is_file"].(type) {
	case bool:
		f.IsFile = v
	case float64:
		f.IsFile = v != 0
	}
	if v, isNumber := body["num_files"].(float64); isNumber {
		n, ok := wholeNumber(v)
		if !ok || n < 0 || n > MaxNumFiles {
			return f, "Invalid num_files"
		}
		f.NumFiles, f.NumKnown = n, true
	} else if info.Num != nil && *info.Num >= 0 && *info.Num <= MaxNumFiles {
		f.NumFiles, f.NumKnown = *info.Num, true
	}
	var list []any
	if l, ok := body["files"].([]any); ok {
		list = l
	} else {
		for _, pair := range info.Files {
			list = append(list, any(pair))
		}
	}
	f.listed = len(list)
	for _, e := range list {
		if len(f.Files) == MaxFiles {
			break
		}
		var entry FileEntry
		switch x := e.(type) {
		case map[string]any:
			entry.Name = Text(x["name"])
			entry.Size, entry.sizeKnown = size(x["size"])
		case []any:
			if len(x) > 0 {
				entry.Name = Text(x[0])
			}
			if len(x) > 1 {
				entry.Size, entry.sizeKnown = size(x[1])
			}
		case string:
			entry.Name = x
		default:
			continue
		}
		entry.Name = Cut(entry.Name, MaxPathLen)
		f.Files = append(f.Files, entry)
	}
	return f, ""
}

// size is a file size of a report and whether it is one: a whole number
// of bytes from 0 up; 0 and false for anything else.
func size(v any) (int64, bool) {
	f, ok := v.(float64)
	if !ok || f < 0 || f != math.Trunc(f) || f >= math.MaxInt64 {
		return 0, false
	}
	return int64(f), true
}

// TotalSize is the size of all files of the transfer and whether it is
// known: only when the report gave how many files there were, listed
// every one of them with its size, and their sum fits.
func (f File) TotalSize() (int64, bool) {
	if !f.NumKnown || f.listed != f.NumFiles || len(f.Files) != f.NumFiles || f.NumFiles == 0 {
		return 0, false
	}
	var total int64
	for _, e := range f.Files {
		if !e.sizeKnown || e.Size > math.MaxInt64-total {
			return 0, false
		}
		total += e.Size
	}
	return total, true
}

// FilesJSON is the files as the listeners store them (files_json).
func (f File) FilesJSON() string {
	if len(f.Files) == 0 {
		return "[]"
	}
	b, err := json.Marshal(f.Files)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// ParseAlarm reads an alarm report; the second result is why it is
// refused (a 400 answer), "" when it is taken.
func ParseAlarm(body map[string]any) (Alarm, string) {
	if body == nil {
		body = map[string]any{}
	}
	a := Alarm{
		HostID: Cut(Text(first(body["host_id"], body["id"])), MaxIDLen),
		PeerID: Cut(Text(body["peer_id"]), MaxIDLen),
	}
	if v, isNumber := first(body["alarm_type"], body["typ"]).(float64); isNumber {
		t, ok := wholeNumber(v)
		if !ok || alarmNames[t] == "" {
			return a, "Invalid alarm_type (0-11)"
		}
		a.Type = t
	}
	switch d := first(body["details"], body["info"]).(type) {
	case nil:
		a.Details = "{}"
	case string:
		a.Details = d
	default:
		if b, err := json.Marshal(d); err == nil {
			a.Details = string(b)
		} else {
			a.Details = "{}"
		}
	}
	return a, ""
}

// TypeMissing is the typ of a report that isn't an alarm: the app tells
// that the server, or a proxy in front of it, refused an audit record for
// its size (HTTP 413) and that the record is lost. ParseAlarm refuses the
// type, so only a listener that knows who sealed the report takes it.
const TypeMissing = 12

// Missing is a device's report of an audit record that got lost.
type Missing struct {
	HostID string
	// Kind is the lost record's: conn, file or alarm, as in its path.
	Kind string
	// Size is how large it was in bytes, 0 when the report doesn't say it.
	Size int64
}

// IsMissing reports whether body is a report of a lost record.
func IsMissing(body map[string]any) bool {
	t, ok := first(body["alarm_type"], body["typ"]).(float64)
	return ok && t == TypeMissing
}

// ParseMissing reads the report of a lost record; the second result is why
// it is refused, "" when it is taken.
func ParseMissing(body map[string]any) (Missing, string) {
	m := Missing{HostID: Cut(Text(first(body["host_id"], body["id"])), MaxIDLen)}
	var info struct {
		Kind string  `json:"kind"`
		Size float64 `json:"size"`
	}
	text, _ := body["info"].(string)
	if json.Unmarshal([]byte(text), &info) != nil || info.Kind != "conn" && info.Kind != "file" && info.Kind != "alarm" {
		return m, "Invalid kind of the missing record (conn, file or alarm)"
	}
	m.Kind = info.Kind
	if info.Size >= 1 && info.Size < 1<<40 {
		m.Size = int64(info.Size)
	}
	return m, ""
}

// Address is the address an alarm's details name ("ip"), the one the
// device refused; "" when they name none.
func (a Alarm) Address() string {
	var d struct {
		IP any `json:"ip"`
	}
	if json.Unmarshal([]byte(a.Details), &d) != nil {
		return ""
	}
	return Cut(Text(d.IP), 64)
}

// Event is the bus event of a file transfer the listener stored
// (events.EventFileTransfer): the largest file it names, how many there
// were when the report says so (never counted from its list), their size
// together when it is known exactly (TotalSize), and the folder. A count
// or size the report doesn't give is left out.
func (f File) Event() events.Event {
	largest, most := "", int64(-1)
	for _, e := range f.Files {
		if e.Size > most {
			largest, most = e.Name, e.Size
		}
	}
	direction := "download"
	if f.Direction == 1 {
		direction = "upload"
	}
	data := map[string]string{
		"host_id": f.HostID, "peer_id": f.PeerID, "peer_name": f.PeerName, "ip": f.IP,
		"direction": direction, "path": f.Path, "file_name": largest,
	}
	if f.NumKnown {
		data["file_count"] = strconv.Itoa(f.NumFiles)
	}
	if total, ok := f.TotalSize(); ok {
		data["size"] = strconv.FormatInt(total, 10)
	}
	return events.Event{Type: events.EventFileTransfer, Data: happened(data, f.At)}
}

// happened adds when a held back report's event happened (occurred_at); the
// bus gives an event the time it is published.
func happened(data map[string]string, at time.Time) map[string]string {
	if !at.IsZero() {
		data["occurred_at"] = at.UTC().Format(time.RFC3339)
	}
	return data
}

// Event is the bus event of an alarm the listener stored
// (events.EventSessionAlarm).
func (a Alarm) Event() events.Event {
	return events.Event{Type: events.EventSessionAlarm, Data: happened(map[string]string{
		"host_id": a.HostID, "peer_id": a.PeerID, "ip": a.Address(),
		"alarm": AlarmName(a.Type), "alarm_type": strconv.Itoa(a.Type), "details": Cut(a.Details, eventDetailsLen),
	}, a.At)}
}

// MaxRecordIDLen is the longest id of a report; a longer one counts as none.
const MaxRecordIDLen = 128

// RecordID is the id an app gave its report ("nonce"), "" for none.
func RecordID(nonce string) string {
	nonce = strings.TrimSpace(nonce)
	if len(nonce) > MaxRecordIDLen {
		return ""
	}
	return nonce
}

// MaxHeld is the longest an app can have held a report back.
const MaxHeld = 7 * 24 * time.Hour

// HeldFor is how long ago what the report says happened (age_seconds), which
// an app sends with a report it held back. A report isn't refused for it: a
// value that is no number or below zero counts as none, one above MaxHeld as
// MaxHeld.
func HeldFor(body map[string]any) time.Duration {
	age, _ := body["age_seconds"].(float64)
	switch {
	case !(age >= 1):
		return 0
	case age >= MaxHeld.Seconds():
		return MaxHeld
	}
	return time.Duration(int64(age)) * time.Second
}

// Values reads a JSON object's members into plain values, as
// encoding/json gives them; raw is each member's JSON text.
func Values(raw map[string]json.RawMessage) map[string]any {
	out := make(map[string]any, len(raw))
	for k, r := range raw {
		var v any
		if json.Unmarshal(r, &v) == nil {
			out[k] = v
		}
	}
	return out
}
