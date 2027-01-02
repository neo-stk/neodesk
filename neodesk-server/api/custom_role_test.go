package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// TestCustomRoleIsEnforcedOnTheAPIPort: a sign-in token of an account with
// a custom role passes the API server's permission checks for the
// permissions the role has and no other, and a Global admin may give the
// role on the API port only while it holds all of them.
func TestCustomRoleIsEnforcedOnTheAPIPort(t *testing.T) {
	auth.SetCustomRoles(nil)
	t.Cleanup(func() { auth.SetCustomRoles(nil) })
	database := testSetupDB(t)
	defer database.Close()
	for _, r := range []*db.CustomRole{
		{Name: "custom_auditor", Label: "Auditor", Permissions: []string{auth.PermAuditView}},
		{Name: "custom_keeper", Label: "Keeper", Permissions: []string{auth.PermAuditView, auth.PermServerConfig}},
	} {
		if err := database.CreateCustomRole(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.LoadCustomRoles(database); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateUser(&db.User{Username: "audrey", PasswordHash: "x", Role: "custom_auditor", AuthProvider: "local"}); err != nil {
		t.Fatal(err)
	}

	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	jwtManager := auth.NewJWTManager("custom-role-test-secret", time.Hour)
	srv.SetJWTManager(jwtManager)
	token, err := jwtManager.Generate("audrey", "custom_auditor")
	if err != nil {
		t.Fatal(err)
	}
	for perm, want := range map[string]int{auth.PermAuditView: http.StatusNoContent, auth.PermUserView: http.StatusForbidden, auth.PermDeviceView: http.StatusForbidden} {
		handler := srv.authMiddleware(srv.requirePermission(perm, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		req := httptest.NewRequest(http.MethodGet, "/api/audit/events", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d: %s", perm, rec.Code, want, rec.Body.String())
		}
	}

	give := func(target string) bool {
		req := httptest.NewRequest(http.MethodPost, "/api/users", nil)
		req = req.WithContext(withRole(req, auth.RoleGlobalAdmin))
		return srv.mayGiveRole(req, target)
	}
	if !give("custom_auditor") {
		t.Error("a Global admin may not give a custom role within its permissions")
	}
	if give("custom_keeper") {
		t.Error("a Global admin may give a custom role with server.config, which it lacks")
	}

	// The API port's override routes leave custom roles to the console
	req := httptest.NewRequest(http.MethodPost, "/api/role-permissions", strings.NewReader(`{"role":"custom_auditor","permission":"user.view","granted":true}`))
	req = req.WithContext(withRole(req, auth.RoleSuperAdmin))
	rec := httptest.NewRecorder()
	srv.handleSetRolePermission(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Permissions page") {
		t.Errorf("override of a custom role on the API port: %d %s", rec.Code, rec.Body.String())
	}
}

// withRole is the request's context with the caller's role set, as the
// auth middleware leaves it.
func withRole(r *http.Request, role string) context.Context {
	return context.WithValue(r.Context(), ctxKeyRole, role)
}
