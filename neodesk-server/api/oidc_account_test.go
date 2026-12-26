package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// byAddress is a sign-on whose provider gave a verified address and no name.
func byAddress(short, address string) *auth.OIDCResult {
	return &auth.OIDCResult{Username: short, Email: address, EmailVerified: true, NameFromAddress: true, Role: auth.RoleViewer}
}

var (
	signupOn  = &auth.OIDCConfig{AllowSignup: true}
	signupOff = &auth.OIDCConfig{}
)

// eachSignOnServer runs test on both databases with the console's tables.
// add makes an account with an address and returns its id.
func eachSignOnServer(t *testing.T, test func(t *testing.T, srv *Server, add func(name, provider, address string) int64)) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		database := storetest.GoServer(t, sdb)
		test(t, &Server{db: database}, func(name, provider, address string) int64 {
			t.Helper()
			u := &db.User{Username: name, PasswordHash: "x", Role: auth.RoleViewer, AuthProvider: provider}
			if err := database.CreateUser(u); err != nil {
				t.Fatal(err)
			}
			if _, err := sdb.Exec(context.Background(), `UPDATE users SET email = ? WHERE id = ?`, address, u.ID); err != nil {
				t.Fatal(err)
			}
			return u.ID
		})
	})
}

// A sign-on comes to the account of its address, in any spelling.
func TestSignOnFindsTheAccountOfItsAddress(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		first := add("anna", db.AuthProviderOIDC, "anna@one.example")
		second, code := srv.ensureOIDCUser(byAddress("anna", "anna@two.example"), signupOn)
		if code != "" || second.ID == first || second.Username != "anna@two.example" {
			t.Fatalf("another address: %+v, %q", second, code)
		}
		for _, tc := range []struct {
			short, address string
			want           int64
		}{
			{"anna", "anna@one.example", first}, {"Anna", " Anna@ONE.example", first},
			{"anna", "anna@two.example", second.ID}, {"ANNA", "ANNA@two.example", second.ID},
		} {
			user, code := srv.ensureOIDCUser(byAddress(tc.short, tc.address), signupOff)
			if code != "" || user.ID != tc.want {
				t.Errorf("%q: %+v, %q, want account %d", tc.address, user, code, tc.want)
			}
		}
		if user, code := srv.ensureOIDCUser(byAddress("anna", "anna@three.example"), signupOff); user != nil || code != errSignOnAddress {
			t.Errorf("an address without an account: %+v, %q", user, code)
		}
		if user, code := srv.ensureOIDCUser(byAddress("bert", "bert@one.example"), signupOff); user != nil || code != "oidc_no_account" {
			t.Errorf("a person without an account: %+v, %q", user, code)
		}
	})
}

// An account without an address, or with one the provider did not vouch
// for, waits until an address is entered on it.
func TestSignOnNeedsAnAddressToCompare(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		add("anna", db.AuthProviderOIDC, "")
		add("cora", db.AuthProviderSCIM, "")
		add("dora", db.AuthProviderOIDC, "")
		unproved := &auth.OIDCResult{Username: "dora", Email: "dora@one.example"}
		if user, code := srv.ensureOIDCUser(unproved, signupOn); code != "" || user == nil {
			t.Fatalf("a sign-on by name: %+v, %q", user, code)
		}
		for _, short := range []string{"anna", "cora", "dora"} {
			if user, code := srv.ensureOIDCUser(byAddress(short, short+"@one.example"), signupOn); user != nil || code != errSignOnAddress {
				t.Errorf("%s: %+v, %q", short, user, code)
			}
		}
	})
}

// An unverified address does not take the place of a verified one.
func TestSignOnKeepsTheVerifiedAddress(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		id := add("anna", db.AuthProviderOIDC, "anna@one.example")
		unproved := &auth.OIDCResult{Username: "anna", Email: "anna@two.example"}
		if _, code := srv.ensureOIDCUser(unproved, signupOn); code != "" {
			t.Fatal(code)
		}
		if user, code := srv.ensureOIDCUser(byAddress("anna", "anna@two.example"), signupOff); user != nil || code != errSignOnAddress {
			t.Errorf("the unverified address: %+v, %q", user, code)
		}
		if user, code := srv.ensureOIDCUser(byAddress("anna", "anna@one.example"), signupOff); code != "" || user.ID != id {
			t.Errorf("the verified address: %+v, %q", user, code)
		}
	})
}

// An account that is already named like the address follows the rules of
// every other account.
func TestSignOnLeavesAccountsNamedLikeTheAddress(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		add("anna", db.AuthProviderLocal, "anna@one.example")
		add("Anna@one.example", db.AuthProviderLocal, "anna@one.example")
		add("bert@one.example", db.AuthProviderLDAP, "bert@one.example")
		add("cora@one.example", db.AuthProviderOIDC, "cora@two.example")
		add("dora@one.example", db.AuthProviderSCIM, "")
		own := add("Emil@one.example", db.AuthProviderSCIM, "emil@one.example")
		for short, want := range map[string]string{
			"anna": "username_collision", "bert": "username_collision", "cora": errSignOnAddress, "dora": errSignOnAddress,
		} {
			if user, code := srv.ensureOIDCUser(byAddress(short, short+"@one.example"), signupOn); user != nil || code != want {
				t.Errorf("%s: %+v, %q, want %q", short, user, code, want)
			}
		}
		if user, code := srv.ensureOIDCUser(byAddress("emil", "emil@one.example"), signupOff); code != "" || user.ID != own {
			t.Errorf("their own account: %+v, %q", user, code)
		}
	})
}

// An address that changed at the provider and was entered on the account
// brings the person back to it, whatever the account is named. Two accounts
// of OpenID Connect with the address are nobody's, and neither is one whose
// provider did not vouch for it.
func TestSignOnFindsTheAccountByAnAddressThatChanged(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		domain := add("eva.smith@old.example", db.AuthProviderOIDC, "Eva.Smith@new.example")
		surname := add("carl.smith", db.AuthProviderSCIM, "carl.jones@one.example")
		add("carl.jones", db.AuthProviderOIDC, "carl.jones@two.example")
		add("bert", db.AuthProviderOIDC, "both@one.example")
		add("bruno", db.AuthProviderOIDC, "both@one.example")
		add("gina", db.AuthProviderOIDC, "gina@one.example")
		add("Gina@one.example", db.AuthProviderOIDC, "GINA@one.example")
		add("local", db.AuthProviderLocal, "dora@one.example")
		add("directory", db.AuthProviderLDAP, "hugo@one.example")
		if _, code := srv.ensureOIDCUser(&auth.OIDCResult{Username: "fred", Email: "frida@one.example"}, signupOn); code != "" {
			t.Fatal(code)
		}
		for _, cfg := range []*auth.OIDCConfig{signupOff, signupOn} {
			for address, want := range map[string]int64{"eva.smith@new.example": domain, "carl.jones@one.example": surname} {
				short, _, _ := strings.Cut(address, "@")
				if user, code := srv.ensureOIDCUser(byAddress(short, address), cfg); code != "" || user.ID != want {
					t.Errorf("%s: %+v, %q, want account %d", address, user, code, want)
				}
			}
			// Also when one of the two is named like the address
			for _, short := range []string{"both", "gina"} {
				if user, code := srv.ensureOIDCUser(byAddress(short, short+"@one.example"), cfg); user != nil || code != errSignOnAddress {
					t.Errorf("two accounts of %s: %+v, %q", short, user, code)
				}
			}
		}
		for _, short := range []string{"dora", "hugo", "frida"} {
			if user, code := srv.ensureOIDCUser(byAddress(short, short+"@one.example"), signupOff); user != nil || code != "oidc_no_account" {
				t.Errorf("%s: %+v, %q", short, user, code)
			}
		}
	})
}

// A person with an account from SCIM and one from OpenID Connect signs in to
// the second, also after an update back and forward, as long as neither is
// disabled and no other one has the address.
func TestSignOnWithAnAccountFromSCIM(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		signsIn := func(when string, want int64) {
			t.Helper()
			for _, cfg := range []*auth.OIDCConfig{signupOff, signupOn} {
				if user, code := srv.ensureOIDCUser(byAddress("anna", "anna@one.example"), cfg); code != "" || user.ID != want {
					t.Errorf("%s: %+v, %q, want account %d", when, user, code, want)
				}
			}
		}
		refused := func(when, want string) {
			t.Helper()
			if user, code := srv.ensureOIDCUser(byAddress("anna", "anna@one.example"), signupOn); user != nil || code != want {
				t.Errorf("%s: %+v, %q, want %q", when, user, code, want)
			}
		}
		disable := func(id int64, disabled bool) {
			t.Helper()
			if err := srv.db.SetUserDisabled(id, disabled); err != nil {
				t.Fatal(err)
			}
		}

		scim := add("anna@one.example", db.AuthProviderSCIM, "Anna@one.example")
		signsIn("with the account from SCIM", scim)
		// An account can have a shorter name
		own := add("anna", db.AuthProviderOIDC, "anna@one.example")
		signsIn("with both", own)

		for _, id := range []int64{scim, own} {
			disable(id, true)
			refused("with one of them disabled", "account_disabled")
			disable(id, false)
			signsIn("with both enabled again", own)
		}

		second := add("anna.berg", db.AuthProviderSCIM, "anna@one.example")
		signsIn("with two from SCIM", own)
		third := add("a.berg", db.AuthProviderOIDC, "anna@one.example")
		refused("with two from OpenID Connect", errSignOnAddress)
		for _, id := range []int64{own, third} {
			if err := srv.db.DeleteUser(id); err != nil {
				t.Fatal(err)
			}
		}
		refused("with two from SCIM alone", errSignOnAddress)
		if err := srv.db.DeleteUser(second); err != nil {
			t.Fatal(err)
		}
		signsIn("with the first one alone", scim)
	})
}

// A name the provider gives finds the account of that name.
func TestSignOnByNameFindsTheAccountOfTheName(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		own := add("anna", db.AuthProviderOIDC, "old@one.example")
		add("bert", db.AuthProviderOIDC, "anna@one.example")
		result := byAddress("anna", "anna@one.example")
		result.NameFromAddress = false
		if user, code := srv.ensureOIDCUser(result, signupOff); code != "" || user.ID != own {
			t.Errorf("the account of that name: %+v, %q, want account %d", user, code, own)
		}
		result = byAddress("cora", "anna@one.example")
		result.NameFromAddress = false
		if user, code := srv.ensureOIDCUser(result, signupOff); user != nil || code != "oidc_no_account" {
			t.Errorf("a name without an account: %+v, %q", user, code)
		}
	})
}

// failingSignOnDB fails to read or to store the addresses.
type failingSignOnDB struct {
	db.Database
	read, store error
}

func (d *failingSignOnDB) SignOnAddress(id int64) (string, error) {
	if d.read != nil {
		return "", d.read
	}
	return d.Database.SignOnAddress(id)
}

func (d *failingSignOnDB) SignOnAddresses() (map[string]string, error) {
	if d.read != nil {
		return nil, d.read
	}
	return d.Database.SignOnAddresses()
}

func (d *failingSignOnDB) StoreSignOn(id int64, address string, verified bool, displayName string) error {
	if d.store != nil {
		return d.store
	}
	return d.Database.StoreSignOn(id, address, verified, displayName)
}

// A database error refuses the sign-on and leaves nothing that would refuse
// the next one.
func TestSignOnAfterADatabaseError(t *testing.T) {
	base := testSetupDB(t)
	failing := &failingSignOnDB{Database: base, store: errors.New("busy")}
	srv := &Server{db: failing}
	if user, code := srv.ensureOIDCUser(byAddress("anna", "anna@one.example"), signupOn); user != nil || code != "oidc_error" {
		t.Fatalf("while storing fails: %+v, %q", user, code)
	}
	failing.store = nil
	made, code := srv.ensureOIDCUser(byAddress("anna", "anna@one.example"), signupOn)
	if code != "" {
		t.Fatal(code)
	}
	failing.read = errors.New("busy")
	if user, code := srv.ensureOIDCUser(byAddress("anna", "anna@one.example"), signupOn); user != nil || code != "oidc_error" {
		t.Errorf("while reading fails: %+v, %q", user, code)
	}
	failing.read = nil
	// testSetupDB has no profile columns, like a server without its console
	if user, code := srv.ensureOIDCUser(byAddress("anna", "anna@one.example"), signupOff); code != "" || user.ID != made.ID {
		t.Errorf("afterwards: %+v, %q", user, code)
	}
}
