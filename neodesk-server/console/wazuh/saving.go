package wazuh

import (
	"context"
	"errors"
	"time"
)

// saveWait is how long a save of a connection's settings waits for the
// setup or removal that works on the connection.
var saveWait = 5 * time.Second

const (
	// saveEvery is how often a waiting save looks again.
	saveEvery = 200 * time.Millisecond
	// saveTries bounds the tries of a save whose row moves on under it.
	saveTries = 5
)

// saving runs save, which reads the connection, changes what the input
// names and writes it at the revision it read. What moves the revision
// between the two is mostly NeoDesk itself (a sync that learns the
// manager's name, another section's save), and the input names only its own
// fields, so save runs again on the row as it is then. While a setup or a
// removal holds the connection it waits up to saveWait, then ErrBusy; a run
// of the content pack takes minutes and answers ErrPackInWork at once.
// ErrChanged is left for a row that keeps changing.
func (s *Service) saving(ctx context.Context, id string, save func() error) error {
	until := time.Now().Add(saveWait)
	for tries := 1; ; {
		err := save()
		if !errors.Is(err, ErrChanged) && !errors.Is(err, ErrBusy) {
			return err
		}
		c, lerr := loadConnection(ctx, s.o.DB, id)
		if lerr != nil {
			return lerr
		}
		if packInWork(c) {
			return ErrPackInWork
		}
		free, lerr := s.o.DB.Exists(ctx, `SELECT 1 FROM wazuh_connections WHERE id = ? AND `+unclaimed(s.o.DB), id)
		if lerr != nil {
			return lerr
		}
		if free {
			if tries++; tries > saveTries {
				return ErrChanged
			}
			continue
		}
		if time.Now().After(until) {
			return ErrBusy
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(saveEvery):
		}
	}
}
