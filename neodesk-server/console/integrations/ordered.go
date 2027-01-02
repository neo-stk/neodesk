package integrations

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// OrderedSink is a sink whose targets take their events one after the
// other, in the order they were emitted: a syslog receiver, which a SIEM
// reads as a stream. For each target only the oldest waiting delivery is
// tried; the ones after it wait until it went through, so a target that
// was down gets what it missed, in order, once it is back. Ordered
// deliveries are retried until they go through (backoff up to
// orderedBackoffCap) and the target isn't switched off for failures; an
// attempt that says Final gives up on that one event and the next one
// goes.
//
// Event ids are time-ordered (orderedID), so the deliveries of a target
// sort by their event id in the order the events were emitted; the audit
// feed emits the audit log in the order of its chain.
type OrderedSink interface {
	Sink
	// SendOrdered sends the batch in order. Each returned result belongs
	// to the corresponding event. A batch can end early or contain a
	// retry among acknowledgments when the receiver accepts only part.
	SendOrdered(ctx context.Context, targetID string, evs []Event, ds []*Delivery) []Attempt
}

// DurableOrderedSink retains pending deliveries until they are handled.
// Ready lets it pause a target without changing the pending deliveries.
type DurableOrderedSink interface {
	OrderedSink
	Ready(ctx context.Context, targetID string) bool
}

// QueueHeartbeat stores an internal check and routes it to just one
// ordered target in the same commit.
func (s *Service) QueueHeartbeat(ctx context.Context, sink, target, org, nonce string) (string, error) {
	if _, ok := s.sink(sink).(DurableOrderedSink); !ok {
		return "", ErrNotFound
	}
	id := "dlv_" + orderedID()
	now := ms(s.o.Now())
	ev, err := s.prepare(ctx, s.o.DB, Event{Type: IntegrationHeartbeat, OrganizationID: org, Data: map[string]any{"nonce": nonce}})
	if err != nil {
		return "", err
	}
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		inserted, err := s.insertEvent(ctx, tx, ev)
		if err != nil {
			return err
		}
		if !inserted {
			return errors.New("the heartbeat event already exists")
		}
		if _, err := tx.Exec(ctx, `UPDATE integration_events SET state = ? WHERE id = ?`, eventFannedOut, ev.ID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO integration_deliveries
			(id, sink, target_id, event_id, event_type, status, next_ms, created_ms, updated_ms)
			VALUES (?, ?, ?, ?, ?, 'pending', ?, ?, ?)`, id, sink, target, ev.ID, ev.Type, now, now, now)
		return err
	})
	if err != nil {
		return "", err
	}
	s.poke()
	return id, nil
}

const (
	// orderedBatch is how many deliveries of a target one round sends.
	orderedBatch = 200
	// orderedBackoffCap is the longest wait between two tries of a
	// target that is down, so it catches up soon after it is back.
	orderedBackoffCap = 5 * time.Minute
	// orderedTime is how long one round may send; the lock lasts lockFor.
	orderedTime = lockFor - 30*time.Second
)

// orderedBackoff is Backoff with the cap of ordered sinks.
func orderedBackoff(attempt int, jitter float64) time.Duration {
	d := Backoff(attempt, 0)
	if d > orderedBackoffCap {
		d = orderedBackoffCap
	}
	return d + time.Duration(float64(d)*0.2*jitter)
}

// stepOrdered sends, for every target of an ordered sink whose oldest
// waiting delivery is due, that delivery and the ones after it.
func (s *Service) stepOrdered(ctx context.Context, sem chan struct{}, wg *sync.WaitGroup) {
	for _, k := range s.allSinks() {
		ok, isOrdered := k.(OrderedSink)
		if !isOrdered {
			continue
		}
		targets, err := s.orderedTargets(ctx, k.Name())
		if err != nil {
			s.logError("Reading ordered deliveries:", err)
			continue
		}
		for _, target := range targets {
			if sem == nil {
				s.sendOrdered(ctx, ok, target)
				continue
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			wg.Add(1)
			go func(target string) {
				defer wg.Done()
				defer func() { <-sem }()
				s.sendOrdered(ctx, ok, target)
			}(target)
		}
	}
}

func (s *Service) orderedTargets(ctx context.Context, sink string) ([]string, error) {
	rows, err := s.o.DB.Query(ctx, `SELECT DISTINCT target_id FROM integration_deliveries WHERE sink = ? AND status = 'pending'`, sink)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// sendOrdered sends a target's waiting deliveries from the oldest on. The
// oldest is locked first: while it is, no other instance starts on the
// target, and the ones after it are locked before anything is sent.
func (s *Service) sendOrdered(ctx context.Context, k OrderedSink, target string) {
	now := ms(s.o.Now())
	durable, keepPending := k.(DurableOrderedSink)
	if keepPending && !durable.Ready(ctx, target) {
		return
	}
	head, err := scanDelivery(s.o.DB.QueryRow(ctx, `SELECT `+deliveryColumns+` FROM integration_deliveries
		WHERE sink = ? AND target_id = ? AND status = 'pending' ORDER BY event_id, id LIMIT 1`, k.Name(), target))
	if err != nil {
		return // none waits any more
	}
	if int64(head.Next) > now {
		return
	}
	lock := s.id + ":" + uuid.NewString()
	if !keepPending && now-int64(head.Created) > keepDeliveries.Milliseconds() {
		// a target down for longer than the log is kept: this one goes,
		// the next one is tried
		if s.claimOne(ctx, head.ID, now, lock) {
			s.finishOrdered(ctx, k.Name(), []*Delivery{head}, []Attempt{{Err: "not delivered within 30 days", Final: true}}, lock, false)
			s.unlock(ctx, lock)
			s.poke()
		}
		return
	}
	until := now + lockFor.Milliseconds()
	// Recheck the head in the claim. Another worker may have finished it
	// between our SELECT and UPDATE, or moved its next attempt back.
	query := `UPDATE integration_deliveries SET locked_until_ms = ?, locked_by = ?
		WHERE id = ? AND status = 'pending' AND next_ms <= ? AND locked_until_ms < ?
		AND NOT EXISTS (SELECT 1 FROM integration_deliveries earlier WHERE earlier.sink = ?
			AND earlier.target_id = ? AND earlier.status = 'pending' AND earlier.event_id < ?)`
	// Workers fan out events concurrently. Wait until older events have
	// all been routed before delivering this one.
	query += ` AND NOT EXISTS (SELECT 1 FROM integration_events WHERE state IN (0, 1) AND id < ?)`
	args := []any{until, lock, head.ID, now, now, k.Name(), target, head.EventID, head.EventID}
	res, err := s.o.DB.Exec(ctx, query, args...)
	if err != nil {
		s.logError("Locking an ordered delivery:", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return // another instance sends to this target
	}
	// Stop the batch at any hole, including an event an earlier fan-out
	// still owns or a refused line whose retry is not due.
	tail := `SELECT id FROM integration_deliveries WHERE sink = ? AND target_id = ? AND status = 'pending'
		AND event_id > ? AND event_id < COALESCE((SELECT MIN(event_id) FROM integration_deliveries
			WHERE sink = ? AND target_id = ? AND status = 'pending' AND event_id > ?
			AND (locked_until_ms >= ? OR next_ms > ?)), 'z')`
	args = []any{until, lock, k.Name(), target, head.EventID, k.Name(), target, head.EventID, now, now}
	tail += ` AND event_id < COALESCE((SELECT MIN(id) FROM integration_events WHERE state IN (0, 1)), 'z')
		ORDER BY event_id, id LIMIT ?`
	args = append(args, orderedBatch-1, now)
	if _, err := s.o.DB.Exec(ctx, `UPDATE integration_deliveries SET locked_until_ms = ?, locked_by = ?
		WHERE id IN (`+tail+`) AND status = 'pending' AND locked_until_ms < ?`, args...); err != nil {
		s.logError("Locking ordered deliveries:", err)
	}

	rows, err := s.o.DB.Query(ctx, `SELECT `+deliveryColumns+` FROM integration_deliveries WHERE locked_by = ? ORDER BY event_id, id`, lock)
	if err != nil {
		s.unlock(ctx, lock)
		return
	}
	var ds []*Delivery
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			break
		}
		ds = append(ds, d)
	}
	rows.Close()
	// the head first; anything that sorts before it was locked by no one
	// and stays for the next round
	if len(ds) == 0 || ds[0].ID != head.ID {
		s.unlock(ctx, lock)
		return
	}
	evs := make([]Event, 0, len(ds))
	for i, d := range ds {
		ev, err := loadEvent(ctx, s.o.DB, d.EventID)
		if err != nil {
			if i == 0 && (errors.Is(err, ErrNotFound) || errors.Is(err, errEventInvalid)) {
				s.finishOrdered(ctx, k.Name(), []*Delivery{d}, []Attempt{{Err: "the event is gone", Final: true}}, lock, false)
				s.poke()
			}
			ds = ds[:i]
			break
		}
		evs = append(evs, ev)
	}
	if len(ds) == 0 {
		s.unlock(ctx, lock)
		return
	}
	sendCtx, cancel := context.WithTimeout(ctx, orderedTime)
	results := k.SendOrdered(sendCtx, target, evs, ds)
	outOfTime := sendCtx.Err() != nil
	cancel()
	if len(results) > len(ds) {
		results = results[:len(ds)]
	}
	wctx := context.WithoutCancel(ctx)
	if len(results) > 0 {
		if outOfTime {
			// A round that ran out of time is no failure of the target.
			for i := range results {
				if !results[i].OK && !results[i].Final && !results[i].Skipped {
					results[i].Unattempted = true
				}
			}
		}
		s.finishOrdered(wctx, k.Name(), ds, results, lock, !keepPending)
	}
	s.unlock(wctx, lock)
	for _, result := range results {
		if result.OK || result.Final || result.Skipped {
			s.poke()
			break
		}
	}
}

// claimOne locks one delivery for this instance; false when another has it.
func (s *Service) claimOne(ctx context.Context, id string, now int64, lock string) bool {
	res, err := s.o.DB.Exec(ctx, `UPDATE integration_deliveries SET locked_until_ms = ?, locked_by = ?
		WHERE id = ? AND status = 'pending' AND locked_until_ms < ?`, now+lockFor.Milliseconds(), lock, id, now)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

func (s *Service) unlock(ctx context.Context, lock string) {
	_, _ = s.o.DB.Exec(context.WithoutCancel(ctx), `UPDATE integration_deliveries SET locked_until_ms = 0, locked_by = '' WHERE locked_by = ?`, lock)
}

// finishOrdered saves acknowledgments together while the head is still
// locked. A partial batch can acknowledge lines after one that must retry.
func (s *Service) finishOrdered(ctx context.Context, sink string, ds []*Delivery, results []Attempt, lock string, note bool) {
	now := s.o.Now()
	err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		for i, a := range results {
			if a.Unattempted {
				continue
			}
			if err := s.recordOrdered(ctx, tx, ds[i], a, now, lock); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.logError("Recording ordered "+sink+" deliveries:", err)
		return
	}
	if note {
		// Syslog records a successful prefix before an error in the
		// same round, which starts a fresh run of failures.
		ok, failed := false, false
		for _, a := range results {
			if !a.Unattempted {
				ok, failed = ok || a.OK, failed || !a.OK
			}
		}
		if ok {
			s.noteOutcome(ctx, ds[0].TargetID, true, now)
		}
		if failed {
			s.noteOutcome(ctx, ds[0].TargetID, false, now)
		}
	}
}

func (s *Service) recordOrdered(ctx context.Context, q store.Querier, d *Delivery, a Attempt, now time.Time, lock string) error {
	d.Attempts++
	d.LastStatus = a.Status
	d.LastError = clip(a.Err, 500)
	d.ResponseExcerpt = clip(a.Excerpt, ExcerptBytes)
	d.DurationMS = a.Duration.Milliseconds()
	switch {
	case a.OK:
		d.Status = StatusSucceeded
	case a.Skipped:
		d.Status = StatusSkipped
	case a.Final:
		d.Status = StatusFailed
	default:
		d.Status = StatusPending
		wait := orderedBackoff(d.Attempts, s.jitter())
		if a.RetryAfter > wait {
			wait = min(a.RetryAfter, orderedBackoffCap)
		}
		d.Next = httpx.MilliTime(ms(now.Add(wait)))
	}
	res, err := q.Exec(ctx, `UPDATE integration_deliveries SET status = ?, attempts = ?, next_ms = ?,
		last_status = ?, last_error = ?, response_excerpt = ?, duration_ms = ?, updated_ms = ?
		WHERE id = ? AND locked_by = ?`,
		d.Status, d.Attempts, d.Next, d.LastStatus, d.LastError, d.ResponseExcerpt, d.DurationMS, ms(now), d.ID, lock)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return sql.ErrNoRows
	}
	return nil
}
