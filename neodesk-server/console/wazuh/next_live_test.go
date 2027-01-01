package wazuh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The weekly check of the next Wazuh (.github/workflows/wazuh-next.yml):
// every read-only call of Client against the newest Wazuh 5 release
// candidate that .github/test-wazuh/next.sh started, once through the v4
// client on purpose (what of 4.x still answers?) and once through v5.
// Each call makes one line of a table: whether it answered as in 4.x,
// answered differently (how), or is gone (the request, its status and
// Wazuh's error). The outcome of a call never fails the test; only a
// check that can't run does.

// nextCall is one read-only call of Client, made the same way through
// both clients. An agent id, a manager name and a 4.x version are given
// on purpose, so v4 sends its requests instead of refusing early. The
// note says what came back where that is worth a line and stays the same
// from run to run on a fresh Wazuh.
type nextCall struct {
	name string
	run  func(ctx context.Context, cl Client, n nextTarget) (note string, err error)
}

// nextTarget is what the calls are made about.
type nextTarget struct {
	manager string
	agent   stateAgent
}

// nextVersion is the 4.x version the calls that depend on one are made
// for: the newest NeoDesk knows.
var nextVersion = V(4, 14, 0)

var nextCalls = []nextCall{
	{"Login", func(ctx context.Context, cl Client, _ nextTarget) (string, error) { return "", cl.Login(ctx) }},
	{"Info", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		info, err := cl.Info(ctx)
		return fmt.Sprintf("version %s, cluster known %v, running %v", info.Version, info.Cluster.Known, info.Cluster.Running), err
	}},
	{"OwnPermissions", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		g, err := cl.OwnPermissions(ctx)
		return fmt.Sprintf("%d actions", len(g.Actions)), err
	}},
	{"Agents", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		page, err := cl.Agents(ctx, AgentQuery{Limit: 10})
		if page == nil {
			return "", err
		}
		ids := []string{}
		for _, a := range page.Agents {
			ids = append(ids, a.ID)
		}
		return fmt.Sprintf("%d agents [%s]", page.Total, strings.Join(ids, " ")), err
	}},
	{"AgentLabels", func(ctx context.Context, cl Client, n nextTarget) (string, error) {
		_, err := cl.AgentLabels(ctx, n.agent.ID)
		return "", err
	}},
	{"AgentKey", func(ctx context.Context, cl Client, n nextTarget) (string, error) {
		// what it read stays here: a key is a secret
		_, err := cl.AgentKey(ctx, n.agent.ID, n.agent.Name)
		return "", err
	}},
	{"AgentGroupExists", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		ok, err := cl.AgentGroupExists(ctx, "default")
		return fmt.Sprintf("group default exists: %v", ok), err
	}},
	{"UpgradeResults", func(ctx context.Context, cl Client, n nextTarget) (string, error) {
		_, err := cl.UpgradeResults(ctx, []string{n.agent.ID})
		return "", err
	}},
	{"IndexerLogin", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		_, err := cl.IndexerLogin(ctx)
		return "", err
	}},
	{"IndexerHealth", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		h, err := cl.IndexerHealth(ctx)
		return fmt.Sprintf("%d node", h.Nodes), err
	}},
	{"FindEvent", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		now := time.Now()
		_, err := cl.FindEvent(ctx, "", now.Add(-time.Hour), now)
		return "", err
	}},
	{"ReadIndex alerts", func(ctx context.Context, cl Client, _ nextTarget) (string, error) { return readIndex(ctx, cl, 0, true) }},
	{"ReadIndex vulnerabilities", func(ctx context.Context, cl Client, _ nextTarget) (string, error) { return readIndex(ctx, cl, 1, true) }},
	{"ReadIndex inventory", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		return readIndex(ctx, cl, 2, false)
	}},
	{"Alerts", func(ctx context.Context, cl Client, n nextTarget) (string, error) {
		now := time.Now()
		_, err := cl.Alerts(ctx, AlertQuery{From: now.Add(-24 * time.Hour), To: now, Manager: n.manager, Size: 10, MinLevel: 3})
		return "", err
	}},
	{"VulnerabilitySummary", func(ctx context.Context, cl Client, n nextTarget) (string, error) {
		_, err := cl.VulnerabilitySummary(ctx, n.manager, []stateAgent{n.agent})
		return "", err
	}},
	{"SCASummary", func(ctx context.Context, cl Client, n nextTarget) (string, error) {
		_, err := cl.SCASummary(ctx, n.agent)
		return "", err
	}},
	{"InventorySummary", func(ctx context.Context, cl Client, n nextTarget) (string, error) {
		_, err := cl.InventorySummary(ctx, nextVersion, n.manager, []stateAgent{n.agent})
		return "", err
	}},
	{"StateList packages", func(ctx context.Context, cl Client, n nextTarget) (string, error) {
		l, err := cl.StateList(ctx, nextVersion, n.manager, n.agent, StateListQuery{Kind: "packages", Limit: 10})
		return l.State, err
	}},
	{"StateList vulnerabilities", func(ctx context.Context, cl Client, n nextTarget) (string, error) {
		l, err := cl.StateList(ctx, nextVersion, n.manager, n.agent, StateListQuery{Kind: ListVulnerabilities, Limit: 10})
		return l.State, err
	}},
	{"ReadFile", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		_, found, err := cl.ReadFile(ctx, FileRules, "local_rules.xml")
		return fmt.Sprintf("found %v", found), err
	}},
	{"Validate", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		_, err := cl.Validate(ctx)
		return "", err
	}},
	{"DeclaredLists", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		_, err := cl.DeclaredLists(ctx)
		return "", err
	}},
	{"AnalysisdStarted", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		_, err := cl.AnalysisdStarted(ctx)
		return "", err
	}},
	{"RuleParents", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		_, err := cl.RuleParents(ctx, []int{5715})
		return "", err
	}},
	{"ActiveResponseCommands", func(ctx context.Context, cl Client, _ nextTarget) (string, error) {
		cmds, err := cl.ActiveResponseCommands(ctx)
		return fmt.Sprintf("%d commands", len(cmds)), err
	}},
}

// nextWrites are the calls of Client that change Wazuh, and the ones that
// make no request: the check leaves them out.
var nextWrites = []string{
	"RegisterAgent", "AssignAgentGroup", "RemoveAgentGroup", "CreateAgentGroup", "UpgradeAgents", "RemoveAgent", "IngestEvents", "RunActiveResponse",
	"SetUp", "Teardown", "PutFile", "DeleteFile", "Reload", "Logtest", "CloseLogtest",
	"Supported", "Untested", "Capabilities", "Roles", "PatternAvailable", "ManagerAgent", "DeviceStateAvailable", "CanReload",
}

// readIndex notes whether the pattern is readable and, with indices,
// whether an index matches it. 5.0's indexer makes its inventory indices
// while its setup plugin starts (.wazuh-setup-status), which the fixture
// doesn't wait for: whether they exist yet depends on timing.
func readIndex(ctx context.Context, cl Client, i int, indices bool) (string, error) {
	acc, err := cl.ReadIndex(ctx, v4IndexPatterns[i])
	if !indices {
		return fmt.Sprintf("readable %v", acc.Readable), err
	}
	return fmt.Sprintf("readable %v, indices %v", acc.Readable, acc.Indices), err
}

// Every method of Client is either a read-only call of the weekly check
// or named as one it leaves out: a new method must be put on one side.
func TestNextCheckCoversEveryCall(t *testing.T) {
	sorted := map[string]bool{}
	for _, c := range nextCalls {
		sorted[strings.Fields(c.name)[0]] = true
	}
	for _, name := range nextWrites {
		if sorted[name] {
			t.Errorf("%s is both a call of the check and left out", name)
		}
		sorted[name] = true
	}
	it := reflect.TypeFor[Client]()
	for i := range it.NumMethod() {
		if name := it.Method(i).Name; !sorted[name] {
			t.Errorf("Client.%s is neither a call of the weekly check (nextCalls) nor left out (nextWrites)", name)
		}
		delete(sorted, it.Method(i).Name)
	}
	for name := range sorted {
		t.Errorf("%s is no method of Client", name)
	}
	if len(v4IndexPatterns) != 3 {
		t.Errorf("%d index patterns: give each its ReadIndex call", len(v4IndexPatterns))
	}
}

// requestLog records the requests of one call, on both sides in their
// order: method, path, status and Wazuh's error of an answer that is not
// 2xx.
type requestLog struct {
	mu      sync.Mutex
	entries []string
}

// logged is a transport that writes into a requestLog.
type logged struct {
	log  *requestLog
	next http.RoundTripper
}

func (l logged) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := l.next.RoundTrip(r)
	entry := r.Method + " " + r.URL.Path
	switch {
	case err != nil:
		entry += " no answer"
	case res.StatusCode >= 300:
		body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		_ = res.Body.Close()
		res.Body = io.NopCloser(bytes.NewReader(body))
		entry += fmt.Sprintf(" %d%s", res.StatusCode, wazuhErrorOf(body))
	default:
		entry += fmt.Sprintf(" %d", res.StatusCode)
	}
	l.log.mu.Lock()
	l.log.entries = append(l.log.entries, entry)
	l.log.mu.Unlock()
	return res, err
}

func (l *requestLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.entries
	l.entries = nil
	return out
}

// wazuhErrorOf is the short part of an error answer: the API's title and
// error number, or the indexer's error type. The longer texts stay out of
// the table, which goes into a public issue.
func wazuhErrorOf(body []byte) string {
	var api struct {
		Title string `json:"title"`
		Error any    `json:"error"`
	}
	if json.Unmarshal(body, &api) != nil {
		return ""
	}
	var parts []string
	if api.Title != "" {
		parts = append(parts, clip(api.Title, 80))
	}
	switch e := api.Error.(type) {
	case float64:
		parts = append(parts, fmt.Sprintf("Wazuh error %d", int(e)))
	case map[string]any:
		if typ, ok := e["type"].(string); ok {
			parts = append(parts, clip(typ, 80))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// nextOutcome puts a call's error and its requests into a line: answers,
// differs or gone, and how.
func nextOutcome(note string, err error, requests []string) (string, string) {
	sent := strings.Join(requests, "; ")
	if sent == "" {
		sent = "no request"
	}
	if err == nil && note != "" {
		sent += ": " + note
	}
	var re *RequestError
	switch {
	case err == nil:
		return "answers", sent
	case errors.Is(err, ErrNotInWazuh5):
		return "refused by v5", sent
	case errors.As(err, &re) && (re.Status == http.StatusNotFound || re.Status == http.StatusMethodNotAllowed || re.Status == http.StatusNotImplemented):
		return "gone", sent
	case errors.As(err, &re) && re.Status >= 200 && re.Status < 300 && re.Kind != KindInvalid:
		// A Wazuh error in an answer of the 4.x form: for an agent the
		// check names but that doesn't exist, as on 4.x
		return "answers", fmt.Sprintf("%s: Wazuh error %d", sent, re.Code)
	case errors.As(err, &re):
		return "differs", fmt.Sprintf("%s: %s", sent, clip(re.Message, 160))
	}
	return "differs", fmt.Sprintf("%s: %s", sent, clip(err.Error(), 160))
}

func readNextEnv(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	env := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			env[k] = v
		}
	}
	for _, k := range []string{"WAZUH_VERSION", "WAZUH_API_URL", "WAZUH_INDEXER_URL", "WAZUH_CA_FILE", "WAZUH_API_ADMIN_USER",
		"WAZUH_API_ADMIN_PASSWORD", "WAZUH_INDEXER_ADMIN_USER", "WAZUH_INDEXER_ADMIN_PASSWORD"} {
		if env[k] == "" {
			t.Fatalf("%s has no %s", path, k)
		}
	}
	return env
}

// TestLiveWazuhNext runs the calls against the Wazuh that
// NEODESK_WAZUH_NEXT_ENV describes and writes the table to
// NEODESK_WAZUH_NEXT_TABLE (tab-separated: client, call, result,
// detail; the first line names the image tag and the version the API
// answered).
func TestLiveWazuhNext(t *testing.T) {
	path, out := os.Getenv("NEODESK_WAZUH_NEXT_ENV"), os.Getenv("NEODESK_WAZUH_NEXT_TABLE")
	if path == "" || out == "" {
		t.Skip("NEODESK_WAZUH_NEXT_ENV and NEODESK_WAZUH_NEXT_TABLE name no running Wazuh: see .github/workflows/wazuh-next.yml")
	}
	env := readNextEnv(t, path)
	ca, err := os.ReadFile(env["WAZUH_CA_FILE"])
	if err != nil {
		t.Fatal(err)
	}
	db := storetest.Migrated(t)
	if err := Ensure(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	box, err := integrations.BoxFromKey(bytes.Repeat([]byte("n"), 32))
	if err != nil {
		t.Fatal(err)
	}
	s := New(Options{DB: db, Box: box, Guard: func() *integrations.Guard { return &integrations.Guard{} }, Now: time.Now})
	c, err := s.Create(t.Context(), Input{
		Name: new("Wazuh next"), APIURL: new(env["WAZUH_API_URL"]), IndexerURL: new(env["WAZUH_INDEXER_URL"]), CACerts: new(string(ca)),
		APIUser: new(env["WAZUH_API_ADMIN_USER"]), APIPassword: new(env["WAZUH_API_ADMIN_PASSWORD"]),
		IndexerUser: new(env["WAZUH_INDEXER_ADMIN_USER"]), IndexerPassword: new(env["WAZUH_INDEXER_ADMIN_PASSWORD"]),
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	base, err := s.privateClient(c)
	if err != nil {
		t.Fatal(err)
	}
	log := &requestLog{}
	for _, e := range []*endpoint{base.api, base.indexer} {
		if e != nil {
			e.http.Transport = logged{log: log, next: e.http.Transport}
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	answered, host, verr := base.apiVersion(ctx)
	cancel()
	log.take()
	target := nextTarget{manager: host, agent: stateAgent{ID: "001", Name: "neodesk-next-check", RegisteredMS: 1}}
	if !validStateManager(target.manager) {
		target.manager = "wazuh.manager"
	}
	head := "# Wazuh " + env["WAZUH_VERSION"]
	if verr == nil {
		head += ", the API answers " + answered.String()
	} else {
		head += ", the API's version can't be read"
	}
	lines := []string{head}
	clients := []struct {
		name string
		cl   Client
	}{{"v4", base}, {"v5", chooseClient(V(wazuh5, 0, 0), base)}}
	for _, k := range clients {
		// Each client signs in afresh, so its Login row shows the request
		base.tokens = newTokenCache(time.Now)
		for _, call := range nextCalls {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			note, err := call.run(ctx, k.cl, target)
			cancel()
			result, detail := nextOutcome(note, err, log.take())
			lines = append(lines, strings.Join([]string{k.name, call.name, result, strings.NewReplacer("\t", " ", "\n", " ").Replace(detail)}, "\t"))
		}
	}
	body := strings.Join(lines, "\n") + "\n"
	// The table goes into a public issue: never with a password
	for _, k := range []string{"WAZUH_API_ADMIN_PASSWORD", "WAZUH_INDEXER_ADMIN_PASSWORD"} {
		if strings.Contains(body, env[k]) {
			t.Fatalf("the table holds %s", k)
		}
	}
	if err := os.WriteFile(out, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + body)
}
