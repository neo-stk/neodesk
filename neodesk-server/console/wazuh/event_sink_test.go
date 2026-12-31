package wazuh

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/encode"
)

func eventQueue(t *testing.T, s *Service) *integrations.Service {
	t.Helper()
	if err := integrations.Ensure(t.Context(), s.o.DB); err != nil {
		t.Fatal(err)
	}
	fs := devicefields.New(s.o.DB)
	q := integrations.New(integrations.Options{DB: s.o.DB, Box: s.o.Box, Guard: s.o.Guard(), Now: s.o.Now,
		ServerName: func() string { return "Test NeoDesk" }, Fields: func() *devicefields.Service { return fs }})
	q.AddSink(s.EventSink(q))
	return q
}

func setEvents(t *testing.T, s *Service, id string, in EventInput) EventTarget {
	t.Helper()
	c, err := s.Connection(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := s.UpdateEventTarget(t.Context(), c, in)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func checkedFields(t *testing.T, line string) map[string]any {
	t.Helper()
	if err := catalogue.Check([]byte(line)); err != nil {
		t.Fatal(err)
	}
	var raw struct {
		NeoDesk map[string]any `json:"neodesk"`
	}
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		t.Fatal(err)
	}
	return raw.NeoDesk
}

func eventName(t *testing.T, line string) string {
	t.Helper()
	return checkedFields(t, line)["event"].(map[string]any)["subject"].(string)
}

func checkEventInstance(t *testing.T, line, want string) {
	t.Helper()
	server, _ := checkedFields(t, line)["server"].(map[string]any)
	if want == "" || server["instance"] != want {
		t.Errorf("event instance = %v, want the installation ID %q", server["instance"], want)
	}
}

func readEventFile(t *testing.T, dir string) []string {
	t.Helper()
	file, err := os.Open(filepath.Join(dir, "wazuh", encode.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var out []string
	scan := bufio.NewScanner(file)
	for scan.Scan() {
		out = append(out, scan.Text())
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func statusOf(t *testing.T, q *integrations.Service, id string) []string {
	t.Helper()
	ds, err := q.Deliveries(t.Context(), id, 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range ds {
		out = append(out, d.Status)
	}
	slices.Reverse(out)
	return out
}

func TestEventFileLeaseOrderRestartAndModeChange(t *testing.T) {
	s := testService(t, nil)
	now := time.Now()
	s.o.Now = func() time.Time { return now }
	s.o.DataDir = t.TempDir()
	held := true
	s.o.FileLease = func() bool { return held }
	other := New(s.o)
	other.o.FileLease = func() bool { return !held }
	q, q2 := eventQueue(t, s), eventQueue(t, other)
	t.Cleanup(s.closeEventFile)
	t.Cleanup(other.closeEventFile)
	ctx := t.Context()
	f := newFake(t)
	c := connect(t, s, f)
	second := connect(t, s, f)
	view, err := s.EventTarget(ctx, c.ID)
	if err != nil || view.Mode != ModeFile || view.Enabled || view.CustomFields || view.RequestBudget != 20 {
		t.Fatalf("defaults: %+v %v", view, err)
	}
	setEvents(t, s, c.ID, EventInput{Enabled: new(true)})
	if _, _, err := s.UpdateEventTarget(ctx, second, EventInput{Enabled: new(true)}); err == nil {
		t.Fatal("two connections share the same agent file")
	}
	q.Emit(ctx, integrations.Event{Type: integrations.DeviceOnline, Subject: "first"})
	q.Emit(ctx, integrations.Event{Type: integrations.DeviceOnline, Subject: "loop", Source: integrations.SourceWazuh})
	q.Emit(ctx, integrations.Event{Type: "poison"})
	q.Emit(ctx, integrations.Event{Type: integrations.DeviceOffline, Subject: "last"})
	q2.Step(ctx, nil, nil)
	file := filepath.Join(s.o.DataDir, "wazuh", encode.FileName)
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("non-holder wrote: %v", err)
	}
	q.Step(ctx, nil, nil)
	lines := readEventFile(t, s.o.DataDir)
	if len(lines) != 2 || eventName(t, lines[0]) != "first" || eventName(t, lines[1]) != "last" {
		t.Fatalf("file: %v", lines)
	}
	want := []string{"succeeded", "skipped", "failed", "succeeded"}
	if status := statusOf(t, q, c.ID); !reflect.DeepEqual(status, want) {
		t.Fatalf("file deliveries: %v, want %v", status, want)
	}

	held = false
	s.closeEventFile()
	q.Emit(ctx, integrations.Event{Type: integrations.DeviceOnline, Subject: "after restart"})
	q2.Step(ctx, nil, nil)
	lines = readEventFile(t, s.o.DataDir)
	if len(lines) != 3 || eventName(t, lines[2]) != "after restart" {
		t.Fatalf("lease handoff: %v", lines)
	}
	for _, line := range lines {
		checkEventInstance(t, line, view.ServerInstance)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	received := make(chan string, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		received <- line
	}()
	q.Emit(ctx, integrations.Event{Type: integrations.DeviceOnline, Subject: "queued before change"})
	_, err = q.FanOut(ctx)
	if err != nil {
		t.Fatal(err)
	}
	setEvents(t, s, c.ID, EventInput{Mode: new(ModeSyslog), SyslogAddress: new("tcp://" + l.Addr().String())})
	q.Step(ctx, nil, nil)
	select {
	case frame := <-received:
		header, line, ok := strings.Cut(frame, " neodesk: ")
		if !ok || !strings.HasPrefix(header, "<") || !strings.HasSuffix(frame, "\n") ||
			!strings.Contains(header, "Test_NeoDesk") || eventName(t, strings.TrimSuffix(line, "\n")) != "queued before change" {
			t.Fatalf("syslog frame: %q", frame)
		}
		checkEventInstance(t, strings.TrimSuffix(line, "\n"), view.ServerInstance)
	case <-time.After(15 * time.Second):
		t.Fatal("syslog input received no newline frame")
	}
	if n := len(readEventFile(t, s.o.DataDir)); n != 3 {
		t.Fatalf("mode change replayed or skipped file events: %d lines", n)
	}
}

func TestEventAPIOutagePartialAndBudget(t *testing.T) {
	s := testService(t, nil)
	now := time.Now()
	s.o.Now = func() time.Time { return now }
	q := eventQueue(t, s)
	f := newFake(t)
	c := connect(t, s, f)
	ctx := t.Context()
	view := setEvents(t, s, c.ID, EventInput{Enabled: new(true), Mode: new(ModeAPI), RequestBudget: new(4)})
	var received []string
	var failedOnce bool
	f.handle = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if r.URL.Path != "/events" {
			return false
		}
		n := f.count("POST /events")
		switch n {
		case 1:
			w.WriteHeader(503)
			return true
		case 2:
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(429)
			return true
		}
		var req struct{ Events []string }
		if err := json.Unmarshal(raw, &req); err != nil || len(req.Events) == 0 || len(req.Events) > MaxEventBatch {
			t.Errorf("event request: %d lines, %v", len(req.Events), err)
		}
		for _, line := range req.Events {
			checkEventInstance(t, line, view.ServerInstance)
		}
		if len(req.Events) > 4 {
			w.WriteHeader(413)
			return true
		}
		var accepted, failed []string
		for _, line := range req.Events {
			name := eventName(t, line)
			if name == "retry this one" && !failedOnce {
				failed = append(failed, line)
				failedOnce = true
			} else {
				accepted = append(accepted, line)
				received = append(received, name)
			}
		}
		replyEvents(w, accepted, failed, 1014)
		return true
	}
	for i := range 8 {
		name := fmt.Sprint(i)
		if i == 1 {
			name = "retry this one"
		}
		q.Emit(ctx, integrations.Event{Type: integrations.DeviceOnline, Subject: name})
	}
	q.Step(ctx, nil, nil)
	status := statusOf(t, q, c.ID)
	if len(status) != 8 || status[0] != "pending" || f.count("POST /events") != 1 {
		t.Fatalf("outage: %v", status)
	}
	// The outage crosses the syslog delivery log's 30-day horizon.
	now = now.Add(31 * 24 * time.Hour)
	s = New(s.o)
	q = eventQueue(t, s)
	q.Step(ctx, nil, nil)
	q.Step(ctx, nil, nil)
	if f.count("POST /events") != 2 || len(received) != 0 {
		t.Fatalf("sent during cooldown: %v", received)
	}
	now = now.Add(2 * time.Minute)
	q.Step(ctx, nil, nil) // the 413 split accepts three and refuses one
	status = statusOf(t, q, c.ID)
	if got := strings.Join(status[:4], ","); got != "succeeded,pending,succeeded,succeeded" {
		t.Fatalf("partial acknowledgments: %v", status)
	}
	now = now.Add(5 * time.Minute)
	q.Step(ctx, nil, nil) // first half passed, second half fits on the retry
	if f.count("POST /events") != 4 {
		t.Fatal("sent beyond the rolling events budget")
	}
	// The wall-clock budget belongs to the database, including across
	// processes. Move the four request timestamps out of its minute.
	if _, err := s.o.DB.Exec(ctx, `UPDATE wazuh_connections SET event_api_requests = '[1,2,3,4]' WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	q.Step(ctx, nil, nil)
	if want := []string{"0", "2", "3", "retry this one", "4", "5", "6", "7"}; !slices.Equal(received, want) {
		t.Fatalf("api acknowledgments: %v, want %v", received, want)
	}
	if status := statusOf(t, q, c.ID); slices.ContainsFunc(status, func(st string) bool { return st != "succeeded" }) {
		t.Fatalf("retry left events behind: %v", status)
	}
}

func replyEvents(w http.ResponseWriter, accepted, refused []string, code int) {
	n := 0
	var failed []map[string]any
	if len(refused) != 0 {
		n = 2
		if len(accepted) == 0 {
			n = 1
		}
		failed = append(failed, map[string]any{"id": refused, "error": map[string]any{"code": code, "message": "untrusted upstream text"}})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"error": n, "data": map[string]any{
		"affected_items": accepted, "failed_items": failed, "total_affected_items": len(accepted), "total_failed_items": len(refused)}})
}

func TestEventOrganizationAndFields(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		s := testService(t, db)
		s.o.DataDir = t.TempDir()
		t.Cleanup(s.closeEventFile)
		ctx := t.Context()
		q := eventQueue(t, s)
		if _, err := db.Exec(ctx, `INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('other', 'Other', 'other')`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO org_devices (org_id, device_id) VALUES ('acme', 'B'), ('other', 'B')`); err != nil {
			t.Fatal(err)
		}
		fs := devicefields.New(db)
		for _, x := range []struct {
			org, key   string
			restricted bool
		}{{"", "shared", false}, {"acme", "own", false}, {"other", "private_org", false}, {"", "restricted", true}} {
			f, err := fs.Create(ctx, devicefields.Input{OrgID: new(x.org), Key: new(x.key), Label: new(x.key), Type: new("text"), Restricted: new(x.restricted)})
			if err != nil {
				t.Fatal(err)
			}
			value, _ := f.Parse(x.key)
			if _, err := fs.Write(ctx, []devicefields.Set{{Field: f, DeviceID: "B", Value: value}}, 1); err != nil {
				t.Fatal(err)
			}
		}
		c, err := s.Create(ctx, Input{Name: new("Acme"), Scope: new(ScopeOrganization), OrgID: new("acme"),
			APIURL: new("https://manager.example")}, "test")
		if err != nil {
			t.Fatal(err)
		}
		view := setEvents(t, s, c.ID, EventInput{Enabled: new(true)})
		if view.ScopeHint == "" || slices.Contains(view.EligibleTypes, integrations.SignInFailed) || !slices.Contains(view.EligibleTypes, integrations.AuditEntry) {
			t.Fatalf("organization event settings: %+v", view)
		}
		ev := integrations.Event{Type: integrations.DeviceOnline, OrganizationID: "acme", Device: &integrations.Device{ID: "B"}}
		q.Emit(ctx, ev)
		wrongOrg := ev
		wrongOrg.OrganizationID = "other"
		q.Emit(ctx, wrongOrg)
		// Audit entries: the organization's own reach it, a server-wide
		// one (an account changed) and another organization's don't, nor
		// sign-ins or the server's own detections
		audit := func(org, action string, seq int64) integrations.Event {
			return integrations.Event{Type: integrations.AuditEntry, OrganizationID: org, Key: fmt.Sprintf("audit:%d", seq),
				Data: map[string]any{"audit": integrations.AuditData{ID: seq, Seq: seq, Action: action, OrgID: org}}}
		}
		q.Emit(ctx, audit("acme", "wazuh_connection_changed", 1))
		q.Emit(ctx, audit("acme", "user_updated", 2))
		// A sign-in with Acme's reference is the account's, never Acme's
		q.Emit(ctx, audit("acme", "api_login_success", 5))
		q.Emit(ctx, audit("other", "wazuh_connection_changed", 3))
		q.Emit(ctx, audit("", "wazuh_connection_changed", 4))
		q.Emit(ctx, integrations.Event{Type: integrations.AuditEntry, OrganizationID: "acme"})
		q.Emit(ctx, integrations.Event{Type: integrations.SignInFailed, OrganizationID: "acme"})
		q.Emit(ctx, integrations.Event{Type: integrations.SecurityAddressBlocked, OrganizationID: "acme"})
		q.Step(ctx, nil, nil)
		lines := readEventFile(t, s.o.DataDir)
		if len(lines) != 2 || strings.Contains(lines[0], `"fields"`) || !strings.Contains(strings.Join(lines, "\n"), "wazuh_connection_changed") {
			t.Fatalf("an organization's delivery: %v", lines)
		}
		lines = lines[:1]
		setEvents(t, s, c.ID, EventInput{CustomFields: new(true)})
		q.Emit(ctx, ev)
		q.Step(ctx, nil, nil)
		lines = readEventFile(t, s.o.DataDir)
		if len(lines) != 3 {
			t.Fatalf("three scoped lines: %v", lines)
		}
		device := checkedFields(t, lines[2])["device"].(map[string]any)
		if want := map[string]any{"own": "own", "shared": "shared"}; !reflect.DeepEqual(device["fields"], want) {
			t.Fatalf("shared fields: %v, want %v", device["fields"], want)
		}
	})
}

// Each organization's connection gets the events of a device that is in
// both organizations, and its line names its own.
func TestADeviceInTwoOrganizationsReachesBothConnections(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		s := testService(t, db)
		s.o.DataDir = t.TempDir()
		t.Cleanup(s.closeEventFile)
		ctx := t.Context()
		q := eventQueue(t, s)
		if _, err := db.Exec(ctx, `INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('other', 'Other', 'other')`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO org_devices (org_id, device_id) VALUES ('other', 'B'), ('acme', 'B')`); err != nil {
			t.Fatal(err)
		}
		udp, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer udp.Close()
		for org, in := range map[string]EventInput{
			"acme":  {Enabled: new(true), Mode: new(ModeSyslog), SyslogAddress: new("udp://" + udp.LocalAddr().String())},
			"other": {Enabled: new(true)},
		} {
			c, err := s.Create(ctx, Input{Name: new(org), Scope: new(ScopeOrganization), OrgID: new(org), APIURL: new("https://manager.example")}, "test")
			if err != nil {
				t.Fatal(err)
			}
			setEvents(t, s, c.ID, in)
		}
		q.Emit(ctx, integrations.Event{Type: integrations.DeviceOnline, Device: &integrations.Device{ID: "B"}})
		q.Step(ctx, nil, nil)
		lines := readEventFile(t, s.o.DataDir)
		if len(lines) != 1 {
			t.Fatalf("the connection of Other wrote %v", lines)
		}
		if org := checkedFields(t, lines[0])["org"]; !reflect.DeepEqual(org, map[string]any{"id": "other", "name": "Other"}) {
			t.Errorf("the line of Other names %v", org)
		}
		_ = udp.SetReadDeadline(time.Now().Add(10 * time.Second))
		buf := make([]byte, 64<<10)
		n, _, err := udp.ReadFrom(buf)
		if err != nil {
			t.Fatal("the connection of Acme sent nothing:", err)
		}
		if msg := string(buf[:n]); !strings.Contains(msg, `"org":{"id":"acme","name":"Acme"}`) || strings.Contains(msg, "ther") {
			t.Errorf("the message of Acme: %s", msg)
		}
	})
}

func TestEventAPIBoundsTheEchoedBatchSize(t *testing.T) {
	s := testService(t, nil)
	f := newFake(t)
	c := connect(t, s, f)
	ctx := t.Context()
	st := EventSettings{RequestBudget: DefaultEventBudget}
	f.handle = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if r.URL.Path != "/events" {
			return false
		}
		var req struct{ Events []string }
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return true
		}
		// Wazuh's Python encoder writes each non-ASCII 'é' as six bytes.
		var size int
		for _, line := range req.Events {
			size += len(line) + 4*strings.Count(line, "é")
		}
		if size >= maxAnswer {
			t.Errorf("the echoed acceptance would exceed the answer limit: %d", size)
			w.WriteHeader(500)
			return true
		}
		replyEvents(w, req.Events, nil, 0)
		return true
	}
	lines := make([][]byte, MaxEventBatch)
	text := strings.Repeat("é", 29950)
	for i := range lines {
		lines[i] = fmt.Appendf(nil, `{"id":%d,"message":%q}`, i, text)
	}
	for len(lines) > 0 {
		attempts := s.writeEventAPI(ctx, c, st, lines)
		for _, a := range attempts {
			if !a.OK {
				t.Fatalf("delivery: %+v", a)
			}
		}
		if len(attempts) == 0 {
			t.Fatal("sent no events")
		}
		lines = lines[len(attempts):]
	}
	if f.count("POST /events") != 2 {
		t.Fatalf("expected two bounded event requests")
	}
}

func TestEventFileGroupErrorIsLocalToFileMode(t *testing.T) {
	s := testService(t, nil)
	s.o.FileGroup = "not-a-group-id"
	s = New(s.o)
	eventQueue(t, s)
	c := connect(t, s, newFake(t))
	view := setEvents(t, s, c.ID, EventInput{Enabled: new(true)})
	if view.State != "unavailable" || !strings.Contains(view.Reason, "WAZUH_FILE_GID") {
		t.Fatalf("invalid group did not pause file mode: %+v", view)
	}
	view = setEvents(t, s, c.ID, EventInput{Mode: new(ModeSyslog), SyslogAddress: new("tcp://syslog.example.org:514")})
	if view.State != "ready" {
		t.Fatalf("an invalid file group interfered with syslog: %+v", view)
	}
}

func TestEventFileNamesRequireOptIn(t *testing.T) {
	s := testService(t, nil)
	s.o.DataDir = t.TempDir()
	t.Cleanup(s.closeEventFile)
	q := eventQueue(t, s)
	c := connect(t, s, newFake(t))
	setEvents(t, s, c.ID, EventInput{Enabled: new(true)})
	ev := integrations.Event{Type: integrations.SessionFileTransfer, Data: map[string]any{
		"path": "/private/records", "file_name": "personal.txt", "size_bytes": int64(3221225477),
	}}
	q.Emit(t.Context(), ev)
	q.Step(t.Context(), nil, nil)
	setEvents(t, s, c.ID, EventInput{IncludeFileNames: new(true)})
	q.Emit(t.Context(), ev)
	q.Step(t.Context(), nil, nil)
	lines := readEventFile(t, s.o.DataDir)
	if len(lines) != 2 || strings.Contains(lines[0], "/private/records") || strings.Contains(lines[0], "personal.txt") ||
		!strings.Contains(lines[1], "/private/records") || !strings.Contains(lines[1], "personal.txt") {
		t.Fatalf("file names with and without opt-in: %v", lines)
	}
	for _, line := range lines {
		if !strings.Contains(line, `"size":3221225477`) {
			t.Fatalf("file size changed: %s", line)
		}
	}
}

func TestEventBudgetPreservesConnectionReserve(t *testing.T) {
	s := testService(t, nil)
	eventQueue(t, s)
	ctx := t.Context()
	c := connect(t, s, newFake(t))
	c, _, err := s.Update(ctx, c.ID, Input{Budget: new(10)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.UpdateEventTarget(ctx, c, EventInput{RequestBudget: new(6)}); err == nil {
		t.Fatal("event budget took one of the connection's reserved requests")
	}
	setEvents(t, s, c.ID, EventInput{Enabled: new(true), Mode: new(ModeAPI), RequestBudget: new(5)})
	c, _, err = s.Update(ctx, c.ID, Input{Budget: new(7)})
	if err != nil {
		t.Fatal(err)
	}
	view, err := s.EventTarget(ctx, c.ID)
	if err != nil || view.EffectiveEventBudget != 2 || view.RequestBudget != 5 {
		t.Fatalf("effective event budget after reducing the connection budget: %+v (%v)", view, err)
	}
	for i := 0; i < 2; i++ {
		if err := s.reserveEventRequest(ctx, c, view.RequestBudget); err != nil {
			t.Fatal(err)
		}
	}
	var limited *RequestError
	if err := s.reserveEventRequest(ctx, c, view.RequestBudget); !errors.As(err, &limited) || limited.Kind != KindRateLimited {
		t.Fatalf("over budget: %v", err)
	}
}

func TestEventBacklogMetricsDuringAnOutage(t *testing.T) {
	s := testService(t, nil)
	now := time.Now()
	s.o.Now = func() time.Time { return now }
	q := eventQueue(t, s)
	ctx := t.Context()
	c := connect(t, s, newFake(t))
	setEvents(t, s, c.ID, EventInput{Enabled: new(true)})
	q.Emit(ctx, integrations.Event{Type: integrations.DeviceOnline})
	q.Emit(ctx, integrations.Event{Type: integrations.DeviceOffline})
	if n, err := q.FanOut(ctx); n != 2 || err != nil {
		t.Fatalf("fan-out: %d (%v)", n, err)
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(s.Collector())
	for _, seconds := range []float64{25, 50} {
		now = now.Add(25 * time.Second)
		samples, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		vals := map[string]float64{}
		for _, sample := range samples {
			if len(sample.Metric) == 1 && sample.Metric[0].Gauge != nil {
				vals[sample.GetName()] = sample.Metric[0].Gauge.GetValue()
			}
		}
		if vals["neodesk_wazuh_events_waiting"] != 2 || vals["neodesk_wazuh_oldest_waiting_seconds"] != seconds {
			t.Fatalf("backlog gauges after %.0f seconds: %v", seconds, vals)
		}
	}
}

// Everything that follows from a Wazuh alert carries the source wazuh: the
// alert, its acknowledgment, the quiet-hour summary, the ticket it opened
// and the audit entries written for them. The Wazuh event target skips
// all of them in file, API and syslog mode and sends NeoDesk's own.
func TestEventTargetSkipsWhatFollowsFromWazuh(t *testing.T) {
	types := []integrations.Type{integrations.AlertRaised, integrations.AlertAcknowledged, integrations.AlertSummary,
		integrations.TicketCreated, integrations.AuditEntry}
	for _, mode := range []string{ModeFile, ModeAPI, ModeSyslog} {
		t.Run(mode, func(t *testing.T) {
			s := testService(t, nil)
			s.o.DataDir = t.TempDir()
			s.o.FileLease = func() bool { return true }
			t.Cleanup(s.closeEventFile)
			q := eventQueue(t, s)
			ctx := t.Context()
			f := newFake(t)
			c := connect(t, s, f)
			var mu sync.Mutex
			var sent []string
			f.handle = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
				if r.URL.Path != "/events" {
					return false
				}
				var req struct{ Events []string }
				_ = json.Unmarshal(raw, &req)
				mu.Lock()
				for _, line := range req.Events {
					sent = append(sent, eventName(t, line))
				}
				mu.Unlock()
				replyEvents(w, req.Events, nil, 0)
				return true
			}
			in := EventInput{Enabled: new(true), Mode: new(mode), Events: new(append([]integrations.Type{integrations.DeviceOnline}, types...))}
			if mode == ModeSyslog {
				l, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = l.Close() })
				go func() {
					conn, err := l.Accept()
					if err != nil {
						return
					}
					defer conn.Close()
					r := bufio.NewReader(conn)
					for {
						frame, err := r.ReadString('\n')
						if err != nil {
							return
						}
						if _, line, ok := strings.Cut(frame, " neodesk: "); ok {
							mu.Lock()
							sent = append(sent, eventName(t, strings.TrimSuffix(line, "\n")))
							mu.Unlock()
						}
					}
				}()
				in.SyslogAddress = new("tcp://" + l.Addr().String())
			}
			setEvents(t, s, c.ID, in)
			for _, ty := range types {
				q.Emit(ctx, integrations.Event{Type: ty, Subject: string(ty), Source: integrations.SourceWazuh})
			}
			q.Emit(ctx, integrations.Event{Type: integrations.DeviceOnline, Subject: "own"})
			q.Step(ctx, nil, nil)
			if mode == ModeFile {
				for _, line := range readEventFile(t, s.o.DataDir) {
					sent = append(sent, eventName(t, line))
				}
			}
			deadline := time.Now().Add(15 * time.Second)
			for {
				mu.Lock()
				n := len(sent)
				mu.Unlock()
				if n > 0 || time.Now().After(deadline) {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			time.Sleep(100 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(sent, []string{"own"}) {
				t.Fatalf("sent %v, want only own", sent)
			}
			want := []string{"skipped", "skipped", "skipped", "skipped", "skipped", "succeeded"}
			if status := statusOf(t, q, c.ID); !reflect.DeepEqual(status, want) {
				t.Fatalf("deliveries %v, want %v", status, want)
			}
		})
	}
}
