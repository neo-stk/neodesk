package onboard

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/onboard"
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

// shellRules are the shell's rules on the console's services, for the
// device's question and for the browser's bridge (ShellFiles).
func shellRules(d *kit.Deps) onboard.ShellRules {
	var r onboard.ShellRules
	if d.Access != nil {
		r.Permission, r.FeaturesOff = d.Access.RoleHasEffectivePermission, d.Access.ClientFeaturesOff
	}
	if d.DeviceGroups != nil {
		r.CanAccess = d.DeviceGroups.UserCanAccessDevice
	}
	if d.Backend != nil {
		r.Device = func(ctx context.Context, id string) *goapi.Object { return d.Backend.GetDeviceByID(ctx, id, false) }
	}
	return r
}

// ShellFiles is why an account doesn't open a device's files as its shell
// account, "" when it does, by the same rules before a session exists.
func ShellFiles(d *kit.Deps) func(ctx context.Context, userID int64, deviceID string) (string, error) {
	rules, sessions := shellRules(d), onboard.NewSessions(d.GoAPI, nil)
	return func(ctx context.Context, userID int64, deviceID string) (string, error) {
		acct, err := d.Authn.UserByID(ctx, userID)
		if err != nil {
			return "", err
		}
		if acct == nil {
			return "no_permission", nil
		}
		pair, err := sessions.ShellDevice(ctx, deviceID)
		if err != nil {
			return "", err
		}
		return rules.Refusal(ctx, onboard.ShellFiles, deviceID, shellCallerOf(userID, acct), pair)
	}
}

// shellCallerOf is the account as the rules read it.
func shellCallerOf(id int64, acct *authn.Account) onboard.ShellCaller {
	return onboard.ShellCaller{ID: id, Username: acct.Username, Role: acct.Role.String, Disabled: acct.Disabled.True()}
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
	if relaySession == "" || len(relaySession) > 128 || device == "" || !onboard.IsShellKind(body.Kind) {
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
	reason, err := shellRules(h.d).Refusal(ctx, body.Kind, device, shellCallerOf(account, acct), pair)
	if err != nil {
		h.log.Error("Shell caller:", err)
		appFail(w, r, http.StatusInternalServerError, "server_error", "")
		return
	}
	if reason != "" {
		refuse(reason, account, acct.Username)
		return
	}
	// Files run in a helper process as the shell account too (A283)
	shell, runAs := pair.Shell, pair.Shell.User
	if h.d.Audit == nil {
		appFail(w, r, http.StatusInternalServerError, "audit_failed", "")
		return
	}
	now := h.now()
	fields := []string{"helper=" + who(acct.Username), "via=" + pair.Via, "run_as=" + runAs}
	if shell.SignedOut {
		fields = append(fields, "signed_in=no_one")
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
	return auditlog.Line(head+auditlog.Value(device)+" "+what, fields...)
}
