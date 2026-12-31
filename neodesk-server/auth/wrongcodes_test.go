package auth

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// An account's wrong codes are counted, right ones are not, requests at
// the same time get no more answers than the cap, and another account has
// its own count.
func TestWrongCodesAreCappedPerAccount(t *testing.T) {
	var codes WrongCodes
	ctx := context.Background()
	for range 3 * MaxWrongCodes {
		try, err := codes.Try(ctx, 1)
		if err != nil {
			t.Fatalf("a right code was refused: %v", err)
		}
		try.Right(ctx)
	}
	var checked atomic.Int64
	var wg sync.WaitGroup
	for range 5 * MaxWrongCodes {
		wg.Go(func() {
			if _, err := codes.Try(ctx, 1); err == nil {
				checked.Add(1)
			}
		})
	}
	wg.Wait()
	if checked.Load() != MaxWrongCodes {
		t.Errorf("%d wrong codes were checked, want %d", checked.Load(), MaxWrongCodes)
	}
	var refused *TooManyCodes
	if _, err := codes.Try(ctx, 1); !errors.As(err, &refused) || refused.RetryAfter < 1 || refused.RetryAfter > int64(WrongCodeWindow/time.Second) {
		t.Errorf("the next code: %v, want a refusal with the seconds to wait", err)
	}
	if _, err := codes.Try(ctx, 2); err != nil {
		t.Errorf("another account's code: %v", err)
	}
}

// weekLog is a CodeLog in memory.
type weekLog struct {
	mu        sync.Mutex
	kept      string
	changedAt int64
}

func (l *weekLog) WrongCodeTimes(int64) (string, int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.kept, l.changedAt, nil
}

func (l *weekLog) SwapWrongCodeTimes(_ int64, old, next string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.kept != old {
		return false, nil
	}
	l.kept = next
	return true, nil
}

// Beside the hour's, an account's wrong codes of seven days are counted,
// also over a restart of the server. The refusal says when the next code is
// checked, and a new password or second factor starts both counts anew.
func TestWrongCodesOfAWeek(t *testing.T) {
	ctx := context.Background()
	log := &weekLog{}
	start := time.Unix(1_800_000_000, 0)
	at := start
	// A server that has just started: its memory holds no places of the hour
	server := func() *WrongCodes {
		return &WrongCodes{log: log, now: func() time.Time { return at }}
	}
	var codes *WrongCodes
	for day := range MaxWrongCodesWeek / MaxWrongCodes {
		at = start.Add(time.Duration(day) * 24 * time.Hour)
		codes = server()
		right, err := codes.Try(ctx, 1)
		if err != nil {
			t.Fatalf("day %d, a right code: %v", day, err)
		}
		right.Right(ctx)
		for i := range MaxWrongCodes {
			if _, err := codes.Try(ctx, 1); err != nil {
				t.Fatalf("day %d, wrong code %d: %v", day, i+1, err)
			}
		}
	}
	refused := func(codes *WrongCodes, until time.Time) {
		t.Helper()
		var tooMany *TooManyCodes
		if _, err := codes.Try(ctx, 1); !errors.As(err, &tooMany) || !tooMany.Until.Equal(until) || tooMany.RetryAfter != int64(until.Sub(at)/time.Second) {
			t.Errorf("at %v: %+v, want a refusal until %v", at, err, until)
		}
	}
	at = at.Add(24 * time.Hour)
	refused(server(), start.Add(WrongCodeWeek))
	at = start.Add(WrongCodeWeek)
	if _, err := server().Try(ctx, 1); err != nil {
		t.Errorf("seven days after the first wrong codes: %v", err)
	}

	// The hour's places are taken, then the password changes
	at = start.Add(5 * 24 * time.Hour)
	log.changedAt = at.Unix() + 1
	at = at.Add(time.Minute)
	for i := range MaxWrongCodes {
		if _, err := codes.Try(ctx, 1); err != nil {
			t.Fatalf("wrong code %d after the change: %v", i+1, err)
		}
	}
	refused(codes, at.Add(WrongCodeWindow))
}

// Codes sent at the same time all count for the week.
func TestWrongCodesOfAWeekAtTheSameTime(t *testing.T) {
	log := &weekLog{}
	codes := &WrongCodes{log: log}
	var wg sync.WaitGroup
	for range 5 * MaxWrongCodes {
		wg.Go(func() { _, _ = codes.Try(context.Background(), 1) })
	}
	wg.Wait()
	if n := len(codeTimes(log.kept, 0)); n != MaxWrongCodes {
		t.Errorf("%d wrong codes are kept, want %d", n, MaxWrongCodes)
	}
}
