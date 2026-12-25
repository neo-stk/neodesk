package db

import (
	"slices"
	"testing"
)

// The address an account belongs to is one the provider vouched for: one it
// did not is kept in the profile only. An address written into the profile
// by somebody else counts by itself.
func TestSignOnAddress(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		u := &User{Username: "anna", PasswordHash: "x", Role: "viewer", AuthProvider: AuthProviderOIDC}
		if err := store.CreateUser(u); err != nil {
			t.Fatal(err)
		}
		expect := func(when, want string) {
			t.Helper()
			if got, err := store.SignOnAddress(u.ID); err != nil || got != want {
				t.Errorf("%s: %q, %v, want %q", when, got, err, want)
			}
		}
		signOn := func(address string, verified bool) {
			t.Helper()
			if err := store.StoreSignOn(u.ID, address, verified, "Anna Berg"); err != nil {
				t.Fatal(err)
			}
		}
		profile := func() string {
			return rawStrings(t, store, `SELECT email, first_name FROM users WHERE id = ?`, u.ID)[0]
		}

		// Without the console's columns
		expect("a new account", "")
		signOn("anna@one.example", true)
		expect("without the profile columns", "anna@one.example")
		if err := store.DeleteConfig(SignOnAddressKey(u.ID)); err != nil {
			t.Fatal(err)
		}

		for _, column := range []string{"email", "first_name", "last_name"} {
			rawExec(t, store, `ALTER TABLE users ADD COLUMN `+column+` TEXT DEFAULT ''`)
		}
		signOn("unproved@one.example", false)
		expect("after an unverified address", "")
		if got := profile(); got != "unproved@one.example" {
			t.Errorf("the profile has %q", got)
		}
		signOn("anna@one.example", true)
		expect("after a verified one", "anna@one.example")
		signOn("unproved@one.example", false)
		signOn("again@one.example", false)
		expect("after unverified ones", "anna@one.example")
		signOn("", false)
		expect("after a sign-in without an address", "anna@one.example")
		rawExec(t, store, `UPDATE users SET email = 'given@one.example' WHERE id = ?`, u.ID)
		expect("after another writer", "given@one.example")

		signOn("unproved@one.example", false)
		if err := store.DeleteUser(u.ID); err != nil {
			t.Fatal(err)
		}
		if note, err := store.GetConfig(SignOnAddressKey(u.ID)); err != nil || note != "" {
			t.Errorf("the note of the deleted account: %q, %v", note, err)
		}
		if _, err := store.SignOnAddress(u.ID); err == nil {
			t.Error("an account that is gone has an address")
		}
	})
}

func TestUsersNamed(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		for _, name := range []string{"Anna", "anna.berg", "bert"} {
			if err := store.CreateUser(&User{Username: name, PasswordHash: "x", Role: "viewer"}); err != nil {
				t.Fatal(err)
			}
		}
		rawExec(t, store, `INSERT INTO users (username, password_hash) VALUES ('anna', 'x')`)
		users, err := store.UsersNamed("anna")
		var names []string
		for _, u := range users {
			names = append(names, u.Username)
		}
		if err != nil || !slices.Equal(names, []string{"anna", "Anna"}) {
			t.Errorf("%q, %v", names, err)
		}
	})
}
