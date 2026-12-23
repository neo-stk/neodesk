package recordings

import (
	"context"
	"fmt"
	"time"
)

// How long a recording may go without a piece before it counts as broken
// off: a browser sends a piece every few seconds, the app every second
// while the picture changes and nothing while it doesn't.
const (
	StaleBrowser = 2 * time.Minute
	StaleClient  = 30 * time.Minute
)

// sweepBatch is how many expired recordings of an organization one sweep
// deletes at most; the next sweep, a minute later, goes on.
var sweepBatch = 500

// SweepResult is what a sweep did.
type SweepResult struct {
	// Interrupted are the recordings it ended because no piece came.
	Interrupted []*Recording
	// Expired are the recordings it deleted after their retention.
	Expired []*Recording
	// Duplicates are the computer's empty recordings of a session the
	// browser recorded, which it deleted.
	Duplicates []*Recording
}

// Sweep ends the recordings whose upload stopped (a closed tab, a
// computer that went away) and deletes the recordings older than their
// organization's retention. A recording under a legal hold stays.
func (s *Service) Sweep(ctx context.Context) (SweepResult, error) {
	var out SweepResult
	now := s.now()
	for _, c := range []struct {
		source string
		after  time.Duration
	}{{"browser", StaleBrowser}, {"client", StaleClient}} {
		stale, err := s.query(ctx, `WHERE state = ? AND source = ? AND last_ms < ? ORDER BY last_ms LIMIT 200`,
			StateRecording, c.source, now.Add(-c.after).UnixMilli())
		if err != nil {
			return out, err
		}
		for _, r := range stale {
			ended, err := s.Finish(ctx, r, StateInterrupted, "no_pieces", 0)
			if err != nil {
				s.warn("Recording not ended:", err.Error())
				continue
			}
			out.Interrupted = append(out.Interrupted, ended)
		}
	}

	if err := s.sweepEmptyClientRecordings(ctx, now, &out); err != nil {
		return out, err
	}

	rules, err := s.Rules(ctx)
	if err != nil {
		return out, err
	}
	orgs, err := s.orgs(ctx)
	if err != nil {
		return out, err
	}
	for _, org := range orgs {
		days := ResolveRules(rules, Target{OrgIDs: []string{org}}).RetentionDays
		if days <= 0 {
			continue
		}
		cutoff := now.Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
		// Held recordings stay out of the query, not after its limit, so
		// many of them can't keep the others from going
		old, err := s.query(ctx, `WHERE org_id = ? AND state <> ? AND started_ms < ? AND `+notHeldSQL+` ORDER BY started_ms LIMIT ?`,
			org, StateRecording, cutoff, sweepBatch)
		if err != nil {
			return out, err
		}
		for _, r := range old {
			if err := s.Delete(ctx, r); err != nil {
				// a hold set since the query keeps it
				if err == ErrHeld {
					continue
				}
				s.warn("Expired recording not deleted:", err.Error())
				continue
			}
			out.Expired = append(out.Expired, r)
		}
	}
	return out, nil
}

func (s *Service) query(ctx context.Context, where string, args ...any) ([]*Recording, error) {
	rows, err := s.db.Query(ctx, `SELECT `+recordingColumns+` FROM recording_recordings `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("recordings: query: %w", err)
	}
	defer rows.Close()
	var out []*Recording
	for rows.Next() {
		r, err := scanRecording(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) orgs(ctx context.Context) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT org_id FROM recording_recordings`)
	if err != nil {
		return nil, fmt.Errorf("recordings: organizations: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var org string
		if err := rows.Scan(&org); err != nil {
			return nil, err
		}
		out = append(out, org)
	}
	return out, rows.Err()
}

// sweepEmptyClientRecordings ends the recordings a computer started and
// never sent a byte of, once their session has ended: the Companion
// starts one for a browser session under "always" too, which the browser
// records itself (#664). Without this it stayed "recording" for
// StaleClient. One that a browser recording of the same computer
// overlaps is deleted, so a session has one recording; any other ends as
// broken off.
func (s *Service) sweepEmptyClientRecordings(ctx context.Context, now time.Time, out *SweepResult) error {
	empty, err := s.query(ctx, `WHERE state = ? AND source = 'client' AND size = 0 AND last_ms < ? AND session_id IN
		(SELECT id FROM peer_connection_sessions WHERE ended_at IS NOT NULL) ORDER BY last_ms LIMIT 200`,
		StateRecording, now.Add(-StaleBrowser).UnixMilli())
	if err != nil && missingTable(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, r := range empty {
		var n int
		if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM recording_recordings WHERE device_id = ? AND source = 'browser' AND id <> ?
			AND started_ms <= ? AND (ended_ms IS NULL OR ended_ms >= ?)`,
			r.DeviceID, r.ID, int64(r.StartedMS)+60_000, int64(r.StartedMS)).Scan(&n); err != nil {
			return fmt.Errorf("recordings: overlapping recordings: %w", err)
		}
		if n > 0 {
			if err := s.Delete(ctx, r); err != nil {
				s.warn("Empty recording not deleted:", err.Error())
				continue
			}
			out.Duplicates = append(out.Duplicates, r)
			continue
		}
		ended, err := s.Finish(ctx, r, StateInterrupted, "no_pieces", 0)
		if err != nil {
			s.warn("Recording not ended:", err.Error())
			continue
		}
		out.Interrupted = append(out.Interrupted, ended)
	}
	return nil
}
