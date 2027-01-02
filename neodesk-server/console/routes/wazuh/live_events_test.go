package wazuh_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/encode"
)

const liveEventFile = "/var/lib/neodesk/neodesk.json"

func liveDocker(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = bytes.NewReader(input)
	return cmd.CombinedOutput()
}

// alertLines are the manager's alerts with text in them, a line of JSON each,
// from alerts.json and from the files of the days. At midnight (UTC) the
// manager starts a new alerts.json, and ten seconds later it packs the file of
// the day before: what it wrote a moment ago is only in there then.
func alertLines(ctx context.Context, container, text string) ([]string, error) {
	out, err := liveDocker(ctx, nil, "exec", container, "/var/ossec/framework/python/bin/python3", "-c", `
import glob, gzip, os, sys
text, seen, logs = sys.argv[1].encode(), set(), "/var/ossec/logs/alerts/"
days = {path.removesuffix(".gz") for path in glob.glob(logs + "*/*/ossec-alerts-*.json*") if path.endswith((".json", ".json.gz"))}
for path in [logs + "alerts.json"] + sorted(days):
    try:
        file = open(path, "rb")
    except FileNotFoundError:
        if not os.path.exists(path + ".gz"):
            continue
        file = gzip.open(path + ".gz")
    with file:
        if os.fstat(file.fileno()).st_ino in seen:
            continue  # alerts.json is a link to the day's file
        seen.add(os.fstat(file.fileno()).st_ino)
        for line in file:
            if text in line:
                sys.stdout.buffer.write(line.rstrip(b"\n") + b"\n")
`, text)
	if err != nil {
		return nil, fmt.Errorf("read the manager's alerts: %w: %.300s", err, out)
	}
	return slices.Collect(strings.Lines(string(out))), nil
}

func liveManager(t *testing.T, env map[string]string) string {
	t.Helper()
	prefix := cmp.Or(os.Getenv("WZ_PREFIX"), "wz-conn")
	name := prefix + "-manager"
	u, _ := url.Parse(env["WAZUH_API_URL"])
	addr, err := liveDocker(t.Context(), nil, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
	if err != nil || strings.TrimSpace(string(addr)) != u.Hostname() {
		t.Fatalf("the running Wazuh manager %q must match the test fixture's API address", name)
	}
	gateway, err := liveDocker(t.Context(), nil, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.Gateway}}{{end}}", name)
	host := strings.TrimSpace(string(gateway))
	if err != nil || net.ParseIP(host) == nil {
		t.Fatal("could not read the test network's gateway")
	}
	config := fmt.Sprintf(`
<ossec_config>
  <remote>
    <connection>syslog</connection>
    <port>5514</port>
    <protocol>tcp</protocol>
    <allowed-ips>%s/32</allowed-ips>
  </remote>
  <localfile>
    <log_format>json</log_format>
    <location>%s</location>
    <only-future-events>no</only-future-events>
  </localfile>
</ossec_config>
`, host, liveEventFile)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	for _, op := range []struct {
		args []string
		in   []byte
	}{
		{[]string{"exec", "-i", name, "sh", "-c",
			"mkdir -p /var/lib/neodesk && touch " + liveEventFile + " && chmod 0644 " + liveEventFile + " && cat >> /var/ossec/etc/ossec.conf"}, []byte(config)},
		{[]string{"cp", "../../../../contrib/wazuh", name + ":/tmp/neodesk-event-pack"}, nil},
		{[]string{"exec", name, "bash", "/tmp/neodesk-event-pack/install.sh", "--yes", "--restart"}, nil},
	} {
		if out, err := liveDocker(ctx, op.in, op.args...); err != nil {
			t.Fatalf("prepare the Wazuh event fixture (%v): %s", err, out)
		}
	}
	return name
}

// liveCopyEventFile appends newly written lines from NeoDesk's file to
// the manager's localfile, where its own logcollector reads them.
func liveCopyEventFile(ctx context.Context, manager, path string) error {
	var offset int
	for ctx.Err() == nil {
		lines, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if end := bytes.LastIndexByte(lines, '\n') + 1; end > offset {
			_, err := liveDocker(ctx, lines[offset:end], "exec", "-i", manager, "sh", "-c", "cat >> "+liveEventFile)
			if err != nil {
				return err
			}
			offset = end
		}
		select {
		case <-ctx.Done():
		case <-time.After(150 * time.Millisecond):
		}
	}
	return nil
}

func liveEvents(t *testing.T, w *routetest.World, a *routetest.Agent, env map[string]string, id string) {
	t.Helper()
	started := time.Now()
	t.Cleanup(func() {
		t.Logf("event delivery job on Wazuh %s took %s", env["WAZUH_VERSION"], time.Since(started).Round(time.Second))
	})
	manager := liveManager(t, env)
	adm := newAdmin(t, env)
	ctx, stop := context.WithCancel(t.Context())
	q := w.Server.Deps().Integrations
	doneQueue := make(chan struct{})
	doneLoopback := make(chan struct{})
	doneCopy := make(chan error, 1)
	go func() { defer close(doneQueue); q.Run(ctx) }()
	go func() {
		defer close(doneLoopback)
		w.Server.Deps().Wazuh.RunEventLoopback(ctx, q, nil)
	}()
	go func() {
		doneCopy <- liveCopyEventFile(ctx, manager, filepath.Join(w.DataDir, "wazuh", encode.FileName))
	}()
	defer func() {
		stop()
		<-doneQueue
		<-doneLoopback
		if err := <-doneCopy; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("copy the event file to the Wazuh logcollector: %v", err)
		}
	}()

	apiURL, _ := url.Parse(env["WAZUH_API_URL"])
	// The larger line fits in the request but exceeds the analysisd
	// message size. The real API must identify each line on both versions.
	connection, err := w.Server.Deps().Wazuh.Connection(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	client, err := w.Server.Deps().Wazuh.Client(connection)
	if err != nil {
		t.Fatal(err)
	}
	receipts, err := client.IngestEvents(ctx, []string{"NeoDesk event receipt test", strings.Repeat("x", 66000)}, nil)
	if err != nil || len(receipts) != 2 || !receipts[0].Accepted || receipts[1].Accepted || !receipts[1].Final || receipts[1].Code != 1012 {
		t.Fatalf("Wazuh %s partial acceptance: %+v (%v)", env["WAZUH_VERSION"], receipts, err)
	}
	t.Logf("Wazuh %s acknowledges the accepted line and identifies the refused line with code 1012", env["WAZUH_VERSION"])
	path := base + "/" + id + "/events"
	var target core.EventTarget
	data(t, a.Do("GET", path, ""), &target)
	instance := target.ServerInstance
	if _, err := uuid.Parse(instance); err != nil {
		t.Fatal("event target returned no installation UUID")
	}
	for _, mode := range []string{core.ModeAPI, core.ModeSyslog, core.ModeFile} {
		t.Run(mode, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"enabled": true, "mode": mode,
				"syslog_address": "tcp://" + net.JoinHostPort(apiURL.Hostname(), "5514")})
			var cfg core.EventTarget
			data(t, a.Do("PATCH", path, string(body)), &cfg)
			if cfg.Mode != mode || cfg.State != "ready" || cfg.ServerInstance != instance {
				t.Fatalf("mode %s: %s (%s)", mode, cfg.State, cfg.Reason)
			}
			cases := liveSamples(t)
			ids := map[string]bool{}
			for i := range cases {
				u, err := uuid.NewV7()
				if err != nil {
					t.Fatal(err)
				}
				cases[i].ID = "evt_" + u.String()
				ids[cases[i].ID] = true
				q.Emit(ctx, cases[i])
			}
			var result core.LoopbackResult
			data(t, a.Do("POST", path+"/test", "{}"), &result)
			if result.State != "pending" {
				t.Fatalf("starting the heartbeat: %+v", result)
			}
			deadline := time.Now().Add(65 * time.Second)
			for result.State == "pending" && time.Now().Before(deadline) {
				time.Sleep(500 * time.Millisecond)
				var target core.EventTarget
				data(t, a.Do("GET", path, ""), &target)
				if target.LastLoopback != nil {
					result = *target.LastLoopback
				}
			}
			if result.State != "found" {
				t.Fatalf("heartbeat using %s: %s (%s)", mode, result.State, result.Message)
			}
			t.Logf("%s heartbeat arrived after %.2f seconds", mode, result.Delay)
			var deliveryLog struct {
				Deliveries []integrations.Delivery `json:"deliveries"`
			}
			data(t, a.Do("GET", path+"/deliveries?limit=200", ""), &deliveryLog)
			sent := map[string]integrations.Event{}
			for _, d := range deliveryLog.Deliveries {
				heartbeat := d.EventType == integrations.IntegrationHeartbeat && d.Created >= result.CheckedAt
				if !ids[d.EventID] && !heartbeat {
					continue
				}
				if d.Status != integrations.StatusSucceeded {
					t.Fatalf("%s delivery %s is %s: %s", mode, d.EventType, d.Status, d.LastError)
				}
				_, ev, err := q.Delivery(ctx, d.ID)
				if err != nil {
					t.Fatal(err)
				}
				sent[d.EventID] = ev
			}
			if len(sent) != len(ids)+1 {
				t.Fatalf("got %d queued events, want %d including heartbeat", len(sent), len(ids)+1)
			}
			readLiveEventAlerts(t, adm, q, env["WAZUH_VERSION"], mode, instance, sent, 0)
		})
	}
	t.Run("correlation", func(t *testing.T) {
		liveSignInCorrelation(t, ctx, w, a, adm, path, instance)
	})
}

func liveSignInCorrelation(t *testing.T, ctx context.Context, w *routetest.World, a *routetest.Agent, adm *admin, path, instance string) {
	t.Helper()
	var cfg core.EventTarget
	data(t, a.Do("PATCH", path, `{"mode":"api","events":["signin.failed"]}`), &cfg)
	if cfg.State != "ready" || cfg.ServerInstance != instance {
		t.Fatalf("correlation target: %+v", cfg)
	}
	deps := w.Server.Deps()
	q := deps.Integrations
	if _, err := q.ForwardAudit(ctx); err != nil {
		t.Fatal(err)
	}
	head, err := auditlog.Head(ctx, w.DB)
	if err != nil {
		t.Fatal(err)
	}
	seq := head.Seq
	for i := 1; i <= 7; i++ {
		ip := "192.0.2.61"
		if i == 7 {
			ip = "192.0.2.62"
		}
		if err := deps.Audit.Write(ctx, 0, "login_failed", "Username: t***t; ip="+ip, ip); err != nil {
			t.Fatal(err)
		}
		if _, err := q.ForwardAudit(ctx); err != nil {
			t.Fatal(err)
		}
		entries, err := auditlog.Entries(ctx, w.DB, seq, 1)
		if err != nil || len(entries) != 1 || entries[0].Action != "login_failed" {
			t.Fatalf("expected a sealed sign-in failure after sequence %d (%v)", seq, err)
		}
		entry := entries[0]
		seq = entry.Seq
		ev := q.AuditEvent(ctx, entry)
		if baseURL := q.BaseURL(); baseURL != "" {
			ev.Link = baseURL + ev.Link
		} else {
			ev.Link = ""
		}
		wantRule := 117440
		if i == 6 {
			wantRule = 117900
		}
		// Wait for one alert before sending the next step. A burst can
		// reach analysisd's rule matcher in a different order.
		readLiveEventAlerts(t, adm, q, adm.env["WAZUH_VERSION"], core.ModeAPI, instance,
			map[string]integrations.Event{ev.ID: ev}, wantRule)
	}
}

func liveSamples(t *testing.T) []integrations.Event {
	t.Helper()
	var samples []integrations.Event
	seen := map[catalogue.Category]bool{catalogue.Integration: true} // tested by the loopback
	for _, ev := range []integrations.Event{
		{Type: integrations.DeviceOnline, Device: &integrations.Device{ID: "123456789"}},
		{Type: integrations.AlertRaised, Data: map[string]any{"rule_id": 1, "message": "Test alert", "severity": "warning"}},
		{Type: integrations.SessionFileTransfer, Data: map[string]any{"size_bytes": int64(3221225477), "direction": "upload"}},
		{Type: integrations.SessionEnded, Data: map[string]any{"session_id": "42", "transport": "relay", "duration_seconds": 19}},
		{Type: integrations.HelpRequestOpened, Data: map[string]any{"reason": "printer"}},
		{Type: integrations.WorkflowMessage, Data: map[string]any{"message": "Test workflow", "started_by": "admin"}},
	} {
		row, ok := catalogue.Lookup(catalogue.Event, string(ev.Type))
		if !ok {
			t.Fatalf("no catalogue row for %s", ev.Type)
		}
		seen[row.Category] = true
		samples = append(samples, ev)
	}
	for _, row := range catalogue.Rows() {
		if seen[row.Category] || row.Kind != catalogue.AuditAction || row.Type == "" {
			continue
		}
		ev := integrations.Event{
			Type: integrations.AuditType(row.Key),
			Data: map[string]any{"audit": integrations.AuditData{Seq: 4711, Action: row.Key,
				Hash: strings.Repeat("a", 64), PrevHash: strings.Repeat("b", 64)}},
		}
		if ev.Type != integrations.AuditEntry {
			ev.Data["signin"] = integrations.SignIn{Method: "password", Channel: "console"}
		}
		samples = append(samples, ev)
		seen[row.Category] = true
	}
	for _, cat := range catalogue.Categories() {
		if !seen[cat.Category] {
			t.Logf("category %s has no deliverable event row in this build", cat.Category)
		}
	}
	return samples
}

type eventAlert struct {
	Rule     struct{ ID string } `json:"rule"`
	Data     map[string]any      `json:"data"`
	Agent    struct{ ID string } `json:"agent"`
	Location string              `json:"location"`
}

func readLiveEventAlerts(t *testing.T, adm *admin, q *integrations.Service, version, mode, instance string, sent map[string]integrations.Event, rule int) {
	t.Helper()
	ids := make([]string, 0, len(sent))
	for id := range sent {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	key := "neodesk.event.id"
	query := map[string]any{"size": len(ids) + 1, "query": map[string]any{"terms": map[string]any{"data." + key: ids}}}
	alerts := map[string]eventAlert{}
	for deadline := time.Now().Add(40 * time.Second); ; {
		var res struct {
			TimedOut bool                 `json:"timed_out"`
			Shards   struct{ Failed int } `json:"_shards"`
			Hits     struct {
				Hits []struct {
					Source eventAlert `json:"_source"`
				}
			} `json:"hits"`
		}
		body := adm.indexer("POST", "/wazuh-alerts-*/_search", query)
		if err := json.Unmarshal(body, &res); err != nil || res.TimedOut || res.Shards.Failed > 0 {
			t.Fatalf("indexer could not read all the delivered alerts (%v)", err)
		}
		for _, h := range res.Hits.Hits {
			values := flatFields(h.Source.Data)
			if id, ok := values[key].(string); ok {
				alerts[id] = h.Source
			}
		}
		if len(alerts) == len(ids) || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Second)
	}
	for _, id := range ids {
		alert, ok := alerts[id]
		ev := sent[id]
		if !ok {
			t.Errorf("%s %s: no alert for %s", version, mode, ev.Type)
			continue
		}
		if alert.Agent.ID != "000" || mode == core.ModeAPI && alert.Location != "API-Webhook" || mode == core.ModeFile && alert.Location != liveEventFile {
			t.Errorf("%s %s %s: agent %q location %q", version, mode, ev.Type, alert.Agent.ID, alert.Location)
		}
		line, err := encode.Encode(integrations.FileNamesFor(ev, false), encode.Input{Server: encode.Server{
			Name: q.ServerName(), URL: q.BaseURL(), Version: q.Version(), Instance: instance,
		}})
		if err != nil {
			t.Fatal(err)
		}
		offset, err := catalogue.Reach(line)
		wantRule := catalogue.DefaultBase + offset
		if rule != 0 {
			wantRule = rule
		}
		if err != nil || alert.Rule.ID != strconv.Itoa(wantRule) {
			t.Errorf("%s %s %s: got rule %s, want %d (%v)", version, mode, ev.Type, alert.Rule.ID, wantRule, err)
		}
		if rule != 0 {
			t.Logf("Wazuh %s delivered sign-in %s as rule %s", version, id, alert.Rule.ID)
		}
		var payload map[string]any
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.UseNumber()
		if err := decoder.Decode(&payload); err != nil {
			t.Fatal(err)
		}
		got := flatFields(alert.Data)
		want := flatFields(payload)
		var paths []string
		for field := range want {
			paths = append(paths, field)
		}
		sort.Strings(paths)
		var types []string
		for _, field := range paths {
			actual, stringField := got[field].(string)
			var expected string
			switch value := want[field].(type) {
			case string:
				expected = value
			case json.Number:
				n, err := value.Int64()
				if err != nil {
					t.Fatalf("%s: %v", field, err)
				}
				expected = value.String()
				if n > 2147483647 || n < -2147483648 {
					expected += ".000000"
				}
				if field == "neodesk.file.size" {
					t.Logf("Wazuh %s mode %s stored file size %s as %q", version, mode, value, actual)
				}
			default:
				t.Fatalf("unknown catalogue value %T for %s", value, field)
			}
			if !stringField || actual != expected {
				t.Errorf("%s %s %s: %s = %#v, want keyword string %q", version, mode, ev.Type, field, got[field], expected)
			}
			types = append(types, field)
		}
		for field := range got {
			if _, expected := want[field]; !expected {
				t.Errorf("%s %s %s: unexpected alert data field %s", version, mode, ev.Type, field)
			}
		}
		t.Logf("Wazuh %s mode %s category %s event %s fields: %s", version, mode,
			got["neodesk.event.category"], ev.Type, strings.Join(types, ", "))
	}
}

func flatFields(data map[string]any) map[string]any {
	out := map[string]any{}
	var walk func(string, map[string]any)
	walk = func(prefix string, obj map[string]any) {
		for k, value := range obj {
			if next, ok := value.(map[string]any); ok {
				walk(prefix+k+".", next)
			} else {
				out[prefix+k] = value
			}
		}
	}
	walk("", data)
	return out
}
