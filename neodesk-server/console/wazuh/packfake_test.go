package wazuh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
)

// manager is a Wazuh manager's content API in memory, in the shapes a
// real 4.14.11 answered (measured 2026-12-06): the files in etc/rules,
// etc/decoders and etc/lists, validation, the analysisd reload and
// logtest. Files come back as Wazuh's API reads them, in Python's text
// mode: CRLF as LF. Logtest judges an event the way the pack's rules would,
// from the files on disk at the moment a session starts: the rule a
// vector expects, with the level the rules file on disk gives that id,
// none when the rules file is gone. Site rules hang on ids (siteRules:
// rule id to parent id); one whose parent is missing gives warning 7617.
type manager struct {
	t       *testing.T
	mu      sync.Mutex
	version string
	files   map[string][]byte // "rules/<name>" and the like
	// loaded is what analysisd runs: the files of the last reload or
	// restart by the admin
	loaded map[string][]byte
	// siteRules are rules of the site: id -> the id they hang on
	siteRules map[int]int
	// missingStock are the warnings of a ruleset that lacks rules of
	// Wazuh's own the endpoint file hangs on, while that file is there
	missingStock []string
	// vectors by event line, from the shipped pack
	vectors  map[string]pack.Vector
	base     int
	sessions map[string]map[string][]byte
	nextTok  int
	reloads  int
	// failReload fails that many reloads with Wazuh's error 1914
	failReload int
	writes     []string
	// fail answers a request first when it returns true
	fail func(r *http.Request) (status int, body string, ok bool)
	// block, when set, holds every PUT of a file until it is closed or
	// its client gives up; limit answers a request ("PUT /rules/files/x")
	// once with 429 and a Retry-After of that many seconds
	block chan struct{}
	limit map[string]int
	// declared are the lists ossec.conf declares, by node ("" for a
	// single manager; a cluster has master and worker)
	declared map[string][]string
	cluster  bool
	// syncAfter is how many questions the worker still answers that it
	// doesn't have the master's files; workerStarted its analysisd's start
	syncAfter     int
	workerStarted time.Time
	// logs are the lines of each node's log, the newest first, noLogs that
	// Wazuh doesn't answer them
	logs   map[string][]map[string]any
	noLogs bool
	// started is analysisd's start; the admin's restart moves it on
	started time.Time
	// audit is the audit log of the service of the test
	audit *auditLog
	// corrupt names a file whose upload the manager stores changed
	corrupt string
	// stealer: a site rule (value) answers the event of a pack rule (key)
	// without hanging on it
	stealer map[int]int
}

func newManager(t *testing.T, version string) *manager {
	m := &manager{t: t, version: version, files: map[string][]byte{}, loaded: map[string][]byte{}, siteRules: map[int]int{},
		vectors: map[string]pack.Vector{}, base: catalogue.DefaultBase, sessions: map[string]map[string][]byte{},
		declared: map[string][]string{}, limit: map[string]int{}, started: time.Now().Add(-time.Hour), workerStarted: time.Now().Add(-time.Hour), audit: &auditLog{}}
	// The admin declared the shipped pack's lists, as the README asks
	shippedLists := []string{"audit-keys"}
	for _, l := range catalogue.Lists() {
		shippedLists = append(shippedLists, l.Name)
	}
	for _, node := range []string{"", "master", "worker"} {
		m.declared[node] = append([]string(nil), shippedLists...)
	}
	p, err := pack.Generate(pack.Options{})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := p.File(pack.VectorsFile)
	sc := bufio.NewScanner(bytes.NewReader(f.Data))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		// Vectors that differ only in the program name share an event and
		// a way: the rule is the event's, the program name decides the
		// decoder. A device line's rule also depends on where it came
		// from (pack.Vector.Location), so the way is part of the key
		var v pack.Vector
		if json.Unmarshal(sc.Bytes(), &v) == nil {
			modes := v.Modes
			if len(modes) == 0 {
				modes = []string{pack.ModeJSON, pack.ModeSyslog}
			}
			for _, mode := range modes {
				key := vectorKey(v.Event, mode, v.Location)
				if old, ok := m.vectors[key]; !ok || old.Offset == pack.NoRule {
					m.vectors[key] = v
				}
			}
		}
	}
	return m
}

// world is a fake Wazuh with the security API of the setup tests and a
// manager, and a service with a connection to it.
func packWorld(t *testing.T, version string) (*fake, *manager, *Service, *Connection) {
	t.Helper()
	f := newFake(t)
	sec := newWazuhSecurity()
	m := newManager(t, version)
	secHandle := sec.handle(f)
	f.handle = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if m.handle(w, r, body) {
			return true
		}
		return secHandle(w, r, body)
	}
	s := testService(t, nil)
	s.o.AuditAs, s.o.AuditHas = m.audit.write, m.audit.has
	c := connectFor(t, s, f)
	return f, m, s, c
}

func (m *manager) json(w http.ResponseWriter, status int, v any) {
	raw, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func items(affected []any, failed []any) map[string]any {
	if affected == nil {
		affected = []any{}
	}
	if failed == nil {
		failed = []any{}
	}
	e := 0
	if len(failed) > 0 {
		e = 2
		if len(affected) == 0 {
			e = 1
		}
	}
	return map[string]any{"data": map[string]any{"affected_items": affected, "total_affected_items": len(affected),
		"total_failed_items": len(failed), "failed_items": failed}, "message": "upstream words", "error": e}
}

func failedItem(code int, msg, id string) any {
	return map[string]any{"error": map[string]any{"code": code, "message": msg, "remediation": "upstream words"}, "id": []any{id}}
}

var filePathRe = regexp.MustCompile(`^/(rules|decoders|lists)/files/([A-Za-z0-9_.-]+)$`)

var missingCode = map[string]int{"rules": 1415, "decoders": 1503, "lists": 1802}

func (m *manager) handle(w http.ResponseWriter, r *http.Request, body []byte) bool {
	m.mu.Lock()
	fail, block := m.fail, m.block
	m.mu.Unlock()
	if fail != nil {
		if status, b, ok := fail(r); ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(b))
			return true
		}
	}
	key := r.Method + " " + r.URL.Path
	// A cluster's master answers the cluster's paths like its own
	if m.cluster {
		switch key {
		case "GET /cluster/status":
			m.json(w, 200, map[string]any{"data": map[string]any{"enabled": "yes", "running": "yes"}, "error": 0})
			return true
		case "GET /cluster/local/info":
			m.json(w, 200, items([]any{map[string]any{"node": "master", "cluster": "wazuh"}}, nil))
			return true
		case "GET /cluster/configuration/validation":
			if r.URL.Query().Get("nodes_list") == "master" {
				key = "GET /manager/configuration/validation"
			}
		}
	}
	if key == "GET /" {
		m.json(w, 200, map[string]any{"data": map[string]any{"api_version": m.version, "hostname": "wazuh.manager"}, "error": 0})
		return true
	}
	if fm := filePathRe.FindStringSubmatch(r.URL.Path); fm != nil {
		if r.Method == http.MethodPut && block != nil {
			// A request whose client gave up lands nowhere
			select {
			case <-block:
			case <-r.Context().Done():
				return true
			}
		}
		m.mu.Lock()
		limit := m.limit[r.Method+" "+r.URL.Path]
		delete(m.limit, r.Method+" "+r.URL.Path)
		m.mu.Unlock()
		if limit > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(limit))
			m.json(w, 429, map[string]any{"title": "Too Many Requests", "error": 6000})
			return true
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		kind, name := fm[1], fm[2]
		path := kind + "/" + name
		switch r.Method {
		case http.MethodGet:
			data, ok := m.files[path]
			if !ok {
				m.json(w, 200, items(nil, []any{failedItem(missingCode[kind], "upstream words", name)}))
				return true
			}
			ct := "application/xml; charset=utf-8"
			if kind == "lists" {
				ct = "text/plain; charset=utf-8"
			}
			w.Header().Set("Content-Type", ct)
			_, _ = w.Write(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")))
		case http.MethodPut:
			if len(body) == 0 {
				m.json(w, 400, map[string]any{"title": "Bad Request", "error": 1912})
				return true
			}
			if _, ok := m.files[path]; ok && r.URL.Query().Get("overwrite") != "true" {
				m.json(w, 200, items(nil, []any{failedItem(1905, "File could not be updated, it already exists", path)}))
				return true
			}
			if bytes.Contains(body, []byte("BROKEN-UPLOAD")) {
				m.json(w, 200, items(nil, []any{failedItem(1113, "XML syntax error: (5107): Syntax error on tag 'bogus' in rule 117000", "etc/"+path)}))
				return true
			}
			m.files[path] = append([]byte(nil), body...)
			if name == m.corrupt {
				m.files[path] = append(m.files[path], '\n')
			}
			what := "put "
			if r.URL.Query().Get("overwrite") == "true" {
				what = "overwrite "
			}
			m.writes = append(m.writes, what+path)
			m.json(w, 200, items([]any{"etc/" + path}, nil))
		case http.MethodDelete:
			if _, ok := m.files[path]; !ok {
				m.json(w, 200, items(nil, []any{failedItem(1906, "File does not exist", "etc/"+path)}))
				return true
			}
			delete(m.files, path)
			m.writes = append(m.writes, "delete "+path)
			m.json(w, 200, items([]any{"etc/" + path}, nil))
		}
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if node, ok := strings.CutPrefix(key, "GET /cluster/"); ok && strings.HasSuffix(node, "/configuration") && m.cluster {
		node = strings.TrimSuffix(node, "/configuration")
		m.json(w, 200, items([]any{map[string]any{"ruleset": map[string]any{"list": listPaths(m.declared[node])}}}, nil))
		return true
	}
	switch key {
	case "GET /manager/configuration":
		m.json(w, 200, items([]any{map[string]any{"ruleset": map[string]any{"list": listPaths(m.declared[""])}}}, nil))
	case "GET /cluster/nodes":
		m.json(w, 200, items([]any{map[string]any{"name": "worker", "type": "worker"}, map[string]any{"name": "master", "type": "master"}}, nil))
	case "GET /cluster/ruleset/synchronization":
		synced := m.syncAfter <= 0
		m.syncAfter--
		m.json(w, 200, items([]any{map[string]any{"name": "master", "synced": true}, map[string]any{"name": "worker", "synced": synced}}, nil))
	case "GET /cluster/master/daemons/stats", "GET /cluster/worker/daemons/stats":
		at := m.started
		if key == "GET /cluster/worker/daemons/stats" {
			at = m.workerStarted
		}
		m.json(w, 200, items([]any{map[string]any{"name": "wazuh-analysisd", "uptime": at.UTC().Format(time.RFC3339)}}, nil))
	case "GET /cluster/master/logs", "GET /cluster/worker/logs":
		if m.noLogs {
			m.json(w, 403, map[string]any{"title": "Permission Denied", "error": 4000})
			return true
		}
		out := []any{}
		for _, l := range m.logs[strings.Split(key, "/")[2]] {
			q := r.URL.Query()
			if tag := q.Get("tag"); (tag == "" || l["tag"] == tag) && strings.Contains(l["description"].(string), q.Get("search")) && strconv.Itoa(len(out)) != q.Get("limit") {
				out = append(out, l)
			}
		}
		m.json(w, 200, items(out, nil))
	case "GET /manager/daemons/stats":
		m.json(w, 200, items([]any{map[string]any{"name": "wazuh-analysisd", "uptime": m.started.UTC().Format(time.RFC3339)}}, nil))
	case "GET /rules":
		var out []any
		for _, f := range strings.Split(r.URL.Query().Get("rule_ids"), ",") {
			id, _ := strconv.Atoi(f)
			if parent, ok := m.siteRules[id]; ok {
				out = append(out, map[string]any{"id": id, "details": map[string]any{"if_sid": strconv.Itoa(parent)}})
			}
		}
		m.json(w, 200, items(out, nil))
	case "GET /manager/configuration/validation":
		if bytes.Contains(m.files["rules/"+pack.RulesFile], []byte("BROKEN-VALIDATION")) {
			m.json(w, 200, items(nil, []any{failedItem(1908, "Error validating configuration: (1220): Error loading the rules: 'etc/rules/0011-neodesk_rules.xml'.", "manager")}))
			return true
		}
		m.json(w, 200, items([]any{map[string]any{"name": "manager", "status": "OK"}}, nil))
	case "PUT /manager/analysisd/reload":
		v, _ := ParseVersion(m.version)
		if !v.AtLeast(V(4, 13, 0)) {
			m.json(w, 404, map[string]any{"title": "Not Found"})
			return true
		}
		m.reloads++
		if m.failReload > 0 {
			m.failReload--
			m.json(w, 200, items(nil, []any{failedItem(1914, "Error reloading ruleset", "manager")}))
			return true
		}
		m.loaded = copyFiles(m.files)
		msg := "Ruleset reload request sent successfully."
		if ws := m.warningsOf(m.files); len(ws) > 0 {
			msg = strings.Join(ws, ", ")
		}
		m.json(w, 200, items([]any{map[string]any{"name": "manager", "msg": msg}}, nil))
	case "PUT /logtest":
		var req struct {
			Token, Event, LogFormat, Location string
		}
		var raw map[string]string
		_ = json.Unmarshal(body, &raw)
		req.Token, req.Event, req.LogFormat, req.Location = raw["token"], raw["event"], raw["log_format"], raw["location"]
		files, ok := m.sessions[req.Token]
		var messages []string
		if !ok {
			// A new session loads the files on disk
			m.nextTok++
			req.Token = fmt.Sprintf("%08x", m.nextTok)
			files = copyFiles(m.files)
			m.sessions[req.Token] = files
			for _, w := range m.warningsOf(files) {
				messages = append(messages, "WARNING: "+w)
			}
			messages = append(messages, "INFO: (7202): Session initialized with token '"+req.Token+"'")
		}
		out := m.judge(files, req.Event, req.LogFormat, req.Location)
		m.json(w, 200, map[string]any{"error": 0, "data": map[string]any{"messages": messages, "token": req.Token, "output": out, "alert": false, "codemsg": 0}})
	default:
		if strings.HasPrefix(key, "DELETE /logtest/sessions/") {
			delete(m.sessions, strings.TrimPrefix(r.URL.Path, "/logtest/sessions/"))
			m.json(w, 200, map[string]any{"error": 0, "data": map[string]any{"messages": []string{"INFO: (7206): closed"}, "codemsg": 0}})
			return true
		}
		return false
	}
	return true
}

// restartByAdmin is the admin restarting the manager: analysisd runs the
// files on disk and has a new start.
func (m *manager) restartByAdmin() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loaded = copyFiles(m.files)
	m.started = time.Now().Add(time.Second)
}

// running reports whether analysisd runs a file with this text.
func (m *manager) running(kind, name string, data []byte) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	got, ok := m.loaded[kind+"/"+name]
	return ok && bytes.Equal(got, data)
}

// auditLog keeps the entries the runs wrote, with their actors.
type auditLog struct {
	mu      sync.Mutex
	entries []string
	fail    bool
}

func (a *auditLog) has(_ context.Context, mark string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range a.entries {
		if strings.Contains(e, mark) {
			return true, nil
		}
	}
	return false, nil
}

// count is how many entries hold mark.
func (a *auditLog) count(mark string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, e := range a.entries {
		if strings.Contains(e, mark) {
			n++
		}
	}
	return n
}

func (a *auditLog) write(_ context.Context, who RunActor, action, details string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail {
		return errors.New("the audit log is full")
	}
	a.entries = append(a.entries, fmt.Sprintf("%d/%d %s %s|%s", who.UserID, who.ActorID, who.IP, action, details))
	return nil
}

func listPaths(names []string) []string {
	out := []string{}
	for _, n := range names {
		out = append(out, "etc/lists/"+n)
	}
	return out
}

func copyFiles(in map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

var syslogLine = regexp.MustCompile(`^[A-Z][a-z]{2} [ 0-9]\d \d\d:\d\d:\d\d \S+ ([^:\[ ]+)(?:\[\d+\])?: (.*)$`)

var ruleLevel = regexp.MustCompile(`<rule id="(\d+)" level="(\d+)"`)

func (m *manager) levels(files map[string][]byte) map[int]int {
	out := map[int]int{}
	for _, mm := range ruleLevel.FindAllSubmatch(files["rules/"+pack.RulesFile], -1) {
		id, _ := strconv.Atoi(string(mm[1]))
		lv, _ := strconv.Atoi(string(mm[2]))
		out[id] = lv
	}
	return out
}

var listRef = regexp.MustCompile(`etc/lists/([A-Za-z0-9_.-]+)`)

// warningsOf are Wazuh's warnings for the site rules whose parent is gone,
// for rules that use a list ossec.conf doesn't declare (7616) and for a
// declared list that is missing (1103).
func (m *manager) warningsOf(files map[string][]byte) []string {
	lv := m.levels(files)
	var out []string
	for path, data := range files {
		if !strings.HasPrefix(path, "rules/") {
			continue
		}
		for _, ref := range listRef.FindAllStringSubmatch(string(data), -1) {
			if !slices.ContainsFunc(m.declared[""], func(d string) bool { return ListName(d) == ListName(ref[1]) }) {
				out = append(out, fmt.Sprintf("(7616): List 'etc/lists/%s' could not be loaded. Rule '117901' will be ignored.", ref[1]))
			}
		}
	}
	for _, name := range m.declared[""] {
		if _, ok := files["lists/"+name]; !ok && strings.HasPrefix(name, "neodesk") {
			out = append(out, fmt.Sprintf("(1103): Could not open file 'etc/lists/%s' due to [(2)-(No such file or directory)].", name))
		}
	}
	if _, ok := files["rules/"+pack.EndpointFile]; ok {
		out = append(out, m.missingStock...)
	}
	for id, parent := range m.siteRules {
		if _, ok := lv[parent]; !ok {
			out = append(out, fmt.Sprintf("(7617): Signature ID '%d' was not found and will be ignored in the 'if_sid' option of rule '%d'.", parent, id),
				fmt.Sprintf("(7619): Empty 'if_sid' value. Rule '%d' will be ignored.", id))
		}
	}
	return out
}

// judge answers an event as the pack on disk would.
// vectorKey finds a vector by its event, how it is sent and, as JSON,
// where it comes from ("" for NeoDesk's own event file).
func vectorKey(event, mode, location string) string {
	if mode == pack.ModeSyslog || location == checkJSONLocation {
		location = ""
	}
	return event + "\x00" + mode + "\x00" + location
}

func (m *manager) judge(files map[string][]byte, event, format, location string) map[string]any {
	decoder := "json"
	line := event
	if format == "syslog" {
		// The pre-decoder takes the program name and strips a pid; the
		// pack's decoder takes the program neodesk
		m := syslogLine.FindStringSubmatch(event)
		if m == nil || m[1] != "neodesk" {
			return map[string]any{"decoder": map[string]any{}}
		}
		line = m[2]
		if _, ok := files["decoders/"+pack.DecodersFile]; !ok {
			return map[string]any{"decoder": map[string]any{}}
		}
		decoder = "neodesk"
	}
	out := map[string]any{"decoder": map[string]any{"name": decoder}}
	mode := pack.ModeJSON
	if format == "syslog" {
		mode = pack.ModeSyslog
	}
	v, ok := m.vectors[vectorKey(line, mode, location)]
	if !ok || v.Offset == pack.NoRule {
		return out
	}
	id := m.base + v.Offset
	lv, ok := m.levels(files)[id]
	if !ok {
		return out
	}
	if site, ok := m.stealer[id]; ok {
		out["rule"] = map[string]any{"id": strconv.Itoa(site), "level": 12, "groups": []string{"local"}}
		return out
	}
	// A site rule that hangs on the expected rule answers instead
	for site, parent := range m.siteRules {
		if parent == id {
			out["rule"] = map[string]any{"id": strconv.Itoa(site), "level": 12, "groups": []string{"local"}}
			return out
		}
	}
	rule := map[string]any{"id": strconv.Itoa(id), "level": lv, "groups": v.Groups}
	for k, val := range map[string][]string{"pci_dss": v.PCIDSS, "gdpr": v.GDPR, "hipaa": v.HIPAA, "nist_800_53": v.NIST80053, "tsc": v.TSC} {
		if len(val) > 0 {
			rule[k] = val
		}
	}
	if len(v.MITRE) > 0 {
		rule["mitre"] = map[string]any{"id": v.MITRE}
	}
	out["rule"] = rule
	return out
}

// shipped is the pack the server ships, at the default base.
func shipped(t *testing.T) *pack.Pack {
	t.Helper()
	p, err := pack.Generate(pack.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// brokenPack is the shipped pack with its rules file changed by edit.
func brokenPack(t *testing.T, edit func([]byte) []byte) func(int) (*pack.Pack, error) {
	return func(base int) (*pack.Pack, error) {
		p, err := pack.Generate(pack.Options{Base: base})
		if err != nil {
			return nil, err
		}
		out := *p
		out.Files = append([]pack.File(nil), p.Files...)
		for i, f := range out.Files {
			if f.Name == pack.RulesFile {
				out.Files[i].Data = edit(append([]byte(nil), f.Data...))
			}
		}
		return &out, nil
	}
}

// listPack is the shipped pack with a list and a correlation rule file
// that uses it, as the correlation rules bring them.
func listPack(t *testing.T, edit func([]byte) []byte) func(int) (*pack.Pack, error) {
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
		out.Files = append(out.Files,
			pack.File{Name: "neodesk-test-list", Kind: "list", Dir: "etc/lists", Data: []byte("desk.example.com:server\n")},
			pack.File{Name: "0013-neodesk_test.xml", Kind: "correlation", Dir: "etc/rules",
				Data: []byte(pack.Marker + "\n<!--\n  NeoDesk content pack for Wazuh 4.x, version 6: correlation.\n  Rule ids 117000 to 117999.\n-->\n" +
					"<group name=\"neodesk,\"><rule id=\"117990\" level=\"10\"><if_sid>117000</if_sid><list field=\"x\" lookup=\"match_key\">etc/lists/neodesk-test-list</list><description>NeoDesk: x</description></rule></group>\n")})
		return &out, nil
	}
}
