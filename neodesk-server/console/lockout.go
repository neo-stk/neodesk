package console

import (
	"context"
	"strconv"

	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/authn"
)

// lockedOutEntry writes the audit entry login_locked_out at the failed
// sign-in that makes a name's or an address's failures reach the limit,
// from which on its sign-ins are refused for a while (login_blocked). The
// name is masked like the one of a failed sign-in.
func lockedOutEntry(ctx context.Context, audit *auditlog.Log, l authn.FailureLimit) {
	if audit == nil || l.Limit <= 0 || l.Failures != int64(l.Limit) {
		return
	}
	window := strconv.Itoa(l.WindowMinutes)
	failures := strconv.FormatInt(l.Failures, 10)
	details, ip := "", ""
	if l.Account != "" {
		details = "Username: " + l.Account + "; locked after " + failures + " failed sign-ins in " + window + " minutes"
	} else {
		details = "Address " + l.Address + " locked after " + failures + " failed sign-ins in " + window + " minutes"
		ip = l.Address
	}
	_ = audit.Write(context.WithoutCancel(ctx), 0, "login_locked_out", details, ip)
}
