package wazuh_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// marker is text a hostile Wazuh puts wherever it can; none of it may
// reach NeoDesk's answers, stored rows or audit log.
const marker = "MARKER-from-the-peer"

// hostileTLS is a TLS server whose certificate (signed by its own CA,
// valid for 127.0.0.1) carries the marker in its subject.
func hostileTLS(t *testing.T, h http.Handler) (*httptest.Server, string) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: marker + " CA", Organization: []string{marker}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: marker, Organization: []string{marker}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
}

// A hostile Wazuh puts its own text everywhere it can: the certificate's
// subject, a malformed Location, a host name of 10 kB, a cluster name with
// control characters, a denied resource and the indexer's health. The
// test, the setup and the audit log show none of it.
func TestAHostileWazuhGetsNoTextIn(t *testing.T) {
	long := strings.Repeat(marker, 10_000/len(marker)+1)
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	ok := func(data any) map[string]any { return map[string]any{"data": data, "error": 0} }
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/security/user/authenticate":
			reply(w, ok(map[string]any{"token": "a-token"}))
		case "/":
			reply(w, ok(map[string]any{"api_version": "4.14.11", "hostname": long}))
		case "/cluster/status":
			reply(w, ok(map[string]any{"enabled": "yes", "running": "yes"}))
		case "/cluster/local/info":
			reply(w, ok(map[string]any{"affected_items": []any{map[string]any{"cluster": "wazuh\x01" + marker, "node": long}},
				"total_affected_items": 1, "total_failed_items": 0, "failed_items": []any{}}))
		case "/security/users/me/policies":
			reply(w, ok(map[string]any{"agent:read": map[string]string{"agent:id:*": "allow", "agent:id:" + marker + "\n<script>": "deny"},
				"rbac_mode": "white"}))
		case "/_plugins/_security/authinfo":
			reply(w, map[string]any{"user_name": marker})
		case "/_cluster/health":
			reply(w, map[string]any{"cluster_name": marker + "\x07", "status": marker, "number_of_nodes": 1})
		case "/security/actions":
			// The setup stops at a malformed redirect
			w.Header().Set("Location", "http://["+marker+"%zz/x")
			w.WriteHeader(http.StatusFound)
		default:
			if strings.HasSuffix(r.URL.Path, "/_search") {
				reply(w, map[string]any{"timed_out": true, "_shards": map[string]any{"total": 2, "failed": 1}, "hits": map[string]any{"total": map[string]any{"value": 3}},
					"error": marker})
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"detail":"`+marker+`"}`)
		}
	})
	srv, ca := hostileTLS(t, handler)
	w := routetest.New(t, routetest.Options{DB: storetest.Migrated(t)})
	w.Server.Deps().Integrations.UseGuard(&integrations.Guard{AllowLoopback: true})
	a := w.As("admin")
	body, _ := json.Marshal(map[string]any{"name": "Hostile", "api_url": srv.URL, "indexer_url": srv.URL, "ca_certs": ca,
		"api_user": "neodesk", "api_password": "pw", "indexer_user": "neodesk", "indexer_password": "pw", "request_budget_count": 300})
	var made struct {
		ID string `json:"id"`
	}
	data(t, a.Do("POST", base, string(body)), &made)

	test := a.Do("POST", base+"/"+made.ID+"/test", "{}")
	var res struct {
		Stages []struct {
			ID, Subject, State, Message string
		} `json:"stages"`
		Hidden []string `json:"hidden_values"`
	}
	data(t, test, &res)
	setup := a.Do("POST", base+"/"+made.ID+"/setup", `{"api_user":"wazuh-wui","api_password":"Admin-Passw0rd."}`)
	shown := a.Do("GET", base+"/"+made.ID, "")
	everything := test.Body + setup.Body + shown.Body + strings.Join(w.AuditRows(), "\n")
	for _, bad := range []string{marker, "\x01", "\x07", "<script>"} {
		if strings.Contains(everything, bad) {
			t.Errorf("%q reached NeoDesk:\n%s", bad, everything)
		}
	}
	// What was left out is said, and the hostile answers are stages that
	// don't pass
	if strings.Join(res.Hidden, ",") != "hostname,cluster name,node name" {
		t.Errorf("hidden values: %v", res.Hidden)
	}
	states := map[string]string{}
	for _, st := range res.Stages {
		states[st.ID+" "+st.Subject] = st.State
	}
	if states["api.permission agent:read on agent:id:*"] != "failed" || states["indexer.health "] != "warning" ||
		states["indexer.index wazuh-alerts-*"] != "warning" || states["api.tls "] != "ok" {
		t.Errorf("stages: %v", states)
	}
	if !strings.Contains(setup.Body, "a redirect was refused") && !strings.Contains(setup.Body, "follows no redirect") {
		t.Errorf("the setup's redirect: %s", setup.Body)
	}
}
