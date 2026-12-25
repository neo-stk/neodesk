package cdapproxy

import (
	"context"
	"slices"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/ws"
)

// SessionCheck is how often an open socket's session, permission, device
// scope and client features are looked at again.
const SessionCheck = 10 * time.Second

// watch looks at the socket's session every SessionCheck while it is open,
// keeps features as they are now, and closes the socket with 1008 "Session
// ended" once the account may no longer open it. A failed lookup counts as
// no, as at the upgrade. The returned function stops the watch and waits
// for it.
func (p *Proxy) watch(u *ws.Upgrade, conn *ws.Conn, ch Channel, userID int64, deviceID string, features *featureSet) (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(p.opts.SessionCheck)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-conn.Context().Done():
				return
			case <-tick.C:
				if !p.stillAllowed(u, conn.Context(), ch, userID, deviceID, features) {
					conn.Close(1008, "Session ended")
					return
				}
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

// stillAllowed reads the socket's session again and runs the checks of the
// upgrade on it.
func (p *Proxy) stillAllowed(u *ws.Upgrade, parent context.Context, ch Channel, userID int64, deviceID string, features *featureSet) bool {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	check := *u
	check.R = u.R.WithContext(ctx)
	session := check.Session()
	if !session.SignedIn() || session.UserID() != userID {
		return false
	}
	if allowed, err := check.RoleHasPermission(session.Role(), ch.Permission); err != nil || !allowed {
		return false
	}
	if p.inScope(ctx, session.User(), deviceID) != 0 {
		return false
	}
	features.store(p.featuresOff(ctx, userID))
	return ch.Feature == "" || !slices.Contains(features.load(), ch.Feature)
}
