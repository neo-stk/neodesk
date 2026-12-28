package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

// MaxWrongCodes is how many wrong two-factor codes an account may give
// within WrongCodeWindow, MaxWrongCodesWeek how many within WrongCodeWeek.
const (
	MaxWrongCodes     = 10
	WrongCodeWindow   = time.Hour
	MaxWrongCodesWeek = 60
	WrongCodeWeek     = 7 * 24 * time.Hour
)

// WrongCodes caps the wrong two-factor codes of an account over all
// addresses and all sign-ins of the server: with MaxWrongCodes of them
// within WrongCodeWindow, or MaxWrongCodesWeek within WrongCodeWeek, no
// further code of the account is checked until the oldest is that old. A
// change of the password or of the second factor, by the person or an
// administrator, starts both counts anew. They are about codes alone.
// Wrong passwords don't count, so only who knows the password, or holds a
// session, can reach the caps, and passkeys and recovery codes go on.
//
// Each wrong code of the hour holds one of the account's MaxWrongCodes
// places in the KV, which the instances of an installation share. Those of
// the week are kept in the database (CodeLog), where a restart leaves them.
// The zero value keeps the hour in memory and has no week.
type WrongCodes struct {
	mu  sync.Mutex
	kv  cluster.KV
	log CodeLog
	now func() time.Time
}

// CodeLog keeps the times of an account's wrong codes, as text WrongCodes
// writes and reads.
type CodeLog interface {
	// WrongCodeTimes returns what is kept, "" for nothing, and when the
	// account's password or second factor last changed, in Unix seconds, 0
	// for never.
	WrongCodeTimes(userID int64) (kept string, changedAt int64, err error)
	// SwapWrongCodeTimes keeps next when old is still what is kept, and
	// reports whether it was.
	SwapWrongCodeTimes(userID int64, old, next string) (bool, error)
}

// Share keeps the wrong codes of the hour in kv. Call it before the first
// sign-in.
func (c *WrongCodes) Share(kv cluster.KV) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kv = kv
}

// Keep keeps the wrong codes of the week in log. Call it before the first
// sign-in.
func (c *WrongCodes) Keep(log CodeLog) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = log
}

func (c *WrongCodes) parts() (cluster.KV, CodeLog, func() time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.kv == nil {
		c.kv = cluster.NewMemKV()
	}
	if c.now == nil {
		c.now = time.Now
	}
	return c.kv, c.log, c.now
}

// TooManyCodes refuses a code because the account gave too many wrong
// ones. Until is when the next one is checked, RetryAfter the seconds
// until then.
type TooManyCodes struct {
	Until      time.Time
	RetryAfter int64
}

func (e *TooManyCodes) Error() string { return "too many wrong two-factor codes" }

// Refusal is the text for an app, in English and with the time in UTC.
func (e *TooManyCodes) Refusal() string {
	return "Too many wrong two-factor codes, no more until " + humanize.System(time.UTC).DateTimeZone(e.Until)
}

func tooManyCodes(until, now int64) error {
	until = max(until, now+1)
	return &TooManyCodes{Until: time.Unix(until, 0), RetryAfter: until - now}
}

// CodeTry is the place a code holds while it is checked.
type CodeTry struct {
	kv         cluster.KV
	key, value string
	// log keeps the code's time at for the account; nil without a week
	log    CodeLog
	userID int64
	at     int64
}

// Try takes a place for a code of the account before the code is checked,
// so requests at the same time get no more answers than there are places.
// It returns *TooManyCodes when none is free, and any other error when the
// places can't be read; the caller checks no code then.
func (c *WrongCodes) Try(ctx context.Context, userID int64) (*CodeTry, error) {
	kv, log, clock := c.parts()
	now := clock().Unix()
	var kept string
	var changedAt int64
	if log != nil {
		var err error
		if kept, changedAt, err = log.WrongCodeTimes(userID); err != nil {
			return nil, fmt.Errorf("read the wrong two-factor codes: %w", err)
		}
	}
	try, err := takeHour(ctx, kv, userID, now, changedAt)
	if err != nil || log == nil {
		return try, err
	}
	// Only as many requests as the hour has places get here at once
	for range 100 {
		times := codeTimes(kept, max(changedAt, now-int64(WrongCodeWeek/time.Second)+1))
		if n := len(times); n >= MaxWrongCodesWeek {
			try.Right(ctx)
			return nil, tooManyCodes(times[n-MaxWrongCodesWeek]+int64(WrongCodeWeek/time.Second), now)
		}
		swapped, err := log.SwapWrongCodeTimes(userID, kept, codeText(append(times, now)))
		if err == nil && swapped {
			try.log, try.userID, try.at = log, userID, now
			return try, nil
		}
		if err == nil {
			kept, changedAt, err = log.WrongCodeTimes(userID)
		}
		if err != nil {
			try.Right(ctx)
			return nil, fmt.Errorf("keep the wrong two-factor codes: %w", err)
		}
	}
	try.Right(ctx)
	return nil, errors.New("keep the wrong two-factor codes: they change all the time")
}

// takeHour takes one of the account's places of the hour. A place taken
// before changedAt is free again.
func takeHour(ctx context.Context, kv cluster.KV, userID, now, changedAt int64) (*CodeTry, error) {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	window := int64(WrongCodeWindow / time.Second)
	first := now + window
	value := strconv.FormatInt(first, 10) + "-" + hex.EncodeToString(nonce[:])
	for i := range MaxWrongCodes {
		key := fmt.Sprintf("wrongcode:%d:%d", userID, i)
		held, taken, err := kv.SetNX(ctx, key, value, WrongCodeWindow)
		until := heldUntil(held)
		if err == nil && !taken && until > 0 && until-window < changedAt {
			if err = kv.DelIf(ctx, key, held); err == nil {
				held, taken, err = kv.SetNX(ctx, key, value, WrongCodeWindow)
				until = heldUntil(held)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("read the wrong two-factor codes: %w", err)
		}
		if taken {
			return &CodeTry{kv: kv, key: key, value: value}, nil
		}
		if until > 0 {
			first = min(first, until)
		}
	}
	return nil, tooManyCodes(first, now)
}

// heldUntil is the end of a place of the hour, 0 for a value that names
// none.
func heldUntil(value string) int64 {
	text, _, _ := strings.Cut(value, "-")
	until, _ := strconv.ParseInt(text, 10, 64)
	return until
}

// codeTimes reads the kept times from since on, oldest first.
func codeTimes(kept string, since int64) []int64 {
	var times []int64
	for _, text := range strings.Split(kept, ",") {
		if at, err := strconv.ParseInt(text, 10, 64); err == nil && at >= since {
			times = append(times, at)
		}
	}
	slices.Sort(times)
	return times
}

func codeText(times []int64) string {
	texts := make([]string, len(times))
	for i, at := range times {
		texts[i] = strconv.FormatInt(at, 10)
	}
	return strings.Join(texts, ",")
}

// Right gives the place back: the code was right. When that fails the code
// counts as a wrong one until its window ends.
func (t *CodeTry) Right(ctx context.Context) {
	_ = t.kv.DelIf(ctx, t.key, t.value)
	if t.log == nil {
		return
	}
	for range 100 {
		kept, _, err := t.log.WrongCodeTimes(t.userID)
		if err != nil {
			return
		}
		times := codeTimes(kept, 0)
		i := slices.Index(times, t.at)
		if i < 0 {
			return
		}
		if swapped, err := t.log.SwapWrongCodeTimes(t.userID, kept, codeText(slices.Delete(times, i, i+1))); err != nil || swapped {
			return
		}
	}
}
