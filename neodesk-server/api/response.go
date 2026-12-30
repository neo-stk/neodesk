package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Device response actions (docs/device-response.md). One-shot actions
// (end sessions, lock the screen, message the user) travel as typed
// telemetry commands named response.*; lasting ones (block new sessions,
// isolate) as the revisioned response_state of every sealed answer. The
// device reports one-shot results in its telemetry results and its
// lasting state in response_report.

// Capabilities a device lists, one per action, and the nudge's.
const (
	CapResponseEndSessions   = "response_end_sessions_v1"
	CapResponseLockScreen    = "response_lock_screen_v1"
	CapResponseMessage       = "response_message_v1"
	CapResponseBlockSessions = "response_block_sessions_v1"
	CapResponseIsolate       = "response_isolate_v1"
	CapHeartbeatNudge        = "heartbeat_nudge_v1"
)

const (
	responseCommandPrefix = "response."
	// responseOneShotWait is how long end sessions and lock wait for
	// their device, responseMessageWait a message
	responseOneShotWait = 5 * time.Minute
	responseMessageWait = time.Hour
	// responseLegacyWait is how long an old client's sessions may stay
	// listed after its disconnect went out
	responseLegacyWait = 30 * time.Second
	// ResponseRollbackWindow is how long a device waits for the sealed
	// answer that confirms its isolation before it removes it
	ResponseRollbackWindow = 10 * time.Minute

	responseTitleMax   = 80
	responseTextMax    = 2000
	responseITNameMax  = 64
	responseMessageMin = 60
	responseMessageMax = 86400
	responseAllowMax   = 64
	responseReportMax  = 4096
	responseResultMax  = 4096
	responseFailureMax = 200
	// responseOpenMax is how many actions may wait for one device
	responseOpenMax = 20
)

// responseCommandOf is the telemetry command of each one-shot kind.
var responseCommandOf = map[string]string{
	db.ResponseEndSessions: responseCommandPrefix + db.ResponseEndSessions,
	db.ResponseLockScreen:  responseCommandPrefix + db.ResponseLockScreen,
	db.ResponseMessage:     responseCommandPrefix + db.ResponseMessage,
}

// ResponseCapabilityOf is the capability a kind needs on the device; ""
// for none (end sessions and the block work without one, see the doc).
func ResponseCapabilityOf(kind string) string {
	switch kind {
	case db.ResponseLockScreen:
		return CapResponseLockScreen
	case db.ResponseMessage:
		return CapResponseMessage
	case db.ResponseIsolate:
		return CapResponseIsolate
	}
	return ""
}

// The refusal codes a device may report (docs/device-response.md 4.3 and
// 6); any other code of a refusal is read as a failure.
var responseRefusalCodes = map[string]bool{
	"invalid_command": true, "wrong_device": true, "wrong_key": true, "expired": true,
	"unsupported_os": true, "not_elevated": true, "no_user_session": true, "device_policy": true,
	"busy": true, "server_unresolved": true, "firewall_unavailable": true,
}

// What a device may report as released_by.
var responseReleasedBy = map[string]bool{
	"until": true, "server_unreachable": true, "server_silent": true, "local_admin": true,
}

// Errors of IssueResponse.
var (
	ErrResponseDevice    = errors.New("response: no such device")
	ErrResponseKind      = errors.New("response: unknown action")
	ErrResponseNoKey     = errors.New("response: the device has no signing key")
	ErrResponseNoChange  = errors.New("response: the device is already in that state")
	ErrResponseCommand   = errors.New("response: the command could not be queued")
	ErrResponseRetrySave = errors.New("response: the state kept changing")
	ErrResponseTooMany   = errors.New("response: the device has too many open actions")
)

// ResponseCapabilityError is an action a device can't take: it lacks
// Capability.
type ResponseCapabilityError struct{ Capability string }

func (e *ResponseCapabilityError) Error() string {
	return "response: the device doesn't list " + e.Capability
}

// ResponseInvalidError is a request that breaks a limit; Field names it.
type ResponseInvalidError struct{ Field, Reason string }

func (e *ResponseInvalidError) Error() string {
	return "response: " + e.Field + " " + e.Reason
}

// ResponseRequest asks for one action on one device.
type ResponseRequest struct {
	DeviceID string
	Kind     string
	// By is who asked, for the audit log; never sent to the device
	By string
	// Title, Text and WaitSeconds of a message
	Title       string
	Text        string
	WaitSeconds int
	// Until ends an isolation by itself; zero for no end
	Until time.Time
	// Override isolates a protected host on purpose
	Override bool
}

// responseRuntime holds the hooks of the response actions.
type responseRuntime struct {
	nudger atomic.Pointer[nudgerHolder]
	guard  atomic.Pointer[responseGuardHolder]
	// endpoints gives the server's public endpoints (SetResponseEndpoints)
	endpoints atomic.Pointer[func() (ResponseEndpoints, bool)]
	// adopted counts the states taken from devices' reports
	adopted atomic.Int64
	// pruned is when finished actions were last pruned (unix nanoseconds)
	pruned   atomic.Int64
	audit    atomic.Pointer[func(ResponseAuditEvent)]
	endAudit atomic.Pointer[func(ResponseEndEvent)]
}

// responseKeyFP is the fingerprint of a device's signing key the commands
// are bound to (docs/device-response.md 3.5).
func responseKeyFP(pk []byte) string {
	if len(pk) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte("neodesk-response-key-v1:" + base64.StdEncoding.EncodeToString(pk)))
	return hex.EncodeToString(sum[:])
}

// newResponseActionID is 32 random lower-case hex digits.
func newResponseActionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// responseTime is a time as the device protocol writes it.
func responseTime(t time.Time) string { return httpx.ISOTime(t) }

// plainText checks a text for the device: within max characters, valid
// UTF-8, no format characters (bidi overrides, zero-width characters) and
// no control characters but line breaks where lines is true.
func plainText(s string, max int, lines bool) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > max {
		return false
	}
	for _, r := range s {
		if r == '\n' && lines {
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

// responseITName is the sender the device shows: the device's
// organization, else the server's company name, cut to its limit.
func (s *Server) responseITName(deviceID string) string {
	name := ""
	if orgID := s.deviceLabelOrg(deviceID); orgID != "" {
		if org, err := s.db.GetOrganization(orgID); err == nil && org != nil {
			name = org.Name
		}
	}
	if strings.TrimSpace(name) == "" {
		name = s.loadBrandingConfig().CompanyName
	}
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			continue
		}
		if n == responseITNameMax {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// IssueResponse makes one action: a typed command for the device, a
// revision of its state, or an old client's disconnect. It nudges the
// device and answers the stored action.
func (s *Server) IssueResponse(req ResponseRequest) (*db.ResponseAction, error) {
	peer, err := s.db.GetPeer(req.DeviceID)
	if err != nil || peer == nil {
		return nil, ErrResponseDevice
	}
	switch req.Kind {
	case db.ResponseEndSessions, db.ResponseLockScreen, db.ResponseMessage, db.ResponseBlockSessions,
		db.ResponseAllowSessions, db.ResponseIsolate, db.ResponseRelease:
	default:
		return nil, ErrResponseKind
	}
	if capability := ResponseCapabilityOf(req.Kind); capability != "" && !s.responseCapable(req.DeviceID, capability) {
		return nil, &ResponseCapabilityError{Capability: capability}
	}
	// An isolation is stored with its allow list, which goes out even when
	// the endpoints are gone by the device's next heartbeat
	var allow allowSnapshot
	if req.Kind == db.ResponseIsolate {
		entries, version, err := s.responseAllowList(req.DeviceID)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(entries)
		if err != nil {
			return nil, err
		}
		allow = allowSnapshot{list: string(raw), version: version}
	}
	if open, err := s.db.Response().ListOpenResponseActions(req.DeviceID); err != nil {
		return nil, err
	} else if len(open) >= responseOpenMax {
		return nil, ErrResponseTooMany
	}
	actionID, err := newResponseActionID()
	if err != nil {
		return nil, err
	}
	orgID := s.deviceLabelOrg(req.DeviceID)
	now := time.Now().UTC()
	action := &db.ResponseAction{ActionID: actionID, DeviceID: req.DeviceID, OrgID: orgID, Kind: req.Kind,
		KeyFP: responseKeyFP(peer.PK), CreatedBy: req.By, CreatedAt: now.Format(time.RFC3339Nano), Override: req.Override}
	if _, oneShot := responseCommandOf[req.Kind]; oneShot {
		err = s.issueResponseCommand(action, req, now)
	} else {
		err = s.issueResponseState(action, req, allow, now)
	}
	if err != nil {
		return nil, err
	}
	s.nudgeForResponse(req.DeviceID)
	return action, nil
}

// issueResponseCommand stores a one-shot action and queues its command
// (none for an old client's end sessions, which goes as disconnect).
func (s *Server) issueResponseCommand(action *db.ResponseAction, req ResponseRequest, now time.Time) error {
	wait := responseOneShotWait
	own := map[string]any{}
	if req.Kind == db.ResponseMessage {
		title, text := strings.TrimSpace(req.Title), strings.TrimSpace(strings.ReplaceAll(req.Text, "\r\n", "\n"))
		if title == "" || !plainText(title, responseTitleMax, false) {
			return &ResponseInvalidError{Field: "title", Reason: fmt.Sprintf("must be 1 to %d characters of plain text", responseTitleMax)}
		}
		if text == "" || !plainText(text, responseTextMax, true) {
			return &ResponseInvalidError{Field: "text", Reason: fmt.Sprintf("must be 1 to %d characters of plain text", responseTextMax)}
		}
		waitSeconds := req.WaitSeconds
		if waitSeconds == 0 {
			waitSeconds = 3600
		}
		if waitSeconds < responseMessageMin || waitSeconds > responseMessageMax {
			return &ResponseInvalidError{Field: "wait_seconds", Reason: fmt.Sprintf("must be %d to %d", responseMessageMin, responseMessageMax)}
		}
		own = map[string]any{"title": title, "text": text, "wait_seconds": waitSeconds}
		wait = responseMessageWait
	}
	// Whole seconds, as the queue stores the command's expiry
	expires := now.Add(wait).Truncate(time.Second)
	action.ExpiresAt = expires.Format(time.RFC3339Nano)
	ownJSON, _ := json.Marshal(own)
	action.Args = string(ownJSON)
	legacy := req.Kind == db.ResponseEndSessions && !s.DeviceCapable(req.DeviceID, CapResponseEndSessions)
	if !legacy && action.KeyFP == "" {
		return ErrResponseNoKey
	}
	if legacy {
		return s.db.Response().CreateResponseAction(action)
	}
	// The command is queued first and the action stored with its id, so
	// no heartbeat sees a typed action without its command (which an old
	// client's end sessions looks like)
	args := map[string]any{"v": 1, "action_id": action.ActionID, "device_id": req.DeviceID, "key_fp": action.KeyFP,
		"issued_at": responseTime(now), "expires_at": responseTime(expires), "it_name": s.responseITName(req.DeviceID)}
	for k, v := range own {
		args[k] = v
	}
	argsJSON, err := json.Marshal(args)
	if err != nil {
		return err
	}
	commandID, err := s.db.QueueTelemetryCommand(&db.TelemetryCommand{DeviceID: req.DeviceID,
		Command: responseCommandOf[req.Kind], Args: string(argsJSON), ExpiresAt: httpx.TimeOf(expires)})
	if err != nil {
		return ErrResponseCommand
	}
	action.CommandID = commandID
	if err := s.db.Response().CreateResponseAction(action); err != nil {
		_ = s.db.CompleteTelemetryCommand(req.DeviceID, commandID, "cancelled", "")
		return err
	}
	return nil
}

// issueResponseState makes a new revision of the device's lasting state
// and the action that waits for the device's report of it. A device that
// can't take the part has the action done at once: the server enforces
// a block on its own, and takes back what it alone holds.
func (s *Server) issueResponseState(action *db.ResponseAction, req ResponseRequest, allow allowSnapshot, now time.Time) error {
	if !req.Until.IsZero() {
		if req.Kind != db.ResponseIsolate || !req.Until.After(now) {
			return &ResponseInvalidError{Field: "until", Reason: "must be in the future, and only for an isolation"}
		}
	}
	store := s.db.Response()
	stamp := now.Format(time.RFC3339Nano)
	for range 5 {
		st, err := store.GetResponseState(req.DeviceID)
		if err != nil {
			return err
		}
		prev := int64(0)
		if st == nil {
			st = &db.ResponseState{DeviceID: req.DeviceID}
		} else {
			prev = st.Revision
		}
		switch req.Kind {
		case db.ResponseBlockSessions:
			if st.Blocked {
				return ErrResponseNoChange
			}
			st.Blocked, st.BlockedSince, st.BlockedBy, st.BlockActionID = true, stamp, req.By, action.ActionID
		case db.ResponseAllowSessions:
			if !st.Blocked {
				return ErrResponseNoChange
			}
			st.Blocked, st.BlockedSince, st.BlockedBy, st.BlockActionID = false, "", "", ""
		case db.ResponseIsolate:
			if st.Isolated {
				return ErrResponseNoChange
			}
			until := ""
			if !req.Until.IsZero() {
				until = req.Until.UTC().Format(time.RFC3339Nano)
			}
			st.Isolated, st.IsolatedSince, st.IsolatedUntil, st.IsolatedBy, st.IsolateActionID = true, stamp, until, req.By, action.ActionID
			st.AllowList, st.AllowVersion = allow.list, allow.version
		case db.ResponseRelease:
			if !st.Isolated {
				return ErrResponseNoChange
			}
			st.ClearIsolation()
		}
		st.OrgID, st.KeyFP, st.UpdatedAt = action.OrgID, action.KeyFP, stamp
		st.Revision = prev + 1
		if err := store.SaveResponseState(st, prev); errors.Is(err, db.ErrResponseStateChanged) {
			continue
		} else if err != nil {
			return err
		}
		action.Revision = st.Revision
		if err := store.CreateResponseAction(action); err != nil {
			return err
		}
		// A device that doesn't take the state has nothing to report: the
		// server alone holds it, and the action ends now
		if !s.responseStateTaker(req.DeviceID) {
			s.finishResponse(action, db.ResponseDone, "server_only", "", "")
		}
		return nil
	}
	return ErrResponseRetrySave
}

// allowSnapshot is an allow list as stored with the state: JSON and its
// version.
type allowSnapshot struct{ list, version string }

// responseStateTaker reports whether the device applies response_state.
func (s *Server) responseStateTaker(deviceID string) bool {
	return s.responseCapable(deviceID, CapResponseBlockSessions) || s.responseCapable(deviceID, CapResponseIsolate)
}

// responseCapable is DeviceCapable for the response actions. Isolation and the
// screen lock on a device with a background service (docs/root-channel.md) are
// the service's to carry out, not the app's: the signed-in person's heartbeat
// may list them while no approved service stands behind them, and then neither
// the app nor the service would enforce the action. There only the service's
// own word counts (noteServiceState), so an action nobody carries out is
// refused with capability_missing instead of accepted and silently dropped.
func (s *Server) responseCapable(deviceID, capability string) bool {
	if s.hasRootService(deviceID) {
		switch capability {
		case CapResponseIsolate:
			// Only the service isolates a computer; the app cannot, so the
			// action is offered only where the service reports it carries state.
			return s.serviceTakesState(deviceID)
		case CapResponseLockScreen:
			if s.serviceTakesState(deviceID) {
				return true
			}
			// A managed Linux desktop whose service can't isolate (no working
			// nftables, so it never reports state) still locks its own signed-in
			// session without root, as it did before the service, so fall back to
			// its own reported capability instead of losing the lock. A Mac's app
			// never locks on its own: it reports its service's lock (see the
			// client's capabilities_of). So this fallback is Linux only, and an
			// unknown platform counts as not Linux.
			if !s.deviceIsLinux(deviceID) {
				return false
			}
		}
	}
	return s.DeviceCapable(deviceID, capability)
}

// deviceIsLinux reports whether the server knows the device as a Linux desktop
// from the platform it stored for it. An unknown platform counts as not Linux.
func (s *Server) deviceIsLinux(deviceID string) bool {
	peer, err := s.db.GetPeer(deviceID)
	if err != nil || peer == nil {
		return false
	}
	return clientPlatform(peer.OS) == "Linux"
}

// nudgeForResponse asks the device for a heartbeat now when it takes the
// nudge.
func (s *Server) nudgeForResponse(deviceID string) {
	if n := s.nudger(); n != nil && s.DeviceCapable(deviceID, CapHeartbeatNudge) {
		n.NudgeDevice(deviceID)
	}
}

// Nudger asks a device to send a sealed heartbeat now (signal.Server).
type Nudger interface {
	NudgeDevice(id string) bool
}

type nudgerHolder struct{ n Nudger }

// SetNudger names who sends nudges; nil for nobody.
func (s *Server) SetNudger(n Nudger) {
	if n == nil {
		s.response.nudger.Store(nil)
		return
	}
	s.response.nudger.Store(&nudgerHolder{n: n})
}

func (s *Server) nudger() Nudger {
	if h := s.response.nudger.Load(); h != nil {
		return h.n
	}
	return nil
}

// responseCommands readies the response.* commands of a sealed answer:
// each goes only to the signer of the heartbeat it was bound to, and only
// while the device still lists the capability; otherwise it is
// withdrawn. Each gets the server's time of this answer.
func (s *Server) responseCommands(deviceID string, commands []queuedTelemetryCommand, signer []byte) []queuedTelemetryCommand {
	out := make([]queuedTelemetryCommand, 0, len(commands))
	signerFP := responseKeyFP(signer)
	var pinned []byte
	for _, c := range commands {
		if !strings.HasPrefix(c.Command, responseCommandPrefix) {
			out = append(out, c)
			continue
		}
		action, err := s.db.Response().GetResponseActionByCommand(deviceID, c.ID)
		if err != nil || action == nil {
			// Not stored yet, or not readable: the command waits
			continue
		}
		if !db.ResponseOpen(action.Status) {
			_ = s.db.CompleteTelemetryCommand(deviceID, c.ID, "cancelled", "")
			continue
		}
		if pinned == nil {
			if peer, err := s.db.GetPeer(deviceID); err == nil && peer != nil {
				pinned = peer.PK
			}
		}
		// A heartbeat that isn't signed by the device's pinned key gets
		// nothing; the command waits
		if len(signer) == 0 || len(pinned) == 0 || responseKeyFP(pinned) != signerFP {
			continue
		}
		if signerFP != action.KeyFP {
			s.withdrawResponse(action, "device_rekeyed")
			continue
		}
		if code := s.responseStale(action); code != "" {
			s.withdrawResponse(action, code)
			continue
		}
		if capability := ResponseCapabilityOf(action.Kind); capability != "" && !s.responseCapable(deviceID, capability) {
			s.withdrawResponse(action, "capability_missing")
			continue
		}
		var args map[string]any
		if json.Unmarshal(c.Args, &args) != nil || args == nil {
			continue
		}
		args["server_time"] = responseTime(time.Now())
		raw, err := json.Marshal(args)
		if err != nil {
			continue
		}
		c.Args = raw
		// The outer expiry in the sealed args' form, so the two never differ
		if expires, ok := args["expires_at"].(string); ok && expires != "" {
			c.Expires = expires
		}
		out = append(out, c)
	}
	return out
}

// withdrawResponse ends an open action before it reached the device; false
// when it had ended already or could not be ended. Its command goes with it:
// one that stays is cancelled when the device asks for its commands
// (responseCommands).
func (s *Server) withdrawResponse(action *db.ResponseAction, code string) bool {
	if !s.finishResponse(action, db.ResponseWithdrawn, code, "", "") {
		return false
	}
	if action.CommandID > 0 {
		_ = s.db.CompleteTelemetryCommand(action.DeviceID, action.CommandID, "cancelled", "")
	}
	return true
}

// finishResponse ends an open action and tells responseEnded.
func (s *Server) finishResponse(action *db.ResponseAction, status, code, message, result string) bool {
	at := responseTime(time.Now())
	ok, err := s.db.Response().FinishResponseAction(action.ActionID, status, code, message, result, at)
	if err != nil {
		log.Printf("[response] finishing %s on %s: %v", action.Kind, action.DeviceID, err)
		return false
	}
	if ok {
		action.Status, action.Code, action.Message, action.FinishedAt = status, code, message, at
		if result != "" {
			action.Result = result
		}
		s.responseEnded(action)
	}
	return ok
}

// responseEnded is told of every action that ended.
func (s *Server) responseEnded(action *db.ResponseAction) {
	s.auditResponseEnded(action)
}

// responseResult is what a device reports for a response.* command.
type responseResult struct {
	V        int             `json:"v"`
	ActionID string          `json:"action_id"`
	Outcome  string          `json:"outcome"`
	Code     string          `json:"code"`
	Message  string          `json:"message"`
	Data     json.RawMessage `json:"data"`
}

// responseAnswer takes a device's answer to a response.* command and
// says how long a running command stays open.
func (s *Server) responseAnswer(deviceID string, commandID int64, status string, raw json.RawMessage) time.Duration {
	action, err := s.db.Response().GetResponseActionByCommand(deviceID, commandID)
	if err != nil || action == nil || !db.ResponseOpen(action.Status) {
		return telemetryCommandTTL
	}
	var res responseResult
	if json.Unmarshal(raw, &res) != nil || res.V != 1 || res.ActionID != action.ActionID {
		if status != "running" {
			s.finishResponse(action, db.ResponseFailed, "invalid_result", "", "")
		}
		return telemetryCommandTTL
	}
	data := "{}"
	if len(res.Data) > 0 && len(res.Data) <= responseResultMax && json.Valid(res.Data) && res.Data[0] == '{' {
		data = string(res.Data)
	}
	if status == "running" {
		if action.Kind != db.ResponseMessage {
			return telemetryCommandTTL
		}
		var shown struct {
			ShownAt string `json:"shown_at"`
		}
		_ = json.Unmarshal(res.Data, &shown)
		at := responseTime(time.Now())
		if t, err := time.Parse(time.RFC3339Nano, shown.ShownAt); err == nil {
			at = responseTime(t)
		}
		var own struct {
			WaitSeconds int `json:"wait_seconds"`
		}
		_ = json.Unmarshal([]byte(action.Args), &own)
		keep := time.Duration(own.WaitSeconds)*time.Second + 5*time.Minute
		_, _ = s.db.Response().MarkResponseRunning(action.ActionID, at, responseTime(time.Now().Add(keep)))
		return keep
	}
	outcome, code := db.ResponseFailed, res.Code
	switch status {
	case "ok":
		outcome, code = db.ResponseDone, ""
	case "rejected":
		outcome = db.ResponseRefused
	case "unsupported":
		outcome, code = db.ResponseRefused, "unsupported_os"
	case "permission_denied":
		outcome, code = db.ResponseRefused, "not_elevated"
	case "timeout":
		code = "not_confirmed"
	}
	if outcome == db.ResponseRefused && !responseRefusalCodes[code] {
		outcome = db.ResponseFailed
	}
	if outcome == db.ResponseFailed && code == "" {
		code = "failed"
	}
	message := ""
	if outcome == db.ResponseFailed {
		message = cleanFailure(res.Message)
	}
	s.finishResponse(action, outcome, code, message, data)
	return telemetryCommandTTL
}

// cleanFailure is a device's failure text as the console may show it.
func cleanFailure(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if unicode.IsControl(r) {
			r = ' '
		}
		if n == responseFailureMax {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// responseReport is what a device reports about its lasting state.
type responseReport struct {
	V             int    `json:"v"`
	Revision      int64  `json:"revision"`
	Outcome       string `json:"outcome"`
	Code          string `json:"code"`
	Message       string `json:"message"`
	Blocked       bool   `json:"blocked"`
	BlockedSince  string `json:"blocked_since"`
	Isolated      bool   `json:"isolated"`
	IsolatedSince string `json:"isolated_since"`
	IsolatedUntil string `json:"isolated_until"`
	AllowVersion  string `json:"allow_version"`
	Confirmed     bool   `json:"confirmed"`
	ReleasedBy    string `json:"released_by"`
}

// noteResponseReport stores the response_report of a verified heartbeat
// and settles the lasting actions it answers.
func (s *Server) noteResponseReport(deviceID string, raw json.RawMessage) bool {
	if len(raw) == 0 || len(raw) > responseReportMax {
		return false
	}
	var rep responseReport
	if json.Unmarshal(raw, &rep) != nil || rep.V != 1 || rep.Revision < 0 {
		return false
	}
	if !responseReleasedBy[rep.ReleasedBy] {
		rep.ReleasedBy = ""
	}
	rep.Message = cleanFailure(rep.Message)
	stored, _ := json.Marshal(rep)
	store := s.db.Response()
	if err := store.SaveResponseReport(deviceID, string(stored), responseTime(time.Now())); err != nil {
		log.Printf("[response] report of %s: %v", deviceID, err)
		return false
	}
	s.adoptReportedState(deviceID, rep)
	s.settleByReport(deviceID, rep)
	if rep.ReleasedBy != "" {
		s.releasedOnDevice(deviceID, rep)
	}
	return true
}

// settleByReport ends the open lasting actions a report answers.
func (s *Server) settleByReport(deviceID string, rep responseReport) {
	store := s.db.Response()
	open, err := store.ListOpenResponseActions(deviceID)
	if err != nil || len(open) == 0 {
		return
	}
	st, err := store.GetResponseState(deviceID)
	if err != nil {
		return
	}
	for _, a := range open {
		if a.Revision == 0 || a.Revision > rep.Revision {
			continue
		}
		if a.Revision < rep.Revision {
			// An action whose part is still in force isn't overtaken: it
			// waits for the report of the server's current revision and
			// settles by it (docs/device-response.md 6.2)
			if !partInForce(st, a) {
				s.finishResponse(a, db.ResponseSuperseded, "", "", "")
				continue
			}
			if rep.Revision < st.Revision {
				continue
			}
		}
		switch rep.Outcome {
		case "done":
			// An isolation is done when the device says it is isolated
			if a.Kind == db.ResponseIsolate && !rep.Isolated {
				s.finishResponse(a, db.ResponseFailed, "not_isolated", "", "")
			} else if a.Kind == db.ResponseBlockSessions && !rep.Blocked {
				s.finishResponse(a, db.ResponseFailed, "not_blocked", "", "")
			} else {
				s.finishResponse(a, db.ResponseDone, "", "", "")
			}
		case "refused":
			code := rep.Code
			if !responseRefusalCodes[code] {
				s.finishResponse(a, db.ResponseFailed, "failed", rep.Message, "")
			} else {
				s.finishResponse(a, db.ResponseRefused, code, "", "")
			}
		case "failed":
			code := rep.Code
			if code == "" {
				code = "failed"
			}
			s.finishResponse(a, db.ResponseFailed, code, rep.Message, "")
		}
	}
}

// partInForce reports whether the state still holds a's part: the block
// or isolation it set is in force with a's action id.
func partInForce(st *db.ResponseState, a *db.ResponseAction) bool {
	if st == nil {
		return false
	}
	switch a.Kind {
	case db.ResponseBlockSessions:
		return st.Blocked && st.BlockActionID == a.ActionID
	case db.ResponseIsolate:
		return st.Isolated && st.IsolateActionID == a.ActionID
	}
	return false
}

// ResponseFoundOnDevice is who set a block or isolation the server
// learned of from the device's report (adoptReportedState).
const ResponseFoundOnDevice = "unknown (found on the device)"

// responseRevisionMax is the highest revision a report may name: higher
// ones are not taken, so the server's revision can always go above it.
const responseRevisionMax = 1 << 50

// adoptReportedState takes the device's state as in force when its report
// names a higher revision than the server has (a server restored from a
// backup, a device deleted and added again): a block or an isolation the
// device reports and the server lacks is added, set by
// ResponseFoundOnDevice with a fresh action id; nothing the server has is
// taken away. The revision goes above the report's, so the device applies
// the server's next change. It reports whether it moved the revision.
func (s *Server) adoptReportedState(deviceID string, rep responseReport) bool {
	if rep.Revision <= 0 || rep.Revision > responseRevisionMax {
		return false
	}
	store := s.db.Response()
	for range 3 {
		st, err := store.GetResponseState(deviceID)
		if err != nil {
			return false
		}
		prev := int64(0)
		if st == nil {
			st = &db.ResponseState{DeviceID: deviceID}
		} else {
			prev = st.Revision
		}
		if prev >= rep.Revision {
			return false
		}
		// Adoption only adds: a part the server has stays as it is (with
		// its since, who and action); a part the device dropped ends only
		// by a person's release or the device's released_by
		now := responseTime(time.Now())
		added := false
		if rep.Blocked && !st.Blocked {
			id, err := newResponseActionID()
			if err != nil {
				return false
			}
			st.Blocked, st.BlockedSince, st.BlockedBy, st.BlockActionID = true, reportedTime(rep.BlockedSince, now), ResponseFoundOnDevice, id
			added = true
		}
		if rep.Isolated && !st.Isolated {
			id, err := newResponseActionID()
			if err != nil {
				return false
			}
			st.Isolated, st.IsolatedSince, st.IsolatedBy, st.IsolateActionID = true, reportedTime(rep.IsolatedSince, now), ResponseFoundOnDevice, id
			st.IsolatedUntil = ""
			if rep.IsolatedUntil != "" {
				st.IsolatedUntil = reportedTime(rep.IsolatedUntil, "")
			}
			// The server has no list of its own for it yet: the device's
			// version is the one in force until a list is built
			st.AllowList, st.AllowVersion = "", rep.AllowVersion
			added = true
		}
		if added {
			st.OrgID = s.deviceLabelOrg(deviceID)
		}
		st.Revision, st.UpdatedAt = rep.Revision+1, now
		if err := store.SaveResponseState(st, prev); errors.Is(err, db.ErrResponseStateChanged) {
			continue
		} else if err != nil {
			return false
		}
		// Audit and event only when a part was added; otherwise the
		// revision moves quietly
		if added {
			s.responseAdopted(deviceID, st)
		}
		return true
	}
	return false
}

// reportedTime is a time a device reported, in the server's form; def
// when it isn't one.
func reportedTime(v, def string) string {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return def
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// responseAdopted is told of a state taken from the device's report.
func (s *Server) responseAdopted(deviceID string, st *db.ResponseState) {
	s.response.adopted.Add(1)
	log.Printf("[response] state of %s taken from the device: blocked %t, isolated %t, revision %d",
		deviceID, st.Blocked, st.Isolated, st.Revision)
	s.auditResponseAdopted(deviceID, st)
}

// releasedOnDevice takes back on the server an isolation the device says
// it released by itself, with a new revision, so the device and the server
// agree. A block stays: it is the server's.
func (s *Server) releasedOnDevice(deviceID string, rep responseReport) {
	store := s.db.Response()
	for range 3 {
		st, err := store.GetResponseState(deviceID)
		if err != nil || st == nil || st.Revision != rep.Revision {
			return
		}
		released := []string{}
		prev := st.Revision
		if st.Isolated && !rep.Isolated {
			st.ClearIsolation()
			released = append(released, db.ResponseIsolate)
		}
		// The block of new sessions is the server's: nothing the device
		// reports lifts it (docs/device-response.md 5.1)
		if len(released) == 0 {
			return
		}
		st.Revision, st.UpdatedAt = prev+1, responseTime(time.Now())
		if err := store.SaveResponseState(st, prev); errors.Is(err, db.ErrResponseStateChanged) {
			continue
		} else if err != nil {
			return
		}
		for _, part := range released {
			s.responseReleased(deviceID, part, rep.ReleasedBy, st.Revision)
		}
		return
	}
}

// responseReleased is told of a block or isolation that ended without a
// person: by the device (reason as released_by) or at its set time.
func (s *Server) responseReleased(deviceID, part, reason string, revision int64) {
	s.auditResponseReleased(deviceID, part, reason, revision)
}

// hasSignedHeartbeats reports whether the device ever sent a verified
// heartbeat: its verified identity is on record. Every client registers a
// key with the signal server, so a key alone doesn't say it.
func (s *Server) hasSignedHeartbeats(deviceID string) bool {
	snap, err := s.db.GetTelemetrySnapshot(deviceID, db.VerifiedIdentityKind)
	return err == nil && snap != nil && snap.Payload != ""
}

// noteConns takes the connection ids of the device's heartbeat and
// answers the ones an old client's disconnect should end now. A device
// that signs its heartbeats (pinned) counts only through verified ones; a
// client that never signed counts through plain ones, and its result says
// so.
func (s *Server) noteConns(deviceID string, conns []int32, verified, pinned bool) []int32 {
	if pinned && !verified {
		return nil
	}
	if len(conns) > 256 {
		conns = conns[:256]
	}
	return s.legacyDisconnect(deviceID, conns, verified)
}

// legacyDisconnect settles an old client's end-sessions actions against
// the connections its heartbeat lists, and answers the ids to send in
// disconnect.
func (s *Server) legacyDisconnect(deviceID string, conns []int32, verified bool) []int32 {
	open, err := s.db.Response().ListOpenResponseActions(deviceID)
	if err != nil {
		return nil
	}
	var send []int32
	now := time.Now()
	for _, a := range open {
		if a.Kind != db.ResponseEndSessions || a.CommandID != 0 {
			continue
		}
		if a.SentAt == "" {
			if len(conns) == 0 {
				s.finishResponse(a, db.ResponseDone, "", "", fmt.Sprintf(`{"ended":0,"verified":%t}`, verified))
				continue
			}
			list, _ := json.Marshal(conns)
			if err := s.db.Response().MarkResponseSent(a.ActionID, string(list), responseTime(now)); err == nil {
				send = append(send, conns...)
			}
			continue
		}
		var sent []int32
		_ = json.Unmarshal([]byte(a.LegacyConns), &sent)
		var left []int32
		for _, id := range sent {
			if slices.Contains(conns, id) {
				left = append(left, id)
			}
		}
		if len(left) == 0 {
			s.finishResponse(a, db.ResponseDone, "", "", fmt.Sprintf(`{"ended":%d,"verified":%t}`, len(sent), verified))
			continue
		}
		if at, err := time.Parse(time.RFC3339Nano, a.SentAt); err == nil && now.Sub(at) > responseLegacyWait {
			s.finishResponse(a, db.ResponseFailed, "still_connected", "", "")
			continue
		}
		send = append(send, left...)
	}
	slices.Sort(send)
	return slices.Compact(send)
}

// ResponseKeepFinished is how long a finished action is kept; the audit
// log keeps the record after it.
const ResponseKeepFinished = 90 * 24 * time.Hour

// sweepResponseLifecycle withdraws the open actions of devices that were
// deleted or moved to another organization since the action was made,
// and deletes finished actions after ResponseKeepFinished, once an hour.
func (s *Server) sweepResponseLifecycle(now time.Time) {
	store := s.db.Response()
	open, err := store.ListAllOpenResponseActions(1000)
	if err == nil {
		for _, a := range open {
			if code := s.responseStale(a); code != "" {
				s.withdrawResponse(a, code)
			}
		}
	}
	// Blocks a rule or workflow set end on time, not with the hourly prune
	s.liftAutoStates(now)
	// Bans a rule made end on time, not with the hourly prune
	s.liftAutoBans(now)
	if last := s.response.pruned.Load(); last != 0 && now.Sub(time.Unix(0, last)) < time.Hour {
		return
	}
	s.response.pruned.Store(now.UnixNano())
	if n, err := store.DeleteFinishedResponseActions(now.Add(-ResponseKeepFinished)); err != nil {
		log.Printf("[response] pruning finished actions: %v", err)
	} else if n > 0 {
		log.Printf("[response] %d finished actions older than %v deleted", n, ResponseKeepFinished)
	}
	if _, err := store.DeleteResponseAutoBefore(now.Add(-ResponseKeepFinished)); err != nil {
		log.Printf("[response] pruning the log of automatic responses: %v", err)
	}
}

// responseStale says why an open action no longer belongs to its device:
// "device_deleted" or "device_moved"; "" while it does.
func (s *Server) responseStale(a *db.ResponseAction) string {
	peer, err := s.db.GetPeer(a.DeviceID)
	if err != nil {
		return ""
	}
	if peer == nil || peer.SoftDeleted {
		return "device_deleted"
	}
	// The action's organization is no longer one of the device's
	if orgs, err := s.deviceOrgs(a.DeviceID); err == nil && !inOrgs(orgs, a.OrgID) {
		return "device_moved"
	}
	return ""
}

// sweepResponse ends one-shot actions nobody fetched in time, and
// isolations whose set time passed.
func (s *Server) sweepResponse(now time.Time) {
	s.sweepResponseLifecycle(now)
	store := s.db.Response()
	expired, err := store.ListExpiredResponseActions(now)
	if err == nil {
		for _, a := range expired {
			if a.CommandID > 0 {
				_ = s.db.CompleteTelemetryCommand(a.DeviceID, a.CommandID, "expired", "")
			}
			// A message shown and never answered failed; anything never
			// fetched expired
			if a.Status == db.ResponseRunning {
				s.finishResponse(a, db.ResponseFailed, "no_answer", "", "")
			} else {
				s.finishResponse(a, db.ResponseExpired, "", "", "")
			}
		}
	}
	states, err := store.ListResponseStates(nil)
	if err != nil {
		return
	}
	for _, st := range states {
		until, err := time.Parse(time.RFC3339Nano, st.IsolatedUntil)
		if !st.Isolated || err != nil || until.After(now) {
			continue
		}
		prev := st.Revision
		st.ClearIsolation()
		st.Revision, st.UpdatedAt = prev+1, responseTime(now)
		if store.SaveResponseState(st, prev) == nil {
			s.responseReleased(st.DeviceID, db.ResponseIsolate, "until", st.Revision)
		}
	}
}

// allowEntry is one entry of an isolation's allow list.
type allowEntry struct {
	Role  string      `json:"role"`
	Host  string      `json:"host"`
	Ports []allowPort `json:"ports"`
}

type allowPort struct {
	Port  int    `json:"port"`
	Proto string `json:"proto"`
}

// ResponseEndpoints are the server's public endpoints as devices are
// configured with them: the API address, the ID server (a host, with or
// without a port) and the relay (host:port). SetByAdmin says an
// administrator named the ID server's host (a public host or server ID,
// RELAY_SERVERS), APISetByAdmin the API address (the public API address,
// or one derived from such a host).
type ResponseEndpoints struct {
	API           string
	IDServer      string
	Relay         string
	SetByAdmin    bool
	APISetByAdmin bool
}

// localOnlyHost reports whether host is "localhost", a loopback or the
// unspecified address.
func localOnlyHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

// knownServerHost reports whether host can be a public endpoint of the
// server in an allow list: never loopback, the unspecified address or
// "localhost", and a name without a dot only when an administrator set it.
func knownServerHost(host string, setByAdmin bool) bool {
	host = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(host), "["), "]")
	if host == "" || strings.EqualFold(host, "localhost") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsLoopback() && !ip.IsUnspecified()
	}
	return setByAdmin || strings.Contains(host, ".")
}

// ErrResponseServerAddress is an isolation the server can't make safe:
// it can't name its own public API and ID server endpoints.
var ErrResponseServerAddress = errors.New("response: the server's public API and ID server addresses are not known")

// SetResponseEndpoints names where the server's public endpoints come
// from (the console's server info); nil for nowhere, which refuses every
// isolation.
func (s *Server) SetResponseEndpoints(fn func() (ResponseEndpoints, bool)) {
	if fn == nil {
		s.response.endpoints.Store(nil)
		return
	}
	s.response.endpoints.Store(&fn)
}

// responseEndpoints are the public endpoints, false when they aren't
// known.
func (s *Server) responseEndpoints() (ResponseEndpoints, bool) {
	fn := s.response.endpoints.Load()
	if fn == nil {
		return ResponseEndpoints{}, false
	}
	ep, ok := (*fn)()
	if !ok || strings.TrimSpace(ep.API) == "" || strings.TrimSpace(ep.IDServer) == "" {
		return ResponseEndpoints{}, false
	}
	return ep, true
}

// responseAllowList is what an isolated device keeps reaching: the API
// and ID server as devices are configured with them, the relays and relay
// nodes, and the Wazuh manager its agent reports to. It fails with
// ErrResponseServerAddress when the server can't name its API and ID
// server.
func (s *Server) responseAllowList(deviceID string) ([]allowEntry, string, error) {
	ep, ok := s.responseEndpoints()
	if !ok {
		return nil, "", ErrResponseServerAddress
	}
	var entries []allowEntry
	seen := map[string]bool{}
	add := func(role, host string, ports ...allowPort) bool {
		host = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(host), "["), "]")
		// A loopback or unspecified address names no server the device
		// can reach (a relay default of 127.0.0.1): it stays out
		if !validAllowHost(host) || localOnlyHost(host) || len(entries) >= responseAllowMax {
			return false
		}
		var keep []allowPort
		for _, p := range ports {
			key := role + "|" + host + "|" + strconv.Itoa(p.Port) + "|" + p.Proto
			if p.Port < 1 || p.Port > 65535 || seen[key] {
				continue
			}
			seen[key] = true
			keep = append(keep, p)
		}
		if len(keep) > 8 {
			keep = keep[:8]
		}
		if len(keep) == 0 {
			return false
		}
		entries = append(entries, allowEntry{Role: role, Host: host, Ports: keep})
		return true
	}
	apiHost, apiPort, ok := urlHostPort(ep.API)
	if !ok || !knownServerHost(apiHost, ep.APISetByAdmin) || !add("api", apiHost, allowPort{apiPort, "tcp"}) {
		return nil, "", ErrResponseServerAddress
	}
	idHost, idPort := splitHostPortDefault(ep.IDServer, s.cfg.SignalPort)
	if !knownServerHost(idHost, ep.SetByAdmin) || !add("signal", idHost, allowPort{idPort, "tcp"}, allowPort{idPort, "udp"}, allowPort{idPort - 1, "tcp"}, allowPort{idPort + 2, "tcp"}) {
		return nil, "", ErrResponseServerAddress
	}
	for _, server := range s.cfg.GetRendezvousServers() {
		host, port := splitHostPortDefault(server, s.cfg.SignalPort)
		add("signal", host, allowPort{port, "tcp"}, allowPort{port, "udp"}, allowPort{port - 1, "tcp"}, allowPort{port + 2, "tcp"})
	}
	relays := append([]string{ep.Relay}, s.cfg.GetRelayServers()...)
	for _, relay := range relays {
		if strings.TrimSpace(relay) == "" {
			continue
		}
		host, port := splitHostPortDefault(relay, s.cfg.RelayPort)
		add("relay", host, allowPort{port, "tcp"}, allowPort{port + 2, "tcp"})
	}
	if nodes, err := s.db.ListRelayNodes(""); err == nil {
		for _, n := range nodes {
			if n.RevokedAt != nil || n.PublicAddr == "" {
				continue
			}
			host, port := splitHostPortDefault(n.PublicAddr, s.cfg.RelayPort)
			add("relay", host, allowPort{port, "tcp"}, allowPort{port + 2, "tcp"})
		}
	}
	if host, port, ok := s.wazuhManagerOf(deviceID); ok {
		add("wazuh_manager", host, allowPort{port, "tcp"})
	}
	raw, _ := json.Marshal(entries)
	sum := sha256.Sum256(raw)
	return entries, hex.EncodeToString(sum[:]), nil
}

// urlHostPort is the host and port of an http or https address, with the
// scheme's port when it names none.
func urlHostPort(raw string) (string, int, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", 0, false
	}
	port := 80
	if u.Scheme == "https" {
		port = 443
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil {
			return "", 0, false
		}
		port = n
	}
	return u.Hostname(), port, true
}

// wazuhManagerOf is the manager the device's Wazuh agent reports to, as
// its last wazuh_agent report names it.
func (s *Server) wazuhManagerOf(deviceID string) (string, int, bool) {
	snap, err := s.db.GetTelemetrySnapshot(deviceID, "wazuh_agent")
	if err != nil || snap == nil {
		return "", 0, false
	}
	var report struct {
		Manager string `json:"manager"`
	}
	if json.Unmarshal([]byte(snap.Payload), &report) != nil || report.Manager == "" {
		return "", 0, false
	}
	host, port := splitHostPortDefault(report.Manager, 1514)
	return host, port, host != ""
}

// splitHostPortDefault splits host:port, with def when there is no port.
func splitHostPortDefault(addr string, def int) (string, int) {
	addr = strings.TrimSpace(addr)
	if host, port, err := net.SplitHostPort(addr); err == nil {
		if p, err := strconv.Atoi(port); err == nil {
			return host, p
		}
		return host, def
	}
	return addr, def
}

// validAllowHost is a DNS name or one address, as the device takes it.
func validAllowHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for _, r := range label {
			if !(r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
				return false
			}
		}
	}
	return true
}

// ErrResponseStateUnavailable is a state the server couldn't build for a
// device that takes it; the heartbeat answer fails rather than go out
// without it, which the device would count as a silent server.
var ErrResponseStateUnavailable = errors.New("response: the device's state could not be built")

// responseStateWire is the response_state of the sealed answer to a
// device's heartbeat: nil for a device that doesn't take it or a heartbeat
// not signed by its pinned key, ErrResponseStateUnavailable when it can't be
// built.
func (s *Server) responseStateWire(deviceID string, signer []byte) (map[string]any, error) {
	if !s.responseStateTaker(deviceID) {
		return nil, nil
	}
	peer, err := s.db.GetPeer(deviceID)
	if err != nil {
		return nil, ErrResponseStateUnavailable
	}
	if peer == nil || len(signer) == 0 || responseKeyFP(peer.PK) != responseKeyFP(signer) {
		return nil, nil
	}
	return s.buildResponseState(deviceID, signer)
}

// serviceResponseState is the response_state for the device's approved
// background service. Every answer to it has one, or fails: the service
// takes answers without one for a server that no longer speaks this, and
// ends the isolation (docs/device-response.md 5).
func (s *Server) serviceResponseState(deviceID string, deviceKey []byte) (map[string]any, error) {
	if len(deviceKey) == 0 {
		return nil, ErrResponseStateUnavailable
	}
	return s.buildResponseState(deviceID, deviceKey)
}

// buildResponseState is the device's state, bound to its key. Never nil
// without an error.
func (s *Server) buildResponseState(deviceID string, deviceKey []byte) (map[string]any, error) {
	st, err := s.db.Response().GetResponseState(deviceID)
	if err != nil {
		return nil, ErrResponseStateUnavailable
	}
	if st == nil {
		st = &db.ResponseState{DeviceID: deviceID}
	}
	wire := map[string]any{"v": 1, "device_id": deviceID, "key_fp": responseKeyFP(deviceKey), "revision": st.Revision,
		"server_time": responseTime(time.Now()), "it_name": s.responseITName(deviceID),
		"block_sessions": nil, "isolation": nil}
	if st.Blocked {
		wire["block_sessions"] = map[string]any{"since": wireStoredTime(st.BlockedSince), "action_id": st.BlockActionID}
	}
	if st.Isolated {
		entries, version, err := s.responseAllowList(deviceID)
		switch {
		case err == nil && version != st.AllowVersion:
			// Kept with the state, for when the endpoints go away
			if raw, merr := json.Marshal(entries); merr == nil {
				_ = s.db.Response().SaveResponseAllowList(deviceID, string(raw), version)
			}
		case err != nil:
			// The list stored with the isolation goes out instead; only a
			// state that can't be read fails the answer
			entries = nil
			if st.AllowList != "" && json.Unmarshal([]byte(st.AllowList), &entries) != nil {
				entries = nil
			}
			version = st.AllowVersion
		}
		var until, allow any
		if st.IsolatedUntil != "" {
			until = wireStoredTime(st.IsolatedUntil)
		}
		// allow is null only for an isolation taken from the device's report
		// before the server could build a list: the device keeps its own
		// (docs/device-response.md 5.3)
		if len(entries) > 0 {
			allow = map[string]any{"version": version, "entries": entries}
		}
		wire["isolation"] = map[string]any{"since": wireStoredTime(st.IsolatedSince), "until": until,
			"action_id": st.IsolateActionID, "allow": allow}
	}
	return wire, nil
}

// wireStoredTime is a stored RFC 3339 time in the device protocol's form.
func wireStoredTime(stored string) string {
	t, err := time.Parse(time.RFC3339Nano, stored)
	if err != nil {
		return stored
	}
	return responseTime(t)
}

// deviceOrgs are the organizations a device is in, by id.
func (s *Server) deviceOrgs(deviceID string) ([]string, error) {
	return s.db.DeviceOrgIDs(deviceID)
}

// deviceLabelOrg is the organization a response row carries as its label:
// the first of the device's organizations by id, "" for none. Decisions
// never take it: they ask whether a row's organization is one of the
// device's (inOrgs).
func (s *Server) deviceLabelOrg(deviceID string) string {
	orgs, err := s.deviceOrgs(deviceID)
	if err != nil || len(orgs) == 0 {
		return ""
	}
	return orgs[0]
}

// inOrgs reports whether org is one of these organizations of a device;
// "" (set while the device was in none) holds only for a device in none.
func inOrgs(orgs []string, org string) bool {
	if org == "" {
		return len(orgs) == 0
	}
	return slices.Contains(orgs, org)
}
