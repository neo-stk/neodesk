//go:build wazuhtesthooks

package wazuh_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
)

// The live test's own files beside the pack's: a list and a rule file
// that uses it, as the correlation rules bring them.
const (
	liveList  = "neodesk-live-list"
	liveRules = "0012-neodesk_live.xml"
)

// livePack is the shipped pack with the test's list and rule file; edit
// changes the pack's rules file (for a broken or a changed pack).
func livePack(edit func([]byte) []byte) func(int) (*pack.Pack, error) {
	return func(base int) (*pack.Pack, error) {
		p, err := pack.Generate(pack.Options{Base: base})
		if err != nil {
			return nil, err
		}
		out := *p
		out.Files = append([]pack.File(nil), p.Files...)
		for i, f := range out.Files {
			if f.Name == pack.RulesFile && edit != nil {
				out.Files[i].Data = edit(append([]byte(nil), f.Data...))
			}
		}
		rule := fmt.Sprintf(`<group name="neodesk,">
  <rule id="%d" level="10">
    <if_sid>%d</if_sid>
    <list field="neodesk.server.name" lookup="match_key">etc/lists/%s</list>
    <description>NeoDesk: live test rule on a list</description>
  </rule>
</group>
`, base+990, base, liveList)
		out.Files = append(out.Files,
			pack.File{Name: liveList, Kind: "list", Dir: "etc/lists", Data: []byte("neodesk-live-placeholder:\n")},
			pack.File{Name: liveRules, Kind: "correlation", Dir: "etc/rules", Data: []byte(pack.Marker + "\n<!--\n  Rule ids " +
				strconv.Itoa(base) + " to " + strconv.Itoa(base+1999) + ".\n-->\n" + rule)})
		return &out, nil
	}
}

// liveRun is a run of the installer as the status shows it.
type liveRun struct {
	ID             string             `json:"id"`
	Operation      string             `json:"operation"`
	State          string             `json:"state"`
	Result         string             `json:"result"`
	Version        int                `json:"version"`
	Stages         []core.PackStage   `json:"stages"`
	RestartNeeded  bool               `json:"restart_needed"`
	RestartCommand string             `json:"restart_command"`
	Restored       bool               `json:"restored"`
	Recovered      bool               `json:"recovered"`
	ToRestore      []string           `json:"to_restore"`
	Error          string             `json:"error"`
	Requests       int                `json:"request_count"`
	Seconds        float64            `json:"duration_seconds"`
	AuditWritten   bool               `json:"audit_written"`
	AuditError     string             `json:"audit_error"`
	LeftOut        []core.PackLeftOut `json:"left_out"`
}

type liveStatus struct {
	Run         *liveRun `json:"run"`
	Running     bool     `json:"running"`
	Interrupted bool     `json:"interrupted"`
	Restart     *struct {
		Loaded  string            `json:"loaded"`
		Command string            `json:"command"`
		Nodes   []core.NodeLoaded `json:"nodes"`
	} `json:"restart"`
	Installed *struct {
		Partial []string         `json:"partial"`
		Missing []string         `json:"missing_lists"`
		Workers []core.NodeLists `json:"workers_missing_lists"`
	} `json:"installed"`
}

// stages is "id subject" to state, and the stages that came twice.
func (r liveRun) stages() (map[string]string, []string) {
	got := map[string]string{}
	var twice []string
	for _, st := range r.Stages {
		key := st.ID
		if st.Subject != "" {
			key += " " + st.Subject
		}
		if _, dup := got[key]; dup {
			twice = append(twice, key)
		}
		got[key] = st.State
	}
	return got, twice
}

// lines is the stages for a failure message: NeoDesk's words only.
func (r liveRun) lines() string {
	var out []string
	for _, st := range r.Stages {
		out = append(out, fmt.Sprintf("  %s %s %s: %s", st.ID, st.Subject, st.State, st.Message))
	}
	return strings.Join(out, "\n")
}

// expect holds a run to exactly the stages of want, and to no stage
// twice; failed logtest checks with a subject may come on top when
// extraChecks.
func expect(t *testing.T, what string, r liveRun, result string, want map[string]string, extraChecks bool) {
	t.Helper()
	got, twice := r.stages()
	var diff []string
	for _, k := range twice {
		diff = append(diff, k+": twice")
	}
	for k, v := range want {
		if got[k] != v {
			diff = append(diff, fmt.Sprintf("%s: %q, want %q", k, got[k], v))
		}
	}
	for k, v := range got {
		if _, ok := want[k]; ok {
			continue
		}
		if extraChecks && strings.HasPrefix(k, "logtest [") && v == core.StateFailed {
			continue
		}
		diff = append(diff, fmt.Sprintf("%s: %q, not expected", k, v))
	}
	sort.Strings(diff)
	if r.Result != result || len(diff) > 0 {
		t.Fatalf("%s: result %s, want %s; %s\n%s\nstages:\n%s", what, r.Result, result, r.Error, strings.Join(diff, "\n"), r.lines())
	}
}

// rawFile uploads or removes a rule file as Wazuh's admin, as a person
// does on the Wazuh side, and answers Wazuh's error number (0 for none).
func (a *admin) rawFile(method, path string, data []byte) int {
	a.t.Helper()
	a.api("GET", "/", nil) // signs in
	req, _ := http.NewRequest(method, a.env["WAZUH_API_URL"]+path, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := a.http.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: no answer", method, strings.SplitN(path, "?", 2)[0])
	}
	defer res.Body.Close()
	var env struct {
		Error int `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&env)
	if res.StatusCode != 200 {
		return res.StatusCode
	}
	return env.Error
}

// read reads a content file as the manager's admin; nil when it is not
// there.
func (a *admin) read(kind, name string) []byte {
	a.t.Helper()
	a.api("GET", "/", nil)
	q := "?raw=true"
	switch kind {
	case "rules":
		q += "&relative_dirname=etc/rules"
	case "decoders":
		q += "&relative_dirname=etc/decoders"
	}
	req, _ := http.NewRequest("GET", a.env["WAZUH_API_URL"]+"/"+kind+"/files/"+name+q, nil)
	req.Header.Set("Authorization", "Bearer "+a.token)
	res, err := a.http.Do(req)
	if err != nil {
		a.t.Fatalf("GET %s: no answer", name)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		return nil
	}
	var b bytes.Buffer
	_, _ = b.ReadFrom(res.Body)
	return b.Bytes()
}

func (a *admin) present(kind, name string) bool { return a.read(kind, name) != nil }

// logtest runs one event through Wazuh's logtest as the admin, in a new
// session, and answers the rule id and level (0, 0 for none). The
// session's token stays in this function.
func (a *admin) logtest(event, format string) (int, int) {
	a.t.Helper()
	var out struct {
		Data struct {
			Token  string `json:"token"`
			Output struct {
				Rule struct {
					ID    string `json:"id"`
					Level int    `json:"level"`
				} `json:"rule"`
			} `json:"output"`
		} `json:"data"`
	}
	_ = json.Unmarshal(a.api("PUT", "/logtest", map[string]string{"event": event, "log_format": format, "location": "neodesk-live-test"}), &out)
	if out.Data.Token != "" {
		a.api("DELETE", "/logtest/sessions/"+out.Data.Token, nil)
	}
	id, _ := strconv.Atoi(out.Data.Output.Rule.ID)
	return id, out.Data.Output.Rule.Level
}

// manager runs a command in the manager's container, as an admin does on
// the manager, and answers its output.
func manager(t *testing.T, env map[string]string, script string) string {
	t.Helper()
	container := env["WAZUH_MANAGER_CONTAINER"]
	if container == "" {
		t.Fatal("the fixture names no manager container (WAZUH_MANAGER_CONTAINER)")
	}
	out, err := exec.Command("docker", "exec", container, "sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("in the manager's container: %v (%d bytes of output)", err, len(out))
	}
	return string(out)
}

// declare puts <list> lines into the <ruleset> section of the manager's
// ossec.conf inside the container, as an admin does by hand; remove takes
// them out again.
func declare(t *testing.T, env map[string]string, lists []string, remove bool) {
	t.Helper()
	for _, l := range lists {
		script := `sed -i '0,/<\/ruleset>/s//  <list>etc\/lists\/` + l + `<\/list>\n  <\/ruleset>/' /var/ossec/etc/ossec.conf`
		if remove {
			script = `sed -i '/<list>etc\/lists\/` + l + `<\/list>/d' /var/ossec/etc/ossec.conf`
		}
		manager(t, env, script)
	}
}

var pidFile = regexp.MustCompile(`wazuh-analysisd-(\d+)\.pid`)

// analysisd is the process id of the manager's analysisd: a restart
// changes it, a reload doesn't.
func analysisd(t *testing.T, env map[string]string) int {
	t.Helper()
	m := pidFile.FindStringSubmatch(manager(t, env, "ls /var/ossec/var/run/"))
	if m == nil {
		t.Fatal("analysisd has no pid file")
	}
	pid, _ := strconv.Atoi(m[1])
	return pid
}

// restartByAdmin restarts the manager inside its container, as the admin
// does after a run on Wazuh before 4.13, and waits for the API.
func restartByAdmin(t *testing.T, env map[string]string, adm *admin) {
	t.Helper()
	manager(t, env, "/var/ossec/bin/wazuh-control restart >/dev/null 2>&1 || true")
	waitForAPI(t, env, adm)
}

func waitForAPI(t *testing.T, env map[string]string, adm *admin) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	time.Sleep(5 * time.Second)
	for {
		adm.token = ""
		req, _ := http.NewRequest("POST", env["WAZUH_API_URL"]+"/security/user/authenticate", nil)
		req.SetBasicAuth(env["WAZUH_API_ADMIN_USER"], env["WAZUH_API_ADMIN_PASSWORD"])
		if res, err := adm.http.Do(req); err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the manager's API didn't come back")
		}
		time.Sleep(3 * time.Second)
	}
}

// reset takes every file of the pack and every list line of NeoDesk's out
// of the manager inside the container and restarts it, as an admin
// would: the tests before this one (the event delivery of
// TestLiveConnection) install the pack with install.sh.
func reset(t *testing.T, env map[string]string, adm *admin) {
	t.Helper()
	manager(t, env, `cd /var/ossec/etc && rm -f rules/0011-neodesk_rules.xml rules/0012-neodesk_*.xml rules/1000-neodesk_*.xml rules/zz_neodesk_live_site.xml decoders/0011-neodesk_decoders.xml decoders/0005-neodesk_*.xml lists/neodesk-* && sed -i '/etc\/lists\/neodesk-/d' ossec.conf`)
	restartByAdmin(t, env, adm)
}

// alerted sends a NeoDesk event to the manager through its API, as
// NeoDesk's API delivery does, and answers the rule of the alert
// analysisd wrote for it to alerts.json (0 when none came within 45 s).
// It proves what analysisd runs, not what is on disk.
func alerted(t *testing.T, env map[string]string, adm *admin) int {
	t.Helper()
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	mark := "live-" + hex.EncodeToString(b)
	event := `{"integration":"neodesk","neodesk":{"schema":1,"event":{"type":"session.started","category":"session","action":"session_started"},"device":{"name":"` + mark + `"}}}`
	var took struct {
		Data struct {
			Total int `json:"total_affected_items"`
		} `json:"data"`
		Error int `json:"error"`
	}
	// The event must be taken before "no alert" means anything
	if err := json.Unmarshal(adm.api("POST", "/events", map[string]any{"events": []string{event}}), &took); err != nil || took.Error != 0 || took.Data.Total != 1 {
		t.Fatalf("the manager's API didn't take the event (error %d, %d taken)", took.Error, took.Data.Total)
	}
	deadline := time.Now().Add(45 * time.Second)
	for {
		out := manager(t, env, "grep -h '"+mark+"' /var/ossec/logs/alerts/alerts.json || true")
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			var alert struct {
				Rule struct {
					ID string `json:"id"`
				} `json:"rule"`
			}
			if json.Unmarshal([]byte(line), &alert) == nil && alert.Rule.ID != "" {
				id, _ := strconv.Atoi(alert.Rule.ID)
				return id
			}
		}
		if time.Now().After(deadline) {
			return 0
		}
		time.Sleep(2 * time.Second)
	}
}

// packLayout is the files of the test's pack by what an install does with
// them: the lists, the rule files that use lists and the lists they use,
// and the rest.
type packLayout struct {
	all, lists, plain, needy, used []string
}

var listRef = regexp.MustCompile(`etc/lists/([A-Za-z0-9_.-]+)`)

func layoutOf(t *testing.T) packLayout {
	t.Helper()
	p, err := livePack(nil)(117000)
	if err != nil {
		t.Fatal(err)
	}
	var l packLayout
	used := map[string]bool{}
	for _, f := range p.Files {
		switch f.Dir {
		case "":
			continue
		case "etc/lists":
			l.lists = append(l.lists, f.Name)
			continue
		case "etc/rules":
			refs := listRef.FindAllStringSubmatch(string(f.Data), -1)
			if len(refs) == 0 {
				l.plain = append(l.plain, f.Name)
				break
			}
			l.needy = append(l.needy, f.Name)
			for _, r := range refs {
				used[r[1]] = true
			}
		default:
			l.plain = append(l.plain, f.Name)
		}
		l.all = append(l.all, f.Name)
	}
	for n := range used {
		l.used = append(l.used, n)
	}
	sort.Strings(l.used)
	return l
}

// TestLivePack installs the content pack through NeoDesk's API on a
// Wazuh that up.sh started (CI does for every version of versions.txt),
// with the connection's own narrow user. Every run is started by a client
// that drops the request as soon as it answered; the test follows the
// run through the status, as ndcli does, and holds it to exactly its
// stages, its result and its audit entry. That analysisd runs the pack
// is proven by an event sent to the manager whose alert in alerts.json
// names the pack's rule; that NeoDesk never restarted the manager by
// analysisd's process id, the same before and after each run.
//
//   - The first install is partial: the test's rule file uses a list the
//     manager doesn't declare. On Wazuh 4.13 and later analysisd reloads;
//     before, the run ends restart_needed, the status says waiting, the
//     test restarts the manager in its container, and the status says
//     loaded.
//   - A second install changes nothing.
//   - After the test declares the list, the next install completes the
//     pack.
//   - A site rule on one of the pack's rules makes the removal refuse and
//     put the files back.
//   - A pack whose rules file has a wrong level fails the spot check and
//     the files of before are back.
//   - A run that stops after its writes is put back by the recovery job.
//   - The removal takes the rule and decoder files and leaves the lists
//     and their lines, and names both.
func TestLivePack(t *testing.T) {
	env := liveWazuh(t)
	v, ok := core.ParseVersion(env["WAZUH_VERSION"])
	if !ok {
		t.Fatalf("WAZUH_VERSION %q", env["WAZUH_VERSION"])
	}
	reload := v.AtLeast(core.V(4, 13, 0))
	// Wazuh before 4.14 has no rule 2946: it leaves out the endpoint rule
	// 117911 that hangs on it, and the run names it
	var leftOut []core.PackLeftOut
	if !v.AtLeast(core.V(4, 14, 0)) {
		leftOut = []core.PackLeftOut{{RuleID: 117911, NeedsID: 2946}}
	}
	endpoint := func(want map[string]string) {
		if len(leftOut) > 0 {
			want["warnings 117911"] = core.StateWarning
		}
	}
	lay := layoutOf(t)
	adm := newAdmin(t, env)
	reset(t, env, adm)
	w := routetest.New(t, routetest.Options{DB: storetest.Migrated(t)})
	svc := w.Server.Deps().Wazuh
	// The test's pack, and the role naming its files, before the setup
	svc.SetPackSource(livePack(nil))
	t.Cleanup(func() { svc.SetPackSource(nil) })
	a := w.As("admin")
	body, _ := json.Marshal(map[string]any{"name": "Wazuh " + v.String(), "api_url": env["WAZUH_API_URL"], "ca_certs": env["CA"]})
	var made struct {
		ID string `json:"id"`
	}
	data(t, a.Do("POST", base, string(body)), &made)
	login, _ := json.Marshal(map[string]string{"api_user": env["WAZUH_API_ADMIN_USER"], "api_password": env["WAZUH_API_ADMIN_PASSWORD"]})
	var setup core.SetupResult
	data(t, a.Do("POST", base+"/"+made.ID+"/setup", string(login)), &setup)
	if !setup.OK {
		t.Fatalf("setup: %s", setup.Error)
	}
	// The narrow role may take a moment to show after the setup
	time.Sleep(5 * time.Second)
	conn, err := svc.Connection(t.Context(), made.ID)
	if err != nil {
		t.Fatal(err)
	}
	var policies struct {
		Data struct {
			Items []item `json:"affected_items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(adm.api("GET", "/security/policies?limit=500", nil), &policies)
	var actions []string
	for _, p := range policies.Data.Items {
		if strings.HasPrefix(p.Name, conn.APIUser+"-") {
			actions = append(actions, p.Policy.Actions...)
		}
	}
	if len(actions) == 0 || slices.Contains(actions, "cluster:restart") || slices.Contains(actions, "manager:restart") != reload {
		t.Fatalf("the role in Wazuh %s: %v", v, actions)
	}
	entries := 0
	run := func(op string) liveRun {
		t.Helper()
		pid := analysisd(t, env)
		// The client drops the request once the run answered
		ctx, cancel := context.WithCancel(t.Context())
		res, err := a.Copy().TryContext(ctx, "POST", base+"/"+made.ID+"/pack/"+op, "{}")
		cancel()
		if err != nil || res.Status != http.StatusAccepted {
			t.Fatalf("%s: %d %v", op, res.Status, err)
		}
		var started struct {
			Data liveRun `json:"data"`
		}
		_ = json.Unmarshal([]byte(res.Body), &started)
		deadline := time.Now().Add(4 * time.Minute)
		for {
			var st liveStatus
			data(t, a.Do("GET", base+"/"+made.ID+"/pack", ""), &st)
			// The run's end, then its audit entry written right after it
			if st.Run != nil && st.Run.ID == started.Data.ID && !st.Running && st.Run.State == "done" && st.Run.AuditWritten {
				if got := analysisd(t, env); got != pid {
					t.Errorf("%s: analysisd restarted during the run (pid %d, then %d)", op, pid, got)
				}
				if n := packEntries(w); n <= entries {
					t.Errorf("%s: no new audit entry", op)
				} else {
					entries = n
				}
				return *st.Run
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the run didn't end: %+v", op, st.Run)
			}
			time.Sleep(time.Second)
		}
	}
	status := func() liveStatus {
		var st liveStatus
		data(t, a.Do("GET", base+"/"+made.ID+"/pack", ""), &st)
		return st
	}
	sample := func(when string) {
		t.Helper()
		adm.token = ""
		for _, c := range []struct {
			event, format string
			id, level     int
		}{
			{`{"integration":"neodesk","neodesk":{"schema":1,"event":{"type":"session.started","category":"session","action":"session_started"}}}`, "json", 117063, 3},
			{`{"integration":"neodesk","neodesk":{"schema":1}}`, "json", 117000, 0},
			{"Dec  5 10:15:00 desk-01 neodesk: " + `{"integration":"neodesk","neodesk":{"schema":1,"event":{"type":"session.started","category":"session","action":"session_started"}}}`, "syslog", 117063, 3},
		} {
			if id, level := adm.logtest(c.event, c.format); id != c.id || level != c.level {
				t.Errorf("%s: logtest answered rule %d level %d, want %d level %d (%s)", when, id, level, c.id, c.level, c.format)
			}
		}
	}
	active := func(when string) {
		t.Helper()
		if id := alerted(t, env, adm); id != 117063 {
			t.Errorf("%s: the event's alert has rule %d, want 117063", when, id)
		}
	}
	set := func(want map[string]string, prefix, state string, names ...[]string) {
		for _, list := range names {
			for _, n := range list {
				want[prefix+" "+n] = state
			}
		}
	}
	// load sets the load stage and answers the result by version; before
	// 4.13 the test restarts the manager and the status shows it loaded
	load := func(want map[string]string, done string) string {
		if reload {
			want["load"] = "ok"
			return done
		}
		want["load"] = "waiting"
		return "restart_needed"
	}
	restarted := func(what string) {
		t.Helper()
		if reload {
			return
		}
		st := status()
		if st.Restart == nil || st.Restart.Loaded != "waiting" || st.Restart.Command == "" {
			t.Fatalf("%s: restart %+v", what, st.Restart)
		}
		restartByAdmin(t, env, adm)
		if st := status(); st.Restart == nil || st.Restart.Loaded != "loaded" {
			t.Fatalf("%s, after the admin's restart: %+v", what, st.Restart)
		}
		if st := status(); st.Restart != nil {
			t.Fatalf("%s, the next status still checks the restart: %+v", what, st.Restart)
		}
	}

	// 1. The first install, at the default budget. The rule files that use
	// lists stay out: the manager declares none of them
	want := map[string]string{"version": "ok", "declare": "waiting", "baseline": "ok", "snapshot": "ok", "read_back": "ok", "validate": "ok", "warnings": "ok", "logtest": "ok"}
	set(want, "read", "ok", lay.all)
	set(want, "upload", "ok", lay.plain, lay.lists)
	first := run("install")
	expect(t, "the first install", first, load(want, "partial"), want, false)
	for _, l := range lay.used {
		if !strings.Contains(first.lines(), "<list>etc/lists/"+l+"</list>") {
			t.Errorf("the declare stage doesn't name %s", l)
		}
	}
	t.Logf("Wazuh %s: install of pack version %d took %.1f s and %d requests at 30 requests a minute", v, first.Version, first.Seconds, first.Requests)
	data(t, a.Do("PATCH", base+"/"+made.ID, `{"request_budget_count":200}`), nil)
	if st := status(); st.Installed == nil || len(st.Installed.Partial) != len(lay.needy) {
		t.Errorf("installed: %+v", st.Installed)
	}
	if !reload {
		// The manager runs the rules of before until the admin restarts it
		if id := alerted(t, env, adm); id >= 117000 && id < 119000 {
			t.Errorf("before the admin's restart analysisd already raises the pack's rule %d", id)
		}
	}
	restarted("the first install")
	for _, f := range lay.needy {
		if adm.present("rules", f) {
			t.Errorf("%s went up although its lists are not declared", f)
		}
	}
	sample("after the first install")
	active("after the first install")

	// 2. Again: nothing changes
	want = map[string]string{"version": "ok", "declare": "waiting", "baseline": "ok", "snapshot": "ok", "warnings": "ok", "logtest": "ok", "load": "skipped"}
	set(want, "read", "ok", lay.all)
	set(want, "upload", "skipped", lay.plain, lay.lists)
	expect(t, "the second install", run("install"), "partial", want, false)

	// 3. The admin declares the lists; the next install completes the pack
	declare(t, env, lay.used, false)
	t.Cleanup(func() { declare(t, env, lay.used, true) })
	want = map[string]string{"version": "ok", "declare": "ok", "baseline": "ok", "snapshot": "ok", "read_back": "ok", "validate": "ok", "warnings": "ok", "logtest": "ok"}
	set(want, "read", "ok", lay.all)
	set(want, "upload", "skipped", lay.plain, lay.lists)
	set(want, "upload", "ok", lay.needy)
	endpoint(want)
	completing := run("install")
	expect(t, "the install after the declaration", completing, load(want, "installed"), want, false)
	if !slices.Equal(completing.LeftOut, leftOut) {
		t.Errorf("the install after the declaration left out %v, want %v", completing.LeftOut, leftOut)
	}
	restarted("the completing install")
	for _, f := range lay.needy {
		if !adm.present("rules", f) {
			t.Errorf("%s is not there", f)
		}
	}
	active("after the completing install")

	// 4. A site rule on one of the pack's rules: the removal refuses and
	// the files go back before analysisd ran without them
	site := []byte(`<group name="local,">
  <rule id="100100" level="12">
    <if_sid>117575</if_sid>
    <description>NeoDesk live test: a site rule on one of the pack's</description>
  </rule>
</group>
`)
	if e := adm.rawFile("PUT", "/rules/files/zz_neodesk_live_site.xml", site); e != 0 {
		t.Fatalf("site rule upload: %d", e)
	}
	refused := run("uninstall")
	want = map[string]string{"version": "ok", "declare": "warning", "baseline": "ok", "snapshot": "ok", "validate": "ok", "warnings": "failed"}
	set(want, "read", "ok", lay.plain, lay.needy)
	set(want, "remove", "ok", lay.plain, lay.needy)
	set(want, "restore", "ok", lay.plain, lay.needy)
	expect(t, "the removal under a site rule", refused, "refused", want, false)
	if !refused.Restored {
		t.Error("the refused removal didn't put the files back")
	}
	var codes []int
	for _, st := range refused.Stages {
		for _, wn := range st.Warnings {
			codes = append(codes, wn.Code)
		}
	}
	if fmt.Sprint(codes) != "[7617 7619]" {
		t.Errorf("warnings %v, want 7617 and 7619", codes)
	}
	sample("after the refused removal")
	active("after the refused removal")
	if e := adm.rawFile("DELETE", "/rules/files/zz_neodesk_live_site.xml", nil); e != 0 {
		t.Fatalf("site rule removal: %d", e)
	}

	// 5. A broken pack: rule 117063 with another level fails the check,
	// and the files of before are back
	before := adm.read("rules", pack.RulesFile)
	svc.SetPackSource(livePack(func(b []byte) []byte {
		return bytes.Replace(b, []byte(`<rule id="117063" level="3"`), []byte(`<rule id="117063" level="9"`), 1)
	}))
	broken := run("install")
	want = map[string]string{"version": "ok", "declare": "ok", "baseline": "ok", "snapshot": "ok", "read_back": "ok", "validate": "ok", "warnings": "ok",
		"upload " + pack.RulesFile: "ok", "restore " + pack.RulesFile: "ok"}
	set(want, "read", "ok", lay.all)
	set(want, "upload", "skipped", lay.lists)
	for _, f := range lay.all {
		if f != pack.RulesFile {
			want["upload "+f] = "skipped"
		}
	}
	endpoint(want)
	expect(t, "the broken pack", broken, "failed", want, true)
	if !broken.Restored || !strings.Contains(broken.lines(), "rule 117063 level 9") || !bytes.Equal(adm.read("rules", pack.RulesFile), before) {
		t.Errorf("broken pack: restored %v\n%s", broken.Restored, broken.lines())
	}
	sample("after the broken pack")
	active("after the broken pack")

	// 6. A run that stops after its writes: its lease runs out and the
	// recovery job puts the files of before back
	svc.SetPackSource(livePack(func(b []byte) []byte {
		return bytes.Replace(b, []byte(`<rule id="117063" level="3"`), []byte(`<rule id="117063" level="4"`), 1)
	}))
	svc.StopRunsAt("written")
	ctx, cancel := context.WithCancel(t.Context())
	res, err := a.Copy().TryContext(ctx, "POST", base+"/"+made.ID+"/pack/install", "{}")
	cancel()
	if err != nil || res.Status != http.StatusAccepted {
		t.Fatalf("the stopped install: %d %v", res.Status, err)
	}
	var stopped struct {
		Data liveRun `json:"data"`
	}
	if json.Unmarshal([]byte(res.Body), &stopped) != nil || stopped.Data.ID == "" {
		t.Fatalf("the stopped install's answer: %s", res.Body)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for adm.read("rules", pack.RulesFile) == nil || bytes.Equal(adm.read("rules", pack.RulesFile), before) {
		if time.Now().After(deadline) {
			t.Fatal("the stopped install never wrote")
		}
		time.Sleep(2 * time.Second)
	}
	time.Sleep(3 * time.Second)
	svc.StopRunsAt("")
	if res := a.Do("DELETE", base+"/"+made.ID, ""); res.Status != http.StatusConflict {
		t.Errorf("delete during the stopped run: %d", res.Status)
	}
	if err := svc.ExpirePackLease(t.Context()); err != nil {
		t.Fatal(err)
	}
	pid := analysisd(t, env)
	svc.RecoverPackRuns(t.Context())
	st := status()
	if st.Interrupted || st.Run == nil || !st.Run.Recovered || !st.Run.Restored || !st.Run.AuditWritten || !bytes.Equal(adm.read("rules", pack.RulesFile), before) {
		t.Fatalf("after the recovery job: %+v\n%s", st, st.Run.lines())
	}
	if got := analysisd(t, env); got != pid {
		t.Errorf("the recovery job restarted analysisd")
	}
	if st.Run.ID != stopped.Data.ID {
		t.Errorf("the job ended run %s, the stopped one was %s", st.Run.ID, stopped.Data.ID)
	}
	var adminUser, runUser string
	for _, row := range w.AuditRows() {
		cols := strings.Split(row, "|")
		switch {
		case strings.HasPrefix(row, "wazuh_connection_created|"):
			adminUser = cols[len(cols)-1]
		case strings.Contains(row, "(run "+stopped.Data.ID+")"):
			if runUser != "" {
				t.Errorf("the stopped run has two audit entries")
			}
			runUser = cols[len(cols)-1]
		}
	}
	if adminUser == "" || adminUser == "0" || runUser != adminUser {
		t.Errorf("the stopped run's audit entry names user %q, the admin who started it is %q", runUser, adminUser)
	}
	sample("after the recovery")
	active("after the recovery")
	svc.SetPackSource(livePack(nil))

	// 7. The removal: the rule and decoder files go, the lists and their
	// lines stay and are named
	listBytes := func() map[string]string {
		out := map[string]string{}
		for _, l := range lay.lists {
			out[l] = string(adm.read("lists", l))
		}
		return out
	}
	listLines := func() string {
		return manager(t, env, `grep -o '<list>[^<]*</list>' /var/ossec/etc/ossec.conf || true`)
	}
	listsBefore, linesBefore := listBytes(), listLines()
	for _, l := range lay.used {
		if !strings.Contains(linesBefore, "<list>etc/lists/"+l+"</list>") {
			t.Fatalf("the container's ossec.conf lacks the line of %s", l)
		}
	}
	removed := run("uninstall")
	want = map[string]string{"version": "ok", "declare": "warning", "baseline": "ok", "snapshot": "ok", "validate": "ok", "warnings": "ok"}
	set(want, "read", "ok", lay.plain, lay.needy)
	set(want, "remove", "ok", lay.plain, lay.needy)
	expect(t, "the removal", removed, load(want, "removed"), want, false)
	restarted("the removal")
	for _, l := range lay.used {
		if !strings.Contains(removed.lines(), "<list>etc/lists/"+l+"</list>") {
			t.Errorf("the removal doesn't name the line of %s", l)
		}
	}
	if after := listBytes(); fmt.Sprint(after) != fmt.Sprint(listsBefore) {
		t.Errorf("the lists changed with the removal")
	}
	for l, b := range listsBefore {
		if b == "" {
			t.Errorf("the list %s is not on the manager", l)
		}
	}
	if after := listLines(); after != linesBefore {
		t.Errorf("the <list> lines of ossec.conf changed with the removal:\n%s\nwas:\n%s", after, linesBefore)
	}
	for _, f := range append(append([]string(nil), lay.plain...), lay.needy...) {
		kind := "rules"
		if f == pack.DecodersFile {
			kind = "decoders"
		}
		if adm.present(kind, f) {
			t.Errorf("%s is still on the manager", f)
		}
	}
	if id, _ := adm.logtest(`{"integration":"neodesk","neodesk":{"schema":1}}`, "json"); id >= 117000 && id < 118000 {
		t.Errorf("after the removal logtest still answers rule %d", id)
	}
	if id := alerted(t, env, adm); id >= 117000 && id < 118000 {
		t.Errorf("after the removal analysisd still raises rule %d", id)
	}
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, "wazuh_pack_") && strings.HasSuffix(row, "|0") {
			t.Errorf("an entry without the person who started the run: %s", row)
		}
	}
}

// packEntries counts the audit entries of content pack runs.
func packEntries(w *routetest.World) int {
	n := 0
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, "wazuh_pack_") {
			n++
		}
	}
	return n
}
