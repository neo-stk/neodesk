package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
)

// approveWaitingFormer approves the request that waits under a former ID, as a
// global admin who allows the former ID does in the console.
func approveWaitingFormer(t *testing.T, srv *Server, id string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/enrollment/approve/"+id, strings.NewReader(`{"allow_former_id":true}`))
	req.SetPathValue("id", id)
	req = req.WithContext(withRoleAndUsername(req.Context(), auth.RoleGlobalAdmin, "admin"))
	rec := httptest.NewRecorder()
	srv.handleApproveDevice(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve of a former ID = %d, want 200; %s", rec.Code, rec.Body.String())
	}
}

// releaseWaitingFormer frees the former ID, so any device may take it.
func releaseWaitingFormer(t *testing.T, srv *Server, id string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/peers/"+id+"/release-former-id", strings.NewReader(`{}`))
	req.SetPathValue("id", id)
	req = req.WithContext(withRoleAndUsername(req.Context(), auth.RoleGlobalAdmin, "admin"))
	rec := httptest.NewRecorder()
	srv.handleReleaseFormerID(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("release of a former ID = %d, want 200; %s", rec.Code, rec.Body.String())
	}
}

// waiting reports whether a join request waits under the ID.
func waiting(t *testing.T, srv *Server, id string) bool {
	t.Helper()
	raw, err := srv.db.GetConfig(pendingDevicePrefix + id)
	if err != nil {
		t.Fatal(err)
	}
	return raw != ""
}

// usesLeft is how many uses the code still has.
func usesLeft(t *testing.T, srv *Server, code string) int {
	t.Helper()
	status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/lookup", map[string]any{"code": code})
	if status != http.StatusOK {
		t.Fatalf("lookup of the code = %d %+v", status, out)
	}
	return out.Record.UsesLeft
}

// TestFormerIDInviteWaitsThenApproval: an invite for a computer whose ID is one
// another device had is refused with needs_admin and queued, its code is not
// spent, and after an administrator's approval the same invite lets the
// computer in once it proves its key, as a known device must.
func TestFormerIDInviteWaitsThenApproval(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		const id = "289485454"
		reserveFormerDeploy(t, srv, id)
		key := newJoinKey(t)
		code := makeOnboardCode(t, srv, map[string]any{"kind": "join", "name": "New laptop"}).Code

		status, out := joinAs(t, srv, code, map[string]any{"uuid": "machine-2", "hostname": "newpc", "public_key": key.b64})
		if status != http.StatusForbidden || out.Error != "device_refused" || out.Reason != "needs_admin" || out.Message != needsAdminRefusal {
			t.Fatalf("invite for a former ID = %d %+v, want 403 needs_admin", status, out)
		}
		if !waiting(t, srv, id) {
			t.Error("the refused invite did not queue the computer")
		}
		if n := usesLeft(t, srv, code); n != 1 {
			t.Errorf("the refused invite spent the code: %d uses left", n)
		}

		approveWaitingFormer(t, srv, id)

		proof := proofOf(key, id, joinPath, "n-approve", time.Now())
		status, out = joinAs(t, srv, code, map[string]any{"uuid": "machine-2", "public_key": key.b64, "proof": proof})
		if status != http.StatusOK || !out.Success {
			t.Fatalf("invite after approval = %d %+v, want 200", status, out)
		}
		if out.Record.UsesLeft != 0 {
			t.Errorf("the working invite left %d uses, want 0", out.Record.UsesLeft)
		}
		if p, _ := srv.db.GetPeer(id); p == nil {
			t.Error("the approved computer has no device row")
		}
	})
}

// TestFormerIDInviteWorksAfterRelease: after an administrator releases the ID,
// without an approval, the same invite lets the computer in and the request is
// gone from the list.
func TestFormerIDInviteWorksAfterRelease(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		const id = "289485454"
		reserveFormerDeploy(t, srv, id)
		key := newJoinKey(t)
		code := makeOnboardCode(t, srv, map[string]any{"kind": "join", "name": "New laptop"}).Code

		if status, out := joinAs(t, srv, code, map[string]any{"uuid": "machine-2", "public_key": key.b64}); status != http.StatusForbidden || out.Reason != "needs_admin" {
			t.Fatalf("invite for a former ID = %d %+v, want 403 needs_admin", status, out)
		}
		releaseWaitingFormer(t, srv, id)

		status, out := joinAs(t, srv, code, map[string]any{"uuid": "machine-2", "public_key": key.b64})
		if status != http.StatusOK || !out.Device.Created {
			t.Fatalf("invite after release = %d %+v, want 200 created", status, out)
		}
		if waiting(t, srv, id) {
			t.Error("the request stayed in the list after the computer joined")
		}
		if f, _ := srv.db.GetFormerPeerID(id); f != nil {
			t.Error("the ID is still held after the release and join")
		}
	})
}

// TestFormerIDQuickSupportWaitsThenRelease: a quick support session for a
// computer whose ID is a former one is refused and queued, and after a release
// it runs and leaves a temporary device.
func TestFormerIDQuickSupportWaitsThenRelease(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		const id = "900900901"
		reserveFormerDeploy(t, srv, id)
		device := map[string]any{"device_id": id, "uuid": "qs-uuid", "hostname": "h", "temporary": true}

		status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/devices", device)
		if status != http.StatusForbidden || out.Error != "device_refused" || out.Reason != "needs_admin" {
			t.Fatalf("quick support for a former ID = %d %+v, want 403 needs_admin", status, out)
		}
		if !waiting(t, srv, id) {
			t.Error("the refused quick support did not queue the computer")
		}

		releaseWaitingFormer(t, srv, id)

		status, out = onboardCall(t, srv, http.MethodPost, "/api/onboard/devices", device)
		if status != http.StatusOK || !out.Created {
			t.Fatalf("quick support after release = %d %+v, want 200 created", status, out)
		}
		if p, _ := srv.db.GetPeer(id); p == nil || p.DeviceType != onboardDeviceType {
			t.Errorf("quick support after release did not leave a temporary device: %+v", p)
		}
	})
}

// TestFormerIDQuickSupportLeavesApprovedDeviceEnrolled: once the waiting
// request is approved into a proper device, a later quick support session runs
// against it without turning the enrolled device into a temporary one.
func TestFormerIDQuickSupportLeavesApprovedDeviceEnrolled(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		const id = "289485454"
		reserveFormerDeploy(t, srv, id)
		key := newJoinKey(t)
		code := makeOnboardCode(t, srv, map[string]any{"kind": "join", "name": "Enrolled"}).Code
		if status, out := joinAs(t, srv, code, map[string]any{"uuid": "machine-2", "public_key": key.b64}); status != http.StatusForbidden {
			t.Fatalf("invite for a former ID = %d %+v, want 403", status, out)
		}
		approveWaitingFormer(t, srv, id)
		enrolled, _ := srv.db.GetPeer(id)
		if enrolled == nil || enrolled.DeviceType == onboardDeviceType {
			t.Fatalf("approval did not make a proper device: %+v", enrolled)
		}

		status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/devices",
			map[string]any{"device_id": id, "uuid": "machine-2", "hostname": "h", "temporary": true})
		if status != http.StatusOK || !out.Success {
			t.Fatalf("quick support for an enrolled device = %d %+v, want 200", status, out)
		}
		if p, _ := srv.db.GetPeer(id); p == nil || p.DeviceType == onboardDeviceType {
			t.Errorf("quick support turned the enrolled device temporary: %+v", p)
		}
	})
}

// TestFormerIDQueueFullRefusesWithoutSpending: when the waiting list is full an
// invite for a former ID answers queue_full and does not spend the code.
func TestFormerIDQueueFullRefusesWithoutSpending(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		const id = "289485454"
		reserveFormerDeploy(t, srv, id)
		srv.maxWaitingDevices = 0
		code := makeOnboardCode(t, srv, map[string]any{"kind": "join", "name": "New laptop"}).Code

		status, out := joinAs(t, srv, code, map[string]any{"uuid": "machine-2", "public_key": newJoinKey(t).b64})
		if status != http.StatusForbidden || out.Reason != "queue_full" || out.Message != enrollmentQueueFullRefusal {
			t.Fatalf("invite with a full queue = %d %+v, want 403 queue_full", status, out)
		}
		if waiting(t, srv, id) {
			t.Error("a full queue still kept the request")
		}
		if n := usesLeft(t, srv, code); n != 1 {
			t.Errorf("a full queue spent the code: %d uses left", n)
		}
	})
}

// TestFormerIDInviteWhenAnotherComputerWaits: an invite for a former ID whose
// waiting request is another computer's (a different uuid) is refused as
// other_machine, not queued under needs_admin, and does not spend the code or
// touch the other computer's request.
func TestFormerIDInviteWhenAnotherComputerWaits(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		const id = "289485454"
		reserveFormerDeploy(t, srv, id)
		if err := srv.db.SetConfig(pendingDevicePrefix+id, `{"device_id":"`+id+`","uuid":"other-uuid","hostname":"theirs","platform":"linux","ip":"198.51.100.9"}`); err != nil {
			t.Fatal(err)
		}
		code := makeOnboardCode(t, srv, map[string]any{"kind": "join", "name": "New laptop"}).Code

		status, out := joinAs(t, srv, code, map[string]any{"uuid": "machine-2", "public_key": newJoinKey(t).b64})
		if status != http.StatusForbidden || out.Reason != "other_machine" || out.Message != otherMachineRefusal {
			t.Fatalf("invite where another computer waits = %d %+v, want 403 other_machine", status, out)
		}
		if n := usesLeft(t, srv, code); n != 1 {
			t.Errorf("the refused invite spent the code: %d uses left", n)
		}
		raw, _ := srv.db.GetConfig(pendingDevicePrefix + id)
		if raw == "" || !strings.Contains(raw, "other-uuid") {
			t.Errorf("the other computer's waiting request was changed: %q", raw)
		}
	})
}
