package api

import (
	"errors"
	"sync"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// is makes a sign-on that of the person subject at the provider the tests
// use.
func is(subject string, result *auth.OIDCResult) *auth.OIDCResult {
	result.Provider, result.Subject = "oidc https://idp.example console", subject
	return result
}

// byName is a sign-on whose provider gave a name.
func byName(name, address string) *auth.OIDCResult {
	result := byAddress(name, address)
	result.NameFromAddress = false
	return result
}

// The account a person signed in to stays theirs when their name and
// address change at the provider, and takes the new address.
func TestSignOnFindsTheAccountOfItsPerson(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		anna, bert := add("anna", db.AuthProviderOIDC, "anna@one.example"), add("bert", db.AuthProviderSCIM, "")
		signsIn := func(what string, result *auth.OIDCResult, want int64) {
			t.Helper()
			if user, code := srv.ensureOIDCUser(result, signupOff); code != "" || user.ID != want {
				t.Errorf("%s: %+v, %q, want account %d", what, user, code, want)
			}
		}
		signsIn("by the address", is("a", byAddress("anna", "anna@one.example")), anna)
		signsIn("another address", is("a", byAddress("berg", "berg@one.example")), anna)
		if address, err := srv.db.SignOnAddress(anna); err != nil || address != "berg@one.example" {
			t.Errorf("the address is %q, %v", address, err)
		}
		signsIn("by the name", is("b", byName("bert", "bert@one.example")), bert)
		signsIn("another name", is("b", byName("bertram", "bertram@one.example")), bert)
		signsIn("the name of somebody else's account", is("b", byName("anna", "berg@one.example")), bert)
	})
}

// An account belongs to one person: a sign-on of another is refused, also
// where accounts are made at sign-in.
func TestSignOnLeavesALinkedAccountToItsPerson(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		hugo := add("hugo", db.AuthProviderOIDC, "hugo@one.example")
		add("ida@one.example", db.AuthProviderOIDC, "")
		for _, result := range []*auth.OIDCResult{is("h", byAddress("hugo", "hugo@one.example")), is("i", byName("ida@one.example", ""))} {
			if _, code := srv.ensureOIDCUser(result, signupOff); code != "" {
				t.Fatal(code)
			}
		}
		for what, result := range map[string]*auth.OIDCResult{
			"the address":                       is("x", byAddress("hugo", "hugo@one.example")),
			"the name":                          is("x", byName("hugo", "hugo@two.example")),
			"an account named like the address": is("x", byAddress("ida", "ida@one.example")),
		} {
			for _, cfg := range []*auth.OIDCConfig{signupOff, signupOn} {
				if user, code := srv.ensureOIDCUser(result, cfg); user != nil || code != errSignOnLinked {
					t.Errorf("%s, sign-up %v: %+v, %q, want %q", what, cfg.AllowSignup, user, code, errSignOnLinked)
				}
			}
		}
		// SCIM made an account for the other person: that one is theirs
		made := add("hugo@one.example", db.AuthProviderSCIM, "hugo@one.example")
		if user, code := srv.ensureOIDCUser(is("x", byAddress("hugo", "hugo@one.example")), signupOff); code != "" || user.ID != made {
			t.Errorf("with an account from SCIM: %+v, %q, want account %d", user, code, made)
		}
		if user, code := srv.ensureOIDCUser(is("h", byAddress("hugo", "hugo@one.example")), signupOff); code != "" || user.ID != hugo {
			t.Errorf("the first person: %+v, %q, want account %d", user, code, hugo)
		}
	})
}

// SCIM disables only the account it knows, so the person is refused at the
// other one too, linked or not. An account linked to somebody else is not
// theirs, and a provider that gives a name goes by the name alone.
func TestSignOnToALinkedAccountBesideADisabledOne(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		dora := add("dora", db.AuthProviderOIDC, "dora@one.example")
		scim := add("dora@one.example", db.AuthProviderSCIM, "dora@one.example")
		next := add("berg@two.example", db.AuthProviderSCIM, "berg@two.example")
		check := func(what string, result *auth.OIDCResult, want string) {
			t.Helper()
			user, code := srv.ensureOIDCUser(is("d", result), signupOn)
			if code != want || want == "" && user.ID != dora {
				t.Errorf("%s: %+v, %q, want account %d, %q", what, user, code, dora, want)
			}
		}
		disable := func(id int64, disabled bool) {
			t.Helper()
			if err := srv.db.SetUserDisabled(id, disabled); err != nil {
				t.Fatal(err)
			}
		}
		old, changed := byAddress("dora", "dora@one.example"), byAddress("berg", "berg@two.example")
		check("the first sign-on", old, "")
		disable(scim, true)
		check("the account from SCIM disabled", old, "account_disabled")
		check("the same after the address changed", changed, "account_disabled")
		check("by the name", byName("dora", "dora@one.example"), "")
		disable(scim, false)
		check("enabled again", old, "")
		disable(next, true)
		check("beside a disabled account with the old address", old, "")
		check("the account of the new address disabled", changed, "account_disabled")
		if ok, err := srv.db.LinkSignOn(next, db.SignOnLink{}, linkOf(is("x", &auth.OIDCResult{}))); !ok || err != nil {
			t.Fatal(ok, err)
		}
		check("the account of the new address is somebody else's", changed, "")
	})
}

// An account without a link signs its person in as before and is linked
// then: with an account from SCIM beside it, after an administrator entered
// the address, and one made at the sign-in.
func TestSignOnLinksTheAccountItFinds(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		pair := add("anna", db.AuthProviderOIDC, "anna@one.example")
		add("anna@one.example", db.AuthProviderSCIM, "anna@one.example")
		entered := add("bert", db.AuthProviderOIDC, "")
		if _, code := srv.ensureOIDCUser(is("b", byAddress("bert", "bert@one.example")), signupOn); code != errSignOnAddress {
			t.Fatalf("without an address: %q", code)
		}
		if err := srv.db.StoreSignOn(entered, "bert@one.example", true, ""); err != nil {
			t.Fatal(err)
		}
		for subject, tc := range map[string]struct {
			result *auth.OIDCResult
			want   int64
		}{
			"a": {byAddress("anna", "anna@one.example"), pair},
			"b": {byAddress("bert", "bert@one.example"), entered},
			"c": {byAddress("cora", "cora@one.example"), 0},
		} {
			user, code := srv.ensureOIDCUser(is(subject, tc.result), signupOn)
			if code != "" || tc.want != 0 && user.ID != tc.want {
				t.Fatalf("%s: %+v, %q, want account %d", subject, user, code, tc.want)
			}
			if now, err := srv.db.GetUserByID(user.ID); err != nil || now.Link != linkOf(tc.result) {
				t.Errorf("%s: the link is %+v, %v", subject, now.Link, err)
			}
		}
	})
}

// A provider set up anew can know its people by other ids: the name or the
// address finds the account again. A SAML link of an account from SCIM and
// a provider without an ID token change nothing.
func TestSignOnAfterTheProviderWasSetUpAnew(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		anna, cora := add("anna", db.AuthProviderOIDC, "anna@one.example"), add("cora", db.AuthProviderSCIM, "cora@one.example")
		anew := is("a2", byAddress("anna", "anna@one.example"))
		anew.Provider = "oidc https://idp.example other"
		bySAML := db.SignOnLink{Provider: "saml idp console", Subject: "c"}
		if ok, err := srv.db.LinkSignOn(cora, db.SignOnLink{}, bySAML); !ok || err != nil {
			t.Fatal(ok, err)
		}
		for i, tc := range []struct {
			result *auth.OIDCResult
			want   int64
			link   db.SignOnLink
		}{
			{is("a", byAddress("anna", "anna@one.example")), anna, linkOf(is("a", &auth.OIDCResult{}))},
			{anew, anna, linkOf(anew)},
			{byAddress("anna", "anna@one.example"), anna, linkOf(anew)},
			{is("c", byAddress("cora", "cora@one.example")), cora, bySAML},
		} {
			user, code := srv.ensureOIDCUser(tc.result, signupOff)
			if code != "" || user.ID != tc.want {
				t.Fatalf("%d: %+v, %q, want account %d", i, user, code, tc.want)
			}
			if now, err := srv.db.GetUserByID(tc.want); err != nil || now.Link != tc.link {
				t.Errorf("%d: the link is %+v, %v, want %+v", i, now.Link, err, tc.link)
			}
		}
	})
}

// A version without links made a second account for a person whose address
// had changed. With links again they are back in the first.
func TestSignOnAfterAVersionWithoutLinks(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		anna := add("anna", db.AuthProviderOIDC, "anna@one.example")
		if _, code := srv.ensureOIDCUser(is("a", byAddress("anna", "anna@one.example")), signupOn); code != "" {
			t.Fatal(code)
		}
		second, code := srv.ensureOIDCUser(byAddress("berg", "berg@one.example"), signupOn)
		if code != "" || second.ID == anna {
			t.Fatalf("without links: %+v, %q", second, code)
		}
		if user, code := srv.ensureOIDCUser(is("a", byAddress("berg", "berg@one.example")), signupOn); code != "" || user.ID != anna {
			t.Errorf("with links again: %+v, %q, want account %d", user, code, anna)
		}
	})
}

// Of two people whose first sign-ons find the same account at the same
// time, one gets it.
func TestSignOnOfTwoPeopleAtOnce(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		add("anna", db.AuthProviderOIDC, "anna@one.example")
		codes := make([]string, 8)
		var wg sync.WaitGroup
		for i := range codes {
			wg.Go(func() {
				_, codes[i] = srv.ensureOIDCUser(is(string(rune('a'+i)), byAddress("anna", "anna@one.example")), signupOff)
			})
		}
		wg.Wait()
		in := 0
		for _, code := range codes {
			if code == "" {
				in++
			} else if code != errSignOnLinked {
				t.Errorf("refused with %q", code)
			}
		}
		if in != 1 {
			t.Errorf("%d of them signed in: %q", in, codes)
		}
	})
}

// failingLinkDB fails to read or to store the links.
type failingLinkDB struct {
	db.Database
	read, store error
}

func (d *failingLinkDB) UserBySignOn(link db.SignOnLink) (*db.User, error) {
	if d.read != nil {
		return nil, d.read
	}
	return d.Database.UserBySignOn(link)
}

func (d *failingLinkDB) LinkSignOn(id int64, was, link db.SignOnLink) (bool, error) {
	if d.store != nil {
		return false, d.store
	}
	return d.Database.LinkSignOn(id, was, link)
}

// A link that can't be read refuses the sign-on, as whose account it is
// isn't known. One that can't be stored keeps nobody out.
func TestSignOnWhileLinksFail(t *testing.T) {
	failing := &failingLinkDB{Database: testSetupDB(t), store: errors.New("busy")}
	srv := &Server{db: failing}
	made, code := srv.ensureOIDCUser(is("a", byName("anna", "")), signupOn)
	if code != "" {
		t.Fatalf("while storing fails: %q", code)
	}
	failing.store, failing.read = nil, errors.New("busy")
	if user, code := srv.ensureOIDCUser(is("a", byName("anna", "")), signupOn); user != nil || code != "oidc_error" {
		t.Errorf("while reading fails: %+v, %q", user, code)
	}
	failing.read = nil
	if user, code := srv.ensureOIDCUser(is("a", byName("anna", "")), signupOff); code != "" || user.ID != made.ID || user.Link.Subject != "a" {
		t.Errorf("afterwards: %+v, %q", user, code)
	}
}
