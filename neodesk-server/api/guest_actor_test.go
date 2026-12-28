package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/guestaccess"
)

// TestGuestLinksBelongToTheActingAccount: a guest link records the account
// the console acts for as its creator, and a caller below the guest admin
// roles lists and revokes only the links of the account it acts for (RV111).
func TestGuestLinksBelongToTheActingAccount(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	alice := consoleBridge
	alice.Actor = "alice"

	status, body := callAs(t, srv, alice, http.MethodPost, "/api/guest/access-links", `{"peer_ids":["PEERAAA1"],"ttl_minutes":30}`)
	var link struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &link); status != http.StatusCreated || err != nil || link.ID == "" {
		t.Fatalf("create a guest link for alice: %d %s", status, body)
	}
	if _, body := callAs(t, srv, alice, http.MethodGet, "/api/guest/access-links", ""); !strings.Contains(body, `"created_by":"alice"`) {
		t.Errorf("the link's creator: %s, want alice", body)
	}

	asAlice := Identity{Username: "rv_op", Role: auth.RoleOperator, Actor: "alice"}
	asBob := Identity{Username: "rv_op", Role: auth.RoleOperator, Actor: "bob"}
	if _, body := callAs(t, srv, asAlice, http.MethodGet, "/api/guest/access-links", ""); !strings.Contains(body, link.ID) {
		t.Errorf("an operator acting for alice does not list her link: %s", body)
	}
	if _, body := callAs(t, srv, asBob, http.MethodGet, "/api/guest/access-links", ""); strings.Contains(body, link.ID) {
		t.Errorf("an operator acting for bob lists alice's link: %s", body)
	}
	if status, body := callAs(t, srv, asBob, http.MethodDelete, "/api/guest/access-links/"+link.ID, ""); status != http.StatusForbidden {
		t.Errorf("an operator acting for bob revokes alice's link: %d %s, want 403", status, body)
	}
	if status, body := callAs(t, srv, asAlice, http.MethodDelete, "/api/guest/access-links/"+link.ID, ""); status != http.StatusOK {
		t.Errorf("an operator acting for alice revokes her link: %d %s, want 200", status, body)
	}
}

// TestGuestLinksKeepTheCreatorsAccountID: a guest link keeps the id of the
// account it was made for, and its validation names it (created_by_id), so
// the console holds a guest's session to that account's client features
// (L164). A creator the server has no account for gives none.
func TestGuestLinksKeepTheCreatorsAccountID(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	anna := &db.User{Username: "anna", PasswordHash: "x", Role: auth.RoleOperator}
	if err := database.CreateUser(anna); err != nil || anna.ID == 0 {
		t.Fatalf("CreateUser: %v (id %d)", err, anna.ID)
	}
	for _, c := range []struct {
		actor string
		want  int64
	}{{"anna", anna.ID}, {"nobody", 0}} {
		as := consoleBridge
		as.Actor = c.actor
		status, body := callAs(t, srv, as, http.MethodPost, "/api/guest/access-links", `{"peer_ids":["PEERAAA1"],"ttl_minutes":30}`)
		var link struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal([]byte(body), &link); status != http.StatusCreated || err != nil || link.Token == "" {
			t.Fatalf("create a guest link for %s: %d %s", c.actor, status, body)
		}
		_, body = callAs(t, srv, as, http.MethodGet, "/api/guest/access-links/validate?token="+link.Token, "")
		var grant struct {
			Valid       bool  `json:"valid"`
			CreatedByID int64 `json:"created_by_id"`
		}
		if err := json.Unmarshal([]byte(body), &grant); err != nil || !grant.Valid || grant.CreatedByID != c.want {
			t.Errorf("validation of %s's link: %s, want created_by_id %d", c.actor, body, c.want)
		}
	}
}

// TestGuestLinksCanAskForRecording: a link made with record keeps it, and
// its validation says so, so the console records its sessions where the
// device's rule is "on request" (A297); a link without it says nothing.
func TestGuestLinksCanAskForRecording(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	as := consoleBridge
	as.Actor = "anna"
	for _, c := range []struct {
		body string
		want bool
	}{{`{"peer_ids":["PEERAAA1"],"record":true}`, true}, {`{"peer_ids":["PEERAAA1"]}`, false}} {
		status, body := callAs(t, srv, as, http.MethodPost, "/api/guest/access-links", c.body)
		var link struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal([]byte(body), &link); status != http.StatusCreated || err != nil || link.Token == "" {
			t.Fatalf("create %s: %d %s", c.body, status, body)
		}
		_, body = callAs(t, srv, as, http.MethodGet, "/api/guest/access-links/validate?token="+link.Token, "")
		var grant struct {
			Valid  bool `json:"valid"`
			Record bool `json:"record"`
		}
		if err := json.Unmarshal([]byte(body), &grant); err != nil || !grant.Valid || grant.Record != c.want {
			t.Errorf("validation of %s: %s, want record %v", c.body, body, c.want)
		}
	}
}

// TestGuestLinksEndWithWhatTheirMakerMayDo: a link is good as long as its
// maker's account exists, isn't disabled, may make links and sees the device.
// The API server answers valid false, also for a link whose uses are counted,
// so the console ends the sessions on it; a check that fails is no such answer.
func TestGuestLinksEndWithWhatTheirMakerMayDo(t *testing.T) {
	type world struct {
		srv      *Server
		database db.Database
		maker    *db.User
	}
	for name, c := range map[string]struct {
		change func(t *testing.T, w world)
		good   bool
		status int
	}{
		"nothing changed": {func(*testing.T, world) {}, true, http.StatusOK},
		"disabled": {func(t *testing.T, w world) {
			if err := w.database.SetUserDisabled(w.maker.ID, true); err != nil {
				t.Fatal(err)
			}
		}, false, http.StatusOK},
		"deleted": {func(t *testing.T, w world) {
			if err := w.database.DeleteUser(w.maker.ID); err != nil {
				t.Fatal(err)
			}
		}, false, http.StatusOK},
		"without guest.create": {func(t *testing.T, w world) {
			w.maker.Role = auth.RoleViewer
			if err := w.database.UpdateUser(w.maker); err != nil {
				t.Fatal(err)
			}
		}, false, http.StatusOK},
		"without the device":     {func(t *testing.T, w world) { w.srv.SetPanelStore(devicesOfBoss("PEERAAA1")) }, false, http.StatusOK},
		"without another device": {func(t *testing.T, w world) { w.srv.SetPanelStore(devicesOfBoss("PEERBBB2")) }, true, http.StatusOK},
		"unread":                 {func(t *testing.T, w world) { w.srv.db = noAccounts{w.database} }, false, http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			srv, database := newInternalServer(t, nil)
			maker := &db.User{Username: "anna", PasswordHash: "x", Role: auth.RoleOperator}
			if err := database.CreateUser(maker); err != nil {
				t.Fatal(err)
			}
			as := consoleBridge
			as.Actor = "anna"
			token, _, err := srv.guestAccessStore().Create([]string{"PEERAAA1", "PEERBBB2"}, "anna", maker.ID, 30, false, "", 1, "")
			if err != nil {
				t.Fatal(err)
			}
			if status, body := callAs(t, srv, as, http.MethodPost, "/api/guest/access-links/consume", `{"token":"`+token+`","peer_id":"PEERAAA1"}`); status != http.StatusOK {
				t.Fatalf("first use: %d %s", status, body)
			}
			c.change(t, world{srv, database, maker})
			status, body := callAs(t, srv, as, http.MethodGet, "/api/guest/access-links/validate?token="+token+"&peer_id=PEERAAA1", "")
			if status != c.status {
				t.Fatalf("validation: %d %s, want %d", status, body, c.status)
			}
			if used := strings.Contains(body, guestaccess.UseLimitReached); used != c.good {
				t.Errorf("validation: %s, want the use limit as its reason: %v", body, c.good)
			}
			if holds := srv.guestAccessStore().StillHolds(token, "PEERAAA1"); holds != (c.good || c.status != http.StatusOK) {
				t.Errorf("a session on the link goes on: %v", holds)
			}
		})
	}
}

// devicesOfBoss is a console whose only device group keeps the devices for the
// account rv_boss.
func devicesOfBoss(ids ...string) *mockPanelACLStore {
	return &mockPanelACLStore{
		userIDs: map[string]int64{"rv_boss": 7},
		groups:  []db.PanelDeviceGroup{{ID: 1, GUID: "dg-boss", Name: "Boss", AllowedUsers: []string{"rv_boss"}}},
		members: map[int64][]string{1: ids},
	}
}

// TestGuestPageShowsWhatTheMakerStillSees: the page of a link lists the
// devices its maker may still give a guest.
func TestGuestPageShowsWhatTheMakerStillSees(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	maker := &db.User{Username: "anna", PasswordHash: "x", Role: auth.RoleOperator}
	if err := database.CreateUser(maker); err != nil {
		t.Fatal(err)
	}
	token, _, err := srv.guestAccessStore().Create([]string{"PEERAAA1", "PEERBBB2"}, "anna", maker.ID, 30, false, "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	srv.SetPanelStore(devicesOfBoss("PEERAAA1"))
	status, body := callAs(t, srv, consoleBridge, http.MethodGet, "/api/guest/access-links/peers?token="+token, "")
	if status != http.StatusOK || strings.Contains(body, "PEERAAA1") || !strings.Contains(body, "PEERBBB2") {
		t.Errorf("devices of the link: %d %s, want PEERBBB2 only", status, body)
	}
}

// noAccounts is a database whose accounts can't be read.
type noAccounts struct{ db.Database }

func (noAccounts) GetUserByID(int64) (*db.User, error) { return nil, errors.New("read failed") }

// TestGuestSessionEntriesComeFromTheConsole: only the console in this process
// writes that a guest's session opened or closed.
func TestGuestSessionEntriesComeFromTheConsole(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	const path, event = "/api/guest/access-links/events", `{"event":"opened","grant_id":"g1","peer_id":"PEERAAA1","source_ip":"203.0.113.5"}`
	entries := func() int { return len(srv.auditLog.RecentByAction(audit.ActionGuestSessionOpened, 10)) }
	if status, body := listenerCall(t, srv, http.MethodPost, path, event, map[string]string{"X-API-Key": testOperatorKey}); status != http.StatusNotFound || entries() != 0 {
		t.Errorf("with an API key: %d %s, %d entries; want 404 and none", status, body, entries())
	}
	if status, body := callAs(t, srv, consoleBridge, http.MethodPost, path, event); status != http.StatusAccepted || entries() != 1 {
		t.Errorf("from the console: %d %s, %d entries; want 202 and one", status, body, entries())
	}
}
