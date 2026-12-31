package wazuh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// A budget of 30 a minute lets 30 requests through at once, then one
// every two seconds; a minute without requests fills it again.
func TestTheBucketKeepsTheBudget(t *testing.T) {
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	b := newBucket(30, clk.now)
	for i := range 30 {
		if d, _ := b.reserveFor(TargetAPI); d != 0 {
			t.Fatalf("request %d waits %v", i+1, d)
		}
	}
	if d, _ := b.reserveFor(TargetAPI); d != 2*time.Second {
		t.Errorf("the 31st waits %v, want 2s", d)
	}
	if d, _ := b.reserveFor(TargetAPI); d != 4*time.Second {
		t.Errorf("the 32nd waits %v, want 4s", d)
	}
	clk.add(time.Minute + 4*time.Second)
	for i := range 30 {
		if d, _ := b.reserveFor(TargetAPI); d != 0 {
			t.Fatalf("after a minute, request %d waits %v", i+1, d)
		}
	}
	// A 429 closes the bucket for Wazuh's minute, also with tokens left
	b.setRate(30)
	clk.add(time.Hour)
	until := b.blockFor(TargetAPI, defaultBlock)
	if d, closed := b.reserveFor(TargetAPI); d != time.Minute || !closed.Equal(until) {
		t.Errorf("after a 429: wait %v until %v, want a minute", d, closed)
	}
	clk.add(time.Minute)
	if d, _ := b.reserveFor(TargetAPI); d != 0 {
		t.Errorf("a minute after the 429: wait %v", d)
	}
	// A smaller budget takes effect at once
	clk.add(time.Hour)
	b.setRate(6)
	for range 6 {
		b.reserveFor(TargetAPI)
	}
	if d, _ := b.reserveFor(TargetAPI); d != 10*time.Second {
		t.Errorf("at 6 a minute: %v, want 10s", d)
	}
}

// A request that gives up waiting gives its token back, and the time
// requests waited shows in the metrics.
func TestWaitingEndsWithTheContextAndIsCounted(t *testing.T) {
	b := newBucket(60, time.Now)
	for range 60 {
		b.reserveFor(TargetAPI)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := b.WaitFor(ctx, TargetAPI); err == nil {
		t.Fatal("waited past the context")
	}
	if d, err := b.WaitFor(context.Background(), TargetAPI); err != nil || d < 900*time.Millisecond || d > 1100*time.Millisecond {
		t.Errorf("the next request waited %v (%v), want about a second: the given-up token came back", d, err)
	}

	m := newMetrics()
	m.wait("wzc_1", 1500*time.Millisecond)
	m.request("wzc_1", TargetAPI, ResultOK)
	m.request("wzc_1", TargetAPI, ResultOK)
	m.request("wzc_1", TargetIndexer, ResultDenied)
	m.limited("wzc_1")
	m.waiting = func() map[string]int { return map[string]int{"wzc_1": 2} }
	got := gather(t, &Collector{m: m})
	want := map[string]float64{
		`neodesk_wazuh_budget_wait_seconds_total{connection="wzc_1"}`:                       1.5,
		`neodesk_wazuh_encode_check_failures_total{}`:                                       0,
		`neodesk_wazuh_budget_waiting_requests{connection="wzc_1"}`:                         2,
		`neodesk_wazuh_rate_limited_total{connection="wzc_1"}`:                              1,
		`neodesk_wazuh_requests_total{connection="wzc_1",result="denied",target="indexer"}`: 1,
		`neodesk_wazuh_requests_total{connection="wzc_1",result="ok",target="api"}`:         2,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("metrics:\n%v\nwant\n%v", got, want)
	}
}

// gather scrapes a collector into "name{label="value",...}" and value.
func gather(t *testing.T, c prometheus.Collector) map[string]float64 {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(c)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, f := range families {
		for _, m := range f.GetMetric() {
			var labels []string
			for _, l := range m.GetLabel() {
				labels = append(labels, l.GetName()+"="+strconv.Quote(l.GetValue()))
			}
			v := m.GetCounter().GetValue() + m.GetGauge().GetValue()
			out[f.GetName()+"{"+strings.Join(labels, ",")+"}"] = v
		}
	}
	return out
}

// The service counts every request of a connection by its result.
func TestTheServiceCountsRequests(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := connect(t, s, f)
	f.routes["GET /agents"] = "agents_partial"
	cl := clientOf(t, s, c)
	if _, err := cl.Agents(t.Context(), AgentQuery{}); err != nil {
		t.Fatal(err)
	}
	f.routes["GET /agents"] = "forbidden"
	_, _ = cl.Agents(t.Context(), AgentQuery{})
	got := gather(t, s.Collector())
	for result, want := range map[string]float64{ResultOK: 1, ResultPartial: 1, ResultDenied: 1} {
		key := `neodesk_wazuh_requests_total{connection="` + c.ID + `",result="` + result + `",target="api"}`
		if got[key] != want {
			t.Errorf("%s: %v, want %v (%v)", result, got[key], want, got)
		}
	}
}

// A 429 from Wazuh closes the connection's budget for the rest of Wazuh's
// minute: the next request waits for it, or gives up at once with a clear
// error when its context can't wait that long, and sends nothing.
func TestARateLimitStopsTheConnection(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := connect(t, s, f)
	f.handle = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.URL.Path == "/security/users/me/policies" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"title":"Too Many Requests","detail":"Maximum number of requests per minute reached","code":6001}`)
			return true
		}
		return false
	}
	cl := clientOf(t, s, c)
	_, err := cl.OwnPermissions(t.Context())
	var re *RequestError
	if !errors.As(err, &re) || re.Kind != KindRateLimited || re.Status != 429 || re.Code != 6001 || strings.Contains(err.Error(), "Maximum") {
		t.Fatalf("the 429: %v", err)
	}
	before := len(f.calls)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err = cl.Agents(ctx, AgentQuery{})
	if !errors.As(err, &re) || re.Kind != KindRateLimited || !strings.Contains(err.Error(), "rest of its minute") || re.RetryAt.IsZero() {
		t.Errorf("a request during the limit: %v", err)
	}
	if len(f.calls) != before {
		t.Errorf("a request went out during the limit: %v", f.calls[before:])
	}
	if got := gather(t, s.Collector())[`neodesk_wazuh_rate_limited_total{connection="`+c.ID+`"}`]; got != 1 {
		t.Errorf("rate limits counted: %v", got)
	}
}

// A 429 of the indexer closes the indexer only: the manager's API goes on
// with the tokens, and the other way round.
func TestRateLimitClosesOnlyItsTarget(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	b := newBucket(60, func() time.Time { return now })
	b.blockFor(TargetIndexer, time.Minute)
	if d, _ := b.reserveFor(TargetAPI); d != 0 {
		t.Fatalf("the API waits %s after the indexer's 429", d)
	}
	if d, _ := b.reserveFor(TargetIndexer); d != time.Minute {
		t.Fatalf("the indexer waits %s", d)
	}
	b.blockFor(TargetAPI, 30*time.Second)
	if d, _ := b.reserveFor(TargetIndexer); d != time.Minute {
		t.Fatalf("the API's 429 changed the indexer's wait to %s", d)
	}
	if !b.closedUntil().Equal(now.Add(30 * time.Second)) {
		t.Fatalf("the API's close: %s", b.closedUntil())
	}
}
