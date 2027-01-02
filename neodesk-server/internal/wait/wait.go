// Package wait holds the waits that end early: with a context, or when a
// channel closes.
package wait

import (
	"context"
	"time"
)

// Sleep waits d or until ctx ends, whose error it then answers.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Every calls run after each interval and returns when done closes, such as
// ctx.Done(). A run that takes longer than the interval is followed by the next
// one at once, and what it missed beyond that is left out.
func Every(done <-chan struct{}, interval time.Duration, run func()) {
	t := time.NewTicker(interval)
	defer t.Stop()
	each(done, t, run)
}

// NowAndEvery is Every with a first call at once.
func NowAndEvery(done <-chan struct{}, interval time.Duration, run func()) {
	t := time.NewTicker(interval)
	defer t.Stop()
	run()
	each(done, t, run)
}

func each(done <-chan struct{}, t *time.Ticker, run func()) {
	for {
		select {
		case <-done:
			return
		case <-t.C:
			run()
		}
	}
}
