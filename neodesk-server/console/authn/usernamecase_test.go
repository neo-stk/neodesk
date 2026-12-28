package authn

import (
	"context"
	"errors"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	serverdb "github.com/neodeskapp/neodesk/neodesk-server/db"
)

// No account is made next to one whose name differs only in letter case,
// by single sign-on, SAML or SCIM either: "ADA" next to "ada" would look
// like the same person in the lists and the audit log (#398).
func TestNoAccountNextToANameInAnotherCase(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s, _, _ := testService(t, db, nil)
		addUser(t, s, "ada", "Strong-Pass-1!", "admin", providerLocal)
		count := func() int64 {
			t.Helper()
			var n int64
			if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		before := count()
		if err := createUser(ctx, s.db, "ADA", "x", "viewer", providerLocal); !errors.Is(err, ErrUsernameCollision) {
			t.Errorf("createUser: %v, want ErrUsernameCollision", err)
		}
		if user, err := s.OIDCUser(ctx, "Ada", "viewer"); !errors.Is(err, ErrUsernameCollision) || user != nil {
			t.Errorf("OIDCUser: %+v %v, want ErrUsernameCollision", user, err)
		}
		if _, err := s.SAMLUser(ctx, "aDa", "viewer", false, true, serverdb.SignOnLink{}); !errors.Is(err, ErrUsernameCollision) {
			t.Errorf("SAMLUser: %v, want ErrUsernameCollision", err)
		}
		if _, err := s.SCIMUser(ctx, "ADA", "viewer"); !errors.Is(err, ErrUsernameCollision) {
			t.Errorf("SCIMUser: %v, want ErrUsernameCollision", err)
		}
		if n := count(); n != before {
			t.Errorf("%d accounts after the refusals, want %d", n, before)
		}
		addUser(t, s, "bob", "Strong-Pass-1!", "viewer", providerLocal)
	})
}

// The same holds for letters outside A to Z, on both databases.
func TestNoAccountNextToANameInAnotherUmlautCase(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s, _, _ := testService(t, db, nil)
		addUser(t, s, "änne", "Strong-Pass-1!", "viewer", providerOIDC)
		if user, err := s.OIDCUser(ctx, "Änne", "viewer"); !errors.Is(err, ErrUsernameCollision) || user != nil {
			t.Errorf("OIDCUser: %+v %v, want ErrUsernameCollision", user, err)
		}
		if other, err := otherSpellingExists(ctx, s.db, " ÄNNE"); err != nil || !other {
			t.Errorf("otherSpellingExists: %v %v, want true", other, err)
		}
		if user, err := s.OIDCUser(ctx, "änne", "viewer"); err != nil || user == nil {
			t.Errorf("the account itself: %+v %v", user, err)
		}
		addUser(t, s, "anne", "Strong-Pass-1!", "viewer", providerLocal)
	})
}
