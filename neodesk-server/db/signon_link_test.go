package db

import (
	"strings"
	"testing"
)

// A person has one account and an account one person. A link is stored only
// over the one it was read with, and accounts without one don't count.
func TestSignOnLink(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		ids := map[string]int64{}
		for _, account := range []string{"anna", "bert", "cora"} {
			u := &User{Username: account, PasswordHash: "x", Role: "viewer", AuthProvider: AuthProviderOIDC}
			if err := database.CreateUser(u); err != nil {
				t.Fatal(err)
			}
			ids[account] = u.ID
		}
		none, first, second := SignOnLink{}, SignOnLink{"idp", "s1"}, SignOnLink{"idp", "s2"}
		link := func(account string, was, link SignOnLink, want bool) {
			t.Helper()
			if ok, err := database.LinkSignOn(ids[account], was, link); ok != want || err != nil {
				t.Errorf("%s from %v to %v: %v, %v, want %v", account, was, link, ok, err, want)
			}
		}
		link("anna", none, first, true)
		link("anna", none, second, false)
		if ok, err := database.LinkSignOn(ids["bert"], none, first); ok || err == nil {
			t.Errorf("a second account of the person: %v, %v, want an error", ok, err)
		}
		link("bert", none, second, true)
		link("bert", second, none, true)
		for who, want := range map[SignOnLink]string{first: "anna", second: "", none: "", {"idp", ""}: "", {"other", "s1"}: "", {"idp", strings.Repeat("s", 2000)}: ""} {
			u, err := database.UserBySignOn(who)
			if err != nil || (u == nil) != (want == "") || u != nil && (u.Username != want || u.Link != who) {
				t.Errorf("the account of %.40v: %+v, %v, want %q", who, u, err, want)
			}
		}
	})
}
