package wazuh_test

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// liveWazuh reads the settings .github/test-wazuh/up.sh wrote for the
// Wazuh it started, from the file NEODESK_WAZUH_ENV names. Without one the
// test is skipped, unless NEODESK_WAZUH_REQUIRED=1 (CI's Wazuh job sets
// it): a job whose fixture went missing fails instead of passing empty.
func liveWazuh(t *testing.T) map[string]string {
	t.Helper()
	path := os.Getenv("NEODESK_WAZUH_ENV")
	if path == "" {
		if os.Getenv("NEODESK_WAZUH_REQUIRED") == "1" {
			t.Fatal("NEODESK_WAZUH_REQUIRED=1 but NEODESK_WAZUH_ENV names no running Wazuh")
		}
		t.Skip("NEODESK_WAZUH_ENV names no running Wazuh: start one with .github/test-wazuh/up.sh start <version> <dir>")
	}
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
	ca, err := os.ReadFile(env["WAZUH_CA_FILE"])
	if err != nil {
		t.Fatal(err)
	}
	env["CA"] = string(ca)
	if stuckIn != "" {
		if why := managerStuck(env); why != "" {
			t.Fatalf("Wazuh is stuck, not NeoDesk: %s, as after %s", why, stuckIn)
		}
		stuckIn = ""
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		if why := managerStuck(env); why != "" {
			stuckIn = t.Name()
			t.Logf("Wazuh is stuck, not NeoDesk: %s", why)
		} else {
			t.Log("Wazuh itself answers its admin: the failure is NeoDesk's or the test's")
		}
	})
	return env
}

// stuckIn is the live test after which Wazuh no longer answered its own
// admin; "" while it does.
var stuckIn string

// managerStuck asks Wazuh for its agents as its admin, without NeoDesk,
// and says what went wrong; "" when it answers. The agents come from
// Wazuh's database, which can hang while its API still takes requests
// (seen on 4.10.5 right after agents and groups were deleted).
func managerStuck(env map[string]string) string {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(env["CA"]))
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	defer client.CloseIdleConnections()
	ask := func(method, path string, auth func(*http.Request)) (string, string) {
		req, err := http.NewRequest(method, env["WAZUH_API_URL"]+path, nil)
		if err != nil {
			return "", err.Error()
		}
		auth(req)
		res, err := client.Do(req)
		if err != nil {
			return "", fmt.Sprintf("%s %s got no answer in %s", method, path, client.Timeout)
		}
		defer res.Body.Close()
		out, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK {
			return "", fmt.Sprintf("%s %s answered %d", method, path, res.StatusCode)
		}
		return string(out), ""
	}
	token, why := ask("POST", "/security/user/authenticate?raw=true", func(r *http.Request) {
		r.SetBasicAuth(env["WAZUH_API_ADMIN_USER"], env["WAZUH_API_ADMIN_PASSWORD"])
	})
	if why == "" {
		_, why = ask("GET", "/agents?limit=1", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) })
	}
	return why
}

// admin talks to Wazuh as its admin, outside NeoDesk: what a person does
// by hand on the Wazuh side. A failure prints the request and the status
// only; what Wazuh answered stays out of the (public) CI log.
type admin struct {
	t     *testing.T
	env   map[string]string
	http  *http.Client
	token string
}

func newAdmin(t *testing.T, env map[string]string) *admin {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(env["CA"]))
	return &admin{t: t, env: env, http: &http.Client{Timeout: 30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}}
}

func (a *admin) do(method, base, path string, body any, auth func(*http.Request)) []byte {
	a.t.Helper()
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, base+path, r)
	req.Header.Set("Content-Type", "application/json")
	auth(req)
	res, err := a.http.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: no answer", method, strings.SplitN(path, "?", 2)[0])
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		a.t.Fatalf("%s %s: status %d", method, strings.SplitN(path, "?", 2)[0], res.StatusCode)
	}
	return out
}

func (a *admin) api(method, path string, body any) []byte {
	a.t.Helper()
	if a.token == "" {
		out := a.do("POST", a.env["WAZUH_API_URL"], "/security/user/authenticate", nil, func(r *http.Request) {
			r.SetBasicAuth(a.env["WAZUH_API_ADMIN_USER"], a.env["WAZUH_API_ADMIN_PASSWORD"])
		})
		var tok struct {
			Data struct{ Token string } `json:"data"`
		}
		_ = json.Unmarshal(out, &tok)
		a.token = tok.Data.Token
	}
	return a.do(method, a.env["WAZUH_API_URL"], path, body, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+a.token) })
}

// tryAPI is api for a call that may fail for a while (a manager still
// filling its databases, a cleanup after a failed step): it answers the
// status and the body and fails nothing; 0 is no answer.
func (a *admin) tryAPI(method, path string) (int, []byte) {
	a.t.Helper()
	if a.token == "" {
		a.api("GET", "/", nil)
	}
	req, _ := http.NewRequest(method, a.env["WAZUH_API_URL"]+path, nil)
	req.Header.Set("Authorization", "Bearer "+a.token)
	res, err := a.http.Do(req)
	if err != nil {
		return 0, nil
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, out
}

func (a *admin) indexer(method, path string, body any) []byte {
	a.t.Helper()
	return a.do(method, a.env["WAZUH_INDEXER_URL"], path, body, func(r *http.Request) {
		r.SetBasicAuth(a.env["WAZUH_INDEXER_ADMIN_USER"], a.env["WAZUH_INDEXER_ADMIN_PASSWORD"])
	})
}

// item is one entry of a security list.
type item struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
	Policy   struct {
		Actions   []string `json:"actions"`
		Resources []string `json:"resources"`
	} `json:"policy"`
}

func (a *admin) find(list, name string) *item {
	a.t.Helper()
	var out struct {
		Data struct {
			Items []item `json:"affected_items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(a.api("GET", "/security/"+list+"?limit=500", nil), &out)
	for i := range out.Data.Items {
		if it := out.Data.Items[i]; it.Name == name || it.Username == name {
			return &it
		}
	}
	return nil
}

// indexerStatus is the HTTP status of an indexer request as the admin.
func (a *admin) indexerStatus(path string) int {
	a.t.Helper()
	req, _ := http.NewRequest("GET", a.env["WAZUH_INDEXER_URL"]+path, nil)
	req.SetBasicAuth(a.env["WAZUH_INDEXER_ADMIN_USER"], a.env["WAZUH_INDEXER_ADMIN_PASSWORD"])
	res, err := a.http.Do(req)
	if err != nil {
		a.t.Fatalf("GET %s: no answer", path)
	}
	res.Body.Close()
	return res.StatusCode
}

type liveResult struct {
	OK           bool              `json:"ok"`
	Stored       bool              `json:"stored"`
	Version      string            `json:"version"`
	Capabilities []core.Capability `json:"capabilities"`
	Stages       []core.Stage      `json:"stages"`
	Missing      []core.Permission `json:"missing_permissions"`
	Unreadable   []string          `json:"unreadable_indices"`
}

// The role NeoDesk's users need, written out by hand: the one place
// allowed to repeat it, so a permission dropped from the code fails here
// instead of leaving the setup, the test and this expectation together.
var (
	wantPermissions = []string{
		"agent:read on agent:id:*",
		"agent:create on *:*:*",
		"agent:delete on agent:id:*",
		"agent:modify_group on agent:id:*",
		"agent:upgrade on agent:id:*",
		"group:read on group:id:*",
		"group:create on *:*:*",
		"group:modify_assignments on group:id:*",
		"active-response:command on agent:id:*",
		"sca:read on agent:id:*",
		"rules:read on rule:file:*",
		"rules:delete on rule:file:0011-neodesk_rules.xml",
		"rules:delete on rule:file:0012-neodesk_correlation.xml",
		"rules:delete on rule:file:1000-neodesk_endpoint.xml",
		"rules:update on *:*:*",
		"decoders:read on decoder:file:0005-neodesk_device_decoders.xml",
		"decoders:delete on decoder:file:0005-neodesk_device_decoders.xml",
		"decoders:read on decoder:file:0011-neodesk_decoders.xml",
		"decoders:delete on decoder:file:0011-neodesk_decoders.xml",
		"decoders:update on *:*:*",
		"lists:read on list:file:neodesk-servers",
		"lists:read on list:file:neodesk-critical-devices",
		"lists:read on list:file:neodesk-operators",
		"lists:read on list:file:neodesk-device-agents",
		"lists:read on list:file:neodesk-work-hours",
		"lists:update on *:*:*",
		"logtest:run on *:*:*",
		"event:ingest on *:*:*",
		"manager:read on *:*:*",
		"manager:restart on *:*:*",
		"cluster:status on *:*:*",
		"cluster:read on node:id:*",
	}
	// manager:restart only from 4.13, where the reload needs it
	restartSince = core.V(4, 13, 0)
	wantPatterns = []string{"wazuh-alerts-*", "wazuh-states-vulnerabilities-*", "wazuh-states-inventory-*"}
)

// permissionsFor is the role for a manager of version v.
func permissionsFor(v core.Version) []string {
	var out []string
	for _, p := range wantPermissions {
		if p == "manager:restart on *:*:*" && !v.AtLeast(restartSince) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// wantStages is every stage of a green test on version v and its state:
// nothing more, nothing less. On a fresh install the vulnerability index
// does not exist (the test containers run no vulnerability scan), so that
// pattern has nothing to read yet; before 4.13 the inventory pattern is
// skipped.
func wantStages(v core.Version) map[string]string {
	want := map[string]string{
		"api.reachable": "ok", "api.tls": "ok", "api.login": "ok", "api.version": "ok", "api.role_scope": "ok",
		"indexer.reachable": "ok", "indexer.tls": "ok", "indexer.login": "ok", "indexer.health": "ok",
		"indexer.index wazuh-alerts-*":                 "ok",
		"indexer.index wazuh-states-vulnerabilities-*": "warning",
		"indexer.index wazuh-states-inventory-*":       "ok",
	}
	if !v.AtLeast(core.V(4, 13, 0)) {
		want["indexer.index wazuh-states-inventory-*"] = "skipped"
	}
	for _, p := range permissionsFor(v) {
		want["api.permission "+p] = "ok"
	}
	return want
}

// stageStates maps "id subject" to a stage's state and names any stage
// that comes twice.
func stageStates(res liveResult) (map[string]string, []string) {
	got := map[string]string{}
	var twice []string
	for _, st := range res.Stages {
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

func diffStages(want map[string]string, res liveResult) []string {
	got, twice := stageStates(res)
	var out []string
	for _, k := range twice {
		out = append(out, k+": twice")
	}
	for k, v := range want {
		if got[k] != v {
			out = append(out, fmt.Sprintf("%s: %q, want %q", k, got[k], v))
		}
	}
	for k, v := range got {
		if _, ok := want[k]; !ok {
			out = append(out, fmt.Sprintf("%s: %q, not expected", k, v))
		}
	}
	sort.Strings(out)
	return out
}

// TestLiveConnection runs against a fresh Wazuh that up.sh started (CI
// does for every version of versions.txt):
//
//   - the setup makes the connection's own narrow users from the admin
//     login, with exactly the permissions and index patterns written out
//     above, and the test passes with exactly the stages of that version;
//   - with one permission taken from the role, a deny of one agent added
//     to it and one index pattern taken from the indexer role, the test
//     names exactly those; a second setup repairs all three, and the test
//     passes with the same full set of stages again;
//   - a second connection whose objects would carry the same names takes
//     another suffix and leaves the first one's objects alone;
//   - deleting the connection with the admin login removes its objects
//     on both sides.
//
// A failure prints states and NeoDesk's own messages only.
func TestLiveConnection(t *testing.T) {
	env := liveWazuh(t)
	want, ok := core.ParseVersion(env["WAZUH_VERSION"])
	if !ok {
		t.Fatalf("WAZUH_VERSION %q", env["WAZUH_VERSION"])
	}
	db := storetest.Migrated(t)
	w := routetest.New(t, routetest.Options{DB: db})
	a := w.As("admin")
	// The containers are on a private network: the integrations' default
	// address rule lets them through, as it does a Wazuh on the LAN
	body, _ := json.Marshal(map[string]any{"name": "Wazuh " + want.String(), "api_url": env["WAZUH_API_URL"],
		"indexer_url": env["WAZUH_INDEXER_URL"], "ca_certs": env["CA"], "request_budget_count": 200})
	var made struct {
		ID string `json:"id"`
	}
	data(t, a.Do("POST", base, string(body)), &made)
	login, _ := json.Marshal(map[string]string{
		"api_user": env["WAZUH_API_ADMIN_USER"], "api_password": env["WAZUH_API_ADMIN_PASSWORD"],
		"indexer_user": env["WAZUH_INDEXER_ADMIN_USER"], "indexer_password": env["WAZUH_INDEXER_ADMIN_PASSWORD"],
	})
	setUp := func(id string) core.SetupResult {
		t.Helper()
		var res core.SetupResult
		data(t, a.Do("POST", base+"/"+id+"/setup", string(login)), &res)
		return res
	}
	test := func() liveResult {
		t.Helper()
		var res liveResult
		data(t, a.Do("POST", base+"/"+made.ID+"/test", "{}"), &res)
		return res
	}
	// Right after a change of a role, Wazuh can answer with the old
	// permissions for a moment (seen in CI, not locally): ask again until
	// the change shows, for at most half a minute by the clock
	testUntil := func(done func(liveResult) bool) liveResult {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		res := test()
		for !done(res) && time.Now().Before(deadline) {
			time.Sleep(time.Second)
			res = test()
		}
		return res
	}
	green := func(when string, res liveResult) {
		t.Helper()
		stages := wantStages(want)
		if env["WAZUH_STATE_FIXTURE"] == "1" {
			stages["indexer.index wazuh-states-vulnerabilities-*"] = "ok"
		}
		if d := diffStages(stages, res); len(d) > 0 || !res.OK || !res.Stored || res.Version != want.String() ||
			len(res.Missing) != 0 || len(res.Unreadable) != 0 {
			t.Fatalf("%s on %s: ok %v stored %v version %q\n%s", when, want, res.OK, res.Stored, res.Version, strings.Join(d, "\n"))
		}
	}

	if res := setUp(made.ID); !res.OK {
		t.Fatalf("setup: %s", res.Error)
	}
	c, err := w.Server.Deps().Wazuh.Connection(t.Context(), made.ID)
	if err != nil {
		t.Fatal(err)
	}
	name := "neodesk-" + c.SetupSuffix
	if len(c.SetupSuffix) != 16 || c.APIUser != name || c.IndexerUser != name {
		t.Fatalf("the connection's users: %q %q", c.APIUser, c.IndexerUser)
	}
	// What the setup made in Wazuh is exactly the table above
	adm := newAdmin(t, env)
	var policies struct {
		Data struct {
			Items []item `json:"affected_items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(adm.api("GET", "/security/policies?limit=500", nil), &policies)
	var inWazuh []string
	for _, p := range policies.Data.Items {
		if strings.HasPrefix(p.Name, name+"-") {
			for _, act := range p.Policy.Actions {
				for _, res := range p.Policy.Resources {
					// The resource of the connection's own name keeps two
					// connections' policies apart and grants nothing
					if strings.HasSuffix(res, ":"+name) {
						continue
					}
					inWazuh = append(inWazuh, act+" on "+res)
				}
			}
		}
	}
	sort.Strings(inWazuh)
	wantSorted := permissionsFor(want)
	sort.Strings(wantSorted)
	if strings.Join(inWazuh, "\n") != strings.Join(wantSorted, "\n") {
		t.Errorf("the setup's policies hold:\n%s\nwant:\n%s", strings.Join(inWazuh, "\n"), strings.Join(wantSorted, "\n"))
	}
	var idxRole map[string]struct {
		IndexPermissions []struct {
			IndexPatterns []string `json:"index_patterns"`
		} `json:"index_permissions"`
	}
	_ = json.Unmarshal(adm.indexer("GET", "/_plugins/_security/api/roles/"+url.PathEscape(name), nil), &idxRole)
	var gotPatterns []string
	for _, ip := range idxRole[name].IndexPermissions {
		gotPatterns = append(gotPatterns, ip.IndexPatterns...)
	}
	if strings.Join(gotPatterns, ",") != strings.Join(wantPatterns, ",") {
		t.Errorf("the indexer role reads %v, want %v", gotPatterns, wantPatterns)
	}

	res := test()
	green("the first test", res)
	caps := map[string]core.Capability{}
	for _, cp := range res.Capabilities {
		caps[cp.ID] = cp
	}
	newer := want.AtLeast(core.V(4, 13, 0))
	for _, id := range []string{"hot_reload", "inventory"} {
		if caps[id].Available != newer || (caps[id].Reason == "") == !newer {
			t.Errorf("Wazuh %s %s: available %v", want, id, caps[id].Available)
		}
	}
	if caps["inventory_extended"].Available != want.AtLeast(core.V(4, 14, 0)) || !caps["events_api"].Available || !caps["vulnerabilities"].Available {
		t.Errorf("Wazuh %s: wrong capabilities", want)
	}
	// The narrow user reads the agents: the manager is agent 000
	cl, err := w.Server.Deps().Wazuh.Client(c)
	if err != nil {
		t.Fatal(err)
	}
	page, err := cl.Agents(t.Context(), core.AgentQuery{})
	if err != nil || len(page.Agents) == 0 || page.Agents[0].ID != "000" {
		t.Fatalf("agents: %v", err)
	}

	// Someone narrows the roles on the Wazuh side
	pol := adm.find("policies", name+"-agents")
	if pol == nil {
		t.Fatalf("no policy %s-agents", name)
	}
	var actions []string
	for _, act := range pol.Policy.Actions {
		if act != "agent:upgrade" {
			actions = append(actions, act)
		}
	}
	adm.api("PUT", fmt.Sprintf("/security/policies/%d", pol.ID), map[string]any{"policy": map[string]any{
		"actions": actions, "resources": pol.Policy.Resources, "effect": "allow"}})
	var created struct {
		Data struct {
			Items []item `json:"affected_items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(adm.api("POST", "/security/policies", map[string]any{"name": "ops-deny-001", "policy": map[string]any{
		"actions": []string{"agent:read"}, "resources": []string{"agent:id:001"}, "effect": "deny"}}), &created)
	role := adm.find("roles", name)
	adm.api("POST", fmt.Sprintf("/security/roles/%d/policies?policy_ids=%d", role.ID, created.Data.Items[0].ID), nil)
	var patterns []string
	for _, p := range wantPatterns {
		if p != "wazuh-states-vulnerabilities-*" {
			patterns = append(patterns, p)
		}
	}
	adm.indexer("PUT", "/_plugins/_security/api/roles/"+url.PathEscape(name), map[string]any{
		"cluster_permissions": []string{"cluster_composite_ops_ro", "cluster:monitor/health"},
		"index_permissions":   []map[string]any{{"index_patterns": patterns, "allowed_actions": []string{"read"}}},
	})

	missingOf := func(res liveResult) string {
		var missing []string
		for _, p := range res.Missing {
			missing = append(missing, p.String()+strings.Join(p.Denied, ""))
		}
		return strings.Join(missing, ",")
	}
	const wantMissing = "agent:read on agent:id:*agent:id:001,agent:upgrade on agent:id:*"
	res = testUntil(func(r liveResult) bool { return missingOf(r) == wantMissing })
	if res.OK || missingOf(res) != wantMissing || strings.Join(res.Unreadable, ",") != "wazuh-states-vulnerabilities-*" {
		t.Errorf("narrowed: ok %v missing %v unreadable %v", res.OK, missingOf(res), res.Unreadable)
	}

	// A second setup repairs all three, and the whole test is green again
	if r := setUp(made.ID); !r.OK {
		t.Fatalf("repair: %s", r.Error)
	}
	res = testUntil(func(r liveResult) bool { return r.OK && len(r.Missing) == 0 })
	green("after the repair", res)
	if adm.find("policies", "ops-deny-001") == nil {
		t.Error("the repair deleted someone else's policy")
	}

	t.Run("event delivery", func(t *testing.T) { liveEvents(t, w, a, env, made.ID) })

	// A second connection whose objects would carry the same names: it
	// owns nothing yet, so it takes another suffix and leaves ours alone
	var other struct {
		ID string `json:"id"`
	}
	data(t, a.Do("POST", base, string(body)), &other)
	if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET setup_suffix = ? WHERE id = ?`, c.SetupSuffix, other.ID); err != nil {
		t.Fatal(err)
	}
	ours := adm.find("users", name)
	if r := setUp(other.ID); !r.OK || r.Collision {
		t.Errorf("a second connection with the same names: ok %v collision %v %s", r.OK, r.Collision, r.Error)
	}
	o, _ := w.Server.Deps().Wazuh.Connection(t.Context(), other.ID)
	if o == nil || o.SetupSuffix == c.SetupSuffix {
		t.Error("the second connection kept the first one's suffix")
	}
	if got := adm.find("users", name); got == nil || got.ID != ours.ID {
		t.Error("the second connection touched the first one's user")
	}

	// Deleting with the admin login removes the connection's objects
	var deleted struct {
		Deleted     string   `json:"deleted"`
		LeftInWazuh []string `json:"left_in_wazuh"`
		Error       string   `json:"error"`
	}
	data(t, a.Do("DELETE", base+"/"+made.ID, string(login)), &deleted)
	if deleted.Deleted != made.ID || len(deleted.LeftInWazuh) != 0 || deleted.Error != "" {
		t.Errorf("delete: deleted %q, left %v, %s", deleted.Deleted, deleted.LeftInWazuh, deleted.Error)
	}
	if adm.find("users", name) != nil || adm.find("roles", name) != nil || adm.find("policies", name+"-agents") != nil {
		t.Error("the connection's API objects are still in Wazuh")
	}
	for _, kind := range []string{"roles", "internalusers", "rolesmapping"} {
		if st := adm.indexerStatus("/_plugins/_security/api/" + kind + "/" + url.PathEscape(name)); st != http.StatusNotFound {
			t.Errorf("the indexer's %s %s answers %d after the delete", kind, name, st)
		}
	}
}
