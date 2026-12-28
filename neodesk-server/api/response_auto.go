package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Automatic responses are the response actions a rule or a workflow
// takes by itself. Every one goes through RunAutoResponse, one gate:
//
//   - the account it runs as must exist, may sign in, hold the action's
//     permission (device.respond, device.isolate for isolate and release)
//     and see the device (its device scope) at that moment;
//   - a device that can't take the action is skipped, not failed;
//   - automatic isolation is fenced (PLAN D2): off until an
//     administrator switches it on, never for a protected host (no
//     override), always with an end (4 hours unless said, at most 24);
//   - every action is capped (W87): isolations by the fence's caps, the
//     other actions (end sessions, block, lock, message) by a second pair;
//     an entry is claimed in the log first and counted after, so a cap
//     holds across deliveries at once and across server processes;
//   - an automatic block ends like an isolation: the server lifts it;
//   - an automatic release only ends an isolation the same rule or
//     workflow set, never one a person set;
//   - a dry run records what would have happened and sends nothing, also
//     while automatic isolation is off (that is what it is for);
//   - each outcome is logged (device_response_auto) and audited with the
//     alert, the rule or workflow and the account.

// ResponseFence is the fence of automatic responses as the console keeps
// it.
type ResponseFence struct {
	// AutoIsolate lets rules and workflows isolate devices at all
	AutoIsolate bool
	// PerHour caps the automatic isolations of the installation in an
	// hour, PerOrgHour those of one organization's devices (devices in no
	// organization count together), PerSourceHour those of one rule or
	// workflow on them
	PerHour       int
	PerOrgHour    int
	PerSourceHour int
	// ActionsPerHour, ActionsPerOrgHour and ActionsPerSourceHour cap the
	// other automatic actions the same way
	ActionsPerHour       int
	ActionsPerOrgHour    int
	ActionsPerSourceHour int
}

// The fence's defaults and bounds.
const (
	FencePerOrgHourDefault           = 10
	FencePerSourceHourDefault        = 5
	FenceActionsPerOrgHourDefault    = 60
	FenceActionsPerSourceHourDefault = 20
	// The installation's cap is this many times an organization's unless it
	// is set
	FenceOrgsPerInstallation = 5
	FencePerHourMax          = 1000
	// An automatic isolation or block ends after AutoIsolateHoursDefault
	// unless the rule or step says otherwise, after AutoIsolateHoursMax at
	// the most
	AutoIsolateHoursDefault = 4
	AutoIsolateHoursMax     = 24
)

// Normalized gives a fence its defaults and bounds.
func (f ResponseFence) Normalized() ResponseFence {
	f.PerHour, f.PerOrgHour, f.PerSourceHour = FenceCaps(f.PerHour, f.PerOrgHour, f.PerSourceHour,
		FencePerOrgHourDefault, FencePerSourceHourDefault)
	f.ActionsPerHour, f.ActionsPerOrgHour, f.ActionsPerSourceHour = FenceCaps(f.ActionsPerHour, f.ActionsPerOrgHour, f.ActionsPerSourceHour,
		FenceActionsPerOrgHourDefault, FenceActionsPerSourceHourDefault)
	return f
}

// FenceCaps gives the caps of the installation, an organization and a rule
// or workflow their defaults and bounds; 0 is one that is not set. A cap of
// the installation that was saved without one per organization is the one
// per organization.
func FenceCaps(all, org, own, orgDefault, ownDefault int) (int, int, int) {
	if org < 1 {
		org, all = max(all, 0), 0
	}
	if org < 1 {
		org = orgDefault
	}
	if all < 1 {
		all = min(org, FencePerHourMax) * FenceOrgsPerInstallation
	}
	all = min(all, FencePerHourMax)
	org = min(org, all)
	if own < 1 {
		own = ownDefault
	}
	return all, org, min(own, org)
}

// AutoResponse is an action a rule or a workflow takes by itself.
type AutoResponse struct {
	DeviceID string
	Kind     string
	// Account is who the rule or workflow runs as: the account that saved
	// it last
	Account string
	// Source is "rule:<id>" or "workflow:<id>", SourceName its name
	Source     string
	SourceName string
	// Alert names the alert that started it, "" for none
	Alert  string
	DryRun bool
	// UntilHours ends an isolation or a block: 0 for the default, at most
	// 24
	UntilHours int
	// Title and Text of a message
	Title string
	Text  string
	// OrgID is the organization of the rule's Wazuh connection: the device
	// must be in it when the action is taken (W102). "" for any device
	OrgID string
	// req is the request that started the run, nil for a run nobody
	// started by hand (a schedule, an alert): a token's own permissions
	// count for its run as on save (W95)
	req *http.Request
}

// AutoResult is what became of an automatic response: Outcome is one of
// db.ResponseAuto*, Reason says why for anything but issued.
type AutoResult struct {
	Outcome  string
	Reason   string
	ActionID string
}

// The kinds a rule or workflow may take by itself.
var autoResponseKinds = map[string]bool{
	db.ResponseEndSessions: true, db.ResponseBlockSessions: true, db.ResponseLockScreen: true,
	db.ResponseMessage: true, db.ResponseIsolate: true, db.ResponseRelease: true,
}

// The groups of capped actions: isolating ones (Wazuh's active response
// is one by another name) count under the fence's caps, the others under
// the actions' caps. A release is not capped: it only undoes what the
// same rule or workflow did.
var (
	isolatingKinds = append([]string{db.ResponseIsolate}, wazuhARKinds()...)
	actionKinds    = []string{db.ResponseEndSessions, db.ResponseBlockSessions, db.ResponseLockScreen, db.ResponseMessage}
)

// AutoResponsePermission is the permission an automatic action needs.
func AutoResponsePermission(kind string) string {
	if kind == db.ResponseIsolate || kind == db.ResponseRelease {
		return auth.PermDeviceIsolate
	}
	return auth.PermDeviceRespond
}

// ResponseCapAlert is a cap of automatic actions that was hit: the
// console raises an alert about it.
type ResponseCapAlert struct {
	Source     string
	SourceName string
	DeviceID   string
	// Scope is "installation", "organization" or "source"
	Scope string
	Limit int
	Alert string
	// Group is "isolation" or "actions"
	Group string
}

type autoRuntime struct {
	fence    atomic.Pointer[func() ResponseFence]
	capAlert atomic.Pointer[func(ResponseCapAlert)]
	wazuhAR  atomic.Pointer[WazuhActiveResponse]
}

// SetResponseFence names who answers the fence (the console's setting);
// nil for nobody, which keeps automatic isolation off.
func (s *Server) SetResponseFence(fn func() ResponseFence) {
	if fn == nil {
		s.auto.fence.Store(nil)
		return
	}
	s.auto.fence.Store(&fn)
}

// SetResponseCapAlert names who raises the alert of a cap that was hit.
func (s *Server) SetResponseCapAlert(fn func(ResponseCapAlert)) {
	if fn == nil {
		s.auto.capAlert.Store(nil)
		return
	}
	s.auto.capAlert.Store(&fn)
}

// ResponseFenceNow is the fence in force.
func (s *Server) ResponseFenceNow() ResponseFence {
	if fn := s.auto.fence.Load(); fn != nil {
		return (*fn)().Normalized()
	}
	return ResponseFence{}.Normalized()
}

// autoEnd is the end of an automatic isolation or block.
func autoEnd(hours int) time.Time {
	if hours <= 0 {
		hours = AutoIsolateHoursDefault
	}
	return time.Now().Add(time.Duration(min(hours, AutoIsolateHoursMax)) * time.Hour)
}

// autoAccountProblem says why account can't take an automatic action on
// device, "" when it can: an account that is gone, disabled or has lost
// the fleet, a permission it lacks, a device outside its device scope.
func (s *Server) autoAccountProblem(r *http.Request, account, perm, device string) string {
	allowed, outside, err := s.fleetOutsideScope(account)
	if err != nil {
		return err.Error()
	}
	if allowed != nil && !allowed(device) {
		// also an account that is gone, disabled or lost the fleet
		return outside
	}
	may, err := s.fleetAccountHolds(r, account, perm)
	if err != nil {
		return "permission unknown: " + err.Error()
	}
	if !may {
		return fmt.Sprintf("%s may not take this action (%s)", account, perm)
	}
	return ""
}

// autoOrg is the organization an automatic action counts for: the one of
// the rule's connection, else the device's, "" for none.
func (s *Server) autoOrg(a AutoResponse) string {
	if a.OrgID != "" {
		return a.OrgID
	}
	return s.deviceLabelOrg(a.DeviceID)
}

// RunAutoResponse takes an automatic action on a device, or says why not.
func (s *Server) RunAutoResponse(a AutoResponse) AutoResult {
	entry := &db.ResponseAutoEntry{DeviceID: a.DeviceID, Kind: a.Kind, Source: a.Source, SourceName: a.SourceName,
		Account: a.Account, Alert: a.Alert}
	entry.OrgID = s.autoOrg(a)
	finish := func(outcome, reason string) AutoResult {
		entry.Outcome, entry.Reason = outcome, reason
		s.logAutoResponse(entry)
		return AutoResult{Outcome: outcome, Reason: reason, ActionID: entry.ActionID}
	}
	if !autoResponseKinds[a.Kind] {
		return finish(db.ResponseAutoRefused, "not an action a rule or workflow takes")
	}
	if a.Account == "" {
		return finish(db.ResponseAutoRefused, "no account to run as")
	}
	if problem := s.autoAccountProblem(a.req, a.Account, AutoResponsePermission(a.Kind), a.DeviceID); problem != "" {
		return finish(db.ResponseAutoRefused, problem)
	}
	peer, err := s.db.GetPeer(a.DeviceID)
	if err != nil || peer == nil {
		return finish(db.ResponseAutoSkipped, "no such device")
	}
	// A rule of an organization's Wazuh connection acts only on that
	// organization's devices, decided by membership now (W102)
	if a.OrgID != "" {
		orgs, err := s.deviceOrgs(a.DeviceID)
		if err != nil {
			return finish(db.ResponseAutoRefused, "the device's organizations could not be read")
		}
		if !slices.Contains(orgs, a.OrgID) {
			return finish(db.ResponseAutoSkipped, "the device is not in the organization of the rule's connection")
		}
	}
	if capability := ResponseCapabilityOf(a.Kind); capability != "" && !s.responseCapable(a.DeviceID, capability) {
		return finish(db.ResponseAutoSkipped, "capability missing: "+capability)
	}
	req := ResponseRequest{DeviceID: a.DeviceID, Kind: a.Kind, By: a.Account, Title: a.Title, Text: a.Text}
	switch a.Kind {
	case db.ResponseIsolate:
		req.Until = autoEnd(a.UntilHours)
		entry.Until = req.Until.UTC().Format(time.RFC3339)
		// No override for an automatic run
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		reasons := s.protectedReasons(ctx, peer)
		cancel()
		if len(reasons) > 0 {
			return finish(db.ResponseAutoRefused, "protected host: "+strings.Join(reasons, ", "))
		}
		if !a.DryRun && !s.ResponseFenceNow().AutoIsolate {
			return finish(db.ResponseAutoRefused, "automatic isolation is switched off on this server")
		}
	case db.ResponseBlockSessions:
		// The server lifts an automatic block at its end (liftAutoStates)
		entry.Until = autoEnd(a.UntilHours).UTC().Format(time.RFC3339)
	case db.ResponseRelease:
		if why := s.notOwnIsolation(a); why != "" {
			return finish(db.ResponseAutoSkipped, why)
		}
	}
	if a.DryRun {
		return finish(db.ResponseAutoDryRun, "")
	}
	if capped := s.claimUnderCap(a, entry); capped != nil {
		return *capped
	}
	action, err := s.IssueResponse(req)
	if err != nil {
		var capErr *ResponseCapabilityError
		var invalid *ResponseInvalidError
		switch {
		case errors.As(err, &capErr):
			return finish(db.ResponseAutoSkipped, "capability missing: "+capErr.Capability)
		case errors.Is(err, ErrResponseNoChange):
			return finish(db.ResponseAutoSkipped, "the device is already in that state")
		case errors.As(err, &invalid):
			return finish(db.ResponseAutoRefused, "invalid "+invalid.Field+": "+invalid.Reason)
		case errors.Is(err, ErrResponseTooMany):
			return finish(db.ResponseAutoRefused, "too many open actions on the device")
		case errors.Is(err, ErrResponseServerAddress):
			return finish(db.ResponseAutoRefused, "the server's public address is not known")
		}
		return finish(db.ResponseAutoRefused, err.Error())
	}
	entry.ActionID = action.ActionID
	res := finish(db.ResponseAutoIssued, "")
	s.publishResponse("requested", a.DeviceID, a.Kind, action.ActionID, action.Status, action.Code)
	return res
}

// notOwnIsolation says why an automatic release doesn't end the device's
// isolation, "" when it may: only an isolation the same rule or workflow
// set is ended, never one a person or another rule set.
func (s *Server) notOwnIsolation(a AutoResponse) string {
	st, err := s.db.Response().GetResponseState(a.DeviceID)
	if err != nil {
		return "the device's state can't be read: " + err.Error()
	}
	if st == nil || !st.Isolated {
		return "the device is not isolated"
	}
	set, err := s.db.Response().GetResponseAutoByAction(st.IsolateActionID)
	if err != nil {
		return "the isolation's origin can't be read: " + err.Error()
	}
	if set == nil || set.Source != a.Source {
		return "the isolation was not set by this rule or workflow"
	}
	return ""
}

// capGroup is the group an action is capped in, with the caps in force.
func (s *Server) capGroup(kind string) (kinds []string, all, org, own int, group string) {
	f := s.ResponseFenceNow()
	if slices.Contains(isolatingKinds, kind) {
		return isolatingKinds, f.PerHour, f.PerOrgHour, f.PerSourceHour, "isolation"
	}
	if slices.Contains(actionKinds, kind) {
		return actionKinds, f.ActionsPerHour, f.ActionsPerOrgHour, f.ActionsPerSourceHour, "actions"
	}
	return nil, 0, 0, 0, ""
}

// claimUnderCap writes the entry as claimed and counts it with those
// claimed or issued before it, in the database: the caps hold across
// deliveries at once and across server processes. Over a cap the entry
// becomes capped (and the first cap hit of the hour per source and
// organization raises an alert); nil when the action may go ahead.
func (s *Server) claimUnderCap(a AutoResponse, entry *db.ResponseAutoEntry) *AutoResult {
	kinds, all, org, own, group := s.capGroup(a.Kind)
	if kinds == nil {
		return nil
	}
	store := s.db.Response()
	entry.Outcome = db.ResponseAutoClaimed
	if err := store.AddResponseAuto(entry); err != nil {
		entry.ID = 0
		res := AutoResult{Outcome: db.ResponseAutoRefused, Reason: "the cap can't be counted: " + err.Error()}
		entry.Outcome, entry.Reason = res.Outcome, res.Reason
		s.logAutoResponse(entry)
		return &res
	}
	since := time.Now().Add(-time.Hour)
	counted := []string{db.ResponseAutoIssued, db.ResponseAutoClaimed}
	installation, err1 := store.CountResponseAutoGroup(kinds, counted, "", since, entry.ID)
	source, err2 := store.CountResponseAutoOrg(kinds, counted, a.Source, entry.OrgID, since, entry.ID)
	organization, err3 := store.CountResponseAutoOrg(kinds, counted, "", entry.OrgID, since, entry.ID)
	scope, limit := "", 0
	switch {
	case err1 != nil || err2 != nil || err3 != nil:
		entry.Outcome, entry.Reason = db.ResponseAutoRefused, "the cap can't be counted"
		s.logAutoResponse(entry)
		return &AutoResult{Outcome: entry.Outcome, Reason: entry.Reason}
	case installation > all:
		scope, limit = "installation", all
	case source > own:
		scope, limit = "source", own
	case organization > org:
		scope, limit = "organization", org
	default:
		return nil
	}
	before, _ := store.CountResponseAutoOrg(kinds, []string{db.ResponseAutoCapped}, a.Source, entry.OrgID, since, 0)
	what := map[string]string{"isolation": "isolated", "actions": "took"}[group]
	unit := map[string]string{"isolation": "devices", "actions": "actions"}[group]
	entry.Outcome = db.ResponseAutoCapped
	switch scope {
	case "installation":
		entry.Reason = fmt.Sprintf("rules and workflows %s %d %s within the hour, the installation's cap", what, limit, unit)
	case "organization":
		entry.Reason = fmt.Sprintf("rules and workflows %s %d %s of the organization within the hour, its cap", what, limit, unit)
	default:
		entry.Reason = fmt.Sprintf("%s %s %d %s within the hour, its cap", a.SourceName, what, limit, unit)
	}
	s.logAutoResponse(entry)
	if before == 0 {
		if fn := s.auto.capAlert.Load(); fn != nil {
			(*fn)(ResponseCapAlert{Source: a.Source, SourceName: a.SourceName, DeviceID: a.DeviceID, Scope: scope, Limit: limit,
				Alert: a.Alert, Group: group})
		}
	}
	return &AutoResult{Outcome: db.ResponseAutoCapped, Reason: entry.Reason}
}

// liftAutoStates ends the automatic blocks whose end passed, when the
// block in force is still the one the rule or workflow set.
func (s *Server) liftAutoStates(now time.Time) {
	store := s.db.Response()
	ended, err := store.ListResponseAutoEnded(db.ResponseBlockSessions, now, 200)
	if err != nil {
		return
	}
	for _, e := range ended {
		st, err := store.GetResponseState(e.DeviceID)
		if err != nil {
			continue
		}
		if st != nil && st.Blocked && st.BlockActionID == e.ActionID {
			if _, err := s.IssueResponse(ResponseRequest{DeviceID: e.DeviceID, Kind: db.ResponseAllowSessions, By: "system"}); err != nil &&
				!errors.Is(err, ErrResponseNoChange) {
				log.Printf("[response] lifting the automatic block of %s: %v", e.DeviceID, err)
				continue
			}
			s.responseAudit(ResponseAuditEvent{Actor: "", DeviceID: e.DeviceID, Action: "device_response_requested",
				Details: auditLine("Automatic block on "+e.DeviceID+" ended at its end", "action="+db.ResponseAllowSessions,
					"automatic="+e.Source, "block_action_id="+e.ActionID)})
		}
		e.Outcome = db.ResponseAutoLifted
		_ = store.UpdateResponseAuto(e)
	}
}

// logAutoResponse writes the log line and the audit entry of an outcome.
func (s *Server) logAutoResponse(e *db.ResponseAutoEntry) {
	var err error
	if e.ID != 0 {
		err = s.db.Response().UpdateResponseAuto(e)
	} else {
		err = s.db.Response().AddResponseAuto(e)
	}
	if err != nil {
		log.Printf("[response] the log of automatic responses: %v", err)
	}
	fields := []string{"action=" + e.Kind, "status=" + e.Outcome, "automatic=" + e.Source, "as=" + e.Account}
	if e.SourceName != "" {
		fields = append(fields, "by="+strconv.Quote(e.SourceName))
	}
	if e.Alert != "" {
		fields = append(fields, "alert="+strconv.Quote(e.Alert))
	}
	if e.ActionID != "" {
		fields = append(fields, "action_id="+e.ActionID)
	}
	if e.Until != "" {
		fields = append(fields, "until="+e.Until)
	}
	if e.Reason != "" {
		fields = append(fields, "reason="+strconv.Quote(e.Reason))
	}
	what := map[string]string{
		db.ResponseAutoIssued: "requested", db.ResponseAutoRefused: "refused", db.ResponseAutoSkipped: "skipped",
		db.ResponseAutoDryRun: "recorded as a dry run", db.ResponseAutoCapped: "stopped by its cap",
	}[e.Outcome]
	text := "Automatic response action " + e.Kind + " on " + e.DeviceID + " " + what
	switch e.Outcome {
	case db.ResponseAutoDryRun:
		s.responseAudit(ResponseAuditEvent{Actor: e.Account, DeviceID: e.DeviceID, Action: "device_response_dry_run",
			Details: auditLine(text, fields...)})
	case db.ResponseAutoCapped:
		s.responseAudit(ResponseAuditEvent{Actor: e.Account, DeviceID: e.DeviceID, Action: "device_response_capped",
			Details: auditLine(text, fields...)})
	default:
		s.responseAudit(ResponseAuditEvent{Actor: e.Account, DeviceID: e.DeviceID, Action: "device_response_requested",
			Details: auditLine(text, fields...)})
	}
}

// WazuhActiveResponse runs a stock command of Wazuh's active response on
// the device's linked agent (the console's Wazuh service); an error says
// why not. skipped is true when the device can't take it (no linked
// agent, a manager without the API), not a failure.
type WazuhActiveResponse func(ctx context.Context, deviceID, command string, fields map[string]string) (skipped bool, err error)

// SetWazuhActiveResponse names who runs Wazuh's active response for the
// workflows' step; nil for nobody, which skips the step.
func (s *Server) SetWazuhActiveResponse(fn WazuhActiveResponse) {
	if fn == nil {
		s.auto.wazuhAR.Store(nil)
		return
	}
	s.auto.wazuhAR.Store(&fn)
}

// The stock commands of Wazuh's active response (the console offers no
// others). Wazuh doesn't end a command NeoDesk sends: the manager's API
// sends it as "!<executable>", which the agent runs with "add" and never
// with "delete" (seen on 4.14.11), and the API has no way to send a
// "delete". Only a command that changes no state may run by itself.
var (
	WazuhARStock   = []string{"disable-account", "firewall-drop", "host-deny", "netsh", "restart-wazuh", "route-null", "win_route-null"}
	wazuhAROneShot = map[string]bool{"restart-wazuh": true}
)

// WazuhARRunsByItself reports whether a rule or workflow may run a stock
// command by itself: only one that leaves nothing to end.
func WazuhARRunsByItself(command string) bool { return wazuhAROneShot[command] }

func wazuhARKinds() []string {
	out := make([]string, 0, len(WazuhARStock))
	for _, c := range WazuhARStock {
		out = append(out, wazuhARKind+":"+c)
	}
	return out
}

// RunAutoWazuhAR runs Wazuh's active response by a workflow, through the
// gate of automatic isolation (W87): the account's permission
// (device.isolate) and device scope at every run, automatic isolation
// switched on, never a protected host, counted with the isolations under
// the fence's caps, and only a command that leaves nothing to end. A
// dry run sends nothing; every outcome is logged and audited.
func (s *Server) RunAutoWazuhAR(a AutoResponse, command string, fields map[string]string) AutoResult {
	a.Kind = wazuhARKind + ":" + command
	entry := &db.ResponseAutoEntry{DeviceID: a.DeviceID, Kind: a.Kind, Source: a.Source, SourceName: a.SourceName,
		Account: a.Account, Alert: a.Alert}
	entry.OrgID = s.autoOrg(a)
	finish := func(outcome, reason string) AutoResult {
		entry.Outcome, entry.Reason = outcome, reason
		var err error
		if entry.ID != 0 {
			err = s.db.Response().UpdateResponseAuto(entry)
		} else {
			err = s.db.Response().AddResponseAuto(entry)
		}
		if err != nil {
			log.Printf("[response] the log of automatic responses: %v", err)
		}
		fields := []string{"command=" + command, "status=" + outcome, "automatic=" + a.Source, "as=" + a.Account}
		if a.Alert != "" {
			fields = append(fields, "alert="+strconv.Quote(a.Alert))
		}
		if reason != "" {
			fields = append(fields, "reason="+strconv.Quote(reason))
		}
		if outcome == db.ResponseAutoDryRun {
			s.responseAudit(ResponseAuditEvent{Actor: a.Account, DeviceID: a.DeviceID, Action: "device_response_dry_run",
				Details: auditLine("Wazuh active response "+command+" on "+a.DeviceID+" recorded as a dry run", fields...)})
		} else {
			s.responseAudit(ResponseAuditEvent{Actor: a.Account, DeviceID: a.DeviceID, Action: "wazuh_active_response_requested",
				Details: auditLine("Wazuh active response "+command+" on "+a.DeviceID+" by a workflow: "+outcome, fields...)})
		}
		return AutoResult{Outcome: outcome, Reason: reason}
	}
	if !slices.Contains(WazuhARStock, command) {
		return finish(db.ResponseAutoRefused, "not a stock command of Wazuh's active response")
	}
	if !wazuhAROneShot[command] {
		return finish(db.ResponseAutoRefused, "Wazuh doesn't end "+command+" when NeoDesk sends it: a rule or workflow takes no action that doesn't end")
	}
	if problem := s.autoAccountProblem(a.req, a.Account, auth.PermDeviceIsolate, a.DeviceID); problem != "" {
		return finish(db.ResponseAutoRefused, problem)
	}
	peer, err := s.db.GetPeer(a.DeviceID)
	if err != nil || peer == nil {
		return finish(db.ResponseAutoSkipped, "no such device")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	reasons := s.protectedReasons(ctx, peer)
	cancel()
	if len(reasons) > 0 {
		return finish(db.ResponseAutoRefused, "protected host: "+strings.Join(reasons, ", "))
	}
	fn := s.auto.wazuhAR.Load()
	if fn == nil {
		return finish(db.ResponseAutoSkipped, "this server reads no Wazuh")
	}
	if a.DryRun {
		return finish(db.ResponseAutoDryRun, "")
	}
	if !s.ResponseFenceNow().AutoIsolate {
		return finish(db.ResponseAutoRefused, "automatic isolation is switched off on this server")
	}
	if capped := s.claimUnderCap(a, entry); capped != nil {
		return *capped
	}
	ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	skipped, err := (*fn)(ctx, a.DeviceID, command, fields)
	switch {
	case skipped:
		reason := "the device can't run it"
		if err != nil {
			reason = err.Error()
		}
		return finish(db.ResponseAutoSkipped, reason)
	case err != nil:
		return finish(db.ResponseAutoRefused, err.Error())
	}
	return finish(db.ResponseAutoIssued, "")
}
