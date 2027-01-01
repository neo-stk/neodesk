package wazuh

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// stagesOf maps "id subject" to a stage.
func stagesOf(r *TestResult) map[string]Stage {
	out := map[string]Stage{}
	for _, st := range r.Stages {
		key := st.ID
		if st.Subject != "" {
			key += " " + st.Subject
		}
		out[key] = st
	}
	return out
}

// Against the answers of a server where the setup ran, every stage is
// green, and the connection keeps the version and the result.
func TestTheTestIsGreenWithTheRecordedAnswers(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := connect(t, s, f)
	res, err := s.Test(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range res.Stages {
		if st.State != StateOK {
			t.Errorf("%s %s: %s %s", st.ID, st.Subject, st.State, st.Message)
		}
	}
	stages := stagesOf(res)
	for id, want := range map[string]string{
		StageIndexerHealth:                        "The indexer cluster is green, 1 node.",
		"api.permission manager:restart on *:*:*": "Reload the rules (Wazuh 4.13 and later). NeoDesk never restarts a manager.",
	} {
		if got := stages[id].Message; got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
	roles := v4RolesFor("<suffix>", v4ReloadSince, "")
	if want := 4 + len(roles.API.Permissions) + 1 + 4 + len(roles.Indexer.Indices); len(res.Stages) != want {
		t.Errorf("%d stages, want %d", len(res.Stages), want)
	}
	if !res.OK || res.Version != "4.14.11" || len(res.MissingPermissions) != 0 || len(res.UnreadableIndices) != 0 ||
		res.Indexer == nil || res.Indexer.Status != "green" || len(res.Capabilities) == 0 || res.TestedAt == 0 {
		t.Errorf("result: %+v", res)
	}
	// Each test signs in afresh, other requests keep the token
	if _, err := s.Test(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	if n := f.count("POST /security/user/authenticate"); n != 2 {
		t.Errorf("%d sign-ins for two tests, want 2", n)
	}
	after, _ := s.Connection(t.Context(), c.ID)
	if after.Version != "4.14.11" || !after.LastTestOK || after.LastTestMS == 0 || after.DetectedMS == 0 || after.LastTest == "" {
		t.Errorf("kept: %+v", after)
	}
	var kept TestResult
	if err := json.Unmarshal([]byte(after.LastTest), &kept); err != nil || len(kept.Stages) != len(res.Stages) {
		t.Errorf("the kept result: %v", err)
	}
}

// The test names exactly the permissions the API user lacks and the
// index patterns the indexer user can't read, each with what it is for.
func TestTheTestNamesEachMissingPermissionAndUnreadableIndex(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := connect(t, s, f)
	var policies map[string]json.RawMessage
	var answer struct {
		Data  map[string]json.RawMessage `json:"data"`
		Error int                        `json:"error"`
	}
	if err := json.Unmarshal(load(t, "me_policies").Body, &answer); err != nil {
		t.Fatal(err)
	}
	policies = answer.Data
	delete(policies, "agent:upgrade")
	// Allowed on another file than the pack's: the pack's file is named
	policies["rules:delete"] = json.RawMessage(`{"rule:file:local_rules.xml": "allow"}`)
	// Allowed on every agent but one: that agent is named
	policies["agent:delete"] = json.RawMessage(`{"agent:id:*": "allow", "agent:id:003": "deny"}`)
	narrowed, _ := json.Marshal(map[string]any{"data": policies, "error": 0})
	f.handle = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		switch {
		case r.URL.Path == "/security/users/me/policies":
			f.reply(w, recorded{Status: 200, Body: narrowed})
			return true
		case strings.HasPrefix(r.URL.Path, "/wazuh-states-vulnerabilities-"):
			f.reply(w, load(t, "indexer_forbidden"))
			return true
		}
		return false
	}
	res, err := s.Test(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK {
		t.Error("the test passed")
	}
	var missing []string
	for _, p := range res.MissingPermissions {
		missing = append(missing, p.String())
	}
	if strings.Join(missing, "; ") != "agent:delete on agent:id:*; agent:upgrade on agent:id:*; rules:delete on rule:file:0011-neodesk_rules.xml; rules:delete on rule:file:0012-neodesk_correlation.xml; rules:delete on rule:file:1000-neodesk_endpoint.xml" ||
		strings.Join(res.MissingPermissions[0].Denied, ",") != "agent:id:003" {
		t.Errorf("missing: %v", missing)
	}
	if strings.Join(res.UnreadableIndices, ",") != "wazuh-states-vulnerabilities-*" {
		t.Errorf("unreadable: %v", res.UnreadableIndices)
	}
	stages := stagesOf(res)
	st := stages["api.permission agent:upgrade on agent:id:*"]
	if st.State != StateFailed || st.Message != "The role of neodesk lacks agent:upgrade on agent:id:*: NeoDesk needs it to upgrade agents and read the results." {
		t.Errorf("agent:upgrade: %+v", st)
	}
	st = stages["api.permission agent:delete on agent:id:*"]
	if st.State != StateFailed || !strings.Contains(st.Message, "denies agent:delete on agent:id:003") {
		t.Errorf("agent:delete: %+v", st)
	}
	st = stages["indexer.index wazuh-states-vulnerabilities-*"]
	if st.State != StateFailed || !strings.Contains(st.Message, "can't read wazuh-states-vulnerabilities-*") {
		t.Errorf("vulnerabilities: %+v", st)
	}
	// A connection whose role NeoDesk's setup made is told to run it again,
	// which adds what a newer NeoDesk needs
	if err := claimSetup(t.Context(), s.o.DB, c.ID, "t1", time.Minute); err != nil {
		t.Fatal(err)
	}
	set, _ := s.Connection(t.Context(), c.ID)
	set.Owned = Owned{API: &OwnedAPI{User: &OwnedObject{Name: "neodesk-1a2b3c4d5e6f7a8b", ID: 9}}}
	if err := saveSetup(t.Context(), s.o.DB, set, "t1", 1); err != nil {
		t.Fatal(err)
	}
	releaseSetup(t.Context(), s.o.DB, c.ID, "t1")
	if res, err = s.Test(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	if st := stagesOf(res)["api.permission agent:upgrade on agent:id:*"]; !strings.HasSuffix(st.Message, "upgrade agents and read the results. Run the connection's setup again: it adds the permission.") {
		t.Errorf("agent:upgrade of a connection NeoDesk set up: %+v", st)
	}
	failed := 0
	for _, st := range res.Stages {
		if st.State == StateFailed {
			failed++
		}
	}
	if failed != 6 {
		t.Errorf("%d stages failed, want 6", failed)
	}
	after, _ := s.Connection(t.Context(), c.ID)
	if after.LastTestOK || after.Version != "4.14.11" {
		t.Errorf("kept: %+v", after)
	}
}

// On Wazuh 4.10 the inventory pattern is skipped with the reason, and a
// version before 4.8 fails the version stage and skips the permissions
// (Wazuh 5: TestConnectionTestOnWazuh5).
func TestTheTestFollowsTheVersion(t *testing.T) {
	for _, tc := range []struct {
		version string
		ok      bool
		message string
	}{
		{"4.10.5", true, ""},
		{"4.9.2", true, "Wazuh 4.9.2 is older than the oldest version NeoDesk is tested with (4.10): it should work, but nothing proves it."},
		{"4.7.5", false, "Wazuh 4.7.5 is too old: NeoDesk works with Wazuh 4.8.0 and later."},
	} {
		f := newFake(t)
		s := testService(t, nil)
		c := connect(t, s, f)
		body := rootAnswering(t, tc.version)
		f.handle = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
			if r.URL.Path == "/" {
				f.reply(w, recorded{Status: 200, Body: body})
				return true
			}
			return false
		}
		res, err := s.Test(t.Context(), c.ID)
		if err != nil {
			t.Fatal(err)
		}
		stages := stagesOf(res)
		if res.OK != tc.ok || res.Version != tc.version {
			t.Errorf("%s: ok %v version %q", tc.version, res.OK, res.Version)
		}
		if tc.ok && tc.message != "" {
			// Older than tested: a warning on the version, the test still passes
			if st := stages["api.version"]; st.State != StateWarning || st.Message != tc.message || stages["api.permission agent:read on agent:id:*"].State != StateOK {
				t.Errorf("%s version: %+v", tc.version, st)
			}
			after, _ := s.Connection(t.Context(), c.ID)
			if !after.LastTestOK {
				t.Errorf("%s: the warning failed the test", tc.version)
			}
			continue
		}
		if tc.ok {
			if st := stages["api.version"]; st.State != StateOK {
				t.Errorf("%s version: %+v", tc.version, st)
			}
			inv := stages["indexer.index wazuh-states-inventory-*"]
			if inv.State != StateSkipped || inv.Message != "Wazuh has inventory from version 4.13 on." {
				t.Errorf("%s inventory: %+v", tc.version, inv)
			}
			continue
		}
		if st := stages["api.version"]; st.State != StateFailed || st.Message != tc.message {
			t.Errorf("%s version: %+v", tc.version, st)
		}
		if st := stages["api.permission agent:read on agent:id:*"]; st.State != StateSkipped {
			t.Errorf("%s permissions: %+v", tc.version, st)
		}
	}
}

// A server that does not answer, and one whose certificate the
// connection's CA certificates don't vouch for, stop at their stage.
func TestTheTestStopsAtTheAddressAndTheCertificate(t *testing.T) {
	s := testService(t, nil)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	c, err := s.Create(t.Context(), Input{Name: new("Gone"), APIURL: new("https://" + addr), APIPassword: new("x")}, "test")
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Test(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	stages := stagesOf(res)
	if res.OK || stages["api.reachable"].State != StateFailed || stages["api.tls"].State != StateSkipped ||
		stages["api.login"].State != StateSkipped || stages["indexer.reachable"].State != StateSkipped {
		t.Errorf("unreachable: %+v", res.Stages[:4])
	}

	f := newFake(t)
	c, err = s.Create(t.Context(), Input{Name: new("Other CA"), APIURL: new(f.srv.URL), APIPassword: new("x"),
		CACerts: new(otherCA(t))}, "test")
	if err != nil {
		t.Fatal(err)
	}
	res, err = s.Test(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	stages = stagesOf(res)
	if st := stages["api.tls"]; st.State != StateFailed || st.Message != "The certificate is not signed by the connection's CA certificates." {
		t.Errorf("other CA: %+v", st)
	}
	if f.count("POST /security/user/authenticate") != 0 {
		t.Error("the password went to a server the connection does not trust")
	}
}

// otherCA is a CA certificate that signed nothing the fake serves.
func otherCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Other CA"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// A pattern with no index yet is a warning that says there is nothing to
// read, not a green stage; the test still passes.
func TestAnEmptyPatternIsAWarning(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := connect(t, s, f)
	f.handle = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if strings.HasPrefix(r.URL.Path, "/wazuh-states-vulnerabilities-") {
			f.reply(w, recorded{Status: 200, Body: []byte(`{"_shards":{"total":0},"hits":{"total":{"value":0}}}`)})
			return true
		}
		return false
	}
	res, err := s.Test(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	st := stagesOf(res)["indexer.index wazuh-states-vulnerabilities-*"]
	if !res.OK || st.State != StateWarning || !strings.HasPrefix(st.Message, "Nothing to read yet") {
		t.Errorf("an empty pattern: ok %v %+v", res.OK, st)
	}
	if st := stagesOf(res)["indexer.index wazuh-alerts-*"]; st.State != StateOK || !strings.Contains(st.Message, "exist today") {
		t.Errorf("alerts: %+v", st)
	}
}

// A test of a connection that changed while it ran answers what it found
// but keeps nothing: an old address's findings never land on a new one.
func TestATestKeepsNothingAfterAChange(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := connect(t, s, f)
	f.handle = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.URL.Path == "/" {
			if _, _, err := s.Update(context.Background(), c.ID, Input{Name: new("Renamed")}); err != nil {
				t.Error(err)
			}
		}
		return false
	}
	res, err := s.Test(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := s.Connection(t.Context(), c.ID)
	if res.Stored || !res.OK || after.LastTestMS != 0 || after.Version != "" || after.Name != "Renamed" {
		t.Errorf("stored %v, kept %+v", res.Stored, after)
	}
}
