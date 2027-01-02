package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// Freeing an ID another device had is only for an account that isn't limited to
// an organization or groups. A limited account (here a viewer) is refused and
// the reservation stays; a global admin frees it.
func TestReleaseFormerIDNeedsUnlimitedAccount(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")

	if err := database.UpsertPeer(&db.Peer{ID: "FORMERREL1", UUID: "u", PK: []byte("k"), Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	if err := database.HardDeletePeerReserving("FORMERREL1"); err != nil {
		t.Fatal(err)
	}

	call := func(role string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/peers/FORMERREL1/release-former-id", nil)
		req.SetPathValue("id", "FORMERREL1")
		req = req.WithContext(withRoleAndUsername(req.Context(), role, role))
		rec := httptest.NewRecorder()
		srv.handleReleaseFormerID(rec, req)
		return rec.Code
	}

	if code := call(auth.RoleViewer); code != http.StatusForbidden {
		t.Errorf("a viewer's release = %d, want 403", code)
	}
	if f, _ := database.GetFormerPeerID("FORMERREL1"); f == nil {
		t.Error("a refused release cleared the reservation")
	}
	if code := call(auth.RoleGlobalAdmin); code != http.StatusOK {
		t.Errorf("a global admin's release = %d, want 200", code)
	}
	if f, _ := database.GetFormerPeerID("FORMERREL1"); f != nil {
		t.Error("the ID stayed a former one after an unlimited release")
	}
}
