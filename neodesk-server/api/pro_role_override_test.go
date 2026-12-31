package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// The Pro role gets no computers, not even when an override of the roles
// grants it one of their permissions.
func TestNoOverrideOpensComputersToTheProRole(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	if err := database.SetRolePermission(auth.RolePro, auth.PermDeviceView, true); err != nil {
		t.Fatal(err)
	}
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	if held, err := srv.RoleHasPermission(auth.RolePro, auth.PermDeviceView); held || err != nil {
		t.Errorf("the Pro role holds device.view: %v, %v", held, err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/peers", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKeyRole, auth.RolePro))
	srv.requirePermission(auth.PermDeviceView, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("a route that needs device.view: %d", rec.Code)
	}
}
