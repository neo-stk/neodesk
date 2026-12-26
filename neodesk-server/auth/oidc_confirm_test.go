package auth

import (
	"testing"
	"time"
)

// The question of a client sign-in is answered once and within its
// lifetime.
func TestClientConfirmIsTakenOnceAndInTime(t *testing.T) {
	p := newTestOIDCProvider(t, &OIDCConfig{Enabled: true, ClientID: "c"})
	now := time.Now()
	p.now = func() time.Time { return now }

	secret, err := p.AskClientPending("poll-code", 7, "alice", "viewer")
	if err != nil || secret == "" || secret == "poll-code" {
		t.Fatalf("ask: %q, %v", secret, err)
	}
	if c := p.TakeClientConfirm("poll-code"); c != nil {
		t.Errorf("the poll code answers the question: %+v", c)
	}
	if c := p.TakeClientConfirm(secret); c == nil || c.Code != "poll-code" || c.UserID != 7 || c.Username != "alice" || c.Role != "viewer" {
		t.Errorf("first answer: %+v", c)
	}
	if c := p.TakeClientConfirm(secret); c != nil {
		t.Errorf("second answer: %+v", c)
	}

	if secret, err = p.AskClientPending("poll-code", 7, "alice", "viewer"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(oidcConfirmLifetime)
	if c := p.TakeClientConfirm(secret); c != nil {
		t.Errorf("answer after the lifetime: %+v", c)
	}
}
