package recordings

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestSignOfLifeKeepsTheRecordingOfASessionOpen: the app sends a part without
// bytes every ten minutes while the picture stands still, and its recording
// goes on, but only as long as the session can still run. A part without bytes
// from another place than the recording's end is refused and counts for nothing.
func TestSignOfLifeKeepsTheRecordingOfASessionOpen(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		if _, err := s.db.Exec(ctx, `CREATE TABLE IF NOT EXISTS peer_connection_sessions (id BIGINT PRIMARY KEY, host_id TEXT NOT NULL,
			ended_at TEXT, end_reason TEXT NOT NULL DEFAULT '')`); err != nil {
			t.Fatal(err)
		}
		start := func(device string, session *int64) *Recording {
			r := begin(t, s, Start{DeviceID: device, Kind: KindClient, Source: "client", Format: "webm", SessionID: session})
			if _, err := s.AddPiece(ctx, r, 0, []byte("webm"), 0); err != nil {
				t.Fatal(err)
			}
			return r
		}
		recs := map[string]*Recording{}
		for i, row := range []struct {
			name   string
			ended  any
			reason string
		}{{"open", nil, ""}, {"wrong place", nil, ""}, {"closed", "2026-11-29 09:00:30", "closed"}, {"out of sight", "2026-11-29 09:00:30", "host_offline"}} {
			id, device := int64(400+i), "90010000"+string(rune('1'+i))
			if _, err := s.db.Exec(ctx, `INSERT INTO peer_connection_sessions (id, host_id, ended_at, end_reason) VALUES (?, ?, ?, ?)`, id, device, row.ended, row.reason); err != nil {
				t.Fatal(err)
			}
			recs[row.name] = start(device, &id)
		}
		recs["no session"] = start("900100009", nil)
		// still lets forty minutes go by with a sign of life every ten
		still := func() {
			for range 4 {
				c.add(10 * time.Minute)
				for name, r := range recs {
					pos := int64(4)
					if name == "wrong place" {
						pos = 2
					}
					if _, err := s.AddPiece(ctx, r, pos, nil, 0); err != nil && !errors.Is(err, ErrEnded) && (name != "wrong place" || !errors.Is(err, ErrPieceOrder)) {
						t.Fatalf("%s: %v", name, err)
					}
				}
				if _, err := s.Sweep(ctx); err != nil {
					t.Fatal(err)
				}
			}
		}
		want := func(when string, states map[string]string) {
			t.Helper()
			for name, state := range states {
				if cur, err := s.Get(ctx, recs[name].ID); err != nil || cur.State != state || cur.Size != 4 {
					t.Errorf("%s, %s: %+v %v, want %s", when, name, cur, err, state)
				}
			}
		}
		still()
		want("after forty minutes", map[string]string{"open": StateRecording, "out of sight": StateRecording,
			"wrong place": StateInterrupted, "closed": StateInterrupted, "no session": StateInterrupted})
		if _, err := s.AddPiece(ctx, recs["closed"], 4, nil, 0); !errors.Is(err, ErrEnded) {
			t.Errorf("a sign of life after the end: %v", err)
		}

		if _, err := s.db.Exec(ctx, `UPDATE peer_connection_sessions SET ended_at = '2026-11-29 09:40:00', end_reason = 'closed'`); err != nil {
			t.Fatal(err)
		}
		still()
		want("after the end of the session", map[string]string{"open": StateInterrupted, "out of sight": StateInterrupted})
	})
}
