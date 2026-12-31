package ticketsync

import (
	"context"
	"slices"
	"time"
)

// PerHour is what one connection takes in within an hour, by webhooks and
// polls together.
type PerHour struct {
	// Tickets and Bytes are how many tickets it imports and how large the
	// files it downloads are together. What comes after waits in the
	// external system: a later poll takes it when there is room again.
	Tickets int
	Bytes   int64
}

// DefaultPerHour are the limits of a connection, as a mailbox has them
// (mailintake.DefaultPerHour).
var DefaultPerHour = PerHour{Tickets: 200, Bytes: 1_000_000_000}

// download is a file that was downloaded, for PerHour.Bytes.
type download struct {
	at   time.Time
	size int64
}

// ticketsFull reports whether a connection imported what it takes within
// an hour.
func (s *Service) ticketsFull(ctx context.Context, connID string) (bool, error) {
	n, err := importedSince(ctx, s.o.DB, connID, s.o.Now().Add(-time.Hour))
	return n >= s.o.PerHour.Tickets, err
}

// filesFull reports whether a connection downloaded what it takes within
// an hour, on this instance.
func (s *Service) filesFull(connID string) bool {
	since := s.o.Now().Add(-time.Hour)
	s.mu.Lock()
	defer s.mu.Unlock()
	var sum int64
	s.downloads[connID] = slices.DeleteFunc(s.downloads[connID], func(d download) bool { return d.at.Before(since) })
	for _, d := range s.downloads[connID] {
		sum += d.size
	}
	return sum >= s.o.PerHour.Bytes
}

func (s *Service) noteDownload(connID string, size int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.downloads[connID] = append(s.downloads[connID], download{at: s.o.Now(), size: int64(size)})
}

// logWaiting notes in the sync log that something waits for a later poll:
// one row an hour, not one for each ticket or file.
func (s *Service) logWaiting(ctx context.Context, connID, source, action, detail string) {
	if s.firstInHour("full "+action, connID) {
		s.recordLog(ctx, connID, DirIn, source, action, 0, "", OutcomeSkipped, detail)
	}
}
