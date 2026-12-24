package onboard

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/onboard"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
)

// Devices without a desktop (A281 to A284): NeoDesk's service-only
// package on a server has nobody at the computer to click Allow. A
// relayed terminal or file session without a password gets in when the
// server vouches for the account that opened it, as for unattended access
// on the Companion (A279), but with the shell's own rules: Open a shell on
// devices for both (a file session acts with the shell account's rights,
// A283), the account's
// client features, the organization's shell settings and its and the
// device's allowed operators. Session approval and the schedule don't
// apply: they are about a person at the computer.
//
// A managed Mac asks the same way while nobody is signed in (#1283), when
// its organizations switched that on and its background service proves that
// the app is at the login window (api/shell_signed_out.go).

// shellAnswer is POST /api/nd/shell/caller when the server vouches for
// the caller.
type shellAnswer struct {
	Success        bool   `json:"success"`
	Vouched        bool   `json:"vouched"`
	DeviceID       string `json:"device_id"`
	Session        string `json:"session"`
	Kind           string `json:"kind"`
	Helper         string `json:"helper"`
	HelperUsername string `json:"helper_username"`
	Via            string `json:"via"`
	// RunAs is the account the terminal and the file helper run as
	RunAs string `json:"run_as"`
}

// shellKinds are the session kinds a device without a desktop asks
// about, with the permission and the client feature each needs.
var shellKinds = map[string]struct{ permission, feature string }{
	"terminal": {auth.PermDeviceShell, "terminal"},
	"files":    {auth.PermDeviceShell, "file_transfer"},
}

// shellCaller answers POST /api/nd/shell/caller with the body {session,
// secret, kind}: a device without a desktop got a relayed terminal or
// file session without a password and asks whether the server vouches
// for the account that opened it. The device token and the device it
// names were checked in front. Wire format and the table of checks:
// PROTOCOL.md, "Shell and file callers".
func (h *handlers) shellCaller(w http.ResponseWriter, r *http.Request) {
	device := kit.Device(r).DeviceID
	var body struct {
		Session string `json:"session"`
		Secret  string `json:"secret"`
		Kind    string `json:"kind"`
		// SignedOut: the app asks at a Mac's login window (#1283), the
		// second time with the challenge and the service's signature
		SignedOut bool   `json:"signed_out"`
		Challenge string `json:"challenge"`
		Proof     string `json:"proof"`
	}
	if err := kit.Bind(r, &body); err != nil {
		appFail(w, r, http.StatusBadRequest, "invalid_body", "")
		return
	}
	relaySession := strings.TrimSpace(body.Session)
	need, knownKind := shellKinds[body.Kind]
	if relaySession == "" || len(relaySession) > 128 || device == "" || !knownKind {
		appFail(w, r, http.StatusBadRequest, "invalid_body", "")
		return
	}
	notVouched := func(reason string) {
		kit.JSON(w, r, http.StatusConflict, refusal{Error: "not_vouched", Reason: reason})
	}
	if !kit.Secure(r) {
		notVouched("not_https")
		return
	}
	ctx := r.Context()
	var (
		pair               *onboard.UnattendedPair
		refused, challenge string
		account            int64
		err                error
	)
	if secret := strings.TrimSpace(body.Secret); body.SignedOut {
		pair, refused, challenge, account, err = h.sessions.SignedOutCaller(ctx, device, relaySession, secret,
			onboard.SignedOut{Kind: body.Kind, Challenge: body.Challenge, Proof: body.Proof})
	} else {
		pair, refused, account, err = h.sessions.UnattendedCaller(ctx, device, relaySession, secret)
	}
	if err != nil {
		h.log.Error("Shell caller:", err)
		appFail(w, r, http.StatusInternalServerError, "server_error", "")
		return
	}
	if refused == onboard.ErrProofRequired {
		// Nothing is decided yet, and the session isn't claimed
		kit.JSON(w, r, http.StatusConflict, map[string]string{"error": refused, "challenge": challenge})
		return
	}
	who := func(username string) string {
		name := h.personName(ctx, account, username)
		if username == "" || name == username {
			return name
		}
		return name + " (" + username + ")"
	}
	refuse := func(reason string, actor int64, username string) {
		if h.d.Audit != nil && account > 0 {
			details := shellDetails(body.Kind, device, "refused", "helper="+who(username), "reason="+reason, "relay_session="+relaySession)
			if err := h.d.Audit.ForDevice(device).WriteAbout(ctx, actor, account, "shell_caller_refused", details, kit.ClientIP(r)); err != nil {
				h.log.Warn("Audit entry shell_caller_refused failed:", err)
			}
		}
		notVouched(reason)
	}
	if refused != "" {
		if refused == "session_not_open" || account <= 0 || h.d.Authn == nil {
			notVouched(refused)
			return
		}
		acct, err := h.d.Authn.UserByID(ctx, account)
		if err != nil || acct == nil {
			refuse(refused, 0, "")
			return
		}
		refuse(refused, account, acct.Username)
		return
	}
	if h.d.Authn == nil || h.d.Access == nil || pair.Shell == nil {
		notVouched("no_permission")
		return
	}
	acct, err := h.d.Authn.UserByID(ctx, account)
	if err != nil {
		h.log.Error("Shell caller account:", err)
		appFail(w, r, http.StatusInternalServerError, "server_error", "")
		return
	}
	if acct == nil {
		refuse("no_permission", 0, "")
		return
	}
	shell := pair.Shell
	switch {
	case !shell.Headless && !shell.SignedOut:
		refuse("not_headless", account, acct.Username)
		return
	case shell.Login == "device_password":
		refuse("password_login", account, acct.Username)
		return
	case shell.SignedOut && !shell.SignedOutAllowed:
		refuse("signed_out_off", account, acct.Username)
		return
	case body.Kind == "terminal" && !shell.Allowed:
		refuse("shell_off", account, acct.Username)
		return
	case body.Kind == "files" && !shell.FilesAllowed:
		refuse("files_off", account, acct.Username)
		return
	case acct.Disabled.True():
		refuse("no_permission", account, acct.Username)
		return
	}
	role := acct.Role.String
	may, err := h.d.Access.RoleHasEffectivePermission(ctx, role, need.permission)
	if err != nil {
		h.log.Error("Shell caller permission:", err)
		appFail(w, r, http.StatusInternalServerError, "server_error", "")
		return
	}
	if !may || h.d.DeviceGroups == nil || h.d.Backend == nil {
		refuse("no_permission", account, acct.Username)
		return
	}
	dev := h.d.Backend.GetDeviceByID(ctx, device, false)
	inScope, err := h.d.DeviceGroups.UserCanAccessDevice(ctx, &session.User{ID: account, Username: acct.Username, Role: role}, dev)
	if err != nil {
		h.log.Error("Shell caller scope:", err)
		appFail(w, r, http.StatusInternalServerError, "server_error", "")
		return
	}
	if !inScope {
		refuse("no_permission", account, acct.Username)
		return
	}
	off, err := h.d.Access.ClientFeaturesOff(ctx, account)
	if err != nil {
		h.log.Error("Shell caller client features:", err)
		appFail(w, r, http.StatusInternalServerError, "server_error", "")
		return
	}
	if slices.Contains(off, need.feature) {
		refuse("feature_off", account, acct.Username)
		return
	}
	if !operatorAllowed(pair, acct.Username) {
		refuse("operator_not_allowed", account, acct.Username)
		return
	}
	// Files run in a helper process as the shell account too (A283)
	runAs := shell.User
	if runAs == "" {
		refuse("no_shell_user", account, acct.Username)
		return
	}
	if shell.SignedOut && runAs == "root" && !shell.RootAllowed {
		refuse("root_not_allowed", account, acct.Username)
		return
	}
	if h.d.Audit == nil {
		appFail(w, r, http.StatusInternalServerError, "audit_failed", "")
		return
	}
	now := h.now()
	fields := []string{"helper=" + who(acct.Username), "via=" + pair.Via, "run_as=" + runAs}
	if shell.SignedOut {
		fields = append(fields, "signed_in=nobody")
	}
	details := shellDetails(body.Kind, device, "started", append(fields, "relay_session="+relaySession)...)
	if err := h.d.Audit.ForDevice(device).WriteAbout(ctx, account, account, shellAction(body.Kind, "started"), details, kit.ClientIP(r)); err != nil {
		h.log.Error("Shell caller audit:", err)
		appFail(w, r, http.StatusInternalServerError, "audit_failed", "")
		return
	}
	h.d.Unattended.Add(onboard.Vouched{
		Session: relaySession, DeviceID: device, Account: account, Actor: account,
		Helper: who(acct.Username), Via: pair.Via, Since: now, Kind: body.Kind, RunAs: runAs,
	})
	// The connection session carries the kind for a recording to link to;
	// the vouch stands without it
	if err := h.sessions.MarkShellSession(ctx, device, relaySession, body.Kind, acct.Username); err != nil {
		h.log.Warn("Shell caller connection session:", err)
	}
	kit.JSON(w, r, http.StatusOK, shellAnswer{
		Success: true, Vouched: true, DeviceID: device, Session: relaySession, Kind: body.Kind,
		Helper: h.personName(ctx, account, acct.Username), HelperUsername: acct.Username, Via: pair.Via, RunAs: runAs,
	})
}

// operatorAllowed applies the organization's and the device's allowed
// operators: the username, trimmed, must be in each list that has names.
func operatorAllowed(pair *onboard.UnattendedPair, username string) bool {
	username = strings.TrimSpace(username)
	in := func(list []string) bool {
		if len(list) == 0 {
			return true
		}
		for _, name := range list {
			if strings.TrimSpace(name) == username {
				return true
			}
		}
		return false
	}
	if !in(pair.OrgOperators) {
		return false
	}
	return pair.Access == nil || in(pair.Access.AllowedOperators)
}

// shellEnded writes the end of a vouched terminal or file session, with
// how long it ran.
func (h *handlers) shellEnded(v onboard.Vouched, ended time.Time) {
	if h.d.Audit == nil {
		return
	}
	seconds := int64(ended.Sub(v.Since).Round(time.Second) / time.Second)
	if seconds < 0 {
		seconds = 0
	}
	fields := []string{"helper=" + v.Helper}
	if v.RunAs != "" {
		fields = append(fields, "run_as="+v.RunAs)
	}
	fields = append(fields, "started="+v.Since.UTC().Format(time.RFC3339),
		"duration_s="+strconv.FormatInt(seconds, 10), "relay_session="+v.Session)
	details := shellDetails(v.Kind, v.DeviceID, "ended", fields...)
	if err := h.d.Audit.ForDevice(v.DeviceID).WriteAbout(context.Background(), v.Actor, v.Account, shellAction(v.Kind, "ended"), details, ""); err != nil {
		h.log.Warn("Audit entry "+shellAction(v.Kind, "ended")+" failed:", err)
	}
}

// shellAction is the audit action of a terminal or file session's start
// or end: shell_session_started, headless_files_ended and so on.
func shellAction(kind, what string) string {
	if kind == "files" {
		return "headless_files_" + what
	}
	return "shell_session_" + what
}

// shellDetails is the detail line of a shell entry: "Shell session to
// device <id> <what>" (files: "File session to device <id> <what>") and
// key=value fields, as unattendedDetails writes them.
func shellDetails(kind, device, what string, fields ...string) string {
	head := "Shell session to device "
	if kind == "files" {
		head = "File session to device "
	}
	parts := []string{head + auditValue(device) + " " + what}
	for _, f := range fields {
		key, value, _ := strings.Cut(f, "=")
		parts = append(parts, key+"="+auditValue(value))
	}
	return strings.Join(parts, "; ")
}
