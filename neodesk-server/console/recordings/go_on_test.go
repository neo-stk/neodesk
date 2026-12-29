package recordings

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestARecordingTheServerEndedGoesOn: a computer that couldn't send for a while
// goes on with the recording the server ended for lack of pieces. It is one
// recording then, with its start and its whole length.
func TestARecordingTheServerEndedGoesOn(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		r := begin(t, s, Start{DeviceID: "900100001", Kind: KindClient, Source: "client", Format: "webm"})
		add := func(pos int64, data string) *Recording {
			t.Helper()
			got, err := s.AddPiece(ctx, r, pos, []byte(data), 0)
			if err != nil {
				t.Fatalf("%q at %d: %v", data, pos, err)
			}
			return got
		}
		add(0, "head")
		c.add(5 * time.Minute)
		add(4, " one")
		c.add(31 * time.Minute)
		if _, err := s.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
		if cur, err := s.Get(ctx, r.ID); err != nil || cur.State != StateInterrupted || cur.EndedMS == nil || cur.DurationMS != 5*60_000 || cur.EndReason != "no_pieces" {
			t.Fatalf("in between: %+v %v", cur, err)
		}
		// The last piece sent again is one the server has, and opens nothing
		if got := add(4, " one"); got.State != StateInterrupted {
			t.Errorf("after a piece sent again: %s", got.State)
		}
		c.add(23 * time.Hour)
		if got := add(8, " two"); got.State != StateRecording || got.EndedMS != nil || got.EndReason != "" || got.DurationMS != 0 || got.StartedMS != r.StartedMS {
			t.Errorf("going on: %+v", got)
		}
		if _, err := s.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
		c.add(time.Minute)
		add(12, " end")
		if err := s.SetHead(ctx, r, []byte("HEAD"), 4); err != nil {
			t.Fatal(err)
		}
		done, err := s.Finish(ctx, r, StateFinished, "closed", 0)
		if err != nil || done.State != StateFinished || done.StartedMS != r.StartedMS || time.Duration(done.DurationMS)*time.Millisecond != 23*time.Hour+37*time.Minute {
			t.Errorf("at the end: %+v %v", done, err)
		}
		if got := string(readAll(t, s, r.ID)); got != "HEAD one two end" {
			t.Errorf("the file: %q", got)
		}
	})
}

// TestOtherEndsOfARecordingStay: only a recording the server ended for lack of
// pieces goes on, at its end, within a day and without a legal hold. Its
// computer can also open it with a sign of life while a session runs.
func TestOtherEndsOfARecordingStay(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		if _, err := s.db.Exec(ctx, `CREATE TABLE IF NOT EXISTS peer_connection_sessions (id BIGINT PRIMARY KEY, host_id TEXT NOT NULL,
			ended_at TEXT, end_reason TEXT NOT NULL DEFAULT '')`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(ctx, `INSERT INTO peer_connection_sessions (id, host_id) VALUES (500, 'in-session')`); err != nil {
			t.Fatal(err)
		}
		ok := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		start := func(source, device string) *Recording {
			r := begin(t, s, Start{DeviceID: device, Kind: KindClient, Source: source, Format: "webm"})
			_, err := s.AddPiece(ctx, r, 0, []byte("webm"), 0)
			ok(err)
			return r
		}
		// broken is a recording the server ended for lack of pieces
		broken := func(source, device string) *Recording {
			r := start(source, device)
			c.add(StaleClient + time.Minute)
			_, err := s.Sweep(ctx)
			ok(err)
			return r
		}
		type try struct {
			rec  *Recording
			pos  int64
			data string
		}
		tries := map[string]try{}

		old := broken("client", "900100001")
		c.add(headWait)
		tries["a day ago"] = try{old, 4, "more"}
		held := broken("client", "900100002")
		_, _, err := s.Hold(ctx, held, "case 7", HoldBy{Name: "admin"})
		ok(err)
		tries["on hold"] = try{held, 4, "more"}
		closed := broken("client", "900100003")
		ok(s.SetHead(ctx, closed, []byte("WEBM"), 4))
		tries["closed with its head"] = try{closed, 4, "more"}
		tries["a sign of life without a session"] = try{broken("client", "900100005"), 4, ""}
		tries["of the browser viewer"] = try{broken("browser", "900100006"), 4, "more"}
		app := start("client", "900100007")
		_, err = s.Finish(ctx, app, StateFinished, "closed", 0)
		ok(err)
		tries["ended by the app"] = try{app, 4, "more"}
		gone := broken("client", "900100008")
		ok(s.Delete(ctx, gone))

		for name, try := range tries {
			before, err := s.Get(ctx, try.rec.ID)
			ok(err)
			if _, err := s.AddPiece(ctx, try.rec, try.pos, []byte(try.data), 0); !errors.Is(err, ErrEnded) {
				t.Errorf("%s: %v", name, err)
			}
			if now, err := s.Get(ctx, try.rec.ID); err != nil || now.State != before.State || now.Size != before.Size || now.EndedMS == nil || *now.EndedMS != *before.EndedMS {
				t.Errorf("%s: %+v, was %+v, %v", name, now, before, err)
			}
		}
		// From another place it only hears where to go on
		if _, err := s.AddPiece(ctx, broken("client", "900100004"), 2, []byte("more"), 0); !errors.Is(err, ErrPieceOrder) {
			t.Errorf("from another place: %v", err)
		}
		if _, err := s.AddPiece(ctx, gone, 4, []byte("more"), 0); !errors.Is(err, ErrNotFound) {
			t.Errorf("deleted by an administrator: %v", err)
		}
		if got, err := s.AddPiece(ctx, broken("client", "in-session"), 4, nil, 0); err != nil || got.State != StateRecording || got.EndedMS != nil {
			t.Errorf("a sign of life in a session: %+v %v", got, err)
		}
	})
}

// TestAPieceTwoServersGetAtOnceIsStoredOnce: a piece sent again reaches another
// server on the same database while the first still stores it. Both say done.
func TestAPieceTwoServersGetAtOnceIsStoredOnce(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		other := New(s.db, Options{KeyPath: s.keyPath, DefaultFolder: s.defaultFolder, Now: c.now})
		r := begin(t, s, Start{DeviceID: "900100001", Kind: KindClient, Source: "client", Format: "webm"})
		// The disk is asked between the look at the size and the entry
		c.add(diskRoomFor)
		between, disk := "same", s.disk
		s.disk = func(dir string) (int64, int64, error) {
			if between != "" {
				piece := between
				between = ""
				if _, err := other.AddPiece(ctx, r, 0, []byte(piece), 0); err != nil {
					t.Errorf("the other server: %v", err)
				}
			}
			return disk(dir)
		}
		if got, err := s.AddPiece(ctx, r, 0, []byte("same"), 0); err != nil || got.Size != 4 {
			t.Errorf("the same piece: %+v %v", got, err)
		}
		if got := string(readAll(t, s, r.ID)); got != "same" {
			t.Errorf("the file: %q", got)
		}
	})
}
