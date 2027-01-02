package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// TestResolvingAgainKeepsTheResolveTime: a help request's updated_at is
// the time of its last change of status, which the trends count as the
// day it was resolved. Acknowledging and resolving are changes and write
// a new time; resolving it again changes nothing, so it keeps the time of
// the first resolve (BUGS L103).
func TestResolvingAgainKeepsTheResolveTime(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	_, body := asConsole(t, srv, http.MethodPost, "/api/help/requests", `{"device_id":"PEERAAA1","message":"help"}`)
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil || created.ID <= 0 {
		t.Fatalf("create: %s", body)
	}
	path := "/api/help/requests/" + strconv.FormatInt(created.ID, 10)
	updated := func() (string, string) {
		t.Helper()
		status, body := asConsole(t, srv, http.MethodGet, path, "")
		var r struct {
			Status    string `json:"status"`
			UpdatedAt string `json:"updated_at"`
		}
		if err := json.Unmarshal([]byte(body), &r); status != http.StatusOK || err != nil {
			t.Fatalf("read the request: %d %s", status, body)
		}
		return r.Status, r.UpdatedAt
	}
	if status, body := asConsole(t, srv, http.MethodPost, path+"/acknowledge", ""); status != http.StatusOK {
		t.Fatalf("acknowledge: %d %s", status, body)
	}
	_, acknowledgedAt := updated()
	// The times are stored to the second
	time.Sleep(1100 * time.Millisecond)
	if status, body := asConsole(t, srv, http.MethodPost, path+"/resolve", ""); status != http.StatusOK {
		t.Fatalf("resolve: %d %s", status, body)
	}
	status, resolvedAt := updated()
	if status != "resolved" || resolvedAt == acknowledgedAt {
		t.Errorf("after the resolve: %s at %s, acknowledged at %s", status, resolvedAt, acknowledgedAt)
	}
	time.Sleep(1100 * time.Millisecond)
	if status, body := asConsole(t, srv, http.MethodPost, path+"/resolve", ""); status != http.StatusOK {
		t.Fatalf("resolve again: %d %s", status, body)
	}
	if status, at := updated(); status != "resolved" || at != resolvedAt {
		t.Errorf("after a second resolve: %s at %s, want resolved at %s", status, at, resolvedAt)
	}
}

// TestAcceptLeavesAClosedRequestClosed: acknowledging a request that is
// resolved or cancelled answers 409 with its status and changes nothing,
// so a page that wasn't reloaded, or a second operator, doesn't open it
// again (#395). A pending request is still acknowledged.
func TestAcceptLeavesAClosedRequestClosed(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	for _, closed := range []string{db.HelpStatusResolved, db.HelpStatusCancelled} {
		id, err := database.CreateHelpRequest(&db.HelpRequest{DeviceID: "PEERAAA1", Message: "help", Status: db.HelpStatusPending})
		if err != nil {
			t.Fatal(err)
		}
		if err := database.UpdateHelpRequestStatus(id, closed, "alice"); err != nil {
			t.Fatal(err)
		}
		path := "/api/help/requests/" + strconv.FormatInt(id, 10)
		status, body := asConsole(t, srv, http.MethodPost, path+"/acknowledge", "")
		var answer struct {
			Error  string `json:"error"`
			ID     int64  `json:"id"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(body), &answer); status != http.StatusConflict || err != nil ||
			answer.Error != "closed" || answer.ID != id || answer.Status != closed {
			t.Errorf("acknowledge a %s request: %d %s", closed, status, body)
		}
		if req, err := database.GetHelpRequest(id); err != nil || req.Status != closed || req.HandledBy != "alice" {
			t.Errorf("the %s request after the acknowledge: %+v, %v", closed, req, err)
		}
	}

	id, err := database.CreateHelpRequest(&db.HelpRequest{DeviceID: "PEERAAA1", Message: "help", Status: db.HelpStatusPending})
	if err != nil {
		t.Fatal(err)
	}
	if status, body := asConsole(t, srv, http.MethodPost, "/api/help/requests/"+strconv.FormatInt(id, 10)+"/acknowledge", ""); status != http.StatusOK {
		t.Errorf("acknowledge a pending request: %d %s", status, body)
	}
	if req, err := database.GetHelpRequest(id); err != nil || req.Status != db.HelpStatusAcknowledged {
		t.Errorf("the pending request after the acknowledge: %+v, %v", req, err)
	}
}
