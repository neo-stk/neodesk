package clientaudit

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func body(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestTheClientsFileReport: the NeoDesk client's own form (id, type,
// is_file as a boolean, info as JSON text) gives the device, the
// controller and its address as the device named them, the folder and the
// files; the event has the largest file, the count, and the size only when
// every file is listed.
func TestTheClientsFileReport(t *testing.T) {
	f, problem := ParseFile(body(t, `{"id":"1340238749","uuid":"aG9zdC11dWlk","peer_id":"222222222","conn_id":3,"type":1,
		"path":"C:\\Users\\ann","is_file":false,"info":"{\"ip\":\"198.51.100.7\",\"name\":\"OPS-PC\",\"num\":3,\"files\":[[\"report.xlsx\",5000],[\"notes.txt\",120]]}"}`))
	if problem != "" {
		t.Fatalf("refused: %s", problem)
	}
	if f.HostID != "1340238749" || f.PeerID != "222222222" || f.PeerName != "OPS-PC" || f.IP != "198.51.100.7" || f.Direction != 1 ||
		f.IsFile || f.NumFiles != 3 || !f.NumKnown || len(f.Files) != 2 || f.Files[0].Name != "report.xlsx" || f.Files[0].Size != 5000 {
		t.Fatalf("parsed %+v", f)
	}
	d := f.Event().Data
	if d["direction"] != "upload" || d["file_name"] != "report.xlsx" || d["file_count"] != "3" || d["ip"] != "198.51.100.7" || d["path"] != `C:\Users\ann` {
		t.Errorf("event %v", d)
	}
	if _, has := d["size"]; has {
		t.Errorf("two of three files listed, and the event has a size: %v", d)
	}
	// every file listed with its size: the size is theirs together
	f, _ = ParseFile(body(t, `{"id":"1","type":0,"info":"{\"num\":2,\"files\":[[\"a\",7],[\"b\",5]]}"}`))
	if d := f.Event().Data; d["size"] != "12" || d["direction"] != "download" || d["ip"] != "" {
		t.Errorf("all files listed: %v", d)
	}
	// no size when one isn't known, the sum doesn't fit, the count isn't
	// given (it is never counted from the list) or the list is longer
	// than what is kept
	long := `[` + strings.Repeat(`[\"x\",1],`, MaxFiles) + `[\"x\",1]]`
	for name, text := range map[string]string{
		"a negative size": `{"id":"1","info":"{\"num\":2,\"files\":[[\"a\",7],[\"b\",-5]]}"}`,
		"a missing size":  `{"id":"1","info":"{\"num\":2,\"files\":[[\"a\",7],[\"b\"]]}"}`,
		"a text size":     `{"id":"1","info":"{\"num\":2,\"files\":[[\"a\",7],[\"b\",\"5\"]]}"}`,
		"an overflow":     `{"id":"1","info":"{\"num\":2,\"files\":[[\"a\",9e18],[\"b\",9e18]]}"}`,
		"no count":        `{"id":"1","info":"{\"files\":[[\"a\",7],[\"b\",5]]}"}`,
		"a long list":     `{"id":"1","info":"{\"num\":` + strconv.Itoa(MaxFiles+1) + `,\"files\":` + long + `}"}`,
	} {
		f, problem := ParseFile(body(t, text))
		if problem != "" {
			t.Fatalf("%s refused: %s", name, problem)
		}
		d := f.Event().Data
		if _, has := d["size"]; has {
			t.Errorf("%s: size %s", name, d["size"])
		}
		if _, has := d["file_count"]; has && name == "no count" {
			t.Errorf("no count: the list's length became the count: %v", d)
		}
	}
}

// TestTheOlderFileReport: the form with host_id, direction, num_files and
// files is read as well, and the same problems refuse it as before.
func TestTheOlderFileReport(t *testing.T) {
	f, problem := ParseFile(body(t, `{"host_id":1340238749,"direction":0,"num_files":1,"files":[{"name":"a.txt","size":10}],"ip":"203.0.113.9","peer_name":"desk"}`))
	if problem != "" || f.HostID != "1340238749" || f.IP != "203.0.113.9" || f.Event().Data["size"] != "10" {
		t.Fatalf("%+v %q", f, problem)
	}
	for text, want := range map[string]string{
		`{"direction":0}`:                 "host_id is required",
		`{"host_id":"1","direction":2}`:   "Invalid direction",
		`{"host_id":"1","num_files":-1}`:  "Invalid num_files",
		`{"host_id":"1","type":"x"}`:      "",
		`{"host_id":"1","direction":1.5}`: "Invalid direction",
	} {
		if _, got := ParseFile(body(t, text)); got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
}

// TestAlarmReports: the client's typ and info and the older alarm_type and
// details are read; every type the client sends is taken, 10 (an ID that
// isn't allowed) included; the event names the address the details name.
func TestAlarmReports(t *testing.T) {
	for typ, name := range map[int]string{0: "ip_not_allowed", 9: "session_scope_violation", 10: "id_not_allowed", 11: "ip_blocked"} {
		a, problem := ParseAlarm(map[string]any{"id": "1340238749", "typ": float64(typ), "info": `{"ip":"203.0.113.9"}`})
		if problem != "" {
			t.Fatalf("type %d refused: %s", typ, problem)
		}
		d := a.Event().Data
		if d["alarm"] != name || d["ip"] != "203.0.113.9" || d["host_id"] != "1340238749" {
			t.Errorf("type %d: %v", typ, d)
		}
	}
	if _, problem := ParseAlarm(map[string]any{"id": "1", "typ": float64(11)}); problem != "Invalid alarm_type (0-10)" {
		t.Errorf("type 11: %q", problem)
	}
	a, _ := ParseAlarm(map[string]any{"host_id": "1", "alarm_type": float64(1), "details": map[string]any{"attempts": float64(31)}})
	if a.Details != `{"attempts":31}` || a.Event().Data["ip"] != "" {
		t.Errorf("older form: %+v", a)
	}
}
