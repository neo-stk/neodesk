package neopbx

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"
)

// liveParty is one side of a live call at NeoPBX.
type liveParty struct {
	ExtensionID string `json:"extension_id"`
	Extension   string `json:"extension"`
	Name        string `json:"name"`
	Number      string `json:"number"`
}

// liveCall is a call of NeoPBX's live state (GET /api/call-control/state).
type liveCall struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	Direction string    `json:"direction"`
	From      liveParty `json:"from"`
	To        liveParty `json:"to"`
	// RingingDevices are the ids of the devices that ring for the call.
	RingingDevices []string `json:"ringing_device_ids"`
	StartedAt      string   `json:"started_at"`
}

// liveDevice is a phone of NeoPBX's live state with the extension it
// belongs to.
type liveDevice struct {
	ID          string `json:"id"`
	ExtensionID string `json:"extension_id"`
}

// liveState is NeoPBX's live state, as far as the link reads it. Devices
// are there only for a token with device.view.
type liveState struct {
	Calls   []liveCall   `json:"calls"`
	Devices []liveDevice `json:"devices"`
}

// Ringing is a call that rings at one or more extensions now.
type Ringing struct {
	CallID string
	// Extension is the number of the extension the call was sent to, ""
	// for a call to a ring group, a queue, a menu or a call flow.
	Extension string
	// ExtensionIDs are the extensions whose phones ring for the call.
	ExtensionIDs []string
	// Number is the caller's number (an outside number in E.164, or the
	// calling extension's number); Name is the name NeoPBX shows.
	Number    string
	Name      string
	StartedAt string
}

// callerOf is the number of the calling side as people see it.
func callerOf(p liveParty) string {
	if p.Number != "" {
		return p.Number
	}
	return p.Extension
}

// ringingOf reads a live call as one that rings at the extensions given;
// ok is false for a call without a readable start.
func ringingOf(call liveCall, extensionIDs []string) (Ringing, bool) {
	// The console answers times in UTC with milliseconds
	started, err := time.Parse(time.RFC3339Nano, call.StartedAt)
	if err != nil {
		return Ringing{}, false
	}
	return Ringing{CallID: call.ID, Extension: call.To.Extension, ExtensionIDs: extensionIDs, Number: callerOf(call.From),
		Name: call.From.Name, StartedAt: started.UTC().Format("2006-01-02T15:04:05.000Z")}, true
}

// ringing lists the state's calls that ring at a phone, and waiting those
// that go somewhere but ring nowhere the state names: NeoPBX leaves the
// phones out of a call that waits in a queue while its agents ring.
func (s liveState) ringing() (out []Ringing, waiting []liveCall) {
	owner := make(map[string]string, len(s.Devices))
	for _, d := range s.Devices {
		owner[d.ID] = d.ExtensionID
	}
	for _, call := range s.Calls {
		if call.Direction == "outbound" || call.State != "ringing" && call.State != "routing" {
			continue
		}
		if call.State == "routing" && len(call.RingingDevices) == 0 {
			waiting = append(waiting, call)
			continue
		}
		var ids []string
		for _, d := range call.RingingDevices {
			// Click to call rings the caller's own phones first: that is
			// nobody calling them
			if id := owner[d]; id != "" && id != call.From.ExtensionID && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 && call.To.Extension == "" {
			continue
		}
		if r, ok := ringingOf(call, ids); ok {
			out = append(out, r)
		}
	}
	return out, waiting
}

// maxQueues bounds the queues one look at the agents who ring asks for.
const maxQueues = 500

// atQueues finds which of the waiting calls ring at the agents of a queue
// now. The token needs queue.view in the queues' departments.
func (c *Client) atQueues(ctx context.Context, waiting []liveCall) ([]Ringing, error) {
	var list struct {
		Items []struct {
			ID   string `json:"id"`
			Live *struct {
				Waiting int `json:"waiting"`
				Agents  struct {
					Ringing int `json:"ringing"`
				} `json:"agents"`
			} `json:"live"`
		} `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/queues?offset=0&limit="+strconv.Itoa(maxQueues), nil, &list); err != nil {
		return nil, err
	}
	var out []Ringing
	taken := map[string]bool{}
	for _, q := range list.Items {
		if q.Live == nil || q.Live.Waiting == 0 || q.Live.Agents.Ringing == 0 {
			continue
		}
		var live struct {
			Callers []struct {
				Number  string   `json:"number"`
				Ringing []string `json:"ringing_extension_ids"`
			} `json:"callers"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/queues/"+url.PathEscape(q.ID)+"/live", nil, &live); err != nil {
			return nil, err
		}
		for _, caller := range live.Callers {
			if len(caller.Ringing) == 0 {
				continue
			}
			// A caller in a queue names no call, only the number it came from
			for _, call := range waiting {
				if taken[call.ID] || callerOf(call.From) != caller.Number {
					continue
				}
				taken[call.ID] = true
				if r, ok := ringingOf(call, caller.Ringing); ok {
					out = append(out, r)
				}
				break
			}
		}
	}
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
	// noQueues is until when the queues are left alone, after NeoPBX
	// refused the token there.
	noQueues time.Time
}

// noQueuesFor is how long a token without queue.view asks for no queue.
const noQueuesFor = 5 * time.Minute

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
	calls, err := s.fetch(fetchCtx, c, now)
	if isCanceled(err) {
		return nil, err
	}
	s.calls, s.err = calls, err
	s.key, s.at = c.Base, now
	return s.calls, s.err
}

// fetch lists the calls that ring now at NeoPBX, the newest first. The
// token needs call.view and device.view in the departments of the
// extensions, and queue.view for the calls of a queue; a queue that does
// not answer leaves only its calls out.
func (s *StateCache) fetch(ctx context.Context, c *Client, now time.Time) ([]Ringing, error) {
	var state liveState
	if err := c.do(ctx, http.MethodGet, "/api/call-control/state", nil, &state); err != nil {
		return nil, err
	}
	out, waiting := state.ringing()
	if len(waiting) > 0 && !now.Before(s.noQueues) {
		queued, err := c.atQueues(ctx, waiting)
		var e *Error
		if errors.As(err, &e) && (e.Status == http.StatusForbidden || e.Status == http.StatusNotFound) {
			s.noQueues = now.Add(noQueuesFor)
		}
		out = append(out, queued...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt > out[j].StartedAt })
	return out, nil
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
	s.noQueues = time.Time{}
	s.mu.Unlock()
}

// At filters calls to those that ring at one extension: its phones ring,
// or the call was sent to its number.
func At(calls []Ringing, id, number string) []Ringing {
	out := []Ringing{}
	for _, r := range calls {
		if number != "" && r.Extension == number || id != "" && slices.Contains(r.ExtensionIDs, id) {
			out = append(out, r)
		}
	}
	return out
}
