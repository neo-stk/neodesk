package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/security"
)

// TestApproveRevokedPendingDeviceUnblocks verifies #880:
// revoke -> re-register -> pending shows blocked=true -> approve unblocks and clears the blocklist entry.
func TestApproveRevokedPendingDeviceUnblocks(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.cfg.EnrollmentMode = "managed"

	blocklist := security.NewBlocklist()
	if err := blocklist.UseStore(database); err != nil {
		t.Fatal(err)
	}
	srv.SetBlocklist(blocklist)

	auditLog := audit.NewLogger("")
	auditLog.UseStore(database)
	t.Cleanup(func() { auditLog.Close() })
	srv.SetAuditLogger(auditLog)

	internal := srv.InternalHandler()
	listener := srv.ListenerHandler()

	withAdmin := func(req *http.Request) *http.Request {
		req.RemoteAddr = "127.0.0.1:50000"
		return req.WithContext(WithIdentity(req.Context(), Identity{
			Username: "apikey:console-bridge",
			Role:     auth.RoleAdmin,
			Actor:    "alice",
		}))
	}

	// Revoke & hard-delete REVOKED1 so its ID is on the blocklist with reason "revoked via panel".
	delReq := withAdmin(httptest.NewRequest(http.MethodDelete, "/api/peers/REVOKED1?revoke=true&hard=true", nil))
	delRec := httptest.NewRecorder()
	internal.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE revoked peer: %d %s", delRec.Code, delRec.Body.String())
	}
	if got := srv.blockedReason("REVOKED1"); got != "device_revoked" {
		t.Fatalf("blockedReason(REVOKED1) = %q, want device_revoked", got)
	}

	// Re-register both REVOKED1 and a normal CLEANDEV in managed mode.
	for _, id := range []string{"REVOKED1", "CLEANDEV"} {
		body := `{"device_id":"` + id + `","hostname":"host-` + id + `","platform":"linux","version":"1.0.0"}`
		regReq := httptest.NewRequest(http.MethodPost, "/api/devices/register", strings.NewReader(body))
		regReq.Header.Set("Content-Type", "application/json")
		regReq.RemoteAddr = "198.51.100.10:40000"
		regRec := httptest.NewRecorder()
		listener.ServeHTTP(regRec, regReq)
		if regRec.Code != http.StatusOK && regRec.Code != http.StatusAccepted {
			t.Fatalf("register %s: %d %s", id, regRec.Code, regRec.Body.String())
		}
	}

	// Pending list must mark REVOKED1 as blocked=true and leave CLEANDEV unblocked.
	pendReq := withAdmin(httptest.NewRequest(http.MethodGet, "/api/enrollment/pending", nil))
	pendRec := httptest.NewRecorder()
	internal.ServeHTTP(pendRec, pendReq)
	if pendRec.Code != http.StatusOK {
		t.Fatalf("GET pending: %d %s", pendRec.Code, pendRec.Body.String())
	}
	var pendResp struct {
		Devices []map[string]any `json:"devices"`
		Count   int              `json:"count"`
	}
	if err := json.Unmarshal(pendRec.Body.Bytes(), &pendResp); err != nil {
		t.Fatalf("decode pending: %v (%s)", err, pendRec.Body.String())
	}
	if pendResp.Count != 2 || len(pendResp.Devices) != 2 {
		t.Fatalf("pending count=%d len=%d body=%s", pendResp.Count, len(pendResp.Devices), pendRec.Body.String())
	}
	byID := map[string]map[string]any{}
	for _, d := range pendResp.Devices {
		id, _ := d["device_id"].(string)
		byID[id] = d
	}
	if byID["REVOKED1"]["blocked"] != true {
		t.Errorf("pending REVOKED1 blocked = %v, want true (entry: %v)", byID["REVOKED1"]["blocked"], byID["REVOKED1"])
	}
	if _, has := byID["CLEANDEV"]["blocked"]; has {
		t.Errorf("pending CLEANDEV unexpectedly has blocked field: %v", byID["CLEANDEV"])
	}

	// Approve REVOKED1: must unblock it both in memory and in the database and audit the unblock.
	appReq := withAdmin(httptest.NewRequest(http.MethodPost, "/api/enrollment/approve/REVOKED1", strings.NewReader(`{}`)))
	appReq.Header.Set("Content-Type", "application/json")
	appRec := httptest.NewRecorder()
	internal.ServeHTTP(appRec, appReq)
	if appRec.Code != http.StatusOK {
		t.Fatalf("approve REVOKED1: %d %s", appRec.Code, appRec.Body.String())
	}
	if blocklist.IsIDBlocked("REVOKED1") {
		t.Errorf("REVOKED1 is still blocked in memory after approval")
	}

	restarted := security.NewBlocklist()
	if err := restarted.UseStore(database); err != nil {
		t.Fatal(err)
	}
	if restarted.IsIDBlocked("REVOKED1") {
		t.Errorf("REVOKED1 is still blocked in database after approval")
	}

	// Verify audit entries for unblock + approval.
	var sawUnblock, sawApprove bool
	for _, e := range auditLog.Recent(10) {
		switch e.Action {
		case audit.ActionBlocklistRemove:
			if e.Target == "REVOKED1" && e.Actor == "alice" &&
				e.Details["type"] == "id" && e.Details["was"] == "device_revoked" && e.Details["reason"] == "enrollment_approved" {
				sawUnblock = true
			}
		case "device_approved":
			if e.Target == "REVOKED1" && e.Actor == "alice" && e.Details["unblocked"] == "device_revoked" {
				sawApprove = true
			}
		}
	}
	if !sawUnblock {
		t.Errorf("missing blocklist_remove audit entry for approval unblock: %+v", auditLog.Recent(10))
	}
	if !sawApprove {
		t.Errorf("missing device_approved audit entry with unblocked=device_revoked: %+v", auditLog.Recent(10))
	}

	// Approving a non-blocked device must not log blocklist_remove.
	cleanReq := withAdmin(httptest.NewRequest(http.MethodPost, "/api/enrollment/approve/CLEANDEV", strings.NewReader(`{}`)))
	cleanReq.Header.Set("Content-Type", "application/json")
	cleanRec := httptest.NewRecorder()
	internal.ServeHTTP(cleanRec, cleanReq)
	if cleanRec.Code != http.StatusOK {
		t.Fatalf("approve CLEANDEV: %d %s", cleanRec.Code, cleanRec.Body.String())
	}
	for _, e := range auditLog.Recent(10) {
		if e.Action == audit.ActionBlocklistRemove && e.Target == "CLEANDEV" {
			t.Errorf("unexpected blocklist_remove audit entry for CLEANDEV: %+v", e)
		}
	}
}
