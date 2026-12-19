package neopbx

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestStateCacheIgnoresCallerCancellation verifies #948:
// a canceled caller context does not cancel the shared fetch, and a
// context.Canceled error returned by the client is never cached.
func TestStateCacheIgnoresCallerCancellation(t *testing.T) {
	t.Run("caller canceled before and during fetch", func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				close(started)
				<-release
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"data":{"calls":[{"id":"c-1","state":"ringing","direction":"inbound","from":{"number":"+493023125700"},"to":{"extension":"200"},"started_at":"2026-12-06T10:00:00Z"}]}}`))
		}))
		t.Cleanup(srv.Close)

		now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
		cache := NewStateCache(2*time.Second, func() time.Time { return now })
		c := &Client{Base: srv.URL, Token: "tok", HTTP: srv.Client()}

		// Caller cancels while the HTTP request is in flight.
		callerCtx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		var got []Ringing
		var err error
		go func() {
			defer close(done)
			got, err = cache.Get(callerCtx, c)
		}()
		<-started
		cancel()
		close(release)
		<-done

		if err != nil || len(got) != 1 || got[0].CallID != "c-1" {
			t.Fatalf("first call after caller cancel: got=%+v err=%v", got, err)
		}

		// Second caller gets the cached result without another request.
		got2, err2 := cache.Get(context.Background(), c)
		if err2 != nil || len(got2) != 1 || got2[0].CallID != "c-1" {
			t.Fatalf("second call: got=%+v err=%v", got2, err2)
		}
		if calls.Load() != 1 {
			t.Fatalf("HTTP calls = %d, want 1", calls.Load())
		}

		// Already-canceled context on a fresh cache still completes and caches.
		cache2 := NewStateCache(2*time.Second, func() time.Time { return now })
		preCanceled, cancelNow := context.WithCancel(context.Background())
		cancelNow()
		got3, err3 := cache2.Get(preCanceled, c)
		if err3 != nil || len(got3) != 1 || got3[0].CallID != "c-1" {
			t.Fatalf("pre-canceled call: got=%+v err=%v", got3, err3)
		}
	})

	t.Run("canceled error from client is not cached", func(t *testing.T) {
		var calls atomic.Int32
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				return nil, context.Canceled
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"success":true,"data":{"calls":[{"id":"c-2","state":"ringing","direction":"inbound","from":{"number":"+493023125701"},"to":{"extension":"201"},"started_at":"2026-12-06T10:00:00Z"}]}}`)),
			}, nil
		})
		now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
		cache := NewStateCache(2*time.Second, func() time.Time { return now })
		c := &Client{Base: "http://neopbx.test", Token: "tok", HTTP: &http.Client{Transport: rt}}

		if _, err := cache.Get(context.Background(), c); err == nil {
			t.Fatalf("first call unexpectedly succeeded")
		}
		got, err := cache.Get(context.Background(), c)
		if err != nil || len(got) != 1 || got[0].CallID != "c-2" {
			t.Fatalf("second call after canceled error: got=%+v err=%v", got, err)
		}
		if calls.Load() != 2 {
			t.Fatalf("HTTP calls = %d, want 2 (canceled error must not be cached)", calls.Load())
		}
	})
}
