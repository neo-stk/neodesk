package session

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// markUnwritten gives a row an updated_at no write leaves, so wasWritten
// can tell whether a request wrote it.
func (f *fixture) markUnwritten(sid string) {
	f.t.Helper()
	f.exec(`UPDATE panel_sessions SET updated_at = '2000-01-01 00:00:00' WHERE sid = ?`, sid)
}

func (f *fixture) wasWritten(sid string) bool {
	f.t.Helper()
	var n int
	if err := f.db.QueryRow(context.Background(), `SELECT COUNT(*) FROM panel_sessions WHERE sid = ? AND updated_at < '2001-01-01'`, sid).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n == 0
}

func TestRequestsWithinAMinuteOfTheLastActivityWriteNothing(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		f := newFixture(t, db)
		pair := f.signIn(alice)
		sid := f.sidOf(pair)

		f.clock.Advance(10 * time.Minute)
		f.serve(get("/api/devices", pair), nil)
		counted := f.clock.Now()
		if got := f.row(sid).lastActivityAt.Int64; got != counted.UnixMilli() {
			t.Fatalf("a request ten minutes after sign-in did not count: last activity %d", got)
		}
		before := f.row(sid)

		// Requests inside the minute, counted or in the background, write
		// nothing: not the activity, not the expiry
		f.markUnwritten(sid)
		for _, step := range []time.Duration{time.Second, 20 * time.Second, 38 * time.Second} {
			f.clock.Advance(step)
			rec := f.serve(get("/api/devices", pair), nil)
			f.serve(background(get("/api/poll", pair)), nil)
			if f.sessionCookie(rec) != pair {
				t.Fatalf("the cookie was not renewed: %q", setCookies(rec))
			}
		}
		if f.wasWritten(sid) {
			after := f.row(sid)
			t.Fatalf("requests within a minute of the last activity wrote the row:\n was %+v\n now %+v", before, after)
		}

		// A minute after the stored activity the next counted request writes
		f.clock.Advance(time.Second)
		f.serve(get("/api/devices", pair), nil)
		if !f.wasWritten(sid) || f.row(sid).lastActivityAt.Int64 != f.clock.Now().UnixMilli() {
			t.Fatalf("a request a minute after the last activity was not written: %+v", f.row(sid))
		}
	})
}

func TestTheIdleTimeoutCountsFromTheStoredActivity(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		f := newFixture(t, db)
		pair := f.signIn(alice)
		sid := f.sidOf(pair)
		f.clock.Advance(10 * time.Minute)
		f.serve(get("/api/devices", pair), nil)
		stored := f.clock.Now()

		// A counted request 30 s later is not written: the session may end
		// up to that much earlier than its last request plus the idle
		// timeout, never later
		f.clock.Advance(30 * time.Second)
		f.serve(get("/api/devices", pair), nil)
		f.clock.Advance(stored.Add(30*time.Minute + time.Millisecond).Sub(f.clock.Now()))
		called := false
		rec := f.serve(background(get("/api/poll", pair)), func(http.ResponseWriter, *http.Request) { called = true })
		if row := f.row(sid); called || rec.Code != http.StatusUnauthorized || row.active || row.reason.String != ReasonIdle {
			t.Fatalf("handler ran %v, %d, row %+v; want the session ended as idle 30 minutes after the stored activity", called, rec.Code, row)
		}
	})
}

func TestRecordActivityIsWrittenWithinTheMinute(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		f := newFixture(t, db)
		pair := f.signIn(alice)
		sid := f.sidOf(pair)
		f.clock.Advance(10 * time.Second)

		// The web app's ping counts at once
		f.serve(get("/api/auth/verify", pair), func(w http.ResponseWriter, r *http.Request) {
			From(r).RecordActivity()
			w.WriteHeader(http.StatusOK)
		})
		now := f.clock.Now()
		row := f.row(sid)
		if row.lastActivityAt.Int64 != now.UnixMilli() || row.expiresAt != now.Add(30*time.Minute).UnixMilli() {
			t.Fatalf("RecordActivity 10 s after sign-in: last activity %d, expires_at %d; want %d and 30 minutes later",
				row.lastActivityAt.Int64, row.expiresAt, now.UnixMilli())
		}

		// A background request records nothing, also when it asks
		f.clock.Advance(10 * time.Second)
		f.markUnwritten(sid)
		f.serve(background(get("/api/auth/verify", pair)), func(w http.ResponseWriter, r *http.Request) {
			From(r).RecordActivity()
			w.WriteHeader(http.StatusOK)
		})
		if f.wasWritten(sid) {
			t.Fatalf("RecordActivity on a background request wrote the row: %+v", f.row(sid))
		}
	})
}

func TestTheWriteIntervalOfAShortIdleTimeout(t *testing.T) {
	for _, tc := range []struct{ idle, want int64 }{
		{60_000, 15_000},
		{4 * 60_000, 60_000},
		{30 * 60_000, 60_000},
		{90 * 24 * 60 * 60_000, 60_000},
	} {
		if got := (Policy{IdleTimeoutMs: tc.idle}).ActivityWriteMs(); got != tc.want {
			t.Errorf("idle %d ms: write interval %d ms, want %d", tc.idle, got, tc.want)
		}
	}
}
