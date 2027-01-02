package integrations

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/events"
)

// The fleet feed turns the events of fleet tasks' runs into
// fleet.task_started and fleet.run_finished. The API server stores each in
// fleet_run_events in the transaction that starts the runs or ends an
// attempt (db.FleetEvent), and the feed deletes the row in the transaction
// that puts the event into the queue: a server that stops in between loses
// none and sends none twice. The rows' ids order them, a batch's start
// before its ends.
//
// The events the bus still carries alone are those a stop can't lose for
// good: a device that went online or offline reports again once the server
// is back, and a help request stays open in its own table.

// ForwardFleetEvents queues the stored fleet events and returns how many.
func (s *Service) ForwardFleetEvents(ctx context.Context) (int, error) {
	rows, err := s.o.DB.Query(ctx, `SELECT id, type, data, created_at FROM fleet_run_events ORDER BY id LIMIT ?`, sessionBatch)
	if err != nil {
		if missingTable(err) {
			return 0, nil // the server hasn't run on this database
		}
		return 0, err
	}
	type stored struct {
		id int64
		ev events.Event
	}
	var due []stored
	for rows.Next() {
		var e stored
		var kind, data, at string
		if err := rows.Scan(&e.id, &kind, &data, &at); err != nil {
			rows.Close()
			return 0, err
		}
		e.ev.Type = events.EventType(kind)
		_ = json.Unmarshal([]byte(data), &e.ev.Data)
		if t, ok := sessionTime(at); ok {
			e.ev.Timestamp = httpx.TimeOf(t)
		}
		due = append(due, e)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	for _, e := range due {
		out, ok := s.translate(ctx, e.ev)
		if ok {
			if out, err = s.prepare(ctx, s.o.DB, out); err != nil {
				return 0, err
			}
		}
		err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
			res, err := tx.Exec(ctx, `DELETE FROM fleet_run_events WHERE id = ?`, e.id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return errSessionTaken // another instance's pass was first
			}
			if !ok {
				return nil
			}
			_, err = s.insertEvent(ctx, tx, out)
			return err
		})
		if err != nil && !errors.Is(err, errSessionTaken) {
			return 0, err
		}
	}
	if len(due) > 0 {
		s.poke()
	}
	return len(due), nil
}
