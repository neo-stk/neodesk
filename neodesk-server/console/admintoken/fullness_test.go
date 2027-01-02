package admintoken

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// A token made with every permission its creator holds is marked full and
// keeps the mark; with fewer it is not; full: true gives it every
// permission the creator holds; a SCIM token is never full (#738).
func TestCreateMarksFullTokens(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db, nil)
		creator := Creator{ID: 7, Username: "ann", Holds: func(p string) bool { return p != "user.view" }}
		make := func(in Input) *Token {
			t.Helper()
			in.Name, in.ExpiresAt = "x", time.Now().Add(time.Hour)
			_, tok, err := s.Create(context.Background(), creator, in, known)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := s.Get(context.Background(), tok.ID)
			if err != nil || stored == nil || stored.Full != tok.Full {
				t.Fatalf("stored %+v, %v; made %+v", stored, err, tok)
			}
			return stored
		}
		if tok := make(Input{Permissions: []string{"device.view", "device.edit", "audit.view"}}); !tok.Full {
			t.Error("a token with every permission its creator holds is not full")
		}
		if tok := make(Input{Permissions: []string{"device.view", "audit.view"}}); tok.Full {
			t.Error("a token with fewer permissions is full")
		}
		tok := make(Input{Full: true, Permissions: []string{"device.view"}})
		if !tok.Full || !slices.Equal(tok.Permissions, []string{"audit.view", "device.edit", "device.view"}) {
			t.Errorf("full: true made %+v", tok)
		}
		_, scim, err := s.Create(context.Background(), Creator{ID: 7, Holds: holdsAll},
			Input{Name: "scim", Scope: ScopeSCIM, Full: true, ExpiresAt: time.Now().Add(time.Hour)}, SCIMPermissions)
		if err != nil || scim.Full {
			t.Errorf("a SCIM token: %+v %v", scim, err)
		}
	})
}

// Tokens from before the mark are marked once: full when they hold every
// permission their account holds apart from the ones after 3.6.0, not
// full when they miss one of the others; SCIM tokens are never full, and a
// token whose account cannot be looked up stays unmarked (#738).
func TestDecideFullnessMarksOldTokensOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db, nil)
		ctx := context.Background()
		// The account of 1 holds device.view, audit.view and the newer
		// recording.view; that of 2 cannot be looked up; 3 is gone; 4
		// holds what a SCIM token carries
		accountHolds := func(_ context.Context, user int64) (func(string) bool, error) {
			switch user {
			case 1:
				return func(p string) bool { return p == "device.view" || p == "audit.view" || p == "recording.view" }, nil
			case 2:
				return nil, errors.New("boom")
			case 4:
				return func(p string) bool { return slices.Contains(SCIMPermissions, p) }, nil
			}
			return func(string) bool { return false }, nil
		}
		all := append([]string{"device.view", "audit.view", "recording.view"}, SCIMPermissions...)
		old := func(user int64, scope string, permissions ...string) string {
			t.Helper()
			_, tok, err := s.Create(ctx, Creator{ID: user, Holds: func(string) bool { return true }},
				Input{Name: "old", Permissions: permissions, Scope: scope, ExpiresAt: time.Now().Add(time.Hour)}, all)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(ctx, `UPDATE admin_tokens SET full_access = NULL WHERE public_id = ?`, tok.ID); err != nil {
				t.Fatal(err)
			}
			return tok.ID
		}
		holdsAllOld := old(1, "", "device.view", "audit.view")
		missesOne := old(1, "", "device.view")
		scim := old(4, ScopeSCIM)
		unknown := old(2, "", "device.view", "audit.view")
		gone := old(3, "", "device.view")
		// Before the marking an old token is not full
		if tok, _ := s.Get(ctx, holdsAllOld); tok.Full {
			t.Fatal("an unmarked token counts as full")
		}
		marked, err := s.DecideFullness(ctx, accountHolds, all)
		if err == nil || marked != 1 {
			t.Errorf("DecideFullness = %d, %v; want 1 and the lookup's error", marked, err)
		}
		for id, want := range map[string]bool{holdsAllOld: true, missesOne: false, scim: false, gone: false, unknown: false} {
			if tok, err := s.Get(ctx, id); err != nil || tok.Full != want {
				t.Errorf("token %s: full %v, want %v (%v)", id, tok.Full, want, err)
			}
		}
		var undecided int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM admin_tokens WHERE full_access IS NULL`).Scan(&undecided); err != nil || undecided != 1 {
			t.Errorf("unmarked tokens: %d %v, want only the one whose account failed", undecided, err)
		}
		// Once: a token marked not full stays so when the account changes
		accountHolds = func(context.Context, int64) (func(string) bool, error) {
			return func(p string) bool { return p == "device.view" }, nil
		}
		if _, err := s.DecideFullness(ctx, accountHolds, all); err != nil {
			t.Fatal(err)
		}
		if tok, _ := s.Get(ctx, missesOne); tok.Full {
			t.Error("a token marked not full was marked again")
		}
		// The one left unmarked is decided by its account as it is now
		if tok, _ := s.Get(ctx, unknown); !tok.Full {
			t.Error("the token left unmarked holds all its account holds now, yet it is not full")
		}
	})
}

// Of the permissions that came after 3.6.0 a token from before the mark
// may miss some only when it carries server.config, which was only ever
// given with everything, or when it carries none of them, as a 3.6.0
// token does. A token made on a later version without some of them was
// made with chosen permissions and must not gain the rest (#738).
func TestHeldBefore360KeepsChosenLaterPermissionsOut(t *testing.T) {
	list := []string{"device.view", "audit.view", "recording.view", "device.shell", ServerConfig}
	operator := func(p string) bool { return p != ServerConfig }
	admin := func(string) bool { return true }
	for _, c := range []struct {
		name        string
		holds       func(string) bool
		permissions []string
		want        bool
	}{
		{"3.6.0 token of an account without server.config", operator, []string{"device.view", "audit.view"}, true},
		{"made with everything now", operator, []string{"device.view", "audit.view", "recording.view", "device.shell"}, true},
		{"made later without device.shell", operator, []string{"device.view", "audit.view", "recording.view"}, false},
		{"3.6.0 token of an admin", admin, []string{"device.view", "audit.view", ServerConfig}, true},
		{"admin token of a version between, with server.config", admin, []string{"device.view", "audit.view", "recording.view", ServerConfig}, true},
		{"admin token without server.config", admin, []string{"device.view", "audit.view", "recording.view", "device.shell"}, false},
	} {
		if got := heldBefore360(c.permissions, list, c.holds); got != c.want {
			t.Errorf("%s: full %v, want %v", c.name, got, c.want)
		}
	}
}

// A full token handed over to another account stops being full: it must
// not follow the new account (#738).
func TestHandOverEndsFullness(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db, nil)
		ctx := context.Background()
		_, tok, err := s.Create(ctx, Creator{ID: 1, Holds: holdsAll}, Input{Name: "x", Full: true, ExpiresAt: time.Now().Add(time.Hour)}, known)
		if err != nil || !tok.Full {
			t.Fatalf("%+v %v", tok, err)
		}
		if ok, err := s.HandOver(ctx, tok.ID, 2, []string{"device.view"}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if got, _ := s.Get(ctx, tok.ID); got.Full || got.UserID != 2 {
			t.Errorf("handed over: %+v", got)
		}
	})
}
