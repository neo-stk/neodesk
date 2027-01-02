package passkeys

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/passkeys/passkeytest"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

const origin = "https://console.example.com"

func account(t *testing.T, db *store.DB, name string) Account {
	t.Helper()
	id, err := db.Insert(context.Background(), `INSERT INTO users (username, password_hash, role) VALUES (?, 'hash', 'viewer')`, name)
	if err != nil {
		t.Fatal(err)
	}
	return Account{ID: id, Name: name}
}

func rp(t *testing.T) RP {
	t.Helper()
	r, err := RelyingParty(origin, "", "NeoDesk")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// register adds the authenticator's credential to the account.
func register(t *testing.T, s *Store, acct Account, a *passkeytest.Authenticator, name string) *Passkey {
	t.Helper()
	ctx := context.Background()
	options, c, err := s.BeginRegistration(ctx, rp(t), acct)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := a.Create(mustJSON(t, options))
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.FinishRegistration(ctx, rp(t), c, acct, name, answer)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	return p
}

func signIn(t *testing.T, s *Store, purpose string, userID int64, a *passkeytest.Authenticator) (Result, error) {
	t.Helper()
	ctx := context.Background()
	options, c, err := s.BeginSignIn(ctx, rp(t), purpose, userID)
	if err != nil {
		return Result{}, err
	}
	answer, err := a.Get(mustJSON(t, options))
	if err != nil {
		t.Fatal(err)
	}
	return s.FinishSignIn(ctx, rp(t), c, purpose, userID, answer)
}

func setup(t *testing.T, db *store.DB) *Store {
	t.Helper()
	ctx := context.Background()
	if err := Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(ctx, db); err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	return New(db, nil)
}

// A passkey is added, listed, signs in with and without a user name, is
// renamed and removed; the stored row holds the public key only.
func TestPasskeyLifecycle(t *testing.T) {
	storetest.EachOrigin(t, func(t *testing.T, db *store.DB, _ storetest.Origin) {
		ctx := context.Background()
		s := setup(t, db)
		ada := account(t, db, "ada")
		key := passkeytest.New(origin)
		p := register(t, s, ada, key, "Laptop")
		if p.Name != "Laptop" || p.RPID != "console.example.com" || !p.Passwordless || p.Synced {
			t.Fatalf("stored %+v", p)
		}
		list, err := s.List(ctx, ada.ID)
		if err != nil || len(list) != 1 || list[0].ID != p.ID {
			t.Fatalf("list %+v %v", list, err)
		}

		// Without a user name: the authenticator names the account
		res, err := signIn(t, s, PurposeSignIn, 0, key)
		if err != nil {
			t.Fatalf("sign-in without a user name: %v", err)
		}
		if res.UserID != ada.ID || !res.Verified || res.Passkey.ID != p.ID {
			t.Fatalf("result %+v", res)
		}
		// As the second factor of the account
		if res, err = signIn(t, s, PurposeSecondFactor, ada.ID, key); err != nil || res.UserID != ada.ID {
			t.Fatalf("second factor: %+v %v", res, err)
		}
		got, _ := s.Get(ctx, ada.ID, p.ID)
		if got.LastUsedAt == 0 {
			t.Fatal("the last use is not noted")
		}

		if _, err := s.Rename(ctx, ada.ID, p.ID, "  Work laptop "); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Get(ctx, ada.ID, p.ID); got.Name != "Work laptop" {
			t.Fatalf("renamed to %q", got.Name)
		}
		for _, bad := range []string{"", "   ", strings.Repeat("x", MaxNameLength+1), "a\nb"} {
			if _, err := s.Rename(ctx, ada.ID, p.ID, bad); !errors.Is(err, ErrBadName) {
				t.Errorf("rename to %q: %v", bad, err)
			}
		}
		bob := account(t, db, "bob")
		if _, err := s.Remove(ctx, bob.ID, p.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("another account removed it: %v", err)
		}
		if _, err := s.Remove(ctx, ada.ID, p.ID); err != nil {
			t.Fatal(err)
		}
		if n, _ := s.Count(ctx, ada.ID); n != 0 {
			t.Fatalf("%d left", n)
		}
		if _, err := signIn(t, s, PurposeSignIn, 0, key); !errors.Is(err, ErrCeremony) {
			t.Fatalf("a removed passkey signed in: %v", err)
		}
	})
}

// The answers a browser or an attacker may send that must not pass.
func TestPasskeyRefusals(t *testing.T) {
	storetest.EachOrigin(t, func(t *testing.T, db *store.DB, _ storetest.Origin) {
		ctx := context.Background()
		s := setup(t, db)
		ada, bob := account(t, db, "ada"), account(t, db, "bob")
		key := passkeytest.New(origin)
		register(t, s, ada, key, "Laptop")
		bobKey := passkeytest.New(origin)
		register(t, s, bob, bobKey, "Phone")

		begin := func(purpose string, userID int64) (string, Ceremony) {
			options, c, err := s.BeginSignIn(ctx, rp(t), purpose, userID)
			if err != nil {
				t.Fatal(err)
			}
			var o struct {
				PublicKey struct {
					Challenge string `json:"challenge"`
				} `json:"publicKey"`
			}
			_ = json.Unmarshal(mustJSON(t, options), &o)
			return o.PublicKey.Challenge, c
		}
		refused := func(what string, c Ceremony, purpose string, userID int64, answer []byte) {
			t.Helper()
			if _, err := s.FinishSignIn(ctx, rp(t), c, purpose, userID, answer); !errors.Is(err, ErrCeremony) {
				t.Errorf("%s: %v", what, err)
			}
		}

		// A phishing page at another origin
		challenge, c := begin(PurposeSignIn, 0)
		answer, _ := key.Sign(challenge, "console.example.com", "https://console-example.com")
		refused("another origin", c, PurposeSignIn, 0, answer)

		// An assertion for another relying party
		challenge, c = begin(PurposeSignIn, 0)
		answer, _ = key.Sign(challenge, "evil.example.net", origin)
		refused("another relying party", c, PurposeSignIn, 0, answer)

		// A replay: the answer to an older challenge
		old, _ := begin(PurposeSignIn, 0)
		_, c = begin(PurposeSignIn, 0)
		answer, _ = key.Sign(old, "console.example.com", origin)
		refused("an old challenge", c, PurposeSignIn, 0, answer)

		// Bob's passkey for Ada's second factor
		challenge, c = begin(PurposeSecondFactor, ada.ID)
		answer, _ = bobKey.Sign(challenge, "console.example.com", origin)
		refused("another account's passkey", c, PurposeSecondFactor, ada.ID, answer)

		// The answer of a second factor ceremony used for the sign-in
		challenge, c = begin(PurposeSecondFactor, ada.ID)
		answer, _ = key.Sign(challenge, "console.example.com", origin)
		refused("another purpose", c, PurposeSignIn, 0, answer)

		// No user verification where the sign-in without password needs it
		key.UV = false
		challenge, c = begin(PurposeSignIn, 0)
		answer, _ = key.Sign(challenge, "console.example.com", origin)
		refused("no user verification", c, PurposeSignIn, 0, answer)
		// As a second factor a touch is enough
		if _, err := signIn(t, s, PurposeSecondFactor, ada.ID, key); err != nil {
			t.Fatalf("second factor without verification: %v", err)
		}
		key.UV = true

		// An expired ceremony
		challenge, c = begin(PurposeSignIn, 0)
		c.Session.Expires = time.Now().Add(-time.Second)
		answer, _ = key.Sign(challenge, "console.example.com", origin)
		refused("an expired ceremony", c, PurposeSignIn, 0, answer)

		// No ceremony at all
		refused("no ceremony", Ceremony{}, PurposeSignIn, 0, answer)
	})
}

// A sign counter that goes back says the passkey was copied.
func TestPasskeyCloneRefused(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := setup(t, db)
		ada := account(t, db, "ada")
		key := passkeytest.New(origin)
		key.Counter = 10
		register(t, s, ada, key, "Key")
		if _, err := signIn(t, s, PurposeSecondFactor, ada.ID, key); err != nil {
			t.Fatal(err)
		}
		key.Counter = 3
		if _, err := signIn(t, s, PurposeSecondFactor, ada.ID, key); !errors.Is(err, ErrCeremony) {
			t.Fatalf("a counter that went back passed: %v", err)
		}
	})
}

// A security key that keeps no credential, or does not verify the
// person, is a second factor only.
func TestPasskeySecondFactorOnly(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := setup(t, db)
		ada := account(t, db, "ada")
		key := passkeytest.New(origin)
		key.NoResidentKey = true
		if p := register(t, s, ada, key, "Key"); p.Passwordless {
			t.Fatal("a credential the key does not keep counts as passwordless")
		}
		other := passkeytest.New(origin)
		other.UV = false
		if p := register(t, s, ada, other, "Old key"); p.Passwordless {
			t.Fatal("a key without user verification counts as passwordless")
		}
		synced := passkeytest.New(origin)
		synced.Synced = true
		if p := register(t, s, ada, synced, "Phone"); !p.Synced {
			t.Fatal("a backed-up passkey is not marked synced")
		}
	})
}

// One authenticator can't be added twice, and an account has at most
// MaxPerAccount passkeys.
func TestPasskeyLimits(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := setup(t, db)
		ada := account(t, db, "ada")
		key := passkeytest.New(origin)
		register(t, s, ada, key, "Laptop")
		options, c, err := s.BeginRegistration(ctx, rp(t), ada)
		if err != nil {
			t.Fatal(err)
		}
		answer, _ := key.Create(mustJSON(t, options))
		if _, err := s.FinishRegistration(ctx, rp(t), c, ada, "Again", answer); !errors.Is(err, ErrKnown) {
			t.Fatalf("the same credential twice: %v", err)
		}
		for i := 1; i < MaxPerAccount; i++ {
			register(t, s, ada, passkeytest.New(origin), "Key")
		}
		if _, _, err := s.BeginRegistration(ctx, rp(t), ada); !errors.Is(err, ErrTooMany) {
			t.Fatalf("passkey %d: %v", MaxPerAccount+1, err)
		}
	})
}

// Passkeys are bound to the console's host name, and only offered on a
// secure page.
func TestRelyingParty(t *testing.T) {
	for _, tc := range []struct {
		origin, configured, id string
		ok                     bool
	}{
		{"https://console.example.com", "", "console.example.com", true},
		{"https://Console.Example.com:5443", "", "console.example.com", true},
		{"https://console.example.com", "https://console.example.com/", "console.example.com", true},
		{"https://other.example.com", "https://console.example.com", "", false},
		{"http://console.example.com", "", "", false},
		{"http://localhost:3375", "", "localhost", true},
		{"https://192.0.2.10:5443", "", "", false},
		{"https://[2001:db8::1]", "", "", false},
		{"ftp://console.example.com", "", "", false},
		{"", "", "", false},
	} {
		got, err := RelyingParty(tc.origin, tc.configured, "")
		if (err == nil) != tc.ok || got.ID != tc.id {
			t.Errorf("%q with %q: %+v %v", tc.origin, tc.configured, got, err)
		}
		if err != nil && !errors.Is(err, ErrUnavailable) {
			t.Errorf("%q: %v is not ErrUnavailable", tc.origin, err)
		}
	}
}
