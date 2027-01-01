package wsrelay

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ws"
)

// account is the signed-in account of a bridge.
type account struct {
	u      *ws.Upgrade
	userID int64
	// session is the handle of the console session of the upgrade, "" for
	// none: the signal server's relay ticket names it (A239)
	session string
	// limited says the account had a device scope at the upgrade: the
	// bridge reads its frames, and every punch or relay request must name
	// a device of the scope.
	limited bool
	// connect and shell are what the role may open: screen and file
	// sessions with device.connect, terminal sessions with device.shell,
	// and with it the files that are the shell account's (filesRefused).
	// A role without both has its frames read.
	connect, shell bool

	mu sync.Mutex
	// opened are the kinds of the requests the bridge let through while
	// it read the frames.
	opened struct{ connect, shell bool }
	// user is the account as the last read of the session found it, for
	// the device scope.
	user *session.User
	// targets are the devices of the punch and relay requests the bridge
	// let through.
	targets map[string]struct{}
}

// newAccount is the account of a signed-in upgrade. A scope that cannot
// be looked up counts as a limit, so the account's requests are checked.
func (s *Service) newAccount(u *ws.Upgrade, sn ws.Session) *account {
	a := &account{u: u, userID: sn.UserID(), user: sn.User(), targets: map[string]struct{}{}}
	if id := u.SessionID(); id != "" {
		a.session = session.Handle(id)
	}
	a.limited = s.hasLimit(u.R.Context(), a.user)
	return a
}

// hasLimit reports whether the account has a device scope; a scope that
// cannot be looked up counts as one.
func (s *Service) hasLimit(ctx context.Context, user *session.User) bool {
	if s.opts.CanAccess == nil {
		return false
	}
	unlimited, err := s.opts.CanAccess(ctx, user, nil)
	return err != nil || !unlimited
}

// readsLocked reports whether the bridge knows what the account opened on
// either socket: its device scope or its role limits it.
func (a *account) readsLocked() bool { return a.limited || !a.connect || !a.shell }

// readsOn reports whether the bridge reads the account's frames on the
// socket label: on /ws/relay only for a device scope. On /ws/rendezvous it
// reads those of every account and passes what the web client sends. The kind
// of a session is decided at the signal server's request there, which reaches the
// device; the relay pairs what signal announced.
func (a *account) readsOn(label string) bool {
	if a == nil {
		return false
	}
	if label != "rendezvous" {
		return a.limited
	}
	return true
}

// mayOpen is why the account may not send a request of this kind, "" when
// it may. Files with device.shell alone are the device's to decide, each
// time a session opens (Options.ShellFiles); a failed lookup counts as no.
func (b *bridge) mayOpen(req *rendezvousRequest) string {
	a := b.account
	a.mu.Lock()
	connect, shell := a.connect, a.shell
	a.mu.Unlock()
	byShell := req.Terminal
	if req.Files && !connect && shell {
		if why := b.filesRefused(req.ID); why != "" {
			return why
		}
		byShell = true
	}
	if (byShell && !shell) || (!byShell && !connect) {
		return refuseNotAuthorized
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if byShell {
		a.opened.shell = true
	} else {
		a.opened.connect = true
	}
	return ""
}

// filesRefused is why an account with device.shell alone doesn't open the
// device's files, "" when it does.
func (b *bridge) filesRefused(deviceID string) string {
	if b.s.opts.ShellFiles == nil {
		return refuseFiles
	}
	ctx, cancel := context.WithTimeout(b.conn.Context(), validateTimeout)
	defer cancel()
	reason, err := b.s.opts.ShellFiles(ctx, b.account.userID, deviceID)
	switch {
	case err != nil:
		logf("WARN: WS proxy [%s]: files of %q for user %d: %s", b.label, deviceID, b.account.userID, err.Error())
		return refuseFiles
	case reason == "feature_off":
		return refuseFilesOff
	case reason == "no_permission":
		return refuseNotAuthorized
	case reason != "":
		return refuseFiles
	}
	return ""
}

// currentUser is the account as the last read of the session found it.
func (a *account) currentUser() *session.User {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.user
}

// addTarget notes a device the bridge sent a request for.
func (a *account) addTarget(id string) {
	a.mu.Lock()
	a.targets[id] = struct{}{}
	a.mu.Unlock()
}

// stillAllowed reads the account's session again: still signed in as the
// same account, its role still with device.connect or device.shell and
// with each kind it opened, and its device scope
// still holding every device the bridge sent a request for. An account
// that had no scope at the upgrade, whose frames were not read, must
// still have none. The session keeps the client features the signal server
// gave it at its start, so one taken away since ends it. A failed lookup
// counts as no, as at the upgrade. The account of that read replaces the bridge's for later scope checks.
func (b *bridge) stillAllowed(parent context.Context) bool {
	a := b.account
	ctx, cancel := context.WithTimeout(parent, validateTimeout)
	defer cancel()
	check := *a.u
	check.R = a.u.R.WithContext(ctx)
	sn := check.Session()
	if !sn.SignedIn() || sn.UserID() != a.userID {
		return false
	}
	connect, shell, err := sessionKinds(&check, sn.UserRole())
	if err != nil || (!connect && !shell) {
		return false
	}
	user := sn.User()
	a.mu.Lock()
	// A kind the role lost ends the bridge that opened one; a bridge that
	// didn't read its frames may have opened either
	unread := !a.readsLocked()
	lost := (a.connect && !connect && (unread || a.opened.connect)) ||
		(a.shell && !shell && (unread || a.opened.shell))
	a.connect, a.shell = connect, shell
	a.user = user
	targets := make([]string, 0, len(a.targets))
	for id := range a.targets {
		targets = append(targets, id)
	}
	a.mu.Unlock()
	if lost {
		return false
	}
	if off, err := b.featureLost(ctx); err != nil || off {
		return false
	}
	if !b.s.hasLimit(ctx, user) {
		return true
	}
	if !a.limited {
		return false
	}
	for _, id := range targets {
		if !b.s.inScope(ctx, a, id) {
			return false
		}
	}
	return true
}

// user is the account whose client features hold the bridge's session: the
// signed-in one, for a guest the one that made the link, 0 for none.
func (b *bridge) user() int64 {
	switch {
	case b.account != nil:
		return b.account.userID
	case b.guest != nil:
		return b.guest.creatorID()
	}
	return 0
}

func (s *Service) featuresOffOf(ctx context.Context, userID int64) ([]string, error) {
	if s.opts.FeaturesOff == nil || userID == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, validateTimeout)
	defer cancel()
	return s.opts.FeaturesOff(ctx, userID)
}

// featureLost reports whether a client feature was taken away from the
// bridge's account since the bridge opened.
func (b *bridge) featureLost(ctx context.Context) (bool, error) {
	off, err := b.s.featuresOffOf(ctx, b.user())
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(off, func(key string) bool { return !slices.Contains(b.featuresOff, key) }), nil
}

// watchSession looks at a signed-in bridge's session every SessionCheck
// and ends the bridge (cause session-ended) once stillAllowed says no.
func (b *bridge) watchSession() {
	defer b.wg.Done()
	tick := time.NewTicker(b.s.opts.SessionCheck)
	defer tick.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-tick.C:
			if !b.stillAllowed(b.conn.Context()) {
				b.cleanup("session-ended", "")
				return
			}
		}
	}
}

// inScope reports whether the account's device scope holds the device of
// id. A device the console does not know, and a lookup or scope check
// that fails, are outside.
func (s *Service) inScope(ctx context.Context, a *account, id string) bool {
	if s.opts.Devices == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, validateTimeout)
	defer cancel()
	device, err := s.opts.Devices(ctx, id)
	if err != nil || device == nil {
		return false
	}
	visible, err := s.opts.CanAccess(ctx, a.currentUser(), device)
	return err == nil && visible
}
