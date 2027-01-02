package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// TestOneDeviceSaysItsOrganization: GET /api/peers/{id} names the
// organization the device is in, as the list does. The console's
// recording rules read it there; without it an organization's rule never
// reached its devices.
func TestOneDeviceSaysItsOrganization(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	for _, id := range []string{"828416501", "828416502"} {
		if err := database.UpsertPeer(&db.Peer{ID: id, UUID: "machine-" + id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.CreateOrganization(&db.Organization{ID: "org-rec", Name: "Org Rec", Slug: "org-rec"}); err != nil {
		t.Fatal(err)
	}
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-rec", DeviceID: "828416501"}); err != nil {
		t.Fatal(err)
	}

	get := func(id string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/peers/"+id, nil)
		req.SetPathValue("id", id)
		srv.handleGetPeer(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s: %v", id, rec.Code, rec.Body.String(), err)
		}
		return out
	}
	if got := get("828416501")["org_id"]; got != "org-rec" {
		t.Errorf("a device in an organization: org_id %v, want org-rec", got)
	}
	if got, ok := get("828416502")["org_id"]; ok && got != "" {
		t.Errorf("a device without an organization: org_id %v, want none", got)
	}
}
