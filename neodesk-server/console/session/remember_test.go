package session

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// signInRemembered signs a user in with "Remember me" ticked and returns
// the cookie pair and the whole Set-Cookie text of the session.
func (f *fixture) signInRemembered(user User, remember bool) (pair, header string) {
	f.t.Helper()
	r := get("/api/auth/login")
	r.Method = http.MethodPost
	rec := f.serve(r, func(w http.ResponseWriter, r *http.Request) {
		s := From(r)
		if err := s.Regenerate(); err != nil {
			f.t.Errorf("Regenerate: %v", err)
		}
		meta := f.m.ClientMeta(r, "fp_abcdef123456")
		meta.Remember = remember
		if _, err := s.Establish(user, meta); err != nil {
			f.t.Errorf("Establish: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	})
	pair = f.sessionCookie(rec)
	if pair == "" {
		f.t.Fatalf("sign-in set no session cookie: %q", setCookies(rec))
	}
	for _, c := range setCookies(rec) {
		if strings.HasPrefix(c, pair) {
			header = c
		}
	}
	return pair, header
}

// cookieExpires reads the Expires of a Set-Cookie text.
func cookieExpires(t *testing.T, header string) time.Time {
	t.Helper()
	_, rest, ok := strings.Cut(header, "Expires=")
	if !ok {
		t.Fatalf("no Expires in %q", header)
	}
	text, _, _ := strings.Cut(rest, ";")
	at, err := time.Parse(http.TimeFormat, text)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// signedInAs runs a request with the cookie and answers the account the
// handler saw, 0 for none.
func (f *fixture) signedInAs(pair string) int64 {
	f.t.Helper()
	var id int64
	f.serve(get("/api/devices", pair), func(w http.ResponseWriter, r *http.Request) {
		id = From(r).UserID()
		w.WriteHeader(http.StatusNoContent)
	})
	return id
}

// A sign-in with "Remember me" lasts SESSION_REMEMBER_MAX_AGE: its cookie
// expires then, it survives days without a request, also through the
// cleanup, and it ends at that age. A sign-in without it ends after the
// idle timeout as before (#401).
func TestRememberMeOutlivesTheIdleTimeout(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		f := newFixture(t, db)
		start := f.clock.Now()
		remembered, header := f.signInRemembered(alice, true)
		if got, want := cookieExpires(t, header), start.Add(30*24*time.Hour); got.Sub(want).Abs() > time.Second {
			t.Errorf("cookie expires %v, want %v", got, want)
		}
		bob := User{ID: 8, Username: "bob", Role: "operator"}
		plain, header := f.signInRemembered(bob, false)
		if got, want := cookieExpires(t, header), start.Add(30*time.Minute); got.Sub(want).Abs() > time.Second {
			t.Errorf("cookie without Remember me expires %v, want %v", got, want)
		}
		if s := f.m.policy.For(true); f.row(f.sidOf(remembered)).expiresAt != start.UnixMilli()+s.MaxAgeMs {
			t.Errorf("row of the remembered session expires at %d", f.row(f.sidOf(remembered)).expiresAt)
		}

		f.clock.Advance(3 * 24 * time.Hour)
		if err := f.m.Cleanup(context.Background()); err != nil {
			t.Fatal(err)
		}
		if row := f.row(f.sidOf(plain)); row.active || row.reason.String != ReasonMaxAge {
			t.Errorf("the session without Remember me after 3 days: %+v", row)
		}
		if row := f.row(f.sidOf(remembered)); !row.active {
			t.Fatalf("the cleanup ended the remembered session: %+v", row)
		}
		if got := f.signedInAs(remembered); got != alice.ID {
			t.Fatalf("after 3 days the remembered session is signed in as %d", got)
		}
		if got := f.signedInAs(plain); got != 0 {
			t.Errorf("after 3 days the other session is signed in as %d", got)
		}

		f.clock.Advance(27*24*time.Hour + time.Minute)
		if got := f.signedInAs(remembered); got != 0 {
			t.Errorf("after 30 days the remembered session is still signed in as %d", got)
		}
		if row := f.row(f.sidOf(remembered)); row.active || row.reason.String != ReasonMaxAge {
			t.Errorf("the remembered session after 30 days: %+v", row)
		}
	})
}

// With SESSION_REMEMBER_MAX_AGE=0 "Remember me" changes nothing.
func TestRememberMeOff(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		f := newFixture(t, db, func(o *Options) { o.Policy = PolicyFromEnv(env("SESSION_REMEMBER_MAX_AGE", "0")) })
		start := f.clock.Now()
		pair, header := f.signInRemembered(alice, true)
		if got, want := cookieExpires(t, header), start.Add(30*time.Minute); got.Sub(want).Abs() > time.Second {
			t.Errorf("cookie expires %v, want %v", got, want)
		}
		f.clock.Advance(31 * time.Minute)
		if got := f.signedInAs(pair); got != 0 {
			t.Errorf("signed in as %d after the idle timeout", got)
		}
	})
}
