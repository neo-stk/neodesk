package console

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/console/channelreach"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations/channels"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
)

// FleetScope is the device scope a fleet task or workflow of account
// runs in (api.FleetScope): the devices the account sees now, by its
// folders, device groups with an access list and grants. allowed is nil
// for an account without a limit; a name that is no account answers
// api.ErrFleetAccountGone, a disabled account api.ErrFleetAccountDisabled
// and one whose role lacks org.manage_devices api.ErrFleetAccountNoFleet.
// The API server asks before every run, a
// schedule's too, so a device that joins a group or tag later reaches
// the task only when its account sees it.
func (s *Server) FleetScope(ctx context.Context, account string) (allowed func(deviceID string) bool, err error) {
	if s.deps.DeviceGroups == nil {
		return nil, nil
	}
	if s.deps.Authn == nil {
		return nil, fmt.Errorf("the console has no accounts")
	}
	name := strings.TrimSpace(account)
	if name == "" {
		return nil, api.ErrFleetAccountGone
	}
	a, err := s.deps.Authn.UserByUsername(ctx, name)
	if err != nil {
		return nil, err
	}
	if a == nil || a.ID.V == 0 {
		return nil, api.ErrFleetAccountGone
	}
	if a.Disabled.True() {
		return nil, api.ErrFleetAccountDisabled
	}
	if s.deps.Access != nil {
		ok, err := s.deps.Access.RoleHasEffectivePermission(ctx, a.Role.String, "org.manage_devices")
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, api.ErrFleetAccountNoFleet
		}
	}
	user := &session.User{ID: a.ID.V, Username: a.Username, Role: a.Role.String}
	scope, err := s.deps.DeviceGroups.LimitedScope(ctx, user, func() []*goapi.Object {
		if s.deps.Backend == nil {
			return nil
		}
		return s.deps.Backend.GetAllDevices(ctx, goapi.DeviceFilters{IncludeDeleted: true})
	})
	if err != nil || scope.Unlimited() {
		return nil, err
	}
	return scope.Has, nil
}

// FleetPermission answers whether account, by its name, holds perm now: a
// workflow's response step runs only for an account that may take the
// action by hand (W78). An account that is gone or disabled holds nothing.
// With token, the public id of the API token the request came with, the
// token must hold perm as well: a token that isn't full holds only what it
// was given, and one that is gone, revoked or expired holds nothing.
func (s *Server) FleetPermission(ctx context.Context, account, token, perm string) (bool, error) {
	if s.deps.Authn == nil || s.deps.Access == nil {
		return false, nil
	}
	name := strings.TrimSpace(account)
	if name == "" {
		return false, nil
	}
	if token != "" {
		if s.tokens == nil {
			return false, nil
		}
		tok, err := s.tokens.Get(ctx, token)
		if err != nil {
			return false, err
		}
		if tok == nil || tok.State(time.Now()) != "active" || tok.Username != name || (!tok.Full && !tok.Has(perm)) {
			return false, nil
		}
	}
	a, err := s.deps.Authn.UserByUsername(ctx, name)
	if err != nil {
		return false, err
	}
	if a == nil || a.ID.V == 0 || a.Disabled.True() {
		return false, nil
	}
	return s.deps.Access.RoleHasEffectivePermission(ctx, a.Role.String, perm)
}

// FleetChannelsUnfit answers which of the notification channels take nothing
// from a workflow step of the organization about the devices.
func (s *Server) FleetChannelsUnfit(ctx context.Context, org string, devices, ids []string) ([]string, error) {
	if s.deps.Integrations == nil {
		return nil, nil
	}
	return channels.Unfit(ctx, s.deps.Integrations, ids, org, devices)
}

// FleetChannels answers which of the notification channels account may not
// send to: a workflow's steps send under the account that saved it.
func (s *Server) FleetChannels(ctx context.Context, account, token string, ids []string) ([]string, error) {
	if s.deps.Integrations == nil {
		return nil, nil
	}
	if s.deps.Authn == nil {
		return nil, fmt.Errorf("the console has no accounts")
	}
	name := strings.TrimSpace(account)
	a, err := s.deps.Authn.UserByUsername(ctx, name)
	if err != nil {
		return nil, err
	}
	var user *session.User
	if a != nil && a.ID.V != 0 && !a.Disabled.True() {
		user = &session.User{ID: a.ID.V, Username: a.Username, Role: a.Role.String}
	}
	trusted := true
	if token != "" {
		if s.tokens == nil {
			return nil, fmt.Errorf("the API token can't be read")
		}
		tok, err := s.tokens.Get(ctx, token)
		if err != nil {
			return nil, err
		}
		trusted = tok != nil && tok.Full && tok.Username == name && tok.State(time.Now()) == "active"
	}
	return channels.Outside(ctx, s.deps.Integrations, ids, channelreach.Of(ctx, s.deps.Store, s.deps.Access, user, trusted))
}

// sessionsBlockedBy reports through the API server whether an
// administrator blocked new sessions to a device (a response action), or
// its organization refuses them until it proved its security chip; a device
// the API server doesn't answer, or whose block it couldn't read, is an
// error.
func sessionsBlockedBy(api *goapi.Client) func(ctx context.Context, deviceID string) (bool, error) {
	return func(ctx context.Context, deviceID string) (bool, error) {
		device := api.GetPeer(ctx, deviceID)
		if device == nil || device.Bool("response_state_unreadable") {
			return false, fmt.Errorf("the block of %s could not be read", deviceID)
		}
		return device.Bool("response_blocked") || device.Bool("unverified_refused"), nil
	}
}
