// Package wait holds a wait that ends with its context.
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
