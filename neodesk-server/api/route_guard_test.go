package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/metrics"
)

// TestRoutesAskAPermission: the CDAP reads ask cdap.view, the strategies
// and the management channel reads device.view, the statistics, detailed
// health and metrics metrics.view, the LDAP password check answers only the
// console, and an organization's invitations only its owners and admins
// (RV182).
func TestRoutesAskAPermission(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	const proKey, issuerKey = "pro-role-api-key-12345", "guest-issuer-api-key-123"
	addTestAPIKey(t, database, proKey, "pro-key", auth.RolePro)
	addTestAPIKey(t, database, issuerKey, "issuer-key", auth.RoleGuestIssuer)
	if err := database.CreateOrganization(&db.Organization{ID: "org-a", Name: "Acme", Slug: "acme", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}

	refused := map[string][]string{
		issuerKey: {"/api/cdap/status", "/api/cdap/devices", "/api/cdap/alerts", "/api/cdap/devices/PEERAAA1",
			"/api/server/stats", "/api/health/detail", "/metrics"},
		proKey: {"/api/cdap/status", "/api/strategies", "/api/strategies/abc", "/api/nd/mgmt/connected",
			"/api/nd/mgmt/BDM00001/status", "/api/server/stats", "/metrics"},
		testOperatorKey: {"/api/org/org-a/invitations", "/api/cdap/status"},
		// IoT devices are for admins (cdap.view)
		testViewerKey: {"/api/cdap/status"},
	}
	for key, paths := range refused {
		for _, path := range paths {
			if status, body := listenerCall(t, srv, http.MethodGet, path, "", map[string]string{"X-API-Key": key}); status != http.StatusForbidden {
				t.Errorf("GET %s with %s: %d %s, want 403", path, key[:8], status, body)
			}
		}
	}
	allowed := map[string][]string{
		testViewerKey: {"/api/server/stats", "/api/health/detail", "/metrics", "/api/strategies"},
	}
	for key, paths := range allowed {
		for _, path := range paths {
			if status, body := listenerCall(t, srv, http.MethodGet, path, "", map[string]string{"X-API-Key": key}); status != http.StatusOK {
				t.Errorf("GET %s with %s: %d %s, want 200", path, key[:8], status, body)
			}
		}
	}

	// The invitations are for an organization's admins, not for a member
	member := orgCaller(t, srv, database, "org-a", db.OrgRoleUser)
	const invitations = "/api/org/org-a/invitations"
	if status, body := listenerCall(t, srv, http.MethodGet, invitations, "", member); status != http.StatusForbidden {
		t.Errorf("GET %s as a member: %d %s, want 403", invitations, status, body)
	}
	if u, err := database.GetUser("person_" + auth.RoleOperator); err != nil || u == nil {
		t.Fatal(err)
	} else if _, err := database.SetOrgMemberRole("org-a", u.ID, db.OrgRoleAdmin); err != nil {
		t.Fatal(err)
	}
	if status, body := listenerCall(t, srv, http.MethodGet, invitations, "", member); status != http.StatusOK {
		t.Errorf("GET %s as the organization's admin: %d %s, want 200", invitations, status, body)
	}

	verify := `{"username":"alice","password":"secret"}`
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/auth/ldap/verify", verify, map[string]string{"X-API-Key": testAPIKey}); status != http.StatusForbidden {
		t.Errorf("LDAP verify over the listener with an admin key: %d %s, want 403", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPost, "/api/auth/ldap/verify", verify); status != http.StatusServiceUnavailable {
		t.Errorf("LDAP verify in process: %d %s, want 503 (LDAP is off)", status, body)
	}
}

// TestMetricsRoutesKeepTheirGuard: with METRICS_LISTEN the API port no
// longer answers /metrics, the metrics listener asks the same permission,
// and METRICS_TOKEN opens the metrics routes and nothing else.
func TestMetricsRoutesKeepTheirGuard(t *testing.T) {
	srv, database := newInternalServer(t, func(c *config.Config) {
		c.MetricsListen = "127.0.0.1:0"
		c.MetricsToken = "metrics-only-token-1"
	})
	issuerKey := "guest-issuer-api-key-456"
	addTestAPIKey(t, database, issuerKey, "issuer-key-2", auth.RoleGuestIssuer)
	srv.SetMetrics(metrics.NewCollector())

	if status, _ := listenerCall(t, srv, http.MethodGet, "/metrics", "", map[string]string{"X-API-Key": testViewerKey}); status != http.StatusNotFound {
		t.Errorf("/metrics on the API port with METRICS_LISTEN: %d, want 404", status)
	}
	for _, c := range []struct {
		header map[string]string
		want   int
	}{
		{map[string]string{"X-API-Key": testViewerKey}, http.StatusOK},
		{map[string]string{"X-API-Key": issuerKey}, http.StatusForbidden},
		{map[string]string{"Authorization": "Bearer metrics-only-token-1"}, http.StatusOK},
		{nil, http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.RemoteAddr = "203.0.113.7:40000"
		for k, v := range c.header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.MetricsHandler().ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("metrics listener with %v: %d, want %d", c.header, rec.Code, c.want)
		}
	}
	for _, path := range []string{"/api/peers", "/api/keys", "/api/users"} {
		if status, _ := listenerCall(t, srv, http.MethodGet, path, "", map[string]string{"Authorization": "Bearer metrics-only-token-1"}); status != http.StatusUnauthorized {
			t.Errorf("GET %s with the metrics token: %d, want 401", path, status)
		}
	}
	if status, _ := listenerCall(t, srv, http.MethodGet, "/api/server/stats", "", map[string]string{"Authorization": "Bearer metrics-only-token-1"}); status != http.StatusOK {
		t.Errorf("GET /api/server/stats with the metrics token: %d, want 200", status)
	}
}
