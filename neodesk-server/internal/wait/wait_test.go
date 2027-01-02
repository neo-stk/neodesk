package wait

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestEvery(t *testing.T) {
	for _, c := range []struct {
		name  string
		every func(<-chan struct{}, time.Duration, func())
		want  []time.Duration
	}{
		{"Every", Every, []time.Duration{10, 20, 35, 40, 50}},
		{"NowAndEvery", NowAndEvery, []time.Duration{0, 15, 20, 30, 40, 50}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
				defer cancel()
				start := time.Now()
				var ran []time.Duration
				slow := 2 // the run that takes longer than the interval
				if c.name == "NowAndEvery" {
					slow = 1
				}
				c.every(ctx.Done(), 10*time.Second, func() {
					ran = append(ran, time.Since(start)/time.Second)
					if len(ran) == slow {
						time.Sleep(15 * time.Second)
					}
				})
				if len(ran) != len(c.want) {
					t.Fatalf("ran after %v s, want %v", ran, c.want)
				}
				for i := range ran {
					if ran[i] != c.want[i] {
						t.Fatalf("ran after %v s, want %v", ran, c.want)
					}
				}
				if took := time.Since(start); took != 55*time.Second {
					t.Errorf("returned after %v, want with the context", took)
				}
			})
		})
	}
}
