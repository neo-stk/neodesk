package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The devices list carries the block and the isolation, only for a
// device that has one, so the console can offer an "Isolated" filter.
func TestPeerListCarriesTheResponseState(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate, CapResponseBlockSessions)
	if err := d.srv.db.UpsertPeer(&db.Peer{ID: "QUIETPEER1", UUID: "dXVpZA"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions}); err != nil {
		t.Fatal(err)
	}
	status, body := callAs(t, d.srv, Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin}, http.MethodGet, "/api/peers", "")
	if status != http.StatusOK {
		t.Fatalf("list: %d %s", status, body)
	}
	var peers []map[string]any
	if err := json.Unmarshal([]byte(body), &peers); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	seen := 0
	for _, p := range peers {
		switch p["id"] {
		case d.id:
			seen++
			if p["response_blocked"] != true || p["response_isolation"] != "pending" {
				t.Fatalf("isolated device %v", p)
			}
		case "QUIETPEER1":
			seen++
			if _, ok := p["response_isolation"]; ok {
				t.Fatalf("a device without a state carries one: %v", p)
			}
		}
	}
	if seen != 2 || !strings.Contains(body, "response_blocked") {
		t.Fatalf("list %s", body)
	}
}

type failingStateList struct{ db.Database }

func (f failingStateList) Response() db.ResponseStore { return failingListStore{f.Database.Response()} }

type failingListStore struct{ db.ResponseStore }

func (failingListStore) ListResponseStates([]string) (map[string]*db.ResponseState, error) {
	return nil, errors.New("disk on fire")
}

// When the states can't be read, every row of the list says so instead of
// looking neither blocked nor isolated.
func TestPeerListSaysWhenTheStatesCantBeRead(t *testing.T) {
	d := newResponseDevice(t, CapResponseBlockSessions)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions}); err != nil {
		t.Fatal(err)
	}
	d.srv.db = failingStateList{d.srv.db}
	status, body := callAs(t, d.srv, Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin}, http.MethodGet, "/api/peers", "")
	if status != http.StatusOK {
		t.Fatalf("list: %d %s", status, body)
	}
	var peers []map[string]any
	if err := json.Unmarshal([]byte(body), &peers); err != nil || len(peers) == 0 {
		t.Fatalf("%v: %s", err, body)
	}
	for _, p := range peers {
		if p["response_state_unreadable"] != true {
			t.Fatalf("row without the mark: %v", p)
		}
	}
}

// An open action stays in the view when twenty newer ones ended: the
// console finds the action it withdraws there.
func TestResponseViewKeepsEveryOpenAction(t *testing.T) {
	d := newResponseDevice(t, CapResponseBlockSessions)
	old, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions})
	if err != nil {
		t.Fatal(err)
	}
	store := d.srv.db.Response()
	for i := 0; i < 25; i++ {
		a := &db.ResponseAction{ActionID: strings.Repeat("a", 30) + string(rune('a'+i/10)) + string(rune('0'+i%10)),
			DeviceID: d.id, Kind: db.ResponseLockScreen, Args: "{}", Status: db.ResponseExpired,
			CreatedAt: httpx.ISOTime(time.Now()), FinishedAt: httpx.ISOTime(time.Now())}
		if err := store.CreateResponseAction(a); err != nil {
			t.Fatal(err)
		}
	}
	status, body := callAs(t, d.srv, Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin}, http.MethodGet, "/api/peers/"+d.id+"/response", "")
	if status != http.StatusOK {
		t.Fatalf("view: %d %s", status, body)
	}
	var view struct {
		Actions []struct {
			ActionID string `json:"action_id"`
			Status   string `json:"status"`
		} `json:"actions"`
	}
	if err := json.Unmarshal([]byte(body), &view); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	found := false
	for _, a := range view.Actions {
		found = found || a.ActionID == old.ActionID
	}
	if !found || len(view.Actions) != 21 {
		t.Fatalf("the open action is in the view: %v, %d actions (want the newest 20 and the open one)", found, len(view.Actions))
	}
}
