package registration_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
)

// Through the console's own routes, with a limited account (an operator granted
// the approve and change-id permissions but not a super or global admin):
// the waiting list hides the date and says an administrator must approve; the
// approve route and the Companion activate route refuse; change-id gives the
// plain "already exists" without the date; release is refused. A global admin
// sees the date, change-id offers to hand the ID on, and approve and activate
// send allow_former_id so the server hands the ID on. The console decides on
// the signed-in account, because it calls the API with the bridge identity.
func TestConsoleFormerIDGatedByAccount(t *testing.T) {
	roles := routetest.Overrides{}
	_ = roles.SetRolePermission("operator", "enrollment.approve", true)
	_ = roles.SetRolePermission("operator", "device.change_id", true)

	api := routetest.NewAPI()
	api.On("GET /api/enrollment/pending", http.StatusOK,
		`{"devices":[{"device_id":"FORMER01","former_until":"2027-01-01T00:00:00Z"}],"count":1}`)
	// change-id DEV2 -> FORMER01, where FORMER01 is an ID another device had.
	api.On("GET /api/peers/DEV2", http.StatusOK, `{"id":"DEV2","hostname":"h"}`)
	api.On("POST /api/peers/DEV2/change-id", http.StatusConflict,
		`{"error":"This ID belonged to another device","code":"former_id","given_up_at":"2027-01-01T00:00:00Z"}`)
	api.On("POST /api/peers/FORMER01/release-former-id", http.StatusOK, `{"status":"released","id":"FORMER01"}`)
	// The approve route and the activate route both call the API's approve. It
	// hands the ID on only when the console sends allow_former_id, which it does
	// only for an unlimited account; without it the server answers former_id.
	// FORMER01 is free to look up (GET /api/peers/FORMER01 is a miss), and the deleted
	// scan finds no peers.
	api.Fallback = func(c routetest.Call) routetest.Reply {
		switch {
		case c.Method == "GET" && strings.HasPrefix(c.Target, "/api/peers?"):
			return routetest.Reply{Status: http.StatusOK, Body: `{"peers":[]}`}
		case c.Method == "POST" && c.Target == "/api/enrollment/approve/FORMER01":
			if strings.Contains(c.Body, `"allow_former_id":true`) {
				return routetest.Reply{Status: http.StatusOK, Body: `{"success":true,"device_id":"FORMER01"}`}
			}
			return routetest.Reply{Status: http.StatusConflict, Body: `{"success":false,"code":"former_id","given_up_at":"2027-01-01T00:00:00Z"}`}
		}
		return routetest.Reply{Status: http.StatusNotFound, Body: `{"error":"not found"}`}
	}
	w := routetest.New(t, routetest.Options{API: api, Roles: roles})

	// The waiting list.
	op := w.As("operator").Do(http.MethodGet, "/api/enrollment/pending", "")
	if strings.Contains(op.Body, "former_until") || !strings.Contains(op.Body, "former_needs_admin") {
		t.Errorf("a limited operator's list should hide the date and mark needs-admin: %s", op.Body)
	}
	ad := w.As("global_admin").Do(http.MethodGet, "/api/enrollment/pending", "")
	if !strings.Contains(ad.Body, "former_until") {
		t.Errorf("a global admin's list should keep the date: %s", ad.Body)
	}

	// Approving a former ID. A limited operator is refused and the API is never
	// asked to hand the ID on. A global admin without the confirm is shown the
	// date (409); only the confirm carries allow_former_id and hands it on. So
	// approving several never carries a former ID along unseen.
	api.Calls()
	if got := w.As("operator").Do(http.MethodPost, "/api/enrollment/approve/FORMER01", `{"display_name":"x"}`); got.Status != http.StatusForbidden {
		t.Errorf("a limited operator's approve of a former ID = %d, want 403; %s", got.Status, got.Body)
	}
	for _, c := range api.Calls() {
		if strings.Contains(c, "allow_former_id") {
			t.Errorf("a limited operator's approve sent allow_former_id: %s", c)
		}
	}
	api.Calls()
	if got := w.As("global_admin").Do(http.MethodPost, "/api/enrollment/approve/FORMER01", `{"display_name":"x"}`); got.Status != http.StatusConflict || !strings.Contains(got.Body, "2027-01-01") {
		t.Errorf("a global admin's approve without the confirm = %d, want 409 with the date; %s", got.Status, got.Body)
	}
	for _, c := range api.Calls() {
		if strings.Contains(c, "allow_former_id") {
			t.Errorf("a global admin's approve without the confirm sent allow_former_id: %s", c)
		}
	}
	api.Calls()
	if got := w.As("global_admin").Do(http.MethodPost, "/api/enrollment/approve/FORMER01", `{"display_name":"x","allow_former_id":true}`); got.Status != http.StatusOK {
		t.Errorf("a global admin's confirmed approve of a former ID = %d, want 200; %s", got.Status, got.Body)
	}
	if !sentAllowFormer(api.Calls(), "POST /api/enrollment/approve/FORMER01") {
		t.Error("a global admin's confirmed approve did not send allow_former_id to the server")
	}

	// The Companion activate route approves a waiting device the same way.
	api.Calls()
	if got := w.As("operator").Do(http.MethodPost, "/api/companion-pairing/activate", `{"device_id":"FORMER01","display_name":"x"}`); got.Status != http.StatusForbidden {
		t.Errorf("a limited operator's activate of a former ID = %d, want 403; %s", got.Status, got.Body)
	}
	for _, c := range api.Calls() {
		if strings.Contains(c, "allow_former_id") {
			t.Errorf("a limited operator's activate sent allow_former_id: %s", c)
		}
	}
	api.Calls()
	if got := w.As("global_admin").Do(http.MethodPost, "/api/companion-pairing/activate", `{"device_id":"FORMER01","display_name":"x"}`); got.Status != http.StatusConflict || !strings.Contains(got.Body, "2027-01-01") {
		t.Errorf("a global admin's activate without the confirm = %d, want 409 with the date; %s", got.Status, got.Body)
	}
	api.Calls()
	if got := w.As("global_admin").Do(http.MethodPost, "/api/companion-pairing/activate", `{"device_id":"FORMER01","display_name":"x","allow_former_id":true}`); got.Status != http.StatusOK {
		t.Errorf("a global admin's confirmed activate of a former ID = %d, want 200; %s", got.Status, got.Body)
	}
	if !sentAllowFormer(api.Calls(), "POST /api/enrollment/approve/FORMER01") {
		t.Error("a global admin's confirmed activate did not send allow_former_id to the server")
	}

	// Changing a device's ID into a former one. A limited operator gets the
	// plain "already exists" with no date; a global admin is shown the date so
	// the dialog can offer to hand the ID on.
	if got := w.As("operator").Do(http.MethodPost, "/api/devices/DEV2/change-id", `{"new_id":"FORMER01"}`); got.Status != http.StatusBadRequest || strings.Contains(got.Body, "2027-01-01") {
		t.Errorf("a limited operator's change-id into a former ID = %d, want 400 without the date; %s", got.Status, got.Body)
	}
	if got := w.As("global_admin").Do(http.MethodPost, "/api/devices/DEV2/change-id", `{"new_id":"FORMER01"}`); got.Status != http.StatusConflict || !strings.Contains(got.Body, "2027-01-01") {
		t.Errorf("a global admin's change-id into a former ID = %d, want 409 with the date; %s", got.Status, got.Body)
	}

	// Releasing: the console refuses a limited account before it calls the API.
	if got := w.As("operator").Do(http.MethodPost, "/api/devices/FORMER01/release-former-id", "{}"); got.Status != http.StatusForbidden {
		t.Errorf("a limited operator's release = %d, want 403; %s", got.Status, got.Body)
	}
	if got := w.As("global_admin").Do(http.MethodPost, "/api/devices/FORMER01/release-former-id", "{}"); got.Status != http.StatusOK {
		t.Errorf("a global admin's release = %d, want 200; %s", got.Status, got.Body)
	}
}

// sentAllowFormer reports whether one of the recorded API calls to target
// carried allow_former_id.
func sentAllowFormer(calls []string, target string) bool {
	for _, c := range calls {
		if strings.HasPrefix(c, target) && strings.Contains(c, `"allow_former_id":true`) {
			return true
		}
	}
	return false
}
