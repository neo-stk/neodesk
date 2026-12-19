package neopbx

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"
)

// liveParty is one side of a live call at NeoPBX.
type liveParty struct {
	Extension string `json:"extension"`
	Name      string `json:"name"`
	Number    string `json:"number"`
}

// liveCall is a call of NeoPBX's live state (GET /api/call-control/state).
type liveCall struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	Direction string    `json:"direction"`
	From      liveParty `json:"from"`
	To        liveParty `json:"to"`
	StartedAt string    `json:"started_at"`
}

// Ringing is a call that rings at an extension now.
type Ringing struct {
	CallID string
	// Extension is the extension's number the call rings at.
	Extension string
	// Number is the caller's number (an outside number in E.164, or the
	// calling extension's number); Name is the name NeoPBX shows.
	Number    string
	Name      string
	StartedAt string
}

// Ringing lists the calls that ring now at NeoPBX, from its live state.
// The token needs call.view in the departments of the extensions.
func (c *Client) Ringing(ctx context.Context) ([]Ringing, error) {
	var state struct {
		Calls []liveCall `json:"calls"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/call-control/state", nil, &state); err != nil {
		return nil, err
	}
	var out []Ringing
	for _, call := range state.Calls {
		if call.State != "ringing" || call.To.Extension == "" || call.Direction == "outbound" {
			continue
		}
		number := call.From.Number
		if number == "" {
			number = call.From.Extension
		}
		// The console answers times in UTC with milliseconds; a call
		// without a readable start is left out
		started, err := time.Parse(time.RFC3339Nano, call.StartedAt)
		if err != nil {
			continue
		}
		out = append(out, Ringing{CallID: call.ID, Extension: call.To.Extension, Number: number, Name: call.From.Name,
			StartedAt: started.UTC().Format("2006-01-02T15:04:05.000Z")})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt > out[j].StartedAt })
	return out, nil
}

// StateCache shares NeoPBX's ringing calls between the people who ask in
// the same few seconds, so NeoPBX gets one request per window however
// many consoles are open.
type StateCache struct {
	// For is how long an answer is shared.
	For time.Duration
	now func() time.Time

	mu    sync.Mutex
	key   string
	at    time.Time
	calls []Ringing
	err   error
}

// NewStateCache makes a cache that shares answers for d.
func NewStateCache(d time.Duration, now func() time.Time) *StateCache {
	if now == nil {
		now = time.Now
	}
	return &StateCache{For: d, now: now}
}

// Get answers the ringing calls, asking NeoPBX through c when the shared
// answer is older than For or was for another server. The fetch runs on a
// bounded context independent of the caller's cancellation, and canceled
// errors are never cached as the shared result.
func (s *StateCache) Get(ctx context.Context, c *Client) ([]Ringing, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.key == c.Base && now.Sub(s.at) < s.For {
		return s.calls, s.err
	}
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), Timeout)
	defer cancel()
	calls, err := c.Ringing(fetchCtx)
	if isCanceled(err) {
		return nil, err
	}
	s.calls, s.err = calls, err
	s.key, s.at = c.Base, now
	return s.calls, s.err
}

func isCanceled(err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	var e *Error
	return errors.As(err, &e) && errors.Is(e.Err, context.Canceled)
}

// Reset forgets the shared answer, after a change of the settings.
func (s *StateCache) Reset() {
	s.mu.Lock()
	s.key = ""
	s.mu.Unlock()
}

// At filters calls to those that ring at one extension.
func At(calls []Ringing, extension string) []Ringing {
	out := []Ringing{}
	for _, r := range calls {
		if r.Extension == extension {
			out = append(out, r)
		}
	}
	return out
}
