package main

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// noLease is the lease set of an instance another one beats to every
// lease.
type noLease struct{}

func (noLease) Held(string) bool { return false }
func (noLease) Close()           {}

// cleanupCounter counts the deletes the cleanup loops ask for.
type cleanupCounter struct {
	db.Database
	sessions, availability, signIns, commands int
}

func (c *cleanupCounter) CleanupOldPeerConnectionSessions(time.Duration) (int64, error) {
	c.sessions++
	return 0, nil
}

func (c *cleanupCounter) CleanupExpiredClientSessions() (int64, error) {
	c.signIns++
	return 0, nil
}

func (c *cleanupCounter) CleanupOldTelemetryCommands(time.Duration) (int64, error) {
	c.commands++
	return 0, nil
}

func (c *cleanupCounter) IsAvailabilityHistoryEnabled() bool    { return true }
func (c *cleanupCounter) AvailabilityHistoryRetentionDays() int { return 30 }
func (c *cleanupCounter) CleanupOldAvailabilityEvents(time.Duration) (int64, error) {
	c.availability++
	return 0, nil
}

// TestCleanupLoopsRunOnlyOnTheLeaseHolder: an instance without the
// cleanup leases deletes nothing; a lone instance deletes.
func TestCleanupLoopsRunOnlyOnTheLeaseHolder(t *testing.T) {
	other := &cleanupCounter{}
	cleanupConnectionSessions(other, noLease{}, nil)
	cleanupAvailabilityHistory(other, noLease{}, nil)
	if *other != (cleanupCounter{}) {
		t.Errorf("without the leases: %+v, want none", *other)
	}

	solo := &cleanupCounter{}
	cleanupConnectionSessions(solo, cluster.Solo{}, nil)
	cleanupAvailabilityHistory(solo, cluster.Solo{}, nil)
	if *solo != (cleanupCounter{sessions: 1, availability: 1, signIns: 1, commands: 1}) {
		t.Errorf("alone: %+v, want one each", *solo)
	}
}
