package wazuh

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// liveEnv reads the settings .github/test-wazuh/up.sh wrote for a running
// Wazuh, from the file NEODESK_WAZUH_ENV names.
func liveEnv(t *testing.T) map[string]string {
	t.Helper()
	path := os.Getenv("NEODESK_WAZUH_ENV")
	if path == "" {
		t.Skip("NEODESK_WAZUH_ENV names no settings of a running Wazuh (.github/test-wazuh/up.sh writes them)")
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
	return env
}

// recorded is an answer of a real Wazuh as the tests replay it.
type recorded struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

const recordDir = "testdata/v4"

// recorder keeps the answers of the requests named by name, with every
// token replaced.
type recorder struct {
	next http.RoundTripper
	name string
	t    *testing.T
}

var jwt = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)

// fakeToken is the token the recorded sign-in holds in place of Wazuh's
// JWT. It is no JWT, so the client keeps it for the 15 minutes it assumes
// then.
const fakeToken = "recorded-wazuh-token"

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := r.next.RoundTrip(req)
	if err != nil || r.name == "" {
		return res, err
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		return nil, err
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	clean := jwt.ReplaceAll(body, []byte(fakeToken))
	var pretty bytes.Buffer
	if json.Indent(&pretty, clean, "", " ") != nil {
		raw, _ := json.Marshal(string(clean))
		pretty.Reset()
		pretty.Write(raw)
	}
	out, _ := json.MarshalIndent(recorded{Status: res.StatusCode, Body: pretty.Bytes()}, "", " ")
	if err := os.WriteFile(filepath.Join(recordDir, r.name+".json"), append(out, '\n'), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.name = ""
	return res, nil
}

// TestRecordAnswers records the answers the unit tests replay from a
// running Wazuh 4.x (NEODESK_WAZUH_ENV and NEODESK_WAZUH_RECORD=1): it
// runs the setup, then asks what the client asks, as NeoDesk's narrow
// users and as the admin for the setup's lists.
func TestRecordAnswers(t *testing.T) {
	env := liveEnv(t)
	if os.Getenv("NEODESK_WAZUH_RECORD") != "1" {
		t.Skip("NEODESK_WAZUH_RECORD=1 records the answers")
	}
	if err := os.MkdirAll(recordDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db := storetest.Migrated(t)
	if err := Ensure(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	box, _ := integrations.BoxFromKey(make([]byte, 32))
	s := New(Options{DB: db, Box: box})
	c, err := s.Create(t.Context(), Input{Name: new("record"), APIURL: new(env["WAZUH_API_URL"]), IndexerURL: new(env["WAZUH_INDEXER_URL"]), CACerts: new(env["CA"])}, "test")
	if err != nil {
		t.Fatal(err)
	}
	admin := AdminLogin{env["WAZUH_API_ADMIN_USER"], env["WAZUH_API_ADMIN_PASSWORD"], env["WAZUH_INDEXER_ADMIN_USER"], env["WAZUH_INDEXER_ADMIN_PASSWORD"]}
	if res, err := s.SetUp(t.Context(), c.ID, admin); err != nil || !res.OK {
		t.Fatalf("setup: %+v %v", res, err)
	}
	c, _ = s.Connection(t.Context(), c.ID)
	cl, err := s.Client(c)
	if err != nil {
		t.Fatal(err)
	}
	v := cl.(*v4)
	api := &recorder{next: v.api.http.Transport, t: t}
	idx := &recorder{next: v.indexer.http.Transport, t: t}
	v.api.http.Transport, v.indexer.http.Transport = api, idx
	ctx := t.Context()
	raw := func(name, method, path string, q url.Values) {
		api.name = name
		_, _ = v.call(ctx, method, path, q, nil, true)
	}

	api.name = "authenticate"
	if err := v.Login(ctx); err != nil {
		t.Fatal(err)
	}
	raw("root", "GET", "/", nil)
	raw("cluster_status", "GET", "/cluster/status", nil)
	raw("cluster_local_info_disabled", "GET", "/cluster/local/info", nil)
	raw("me_policies", "GET", "/security/users/me/policies", nil)
	api.name = "agents"
	if _, err := v.Agents(ctx, AgentQuery{}); err != nil {
		t.Fatal(err)
	}
	raw("agents_partial", "GET", "/agents", url.Values{"agents_list": {"000,999"}})
	raw("agents_none", "GET", "/agents", url.Values{"agents_list": {"999"}})
	// A list the user may not see is empty, not refused
	raw("hidden_list", "GET", "/security/users", nil)
	api.name = "forbidden"
	_, _ = v.call(ctx, "POST", "/security/policies", nil, map[string]any{"name": "neodesk_record_denied", "policy": map[string]any{
		"actions": []string{"agent:read"}, "resources": []string{"agent:id:*"}, "effect": "allow"}}, false)
	api.name = "invalid_token"
	_, _ = v.api.send(ctx, "GET", "/", nil, nil, bearer(fakeToken))
	api.name = "invalid_credentials"
	_, _ = v.api.send(ctx, "POST", "/security/user/authenticate", nil, nil, basic(c.APIUser, "wrong-Passw0rd."))

	idx.name = "indexer_authinfo"
	if _, err := v.IndexerLogin(ctx); err != nil {
		t.Fatal(err)
	}
	idx.name = "indexer_health"
	if _, err := v.IndexerHealth(ctx); err != nil {
		t.Fatal(err)
	}
	idx.name = "indexer_search"
	if _, err := v.ReadIndex(ctx, v4IndexPatterns[0]); err != nil {
		t.Fatal(err)
	}
	idx.name = "indexer_forbidden"
	if acc, err := v.ReadIndex(ctx, IndexPattern{Pattern: "wazuh-monitoring-*", Probe: "wazuh-monitoring-neodesk-access-check"}); err != nil || acc.Readable {
		t.Fatalf("an index outside the role: %+v %v", acc, err)
	}
	idx.name = "indexer_unauthorized"
	_, _ = v.indexer.send(ctx, "GET", "/_plugins/_security/authinfo", nil, nil, basic(c.IndexerUser, "wrong-Passw0rd."))

	// The setup's answers, as the admin
	adm := v.adminAPI(admin)
	if err := adm.Login(ctx); err != nil {
		t.Fatal(err)
	}
	araw := func(name, method, path string, q url.Values, body any) {
		api.name = name
		_, _ = adm.call(ctx, method, path, q, body, true)
	}
	araw("actions", "GET", "/security/actions", nil, nil)
	araw("policies", "GET", "/security/policies", url.Values{"limit": {"500"}}, nil)
	araw("roles", "GET", "/security/roles", url.Values{"limit": {"500"}}, nil)
	araw("users", "GET", "/security/users", url.Values{"limit": {"500"}}, nil)
	araw("policy_created", "POST", "/security/policies", nil, map[string]any{"name": "neodesk_record", "policy": map[string]any{
		"actions": []string{"agent:read"}, "resources": []string{"agent:id:001"}, "effect": "allow"}})
	araw("policy_bad_action", "POST", "/security/policies", nil, map[string]any{"name": "neodesk_record_bad", "policy": map[string]any{
		"actions": []string{"agent:fly"}, "resources": []string{"agent:id:*"}, "effect": "allow"}})
	// Leave nothing of the recording behind
	if pols, err := adm.listAll(ctx, "/security/policies"); err == nil {
		for _, p := range pols {
			if strings.HasPrefix(p.Name, "neodesk_record") {
				_, _ = adm.call(ctx, "DELETE", "/security/policies", url.Values{"policy_ids": {itoa(p.ID)}}, nil, false)
			}
		}
	}
}

func itoa(n int) string { return ids([]int{n}) }
