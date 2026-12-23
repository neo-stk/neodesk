package auth

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestProviderIsAvailableOnlyWhileItAnswers(t *testing.T) {
	p := NewOIDCProvider(&OIDCConfig{Enabled: true, ClientID: "c",
		AuthorizationURL: "https://idp.example.com/a", TokenURL: "https://idp.example.com/t"})
	defer p.Close()
	var now atomic.Int64
	now.Store(1_700_000_000)
	p.now = func() time.Time { return time.Unix(now.Load(), 0) }
	type answer struct {
		status int
		err    error
	}
	answers := make(chan answer)
	var looks atomic.Int32
	p.probe = func(_ context.Context, url string) (int, error) {
		looks.Add(1)
		if url != "https://idp.example.com/t" {
			t.Errorf("looked at %s", url)
		}
		a := <-answers
		return a.status, a.err
	}
	// finish ends the look in progress with a
	finish := func(a answer) {
		t.Helper()
		answers <- a
		for busy := true; busy; time.Sleep(time.Millisecond) {
			p.checkMu.Lock()
			busy = p.checking
			p.checkMu.Unlock()
		}
	}

	last := true
	for i, tc := range []struct {
		name string
		answer
		want bool
	}{
		{"it refuses the request, so it answers", answer{status: http.StatusMethodNotAllowed}, true},
		{"no connection", answer{err: errors.New("connection refused")}, false},
		{"it is back", answer{status: http.StatusBadRequest}, true},
		{"its gateway has no server behind it", answer{status: http.StatusBadGateway}, false},
	} {
		// The last result counts until the look is done; nobody waits
		if got := p.Available(); got != last {
			t.Errorf("%s: available %v before the look ended, want %v", tc.name, got, last)
		}
		last = tc.want
		finish(tc.answer)
		if got := p.Available(); got != tc.want {
			t.Errorf("%s: available %v, want %v", tc.name, got, tc.want)
		}
		if n := looks.Load(); n != int32(i+1) {
			t.Fatalf("%s: %d looks, want %d", tc.name, n, i+1)
		}
		now.Add(int64(oidcCheckInterval / time.Second))
	}

	// A new configuration starts over
	p.UpdateConfig(&OIDCConfig{Enabled: true, ClientID: "c",
		AuthorizationURL: "https://idp.example.com/a", TokenURL: "https://idp.example.com/t"})
	if !p.Available() {
		t.Error("the new configuration keeps the old result")
	}
	answers <- answer{status: http.StatusOK}

	for name, cfg := range map[string]*OIDCConfig{
		"off":            {ClientID: "c", AuthorizationURL: "https://idp.example.com/a", TokenURL: "https://idp.example.com/t"},
		"not discovered": {Enabled: true, ClientID: "c"},
	} {
		q := NewOIDCProvider(cfg)
		if q.Available() {
			t.Errorf("%s: available", name)
		}
		q.Close()
	}
	if (*OIDCProvider)(nil).Available() {
		t.Error("no provider is available")
	}
}
