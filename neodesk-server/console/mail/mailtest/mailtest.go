// Package mailtest stands in for the mail server in tests.
package mailtest

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
)

// Outbox is a mail.Transport that keeps what it is given.
type Outbox struct {
	mu   sync.Mutex
	sent []mail.Outgoing
	err  error
}

// Send keeps m, or gives the error of Refuse.
func (o *Outbox) Send(_ context.Context, _ mail.Settings, m mail.Outgoing) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return o.err
	}
	o.sent = append(o.sent, m)
	return nil
}

func (o *Outbox) Verify(context.Context, mail.Settings) error { return nil }

// Sent gives the mails kept so far.
func (o *Outbox) Sent() []mail.Outgoing {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.sent)
}

// Take gives the mails sent since the last call, by recipient.
func (o *Outbox) Take() map[string][]mail.Outgoing {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := map[string][]mail.Outgoing{}
	for _, m := range o.sent {
		to := strings.Join(m.To, ",")
		out[to] = append(out[to], m)
	}
	o.sent = nil
	return out
}

// Refuse makes every later mail fail with err; nil takes mails again.
func (o *Outbox) Refuse(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.err = err
}
