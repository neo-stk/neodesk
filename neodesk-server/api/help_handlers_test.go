package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/cdap"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	eventsModule "github.com/neodeskapp/neodesk/neodesk-server/events"
)

// TestCreateHelpRequestIsStored: POST /api/help/requests, which the
// console calls for a device's help request, stores the request, answers
// with its id, lists it and publishes it; it needs chat.support (BUGS G1,
// RG12).
func TestCreateHelpRequestIsStored(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	bus := eventsModule.NewBus()
	srv.SetEventBus(bus)
	sub := bus.Subscribe("help_request")
	defer bus.Unsubscribe(sub)

	status, body := asConsole(t, srv, http.MethodPost, "/api/help/requests",
		`{"device_id":"PEERAAA1","hostname":"host-a","message":"The printer is gone"}`)
	var created struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(body), &created); status != http.StatusOK || err != nil || created.ID <= 0 || created.Status != "pending" {
		t.Fatalf("create: %d %s", status, body)
	}
	status, body = asConsole(t, srv, http.MethodGet, "/api/help/requests", "")
	if status != http.StatusOK || !strings.Contains(body, `"message":"The printer is gone"`) || !strings.Contains(body, `"device_id":"PEERAAA1"`) {
		t.Errorf("list after the create: %d %s", status, body)
	}
	select {
	case ev := <-sub.Ch:
		if ev.Type != "help_request" || ev.Data["device_id"] != "PEERAAA1" {
			t.Errorf("event: %+v", ev)
		}
	default:
		t.Error("no help_request event")
	}

	issuer := Identity{Username: "issuer", Role: auth.RoleGuestIssuer}
	if status, body := callAs(t, srv, issuer, http.MethodPost, "/api/help/requests", `{"device_id":"PEERAAA1"}`); status != http.StatusForbidden {
		t.Errorf("create without chat.support: %d %s", status, body)
	}
}

// TestHelpRequestsOfADeviceHaveALimit: a device's requests count together,
// from the console and from the device itself. Past the limit the answer is
// 429 and nothing is stored; another device's requests count for themselves.
func TestHelpRequestsOfADeviceHaveALimit(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	if err := database.UpsertPeer(&db.Peer{ID: "PEERLIM1", UUID: "u"}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateDeviceToken(&db.DeviceToken{Token: "limit-token", TokenHash: hashToken("limit-token"), PeerID: "PEERLIM1", Status: db.TokenStatusActive, CreatedBy: "admin"}); err != nil {
		t.Fatal(err)
	}
	self := func() int {
		status, _ := asConsole(t, srv, http.MethodPost, "/api/devices/self/help-request", `{"device_id":"PEERLIM1","device_token":"limit-token","message":"help"}`)
		return status
	}
	console := func(id string) int {
		status, _ := asConsole(t, srv, http.MethodPost, "/api/help/requests", `{"device_id":"`+id+`","message":"help"}`)
		return status
	}
	if status := self(); status != http.StatusOK {
		t.Fatalf("the device's first request: %d", status)
	}
	for i := 1; i < cdap.MaxHelpRequests; i++ {
		if status := console("PEERLIM1"); status != http.StatusOK {
			t.Fatalf("request %d: %d", i+1, status)
		}
	}
	if a, b := self(), console("PEERLIM1"); a != http.StatusTooManyRequests || b != http.StatusTooManyRequests {
		t.Errorf("past the limit: %d from the device, %d from the console, want 429", a, b)
	}
	if requests, err := database.ListHelpRequests(db.HelpRequestFilter{Limit: 100}); err != nil || len(requests) != cdap.MaxHelpRequests {
		t.Errorf("%d requests stored, want %d (%v)", len(requests), cdap.MaxHelpRequests, err)
	}
	if status := console("PEERLIM2"); status != http.StatusOK {
		t.Errorf("another device's request: %d", status)
	}
}

// TestHelpRequestsFollowTheDeviceScope: a caller on the API port lists,
// reads, changes and raises only the help requests of the devices it sees,
// a removed device's too; one of an unknown device is for callers without a
// limit.
func TestHelpRequestsFollowTheDeviceScope(t *testing.T) {
	srv := scopedFixture(t)
	key := map[string]string{"X-API-Key": testOperatorKey}
	ids := map[string]int64{}
	for _, device := range []string{"PEERBBB2", "PEERAAA1", "NOSUCH99"} {
		id, err := srv.db.CreateHelpRequest(&db.HelpRequest{DeviceID: device, Message: "help", Status: db.HelpStatusPending})
		if err != nil {
			t.Fatal(err)
		}
		ids[device] = id
	}
	check := func(when string) {
		t.Helper()
		for _, id := range ids {
			if err := srv.db.UpdateHelpRequestStatus(id, db.HelpStatusPending, ""); err != nil {
				t.Fatal(err)
			}
		}
		// The request of the caller's device is older than the others
		status, body := listenerCall(t, srv, http.MethodGet, "/api/help/requests?limit=1", "", key)
		if status != http.StatusOK || !strings.Contains(body, "PEERBBB2") || strings.Contains(body, "PEERAAA1") || strings.Contains(body, "NOSUCH99") {
			t.Errorf("%s: list %d %s, want PEERBBB2 alone", when, status, body)
		}
		for device, id := range ids {
			want := http.StatusForbidden
			if device == "PEERBBB2" {
				want = http.StatusOK
			}
			path := fmt.Sprintf("/api/help/requests/%d", id)
			for _, call := range []struct{ method, path, body string }{
				{http.MethodGet, path, ""},
				{http.MethodPost, path + "/acknowledge", ""},
				{http.MethodPost, path + "/resolve", ""},
			} {
				if status, body := listenerCall(t, srv, call.method, call.path, call.body, key); status != want {
					t.Errorf("%s: %s %s of %s: %d %s, want %d", when, call.method, call.path, device, status, body, want)
				}
			}
			if req, err := srv.db.GetHelpRequest(id); err != nil || (req.Status == db.HelpStatusPending) != (want == http.StatusForbidden) {
				t.Errorf("%s: the request of %s is %+v (%v)", when, device, req, err)
			}
		}
	}
	check("devices there")
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/help/requests", `{"device_id":"PEERAAA1","message":"x"}`, key); status != http.StatusForbidden {
		t.Errorf("raise one for PEERAAA1: %d %s, want 403", status, body)
	}
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/help/requests", `{"device_id":"PEERBBB2","message":"x"}`, key); status != http.StatusOK {
		t.Errorf("raise one for PEERBBB2: %d %s, want 200", status, body)
	}
	if err := srv.db.DeletePeer("PEERAAA1"); err != nil {
		t.Fatal(err)
	}
	check("PEERAAA1 removed")
	if status, body := asConsole(t, srv, http.MethodGet, "/api/help/requests", ""); status != http.StatusOK || !strings.Contains(body, "PEERAAA1") || !strings.Contains(body, "NOSUCH99") {
		t.Errorf("the console's list: %d %s, want every request", status, body)
	}
}
