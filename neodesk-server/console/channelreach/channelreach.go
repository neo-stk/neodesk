// Package channelreach says to which notification channels an account may
// send: a workflow step's message goes out under the account that saved
// the step, so an account of one organization must not write into the
// channel of another one.
package channelreach

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations/channels"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Of is the reach of an account. A server-level role reaches every channel
// (trusted false takes that away: an API token that isn't full). Any other
// account reaches the channels without a limit, those of the organizations
// it is a member of and those of the device groups open to it. nil is every
// channel.
func Of(ctx context.Context, db *store.DB, groups *access.Service, user *session.User, trusted bool) channels.Reach {
	if user != nil && trusted && auth.IsServerLevel(user.Role) {
		return nil
	}
	var orgs map[string]bool
	return func(t *integrations.Target) (bool, error) {
		switch t.ScopeType {
		case integrations.ScopeAll:
			return true, nil
		case integrations.ScopeOrganization:
			if user == nil || t.ScopeID == "" {
				return false, nil
			}
			if orgs == nil {
				orgs, _ = devicefields.Memberships(ctx, db, user.ID, user.Username)
			}
			return orgs[t.ScopeID], nil
		case integrations.ScopeDeviceGroup:
			if user == nil || groups == nil {
				return false, nil
			}
			var guid string
			err := db.QueryRow(ctx, `SELECT guid FROM device_groups WHERE CAST(id AS TEXT) = ?`, t.ScopeID).Scan(&guid)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			var group *access.DeviceGroup
			if err == nil {
				group, err = groups.DeviceGroupByGUID(ctx, guid)
			}
			if err != nil {
				return false, fmt.Errorf("read the device group of a channel: %w", err)
			}
			if group == nil {
				return false, nil
			}
			rights, err := groups.GroupRightsForUser(ctx, devicegroups.ScopeUser(user), group)
			return rights.Change, err
		}
		return false, nil
	}
}
