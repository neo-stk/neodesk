package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/audit"
	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// TestServerEventsNameWhatChanged: an event the console causes names the
// organization, setting or object it is about as its target, never the
// console's own API key, and the account the console acts for as actor.
func TestServerEventsNameWhatChanged(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	log := audit.NewLogger("")
	log.UseStore(database)
	t.Cleanup(func() { log.Close() })
	srv.SetAuditLogger(log)
	handler := srv.InternalHandler()
	bridge := Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "alice"}
	call := func(method, path, body string) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "127.0.0.1:0"
		req = req.WithContext(WithIdentity(req.Context(), bridge))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	user := &db.User{Username: "bea", PasswordHash: "x", Role: auth.RoleOperator}
	if err := database.CreateUser(user); err != nil {
		t.Fatal(err)
	}
	var org struct{ ID string }
	if err := json.Unmarshal([]byte(call(http.MethodPost, "/api/org", `{"name":"Acme","slug":"acme"}`)), &org); err != nil || org.ID == "" {
		t.Fatalf("create org: %v %q", err, org.ID)
	}
	uid := strconv.FormatInt(user.ID, 10)
	call(http.MethodPut, "/api/org/"+org.ID+"/policy/security", `{}`)
	call(http.MethodPost, "/api/org/"+org.ID+"/members", `{"user_id":`+uid+`}`)
	call(http.MethodDelete, "/api/org/"+org.ID+"/members/"+uid, ``)
	call(http.MethodPut, "/api/enrollment/mode", `{"mode":"managed"}`)

	want := map[string]string{
		"org_policy_changed":      org.ID,
		"org_user_linked":         org.ID,
		"org_user_unlinked":       org.ID,
		"enrollment_mode_changed": "enrollment_mode",
	}
	seen := map[string]bool{}
	for _, e := range log.Recent(20) {
		target, ok := want[string(e.Action)]
		if !ok {
			continue
		}
		seen[string(e.Action)] = true
		if e.Target != target || e.Actor != "alice" {
			t.Errorf("%s by %q on %q, want by alice on %q", e.Action, e.Actor, e.Target, target)
		}
	}
	for action := range want {
		if !seen[action] {
			t.Errorf("no %s event", action)
		}
	}
}
