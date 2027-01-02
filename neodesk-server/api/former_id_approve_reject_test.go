package api

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// reserveFormerWithPending makes id a former ID with a waiting enrollment
// request, so the approve and reject handlers have something to act on.
func reserveFormerWithPending(t *testing.T, database db.Database, id string) {
	t.Helper()
	if err := database.UpsertPeer(&db.Peer{ID: id, UUID: "u", PK: []byte("k"), Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	if err := database.HardDeletePeerReserving(id); err != nil {
		t.Fatal(err)
	}
	if err := database.SetConfig(pendingDevicePrefix+id, `{"device_id":"`+id+`","uuid":"u2","hostname":"h","platform":"linux","ip":"198.51.100.9"}`); err != nil {
		t.Fatal(err)
	}
}

// Approving an ID another device had checks the caller's permission first. A
// limited direct-API caller gets a plain 403 without the date; an unlimited
// caller without allow_former_id gets the 409 that names the date.
func TestApproveFormerIDChecksPermissionBeforeDate(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")

	const id = "FORMERAPP1"
	reserveFormerWithPending(t, database, id)

	approve := func(role string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/enrollment/approve/"+id, strings.NewReader(`{"display_name":"x"}`))
		req.SetPathValue("id", id)
		req = req.WithContext(withRoleAndUsername(req.Context(), role, role))
		rec := httptest.NewRecorder()
		srv.handleApproveDevice(rec, req)
		return rec
	}

	limited := approve(auth.RoleViewer)
	if limited.Code != http.StatusForbidden {
		t.Fatalf("a limited caller's approve of a former ID = %d, want 403; %s", limited.Code, limited.Body.String())
	}
	if strings.Contains(limited.Body.String(), "given_up_at") || strings.Contains(limited.Body.String(), "former_id") {
		t.Errorf("a limited caller got the date or the former_id code: %s", limited.Body.String())
	}
	// The ID is still reserved: the refused approval handed nothing on.
	if f, _ := database.GetFormerPeerID(id); f == nil {
		t.Error("a refused approval cleared the reservation")
	}

	unlimited := approve(auth.RoleGlobalAdmin)
	if unlimited.Code != http.StatusConflict {
		t.Fatalf("an unlimited caller without allow_former_id = %d, want 409; %s", unlimited.Code, unlimited.Body.String())
	}
	if !strings.Contains(unlimited.Body.String(), "given_up_at") || !strings.Contains(unlimited.Body.String(), "former_id") {
		t.Errorf("an unlimited caller's 409 should name the former ID and the date: %s", unlimited.Body.String())
	}
}

// Rejecting a former ID with a ban must not free the ID. The audit peer a ban
// would create under the ID is refused (it would take the reservation), so the
// reservation stays and a later open registration still waits for approval.
func TestRejectBanLeavesFormerReservation(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")

	const id = "FORMERREJ1"
	reserveFormerWithPending(t, database, id)
	// The waiting request carries the rejected device's key: a ban must not
	// leave device_public_key_<id> behind under a former ID.
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	if err := database.SetConfig(pendingDevicePrefix+id, `{"device_id":"`+id+`","uuid":"u2","hostname":"h","platform":"linux","ip":"198.51.100.9","public_key":"`+key+`"}`); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/enrollment/reject/"+id, strings.NewReader(`{"ban":true}`))
	req.SetPathValue("id", id)
	req = req.WithContext(withRoleAndUsername(req.Context(), auth.RoleGlobalAdmin, auth.RoleGlobalAdmin))
	rec := httptest.NewRecorder()
	srv.handleRejectDevice(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("reject with ban = %d, want 200; %s", rec.Code, rec.Body.String())
	}

	// The reservation is untouched and no peer row took the ID.
	if f, _ := database.GetFormerPeerID(id); f == nil {
		t.Error("reject with ban freed the former ID")
	}
	if p, _ := database.GetPeer(id); p != nil {
		t.Errorf("reject with ban created a peer under the former ID: %+v", p)
	}
	if state, _ := database.GetPeerIDState(id); state != db.PeerIDFormer {
		t.Errorf("the ID is no longer a former one after reject+ban: %v", state)
	}

	// The ban was skipped, so the answer, the rejection marker and the history
	// must say banned=false, not repeat the request.
	if strings.Contains(rec.Body.String(), `"banned":true`) {
		t.Errorf("the answer says the device was banned: %s", rec.Body.String())
	}
	marker, _ := database.GetConfig(rejectedDevicePrefix + id)
	if !strings.Contains(marker, `"banned":false`) {
		t.Errorf("the rejection marker does not record banned=false: %s", marker)
	}
	decision, _ := database.GetConfig(enrollmentDecisionPrefix + id)
	if strings.Contains(decision, `"banned":true`) {
		t.Errorf("the decision history says the device was banned: %s", decision)
	}

	// No audit peer was created, so the rejected device's key is not left under
	// the former ID.
	if k, _ := database.GetConfig(ndMgmtPublicKeyConfigPref + id); k != "" {
		t.Errorf("reject with ban left the device's key under a former ID: %q", k)
	}
}
