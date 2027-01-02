package session

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// A signed-in session whose request comes from outside the console network
// restriction ends: the API call gets 401 with session_outside_network, a
// page the sign-in page with the reason, a websocket no session, and the
// row and the audit log say why. Inside the list nothing changes.
func TestSessionOutsideTheNetworkEnds(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		allowed := map[string]bool{"203.0.113.5": true}
		f := newFixture(t, db)
		f.m.RestrictAddresses(func(_ context.Context, ip string) bool { return allowed[ip] })
		pair := f.signIn(alice)
		sid := f.sidOf(pair)

		signedIn := func(w http.ResponseWriter, r *http.Request) {
			if From(r).UserID() == 0 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
		if rec := f.serve(get("/api/devices", pair), signedIn); rec.Code != http.StatusNoContent {
			t.Fatalf("inside the list: %d", rec.Code)
		}

		// The browser moves to another network
		outside := get("/api/devices", pair)
		outside.RemoteAddr = "198.51.100.9:5000"
		called := false
		rec := f.serve(outside, func(w http.ResponseWriter, _ *http.Request) { called = true })
		if called || rec.Code != http.StatusUnauthorized {
			t.Fatalf("outside the list: status %d, handler called %v", rec.Code, called)
		}
		var answer struct{ Code string }
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		if answer.Code != "session_outside_network" {
			t.Fatalf("answer %s, want the code session_outside_network", rec.Body.String())
		}
		if row := f.row(sid); row == nil || row.active || row.reason.String != ReasonOutsideNetwork {
			t.Fatalf("row %+v, want it ended with %s", row, ReasonOutsideNetwork)
		}
		found := false
		for _, a := range f.audits {
			if a.action == "session_outside_network" && a.userID == alice.ID && a.ip == "198.51.100.9" && strings.Contains(a.details, "198.51.100.9") {
				found = true
			}
		}
		if !found {
			t.Fatalf("no audit entry of the end: %+v", f.audits)
		}

		// The session stays ended when the browser is back inside the list
		if rec := f.serve(get("/api/devices", pair), signedIn); rec.Code == http.StatusNoContent {
			t.Fatal("an ended session must not come back inside the list")
		}

		// A page goes to the sign-in page with the reason
		pair = f.signIn(alice)
		page := get("/devices", pair)
		page.RemoteAddr = "198.51.100.9:5000"
		rec = f.serve(page, nil)
		if loc := rec.Header().Get("Location"); rec.Code != http.StatusFound || !strings.Contains(loc, "reason=session_outside_network") {
			t.Fatalf("page outside the list: %d to %q", rec.Code, loc)
		}

		// A websocket upgrade from outside gets no session
		pair = f.signIn(alice)
		upgrade := get("/ws/status", pair)
		upgrade.RemoteAddr = "198.51.100.9:5000"
		s, err := f.m.Load(upgrade)
		if err != nil || s.UserID() != 0 {
			t.Fatalf("Load outside the list: user %d, %v", s.UserID(), err)
		}
		if row := f.row(f.sidOf(pair)); row == nil || row.active {
			t.Fatal("the websocket's session must end too")
		}
	})
}

// Without the restriction (nil) every address keeps its session.
func TestSessionWithoutNetworkRestriction(t *testing.T) {
	f := newFixture(t, storetest.Migrated(t))
	pair := f.signIn(alice)
	r := get("/api/devices", pair)
	r.RemoteAddr = "198.51.100.9:5000"
	if rec := f.serve(r, func(w http.ResponseWriter, r *http.Request) {
		if From(r).UserID() != alice.ID {
			t.Error("the session must stay signed in")
		}
	}); rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
}
