package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// The routes of the response actions (docs/device-response.md). A block
// of new sessions stops every interactive way onto the device the server
// takes part in: punch hole, relay and LAN exchange (signal), the agent
// tools over the management channel, CDAP and Mesh sessions (unblocked);
// it leaves fleet tasks, scripts, exec and the response actions open.
//
//	GET  /api/peers/{id}/response  what the device can do, its state and
//	                               its recent actions (device.view)
//	POST /api/peers/{id}/response  take one action (device.view to reach it, every refusal audited): device.respond, or
//	                               device.isolate for isolate and release

// responseRouteActions are the actions the POST route takes, by their
// name in the body.
var responseRouteActions = map[string]string{
	"end_sessions": db.ResponseEndSessions, "lock_screen": db.ResponseLockScreen, "message": db.ResponseMessage,
	"block_sessions": db.ResponseBlockSessions, "allow_sessions": db.ResponseAllowSessions,
	"isolate": db.ResponseIsolate, "release": db.ResponseRelease,
}

// ResponseGuard names the hosts no device may be isolated as without an
// explicit override: the console's Wazuh service gives its managers.
type ResponseGuard interface {
	// ProtectedHosts are host names or addresses, each with its reason
	// ("wazuh_manager")
	ProtectedHosts(ctx context.Context) map[string]string
}

type responseGuardHolder struct{ g ResponseGuard }

// SetResponseGuard names who knows the Wazuh managers; nil for none.
func (s *Server) SetResponseGuard(g ResponseGuard) {
	if g == nil {
		s.response.guard.Store(nil)
		return
	}
	s.response.guard.Store(&responseGuardHolder{g: g})
}

func (s *Server) responseGuard() ResponseGuard {
	if h := s.response.guard.Load(); h != nil {
		return h.g
	}
	return nil
}

// protectedReasons says why isolating the device would cut off NeoDesk or
// Wazuh itself: "neodesk_server" when it is this server's host,
// "wazuh_manager" when it is a connected Wazuh manager's host.
func (s *Server) protectedReasons(ctx context.Context, peer *db.Peer) []string {
	var reasons []string
	ip := peerAddress(peer.IP)
	if host, err := os.Hostname(); err == nil && sameHostName(host, peer.Hostname) {
		reasons = append(reasons, "neodesk_server")
	} else if ip != nil && (ip.IsLoopback() || localAddress(ip)) {
		reasons = append(reasons, "neodesk_server")
	}
	if g := s.responseGuard(); g != nil {
		resolveCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		for host, reason := range g.ProtectedHosts(resolveCtx) {
			if slices.Contains(reasons, reason) {
				continue
			}
			if sameHostName(host, peer.Hostname) {
				reasons = append(reasons, reason)
				continue
			}
			if ip == nil {
				continue
			}
			addrs, err := net.DefaultResolver.LookupIP(resolveCtx, "ip", host)
			if err != nil {
				continue
			}
			for _, a := range addrs {
				if a.Equal(ip) {
					reasons = append(reasons, reason)
					break
				}
			}
		}
	}
	slices.Sort(reasons)
	return reasons
}

// peerAddress is the address of a device's last contact, without a port.
func peerAddress(v string) net.IP {
	v = strings.TrimSpace(v)
	if host, _, err := net.SplitHostPort(v); err == nil {
		v = host
	}
	return net.ParseIP(strings.Trim(v, "[]"))
}

// localAddress reports whether ip is an address of this host.
func localAddress(ip net.IP) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// sameHostName compares two host names by their first label, without
// case; an address or an empty name matches nothing.
func sameHostName(a, b string) bool {
	first := func(h string) string {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || net.ParseIP(h) != nil {
			return ""
		}
		label, _, _ := strings.Cut(h, ".")
		return label
	}
	fa, fb := first(a), first(b)
	return fa != "" && fa == fb
}

// responseCapabilities says what the device can do, for the console.
func (s *Server) responseCapabilities(deviceID string) map[string]any {
	has := func(c string) bool { return s.responseCapable(deviceID, c) }
	endSessions, block := "legacy", "server_only"
	if has(CapResponseEndSessions) {
		endSessions = "typed"
	}
	if has(CapResponseBlockSessions) {
		block = "device"
	}
	return map[string]any{"end_sessions": endSessions, "lock_screen": has(CapResponseLockScreen),
		"message": has(CapResponseMessage), "block_sessions": block, "isolate": has(CapResponseIsolate),
		"nudge": has(CapHeartbeatNudge)}
}

// reportedBefore reports whether a report that came in at reportAt is
// older than since (both stored times); true when either can't be read.
func reportedBefore(reportAt, since string) bool {
	at, err := time.Parse(time.RFC3339Nano, reportAt)
	from, ferr := time.Parse(time.RFC3339Nano, since)
	// The report's time has milliseconds (httpx.ISOTime), the state's more: a
	// report within the same millisecond isn't from before it
	return err != nil || ferr != nil || at.Before(from.Truncate(time.Millisecond))
}

// isolationView is how the console shows an isolation: "isolated" once
// the device confirmed it, "pending" before, "may_have_rolled_back" when
// the device never confirmed it and hasn't been heard of for the roll-back
// window, "none" without one.
func isolationView(st *db.ResponseState, now time.Time) string {
	if st == nil || !st.Isolated {
		return "none"
	}
	var rep responseReport
	_ = json.Unmarshal([]byte(st.Report), &rep)
	if rep.Revision >= st.Revision && rep.Isolated {
		return "isolated"
	}
	// A confirmed isolation stays confirmed: a report after the isolation
	// was set that says it is in force and confirmed counts, also while a
	// newer revision (a block, a new list) is on its way to the device
	if rep.Isolated && rep.Confirmed && !reportedBefore(st.ReportAt, st.IsolatedSince) {
		return "isolated"
	}
	// An isolation taken from the device's report sits one revision above
	// it; the device's confirmation of it counts
	if st.IsolatedBy == ResponseFoundOnDevice && rep.Isolated && rep.Confirmed && rep.Revision == st.Revision-1 {
		return "isolated"
	}
	since, err := time.Parse(time.RFC3339Nano, st.IsolatedSince)
	heard, herr := time.Parse(time.RFC3339Nano, st.ReportAt)
	if herr != nil || heard.Before(since) {
		heard = since
	}
	if err == nil && now.Sub(heard) > ResponseRollbackWindow {
		return "may_have_rolled_back"
	}
	return "pending"
}

// unblocked refuses the interactive routes of a device whose new sessions
// an administrator blocked (docs/device-response.md 5.1): CDAP, Mesh and
// the agent tools over the management channel. Fleet tasks, exec and the
// response actions stay open, so a blocked device can be repaired.
func (s *Server) unblocked(param string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.refuseBlocked(w, strings.TrimSpace(r.PathValue(param))) {
			return
		}
		handler(w, r)
	}
}

// refuseBlocked answers 409 sessions_blocked for a device whose new
// sessions are blocked, 409 device_not_verified for one its organization
// refuses until it proved its chip (attestation_policy.go), and a server
// error when its state can't be read; it reports whether it answered.
func (s *Server) refuseBlocked(w http.ResponseWriter, deviceID string) bool {
	st, err := s.db.Response().GetResponseState(deviceID)
	if err != nil {
		writeInternalError(w, err, "response state")
		return true
	}
	if st != nil && st.Blocked {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "sessions_blocked",
			"message": "New sessions to this computer are blocked by its administrator"})
		return true
	}
	return s.refuseUnverified(w, deviceID)
}

// blockOnDevice says whether the device enforces the server's block too:
// "server_only" for a device that can't, "no" when its report of the
// current revision says it doesn't (released it itself), "yes" when it
// says it does, "unknown" before it reported, "" without a block.
func blockOnDevice(st *db.ResponseState, takes bool) string {
	if st == nil || !st.Blocked {
		return ""
	}
	if !takes {
		return "server_only"
	}
	var rep responseReport
	if json.Unmarshal([]byte(st.Report), &rep) != nil || rep.Revision < st.Revision-1 {
		return "unknown"
	}
	if rep.Blocked {
		return "yes"
	}
	if rep.ReleasedBy != "" || rep.Revision >= st.Revision {
		return "no"
	}
	return "unknown"
}

// responseActionView is one action as the routes answer it; orgID is the
// device's organization now: who asked for an action made while it was in
// another one is not shown.
func responseActionView(a *db.ResponseAction, orgs []string) map[string]any {
	by := a.CreatedBy
	// Who acted while the device was in another organization isn't shown
	if !inOrgs(orgs, a.OrgID) {
		by = ""
	}
	result := json.RawMessage(a.Result)
	if !json.Valid(result) {
		result = json.RawMessage(`{}`)
	}
	return map[string]any{"action_id": a.ActionID, "action": a.Kind, "status": a.Status, "code": a.Code,
		"message": a.Message, "result": result, "revision": a.Revision, "requested_by": by,
		"requested_at": timeOrNull(a.CreatedAt), "expires_at": timeOrNull(a.ExpiresAt), "shown_at": timeOrNull(a.ShownAt),
		"finished_at": timeOrNull(a.FinishedAt), "override": a.Override}
}

// timeOrNull is a stored time for an answer, in the API's form
// (milliseconds, UTC): null when there is none.
func timeOrNull(at string) any {
	if at == "" {
		return nil
	}
	return wireStoredTime(at)
}

// handleGetPeerResponse answers what the device can do, its state, what
// an isolation leaves open, and its recent actions.
func (s *Server) handleGetPeerResponse(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.deviceInScope(w, r, id) {
		return
	}
	peer, err := s.db.GetPeer(id)
	if err != nil || peer == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "device_not_found"})
		return
	}
	store := s.db.Response()
	st, err := store.GetResponseState(id)
	if err != nil {
		writeInternalError(w, err, "GetResponseState")
		return
	}
	actions, err := store.ListResponseActions(id, 20)
	if err != nil {
		writeInternalError(w, err, "ListResponseActions")
		return
	}
	// Every action that can still be withdrawn is in the view, also one
	// older than the newest twenty: the console reads its kind here to
	// know which permission withdrawing it needs
	open, err := store.ListOpenResponseActions(id)
	if err != nil {
		writeInternalError(w, err, "ListOpenResponseActions")
		return
	}
	listed := make(map[string]bool, len(actions))
	for _, a := range actions {
		listed[a.ActionID] = true
	}
	for i := len(open) - 1; i >= 0; i-- {
		if !listed[open[i].ActionID] {
			actions = append(actions, open[i])
		}
	}
	state := map[string]any{"revision": int64(0), "blocked": false, "blocked_since": nil, "blocked_by": "",
		"isolated": false, "isolated_since": nil, "isolated_until": nil, "isolated_by": "",
		"isolation": isolationView(st, time.Now()), "report": nil, "report_at": nil}
	if st != nil {
		state["revision"], state["blocked"], state["blocked_since"], state["blocked_by"] = st.Revision, st.Blocked, timeOrNull(st.BlockedSince), st.BlockedBy
		state["isolated"], state["isolated_since"], state["isolated_until"], state["isolated_by"] = st.Isolated, timeOrNull(st.IsolatedSince), timeOrNull(st.IsolatedUntil), st.IsolatedBy
		if json.Valid([]byte(st.Report)) && st.Report != "" {
			state["report"] = json.RawMessage(st.Report)
		}
		state["report_at"] = timeOrNull(st.ReportAt)
		state["block_on_device"] = blockOnDevice(st, s.responseCapabilities(id)["block_sessions"] == "device")
	}
	orgs, err := s.db.DeviceOrgIDs(id)
	if err != nil {
		writeInternalError(w, err, "DeviceMembershipsOf")
		return
	}
	list := make([]map[string]any, 0, len(actions))
	for _, a := range actions {
		list = append(list, responseActionView(a, orgs))
	}
	// A state set before the device joined its organizations (in another
	// one, or in none) says so, and not who set it (W102)
	state["set_before_join"] = false
	if st != nil && (st.Blocked || st.Isolated) && !inOrgs(orgs, st.OrgID) {
		state["blocked_by"], state["isolated_by"], state["set_before_join"] = "", "", true
	}
	// What an isolation leaves open, for the confirmation: the list the
	// device would get, as this request reached the server
	allow, allowVersion, err := s.responseAllowList(id)
	if allow == nil || err != nil {
		allow, allowVersion = []allowEntry{}, ""
	}
	protected := s.protectedReasons(r.Context(), peer)
	if protected == nil {
		protected = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"device_id": id, "capabilities": s.responseCapabilities(id),
		"state": state, "allow": allow, "allow_version": allowVersion, "protected": protected, "actions": list,
		"rollback_minutes": int(ResponseRollbackWindow / time.Minute)})
}

// handlePostPeerResponse takes one action on the device.
func (s *Server) handlePostPeerResponse(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.deviceInScope(w, r, id) {
		return
	}
	var body struct {
		Action          string `json:"action"`
		Title           string `json:"title"`
		Text            string `json:"text"`
		WaitSeconds     int    `json:"wait_seconds"`
		DurationMinutes int    `json:"duration_minutes"`
		Override        bool   `json:"override_protected"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	kind, ok := responseRouteActions[body.Action]
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_action"})
		return
	}
	perm := auth.PermDeviceRespond
	if kind == db.ResponseIsolate || kind == db.ResponseRelease {
		perm = auth.PermDeviceIsolate
	}
	if !s.permitted(w, r, perm) {
		s.auditRefused(r, id, kind, "permission")
		return
	}
	peer, err := s.db.GetPeer(id)
	if err != nil || peer == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "device_not_found"})
		return
	}
	var protected []string
	req := ResponseRequest{DeviceID: id, Kind: kind, By: s.eventActor(r), Title: body.Title, Text: body.Text,
		WaitSeconds: body.WaitSeconds, Override: body.Override && kind == db.ResponseIsolate}
	if body.DurationMinutes != 0 {
		if kind != db.ResponseIsolate || body.DurationMinutes < 5 || body.DurationMinutes > 30*24*60 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_duration", "field": "duration_minutes"})
			return
		}
		req.Until = time.Now().Add(time.Duration(body.DurationMinutes) * time.Minute)
	}
	// NeoDesk's own host and a Wazuh manager's are isolated only on purpose
	if kind == db.ResponseIsolate {
		reasons := s.protectedReasons(r.Context(), peer)
		if len(reasons) > 0 && !body.Override {
			s.auditRefused(r, id, kind, "protected_host")
			writeJSON(w, http.StatusConflict, map[string]any{"error": "protected_host", "reasons": reasons})
			return
		}
		// The override counts only where there is something to override
		req.Override = len(reasons) > 0
		protected = reasons
	}
	action, err := s.IssueResponse(req)
	var capErr *ResponseCapabilityError
	var invalid *ResponseInvalidError
	if err != nil {
		reason := "failed"
		switch {
		case errors.As(err, &capErr):
			reason = "capability_missing"
		case errors.As(err, &invalid):
			reason = "invalid_" + invalid.Field
		case errors.Is(err, ErrResponseNoChange):
			reason = "no_change"
		case errors.Is(err, ErrResponseTooMany):
			reason = "too_many_open"
		case errors.Is(err, ErrResponseServerAddress):
			reason = "server_address_unknown"
		case errors.Is(err, ErrResponseNoKey):
			reason = "device_key_missing"
		}
		s.auditRefused(r, id, kind, reason)
	}
	switch {
	case errors.Is(err, ErrResponseTooMany):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "too_many_open"})
		return
	case errors.Is(err, ErrResponseServerAddress):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "server_address_unknown"})
		return
	case errors.As(err, &capErr):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "capability_missing", "capability": capErr.Capability})
		return
	case errors.As(err, &invalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_" + invalid.Field, "field": invalid.Field})
		return
	case errors.Is(err, ErrResponseNoChange):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "no_change"})
		return
	case errors.Is(err, ErrResponseNoKey):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "device_key_missing"})
		return
	case errors.Is(err, ErrResponseDevice):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "device_not_found"})
		return
	case err != nil:
		writeInternalError(w, err, "IssueResponse")
		return
	}
	fields := []string{"action=" + kind, "action_id=" + action.ActionID, "status=" + action.Status}
	if action.Revision > 0 {
		fields = append(fields, "revision="+strconv.FormatInt(action.Revision, 10))
	}
	if !req.Until.IsZero() {
		fields = append(fields, "until="+req.Until.UTC().Format(time.RFC3339))
	}
	if action.Override {
		fields = append(fields, "override_protected="+strings.Join(protected, ","))
	}
	s.responseAudit(ResponseAuditEvent{Actor: actorFromCtx(r), DeviceID: id, Action: "device_response_requested",
		Details: auditLine("Response action "+kind+" on "+id+" requested", fields...), IP: s.remoteIP(r)})
	s.publishResponse("requested", id, kind, action.ActionID, action.Status, action.Code)
	orgs, _ := s.db.DeviceOrgIDs(action.DeviceID)
	writeJSON(w, http.StatusAccepted, map[string]any{"action": responseActionView(action, orgs),
		"capabilities": s.responseCapabilities(id)})
}

// ResponseAuditEvent is an audit entry of a response action for the
// console's audit log.
type ResponseAuditEvent struct {
	Actor    string
	DeviceID string
	Action   string
	Details  string
	IP       string
}

// SetResponseAudit names where the audit entries of response actions go
// (the console's audit log, about the device); nil for nowhere.
func (s *Server) SetResponseAudit(fn func(ResponseAuditEvent)) {
	if fn == nil {
		s.response.audit.Store(nil)
		return
	}
	s.response.audit.Store(&fn)
}

func (s *Server) responseAudit(e ResponseAuditEvent) {
	if fn := s.response.audit.Load(); fn != nil {
		(*fn)(e)
	}
}

// handleCancelPeerResponse withdraws an open one-shot action before its
// device took it: POST /api/peers/{id}/response/{actionId}/cancel. A block
// or an isolation is lifted with its opposite action instead.
func (s *Server) handleCancelPeerResponse(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.deviceInScope(w, r, id) {
		return
	}
	a, err := s.db.Response().GetResponseAction(r.PathValue("actionId"))
	if err != nil {
		writeInternalError(w, err, "GetResponseAction")
		return
	}
	if a == nil || a.DeviceID != id {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "action_not_found"})
		return
	}
	perm := auth.PermDeviceRespond
	if a.Kind == db.ResponseIsolate || a.Kind == db.ResponseRelease {
		perm = auth.PermDeviceIsolate
	}
	if !s.permitted(w, r, perm) {
		s.auditRefused(r, id, "cancel", "permission")
		return
	}
	if a.Revision > 0 {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not_cancellable"})
		return
	}
	if !db.ResponseOpen(a.Status) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not_open"})
		return
	}
	if !s.withdrawResponse(a, "cancelled") {
		// It ended since it was read above, or the database refused
		now, err := s.db.Response().GetResponseAction(a.ActionID)
		if err == nil && now != nil && db.ResponseOpen(now.Status) {
			err = errors.New("the action could not be withdrawn and is still open")
		}
		if err != nil {
			writeInternalError(w, err, "cancel response action")
			return
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not_open"})
		return
	}
	s.responseAudit(ResponseAuditEvent{Actor: actorFromCtx(r), DeviceID: id, Action: "device_response_requested",
		Details: auditLine("Response action "+a.Kind+" on "+id+" cancelled", "action=cancel", "cancels="+a.Kind,
			"action_id="+a.ActionID, "status="+db.ResponseDone), IP: s.remoteIP(r)})
	orgs, _ := s.db.DeviceOrgIDs(id)
	writeJSON(w, http.StatusOK, map[string]any{"action": responseActionView(a, orgs)})
}

// auditResponseEnded writes the audit entry of an action that ended. A
// result that isn't known has the status not_known there, as the console
// says it.
func (s *Server) auditResponseEnded(action *db.ResponseAction) {
	status, ended := action.Status, "ended "+action.Status
	if action.ResultNotKnown() {
		status, ended = "not_known", "ended, result not known"
	}
	fields := []string{"action=" + action.Kind, "action_id=" + action.ActionID, "status=" + status}
	if action.Code != "" {
		fields = append(fields, "code="+action.Code)
	}
	if action.Revision > 0 {
		fields = append(fields, "revision="+strconv.FormatInt(action.Revision, 10))
	}
	s.responseEndAudit(ResponseEndEvent{DeviceID: action.DeviceID, Action: "device_response_finished",
		Details: auditLine("Response action "+action.Kind+" on "+action.DeviceID+" "+ended, fields...)})
	s.publishResponse("finished", action.DeviceID, action.Kind, action.ActionID, action.Status, action.Code)
}

// auditResponseReleased writes the audit entry of a block or isolation
// that ended without a person: by the device (reason as released_by) or at
// its set time.
func (s *Server) auditResponseReleased(deviceID, part, reason string, revision int64) {
	release := db.ResponseRelease
	if part == db.ResponseBlockSessions {
		release = db.ResponseAllowSessions
	}
	s.responseEndAudit(ResponseEndEvent{DeviceID: deviceID, Action: "device_response_finished",
		Details: auditLine("Response action "+release+" on "+deviceID+" ended done", "action="+release,
			"status="+db.ResponseDone, "released_by="+reason, "revision="+strconv.FormatInt(revision, 10))})
	s.publishResponse("finished", deviceID, release, "", db.ResponseDone, reason)
}

// responseDeviceGone writes the end entries of what a hard delete is about
// to remove: every open action withdrawn, and the block and isolation
// ended.
func (s *Server) responseDeviceGone(deviceID string) {
	store := s.db.Response()
	if open, err := store.ListOpenResponseActions(deviceID); err == nil {
		for _, a := range open {
			s.withdrawResponse(a, "device_deleted")
		}
	}
	st, err := store.GetResponseState(deviceID)
	if err != nil || st == nil {
		return
	}
	if st.Blocked {
		s.auditResponseReleased(deviceID, db.ResponseBlockSessions, "device_deleted", st.Revision)
	}
	if st.Isolated {
		s.auditResponseReleased(deviceID, db.ResponseIsolate, "device_deleted", st.Revision)
	}
}

// auditResponseAdopted writes the audit entry of a state the server took
// from the device's report (adoptReportedState).
func (s *Server) auditResponseAdopted(deviceID string, st *db.ResponseState) {
	s.responseEndAudit(ResponseEndEvent{DeviceID: deviceID, Action: "device_response_finished",
		Details: auditLine("Response state of "+deviceID+" found on the device", "action=found_on_device",
			"blocked="+strconv.FormatBool(st.Blocked), "isolated="+strconv.FormatBool(st.Isolated),
			"revision="+strconv.FormatInt(st.Revision, 10))})
	s.publishResponse("found", deviceID, "found_on_device", "", db.ResponseDone, "")
}

// auditRefused writes the audit entry of a request the server refused,
// with why.
func (s *Server) auditRefused(r *http.Request, deviceID, kind, reason string) {
	s.responseAudit(ResponseAuditEvent{Actor: actorFromCtx(r), DeviceID: deviceID, Action: "device_response_requested",
		Details: auditLine("Response action "+kind+" on "+deviceID+" refused", "action="+kind, "status=refused",
			"reason="+reason), IP: s.remoteIP(r)})
}

// ResponseEndEvent is the audit entry of an action's end, which no
// account makes: the device's answer, its expiry, a release by itself.
type ResponseEndEvent struct {
	DeviceID string
	Action   string
	Details  string
}

// SetResponseEndAudit names where the end entries go (the console's
// audit log, about the device, without an account); nil for nowhere.
func (s *Server) SetResponseEndAudit(fn func(ResponseEndEvent)) {
	if fn == nil {
		s.response.endAudit.Store(nil)
		return
	}
	s.response.endAudit.Store(&fn)
}

func (s *Server) responseEndAudit(e ResponseEndEvent) {
	if fn := s.response.endAudit.Load(); fn != nil {
		(*fn)(e)
	}
}

// publishResponse puts one event on the bus for every request and every
// end of a response action (phase "requested", "finished" or "found"),
// for workflows and rules to act on.
func (s *Server) publishResponse(phase, deviceID, kind, actionID, status, code string) {
	if s.eventBus == nil {
		return
	}
	orgID := s.deviceLabelOrg(deviceID)
	s.eventBus.Publish(events.Event{Type: events.EventDeviceResponse, Data: map[string]string{
		"phase": phase, "device_id": deviceID, "action": kind, "action_id": actionID, "status": status,
		"code": code, "org_id": orgID}})
}
