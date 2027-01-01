package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The console holds an account to its device scope when the account
// creates or changes a fleet task or workflow. A group, tag or
// organization the task names takes in whatever it holds when the task
// runs, though, and a schedule runs without anyone signed in. So every
// run keeps to the device scope of the account that changed the task or
// workflow last, else of the one that created it: the console answers
// that scope (SetFleetScope). The devices outside it are left out, and
// the run says so.

// FleetScope answers which devices an account may reach: allowed is nil
// when the account sees every device. It answers ErrFleetAccountGone for
// a name that is no account (any more).
type FleetScope func(ctx context.Context, account string) (allowed func(deviceID string) bool, err error)

// ErrFleetAccountGone is a task's or workflow's account that no longer
// exists: none of its devices are reached.
var ErrFleetAccountGone = errors.New("no such account")

// ErrFleetAccountDisabled is an account that may not sign in, and
// ErrFleetAccountNoFleet one whose role no longer has org.manage_devices:
// their tasks and workflows reach no device either (#522).
var (
	ErrFleetAccountDisabled = errors.New("account disabled")
	ErrFleetAccountNoFleet  = errors.New("account without org.manage_devices")
)

// fleetSchedulePrefix starts the actor of a run a schedule started.
const fleetSchedulePrefix = "schedule:"

// fleetScopeWait is how long a run waits for the console's answer.
const fleetScopeWait = 30 * time.Second

type fleetScopeState struct {
	// wait says the console starts and has not given its scope yet
	wait  bool
	scope FleetScope
}

// HoldFleetSchedules makes the fleet scheduler wait for the console:
// until SetFleetScope or NoFleetScope, no scheduled task or workflow
// runs. Call it before Start on a server whose console starts after it.
func (s *Server) HoldFleetSchedules() {
	s.fleet.scope.Store(&fleetScopeState{wait: true})
}

// SetFleetScope gives the fleet runs the console's device scopes.
func (s *Server) SetFleetScope(scope FleetScope) {
	s.fleet.scope.Store(&fleetScopeState{scope: scope})
}

// FleetPermission answers whether an account, by its name, holds a
// permission now (the console's accounts and roles). token is the public
// id of the console API token the request came with, "" for none: a
// token holds only what it was given.
type FleetPermission func(ctx context.Context, account, token, perm string) (bool, error)

// SetFleetPermission names who answers an account's permissions for
// workflows' response steps; nil for nobody, which lets only API keys of
// this server use them.
func (s *Server) SetFleetPermission(fn FleetPermission) {
	if fn == nil {
		s.fleet.permission.Store(nil)
		return
	}
	s.fleet.permission.Store(&fn)
}

// fleetAccountHolds reports whether account holds perm: an API key by its
// own role (the request's, when the key made it; else the stored key's),
// any other account as the console says, with the console API token the
// request came with when the request is the account's own.
func (s *Server) fleetAccountHolds(r *http.Request, account, perm string) (bool, error) {
	if strings.HasPrefix(account, "apikey:") {
		if r != nil && getUsernameFromCtx(r) == account {
			return s.RoleHasPermission(getRoleFromCtx(r), perm)
		}
		keys, err := s.db.ListAPIKeys()
		if err != nil {
			return false, err
		}
		for _, k := range keys {
			if "apikey:"+k.Name != account {
				continue
			}
			if !k.ExpiresAt.IsZero() && k.ExpiresAt.Before(time.Now()) {
				return false, nil
			}
			return s.RoleHasPermission(k.Role, perm)
		}
		return false, nil
	}
	fn := s.fleet.permission.Load()
	if fn == nil {
		return false, nil
	}
	token := ""
	if r != nil && actorFromCtx(r) == account {
		token = tokenOf(r)
	}
	ctx, cancel := context.WithTimeout(context.Background(), fleetScopeWait)
	defer cancel()
	return (*fn)(ctx, account, token, perm)
}

// FleetChannels answers which of the notification channels ids the account,
// by its name, may not send to. token is as in FleetPermission.
type FleetChannels func(ctx context.Context, account, token string, ids []string) (outside []string, err error)

// FleetChannelsUnfit answers which of the notification channels ids get
// nothing from a workflow step of the organization (empty for none) about
// the devices, because of what they are limited to.
type FleetChannelsUnfit func(ctx context.Context, org string, devices, ids []string) (unfit []string, err error)

// SetFleetChannels names who knows the accounts' notification channels and
// what they are limited to; nil for nobody, a server without channels.
func (s *Server) SetFleetChannels(outside FleetChannels, unfit FleetChannelsUnfit) {
	s.fleet.channels.Store(nil)
	s.fleet.unfit.Store(nil)
	if unfit != nil {
		s.fleet.unfit.Store(&unfit)
	}
	if outside != nil {
		s.fleet.channels.Store(&outside)
	}
}

// fleetChannelsUnfit are the channels of ids that take nothing from a step.
func (s *Server) fleetChannelsUnfit(org string, devices, ids []string) ([]string, error) {
	fn := s.fleet.unfit.Load()
	if fn == nil || len(ids) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), fleetScopeWait)
	defer cancel()
	return (*fn)(ctx, org, devices, ids)
}

// fleetChannelsOutside are the channels of ids the account may not send
// to. An API key of this server reaches them all.
func (s *Server) fleetChannelsOutside(r *http.Request, account string, ids []string) ([]string, error) {
	fn := s.fleet.channels.Load()
	if fn == nil || len(ids) == 0 || strings.HasPrefix(account, "apikey:") {
		return nil, nil
	}
	token := ""
	if r != nil && actorFromCtx(r) == account {
		token = tokenOf(r)
	}
	ctx, cancel := context.WithTimeout(context.Background(), fleetScopeWait)
	defer cancel()
	return (*fn)(ctx, account, token, ids)
}

// NoFleetScope says the server runs without a console: there are no
// device scopes, and runs reach every device their targets name.
func (s *Server) NoFleetScope() {
	s.fleet.scope.Store(nil)
}

// fleetSchedulesWait reports whether the scheduler waits for the console.
func (s *Server) fleetSchedulesWait() bool {
	st := s.fleet.scope.Load()
	return st != nil && st.wait
}

// fleetAccount is the account a task or workflow runs for: the one that
// changed it last, else the one that created it. A task a workflow's
// schedule made names it as "schedule:<account>".
func fleetAccount(createdBy, updatedBy string) string {
	account := strings.TrimSpace(updatedBy)
	if account == "" {
		account = strings.TrimSpace(createdBy)
	}
	return strings.TrimPrefix(account, fleetSchedulePrefix)
}

// FleetAccountScope is the device scope of account: allowed nil for every
// device. An API key of this server sees every device, as do all callers
// of a server without a console. An account that no longer exists, is
// disabled or may not manage devices answers ErrFleetAccountGone,
// ErrFleetAccountDisabled or ErrFleetAccountNoFleet.
func (s *Server) FleetAccountScope(account string) (allowed func(string) bool, err error) {
	st := s.fleet.scope.Load()
	if st == nil || strings.HasPrefix(account, "apikey:") {
		return nil, nil
	}
	if st.wait {
		return nil, errors.New("the console has not started yet")
	}
	if st.scope == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), fleetScopeWait)
	defer cancel()
	return st.scope(ctx, account)
}

// fleetOutsideScope is the scope of account for a run: the devices it
// may reach (nil for all) and the reason a device outside it is left
// out. An account that no longer exists, is disabled or may no longer
// manage devices reaches none.
func (s *Server) fleetOutsideScope(account string) (allowed func(string) bool, reason string, err error) {
	allowed, err = s.FleetAccountScope(account)
	none := func(string) bool { return false }
	switch {
	case errors.Is(err, ErrFleetAccountGone):
		return none, fmt.Sprintf("the account %q it runs for no longer exists", account), nil
	case errors.Is(err, ErrFleetAccountDisabled):
		return none, fmt.Sprintf("the account %q it runs for is disabled", account), nil
	case errors.Is(err, ErrFleetAccountNoFleet):
		return none, fmt.Sprintf("the account %q it runs for may no longer manage devices (org.manage_devices)", account), nil
	case err != nil:
		return nil, "", fmt.Errorf("the device scope of %q cannot be read: %w", account, err)
	}
	return allowed, fmt.Sprintf("outside the device scope of %q", account), nil
}

// splitByScope parts devices into those allowed reaches and the others.
func splitByScope(devices []string, allowed func(string) bool) (in, out []string) {
	if allowed == nil {
		return devices, nil
	}
	in = make([]string, 0, len(devices))
	for _, device := range devices {
		if allowed(device) {
			in = append(in, device)
		} else {
			out = append(out, device)
		}
	}
	return in, out
}

// A resource of an organization names no account, and one for the
// organization or a group goes to every device that joins later. So an
// account with a device scope gives resources to devices it names, and
// changes or deletes those that go to its devices alone.

// fleetResourceScope answers which devices the caller may give resources to,
// allowed nil for every device: the device scope of the account the console
// names, else the caller's own at the API port.
func (s *Server) fleetResourceScope(r *http.Request) (allowed func(deviceID string) bool, err error) {
	if account := actorOf(r); account != "" {
		allowed, _, err = s.fleetOutsideScope(account)
		return allowed, err
	}
	username, role := getUsernameFromCtx(r), getRoleFromCtx(r)
	limit, err := s.rustDeskVisiblePeerSet(s.rustDeskUserForGroups(r, username, role), role, nil)
	if err != nil || limit == nil {
		return nil, err
	}
	peers, err := s.db.ListPeers(true)
	if err != nil {
		return nil, err
	}
	visible, err := s.visiblePeerSet(r, peers)
	if err != nil {
		return nil, err
	}
	return func(deviceID string) bool { return visible[deviceID] }, nil
}

// fleetResourceWithin reports whether every device that gets the resource
// now, switched on or off, is one allowed reaches (nil: every device).
// devices are those of the resource's organization.
func fleetResourceWithin(res *db.FleetResource, allowed func(deviceID string) bool, devices []*db.OrgDevice, groups *fleetGroups) (bool, error) {
	if allowed == nil {
		return true, nil
	}
	if res.Scope == "device" {
		_, outside := splitByScope(splitTargets(res.ScopeValue), allowed)
		return len(outside) == 0, nil
	}
	for _, d := range devices {
		if allowed(d.DeviceID) {
			continue
		}
		if takes, err := fleetScopeTakes(res, d.DeviceID, groups); err != nil || takes {
			return false, err
		}
	}
	return true, nil
}

// mayChangeFleetResource holds the caller to its device scope when it adds
// (before nil), changes or deletes (after nil) a resource. When it may not,
// the refusal has been written.
func (s *Server) mayChangeFleetResource(w http.ResponseWriter, r *http.Request, before, after *db.FleetResource) bool {
	allowed, err := s.fleetResourceScope(r)
	if err != nil {
		log.Printf("[fleet] device scope of %q: %v", actorFromCtx(r), err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not read your device scope"})
		return false
	}
	if allowed == nil {
		return true
	}
	refusal := ""
	if before != nil {
		devices, err := s.db.ListOrgDevices(before.OrgID)
		within := false
		if err == nil {
			within, err = fleetResourceWithin(before, allowed, devices, &fleetGroups{s: s})
		}
		if err != nil {
			writeInternalError(w, err, "devices of a fleet resource")
			return false
		}
		if !within {
			refusal = "This resource also goes to devices outside your device scope"
		}
	}
	if after != nil && refusal == "" {
		if after.Scope != "device" {
			refusal = "Your account has a device scope: a resource needs the IDs of the devices that get it"
		} else if _, outside := splitByScope(splitTargets(after.ScopeValue), allowed); len(outside) > 0 {
			refusal = "Device is outside your device scope"
		}
	}
	if refusal != "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": refusal})
		return false
	}
	return true
}

// fleetReach is which tasks and workflows a caller may open: those of its
// organizations, and with a device scope the ones the console gives an
// account with one (console/routes/fleet/scope.go). A task or workflow is
// then the caller's when every device it names is in the scope, a workflow
// with a trigger that names none when the caller made it or changed it last.
type fleetReach struct {
	s       *Server
	r       *http.Request
	account string
	// allowed are the caller's devices, nil for every device. The console
	// holds its own accounts to theirs.
	allowed func(deviceID string) bool
}

func (s *Server) fleetReachOf(r *http.Request) (*fleetReach, error) {
	reach := &fleetReach{s: s, r: r, account: actorFromCtx(r)}
	if actorOf(r) != "" {
		return reach, nil
	}
	var err error
	reach.allowed, err = s.fleetResourceScope(r)
	return reach, err
}

// fleetReachFor is fleetReachOf for a route. When the scope can't be read,
// the refusal has been written.
func (s *Server) fleetReachFor(w http.ResponseWriter, r *http.Request) (*fleetReach, bool) {
	reach, err := s.fleetReachOf(r)
	if err != nil {
		log.Printf("[fleet] device scope of %q: %v", actorFromCtx(r), err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not read your device scope"})
	}
	return reach, err == nil
}

func (f *fleetReach) inOrg(orgID string) bool {
	if own := fleetOrgOf(f.r); own != "" {
		return orgID == own
	}
	return orgID == "" || f.s.fleetOrgAllowed(f.r, orgID)
}

// covers reports whether every device a target text names now is in the
// scope. A text that can't be read or names no device now counts as outside.
func (f *fleetReach) covers(targets string) bool {
	if f.allowed == nil {
		return true
	}
	named, problem := f.s.resolveFleetTargets(nil, targets, fleetTargetOptions{keepCompanions: true, allowEmpty: true})
	if problem != nil {
		return false
	}
	_, outside := splitByScope(named.Devices, f.allowed)
	return len(named.Devices) > 0 && len(outside) == 0
}

func (f *fleetReach) task(t *db.FleetTask) bool { return f.inOrg(t.OrgID) && f.covers(t.Targets) }

// lastRun reports whether every device of a task's last run is in the
// scope: the runs keep the devices the task named when it started, and the
// routes of one task show their output and run them again.
func (f *fleetReach) lastRun(t *db.FleetTask) (bool, error) {
	if f.allowed == nil {
		return true, nil
	}
	runs, err := f.s.db.Fleet().ListFleetRuns(t.ID, 0)
	if err != nil {
		return false, err
	}
	for _, run := range runs {
		if !f.allowed(run.DeviceID) {
			return false, nil
		}
	}
	return true, nil
}

func (f *fleetReach) workflow(wf *db.FleetWorkflow) bool {
	return wf != nil && f.inOrg(wf.OrgID) && f.saved(wf, map[int64]bool{wf.ID: true}, fleetMaxChain)
}

func (f *fleetReach) saved(wf *db.FleetWorkflow, seen map[int64]bool, depth int) bool {
	if f.allowed == nil {
		return true
	}
	g, err := parseWorkflow(json.RawMessage(wf.Nodes), json.RawMessage(wf.Connections))
	return err == nil && f.steps(g, f.account != "" && (wf.CreatedBy == f.account || wf.UpdatedBy == f.account), seen, depth)
}

// steps reports whether every trigger of the steps names devices in the
// scope, and every workflow they start does too, depth workflows deep. mine
// says that the steps are the caller's own, whose triggers may name none.
func (f *fleetReach) steps(g *wfGraph, mine bool, seen map[int64]bool, depth int) bool {
	if f.allowed == nil {
		return true
	}
	triggers := 0
	for _, n := range g.nodes {
		if fleetStepTypes[n.Type] == "trigger" {
			triggers++
			if targets := n.Config["targets"]; !(mine && targets == "") && !f.covers(targets) {
				return false
			}
		}
		id, err := strconv.ParseInt(n.Config["workflow_id"], 10, 64)
		if n.Type != "result_chain" || err != nil || seen[id] {
			continue
		}
		seen[id] = true
		next, err := f.s.db.Fleet().GetFleetWorkflow(id)
		if err != nil || depth == 0 || !f.saved(next, seen, depth-1) {
			return false
		}
	}
	return mine || triggers > 0
}
