package onboard

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/policy/unattended"
)

// UnattendedPair is what the API server knows about the relay session a
// Companion asks about (UNATTENDED-CONTRACT.md): the account that opened
// it, how (Via "console" or "desktop"), and the device's inputs of the
// rule.
type UnattendedPair struct {
	Account      int64              `json:"account"`
	Via          string             `json:"via"`
	Mode         string             `json:"mode"`
	OrgOperators []string           `json:"org_operators"`
	Access       *unattended.Access `json:"access"`
	// Shell is what the shell check of a device without a desktop needs
	// (A282); nil from an API server that predates it
	Shell *ShellFacts `json:"shell"`
}

// ShellFacts are the device's shell facts of the caller answer: whether
// it has no desktop, the account its shell runs as ("" for none), whether
// it takes root, and the organization's shell settings.
type ShellFacts struct {
	Headless     bool   `json:"headless"`
	User         string `json:"user"`
	RootAllowed  bool   `json:"root_allowed"`
	Allowed      bool   `json:"allowed"`
	Login        string `json:"login"`
	FilesAllowed bool   `json:"files_allowed"`
	// SignedOut: the service of a managed Mac proved that the app asks at
	// the login window (#1283), and SignedOutAllowed that the Mac's
	// organizations let such sessions in
	SignedOut        bool `json:"signed_out"`
	SignedOutAllowed bool `json:"signed_out_allowed"`
}

// SignedOut is what an app at a Mac's login window adds to its question:
// the kind of the session, and the second time the challenge it got and the
// signature of the Mac's background service.
type SignedOut struct {
	Kind      string `json:"kind"`
	Challenge string `json:"challenge"`
	Proof     string `json:"proof"`
}

// ErrProofRequired is the refusal of a question without a proof; it comes
// with the challenge to sign and leaves the session unclaimed.
const ErrProofRequired = "proof_required"

// MarkShellSession tells the API server that the session of a device
// without a desktop was vouched for as kind ("terminal" or "files"), so
// its connection session carries the kind and the account (A284).
func (s *Sessions) MarkShellSession(ctx context.Context, deviceID, session, kind, username string) error {
	resp, err := s.api.Request(ctx, http.MethodPost, "/shell/session",
		goapi.Body(map[string]string{"device_id": deviceID, "session": session, "kind": kind, "username": username}),
		goapi.ValidateStatus(func(int) bool { return true }))
	if err != nil {
		return fmt.Errorf("POST /shell/session: %w", err)
	}
	if resp.Status != http.StatusOK {
		return fmt.Errorf("POST /shell/session: the API server answered %d", resp.Status)
	}
	return nil
}

// UnattendedCaller asks the API server about the relay session to
// deviceID. It answers the pair, or nil, the API server's refusal code
// (session_not_open, too_late, already_used, no_account) and the account
// the session names when the refusal carries one. The API server answers
// once per session, shared with CallerAccount.
func (s *Sessions) UnattendedCaller(ctx context.Context, deviceID, session, secret string) (*UnattendedPair, string, int64, error) {
	answer, err := s.caller(ctx, map[string]any{"device_id": deviceID, "session": session, "secret": secret})
	return answer.pair, answer.refused, answer.account, err
}

// SignedOutCaller is UnattendedCaller for an app at a Mac's login window.
// The refusal ErrProofRequired comes with a challenge.
func (s *Sessions) SignedOutCaller(ctx context.Context, deviceID, session, secret string, q SignedOut) (pair *UnattendedPair, refused, challenge string, account int64, err error) {
	answer, err := s.caller(ctx, map[string]any{"device_id": deviceID, "session": session, "secret": secret, "signed_out": q})
	return answer.pair, answer.refused, answer.challenge, answer.account, err
}

type callerAnswer struct {
	pair               *UnattendedPair
	refused, challenge string
	account            int64
}

func (s *Sessions) caller(ctx context.Context, question map[string]any) (callerAnswer, error) {
	resp, err := s.api.Request(ctx, http.MethodPost, "/unattended/caller", goapi.Body(question),
		goapi.ValidateStatus(func(int) bool { return true }))
	if err != nil {
		return callerAnswer{}, fmt.Errorf("POST /unattended/caller: %w", err)
	}
	var out struct {
		UnattendedPair
		Error     string `json:"error"`
		Challenge string `json:"challenge"`
	}
	if err := resp.Decode(&out); err != nil {
		return callerAnswer{}, fmt.Errorf("POST /unattended/caller: answer %d is no JSON: %w", resp.Status, err)
	}
	switch {
	case resp.Status == http.StatusOK && out.Account > 0 && out.Via != "":
		pair := out.UnattendedPair
		return callerAnswer{pair: &pair, account: pair.Account}, nil
	case resp.Status == http.StatusConflict && out.Error != "":
		return callerAnswer{refused: out.Error, challenge: out.Challenge, account: out.Account}, nil
	}
	return callerAnswer{}, fmt.Errorf("POST /unattended/caller: the API server answered %d %s", resp.Status, out.Error)
}

// Vouched is an unattended session the server vouched for, from the vouch
// until the relay ends it.
type Vouched struct {
	Session  string
	DeviceID string
	Account  int64
	// Actor is the account as the audit entry's actor: Account, or 0
	// when it has no row (never, for a vouched account)
	Actor  int64
	Helper string
	Via    string
	Since  time.Time
	// Kind is "" for an unattended session, "terminal" or "files" for one
	// of a device without a desktop (A284)
	Kind string
	// RunAs is the account a terminal session runs as
	RunAs string
}

// vouchedMaxAge is how long the book keeps a session the relay never
// reported the end of (the relay's own live entries last as long).
const vouchedMaxAge = 7 * 24 * time.Hour

// UnattendedBook remembers, in memory, the unattended sessions the server
// vouched for, so that the relay's end of one writes its audit entry with
// the duration. A session that ends on another instance of a cluster, or
// after a restart, gets no end entry.
type UnattendedBook struct {
	mu    sync.Mutex
	now   func() time.Time
	pairs map[string]Vouched
	onEnd func(v Vouched, ended time.Time)
}

// NewUnattendedBook returns an empty book; now nil is time.Now.
func NewUnattendedBook(now func() time.Time) *UnattendedBook {
	if now == nil {
		now = time.Now
	}
	return &UnattendedBook{now: now, pairs: map[string]Vouched{}}
}

// OnEnd names what End calls for a vouched session; nil for nothing.
func (b *UnattendedBook) OnEnd(fn func(v Vouched, ended time.Time)) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.onEnd = fn
	b.mu.Unlock()
}

// Add notes a vouched session.
func (b *UnattendedBook) Add(v Vouched) {
	if b == nil || v.Session == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for k, p := range b.pairs {
		if now.Sub(p.Since) > vouchedMaxAge {
			delete(b.pairs, k)
		}
	}
	b.pairs[v.Session] = v
}

// End is the relay's end of the relay session uuid: a vouched session
// leaves the book and goes to OnEnd. Other sessions are not noted.
func (b *UnattendedBook) End(uuid string) {
	if b == nil || uuid == "" {
		return
	}
	b.mu.Lock()
	v, ok := b.pairs[uuid]
	delete(b.pairs, uuid)
	fn := b.onEnd
	now := b.now()
	b.mu.Unlock()
	if ok && fn != nil {
		fn(v, now)
	}
}
