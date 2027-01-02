package authn

import (
	"context"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// A new lifetime counts for the next token, without a restart; a value
// that is no whole number above zero means 7 days, as at the start.
func TestTokenLifetimeFollowsTheSetting(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
		s, _, _ := testService(t, db, func(o *Options) { o.Now = func() time.Time { return now } })
		id := addUser(t, s, "operator", "pw", "operator", "local")
		for _, c := range []struct {
			set  string
			days int
		}{{"", 7}, {"30", 30}, {"12.9", 12}, {"0", 7}, {"abc", 7}, {"2", 2}} {
			if c.set != "" {
				s.SetTokenExpiryDays(c.set)
			}
			if got := s.TokenExpiryDays(); got != c.days {
				t.Errorf("after %q: %d days, want %d", c.set, got, c.days)
			}
			token, err := s.GenerateSignInToken(ctx, id, "", "uuid-"+c.set, "")
			if err != nil {
				t.Fatal(err)
			}
			want := store.DateTimeMillis(now.Add(time.Duration(c.days) * 24 * time.Hour))
			var found int
			if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM access_tokens WHERE token_hash = ? AND expires_at = ?", HashAccessToken(token), want).Scan(&found); err != nil {
				t.Fatal(err)
			}
			if found != 1 {
				t.Errorf("after %q: the token does not end at %s", c.set, want)
			}
		}
	})
}

// A client that signed in through the console's address keeps its session
// while it is in use, as on the API port (#625): with Extend session on
// activity on (the default) each use moves the token's end to the Session
// duration from now, never past the Maximum session lifetime from the
// sign-in; with it off a use moves nothing.
func TestTokenUseFollowsTheSessionSettings(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Second)
		s, _, _ := testService(t, db, func(o *Options) { o.Now = func() time.Time { return now } })
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT)`)
		id := addUser(t, s, "client", "pw", "operator", "local")
		token, err := s.IssueAccessToken(ctx, id, "client-id", "uuid", "198.51.100.7")
		if err != nil {
			t.Fatal(err)
		}
		// set makes the token signed in ten days ago, ending in an hour
		set := func() {
			t.Helper()
			mustExec(t, db, `UPDATE access_tokens SET created_at = ?, expires_at = ? WHERE token_hash = ?`,
				s.expiryText(now.Add(-10*24*time.Hour)), s.expiryText(now.Add(time.Hour)), HashAccessToken(token))
		}
		// endsAt checks that the token is valid and then ends at want
		endsAt := func(what string, want time.Time) {
			t.Helper()
			if user, err := s.ValidateAccessToken(ctx, token); err != nil || user == nil {
				t.Fatalf("%s: the token: %v, %v", what, user, err)
			}
			record, err := s.LookupAccessToken(ctx, token)
			if err != nil || record == nil {
				t.Fatalf("%s: read the token back: %v, %v", what, record, err)
			}
			got, ok := record.ExpiresAt.Instant()
			if !ok || !got.Equal(want) {
				t.Errorf("%s: the token ends at %v, want %v", what, got, want)
			}
		}
		config := func(key, value string) {
			t.Helper()
			mustExec(t, db, `DELETE FROM server_config WHERE key = ?`, key)
			mustExec(t, db, `INSERT INTO server_config (key, value) VALUES (?, ?)`, key, value)
		}

		set()
		endsAt("nothing saved", now.Add(7*24*time.Hour))
		set()
		config(SessionDurationKey, "14")
		endsAt("Session duration 14 days", now.Add(14*24*time.Hour))
		set()
		config(SessionMaxDaysKey, "12")
		endsAt("Maximum session lifetime 12 days", now.Add(2*24*time.Hour))
		set()
		config(SessionSlidingKey, "false")
		endsAt("Extend session on activity off", now.Add(time.Hour))
	})
}
