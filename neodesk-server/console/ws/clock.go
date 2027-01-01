package ws

import "time"

// Clock is the time a relay sees: Date.now and setTimeout.
type Clock interface {
	Now() time.Time
	// AfterFunc calls f once after d in its own goroutine, unless the
	// timer is stopped first.
	AfterFunc(d time.Duration, f func()) Timer
}

// Timer is a pending AfterFunc.
type Timer interface {
	// Stop prevents the call; it reports whether it did.
	Stop() bool
}

// RealClock is the system's clock.
type RealClock struct{}

// Now is the time.
func (RealClock) Now() time.Time { return time.Now() }

// AfterFunc is time.AfterFunc.
func (RealClock) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }
