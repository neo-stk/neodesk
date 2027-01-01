package api

import (
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/policy"
)

// Devices without a desktop (A281 to A283): NeoDesk's service-only
// package for servers. It says so in its signed heartbeat (product
// neodesk-headless) together with the account it was joined to run its
// shell as and whether it takes root from the console. The console may
// set another account (headless_devices); the device gets it in the
// shell block of GET /api/nd/device-policy and applies it, root only when
// it was joined to take root.

// headlessSKU is the product of the service-only package.
const headlessSKU = "neodesk-headless"

// shellUserPattern is an account name a device can run a shell as: a
// Linux user name, or a Windows one with its domain (DOMAIN\user,
// user@domain). No spaces, no quotes, at most 64 characters.
var shellUserPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@$\\-]{0,63}$`)

// shellUserOf is name trimmed when it is an account name, else "".
func shellUserOf(name string) string {
	name = strings.TrimSpace(name)
	if !shellUserPattern.MatchString(name) {
		return ""
	}
	return name
}

// shellIsRoot reports whether name is the account with every right: root,
// and SYSTEM of a Windows server under its names (the client's
// is_root_name takes root for SYSTEM on Windows too).
func shellIsRoot(name string) bool {
	return name == "root" || strings.EqualFold(name, "system") || strings.EqualFold(name, "localsystem")
}

// shellState is what the server knows about a device's shell.
type shellState struct {
	// Headless: the device's signed heartbeat names the service-only
	// package
	Headless bool `json:"headless"`
	// User is the account the shell runs as: the console's, else the
	// reported one, "" for none (the device then has no shell)
	User string `json:"shell_user"`
	// Source is where User comes from: "console", "device" or "none"
	Source       string `json:"source"`
	ReportedUser string `json:"reported_user"`
	ConsoleUser  string `json:"console_user"`
	// RootAllowed: the device was joined to take root from the console
	RootAllowed bool `json:"root_allowed"`
	// ManagedMac: the approved background service of a Mac says that it
	// opens such sessions while nobody is signed in (shell_signed_out.go)
	ManagedMac bool `json:"managed_mac,omitempty"`
	// NobodySignedIn: that service said so a moment ago, and the Mac is
	// online
	NobodySignedIn bool `json:"nobody_signed_in,omitempty"`
	// SignedOut is whether the Mac's organizations let them in, for the
	// account that asks; nil for another device
	SignedOut *signedOutSwitch `json:"signed_out,omitempty"`
}

// shellStateOf reads a device's shell state.
func (s *Server) shellStateOf(deviceID string) (shellState, error) {
	identity := s.verifiedIdentity(deviceID)
	st := shellState{Headless: identity.ProductSKU == headlessSKU, Source: "none"}
	if st.Headless {
		st.ReportedUser, st.RootAllowed = identity.ShellUser, identity.ShellRoot
	} else if record := s.loadServiceKey(deviceID); record.Approved != nil && record.Shell != nil {
		st.ManagedMac, st.ReportedUser, st.RootAllowed = true, record.Shell.User, record.Shell.Root
		st.NobodySignedIn = s.nobodySignedIn(deviceID, record)
	}
	console, err := s.db.HeadlessShellUser(deviceID)
	if err != nil {
		return st, err
	}
	st.ConsoleUser = console
	switch {
	case console != "":
		st.User, st.Source = console, "console"
	case st.ReportedUser != "":
		st.User, st.Source = st.ReportedUser, "device"
	}
	return st, nil
}

// shellPolicy is the organization's word on shells (security group,
// A281): whether a device without a desktop opens one, how the caller is
// let in ("account": the server vouches; "device_password": the device
// asks its password), and whether file sessions are allowed
// (features.allow_file_transfer).
type shellPolicy struct {
	Allowed      bool   `json:"allowed"`
	Login        string `json:"login"`
	FilesAllowed bool   `json:"files_allowed"`
	// SignedOut: also on a managed Mac while nobody is signed in
	// (shell_signed_out.go); off until it is switched on
	SignedOut bool `json:"signed_out"`
}

// shellPolicyOf reads the shell settings of an organization's policy
// groups; unset is allowed, with the vouch, and off for a Mac nobody is
// signed in on.
func shellPolicyOf(policies map[string]any) shellPolicy {
	p := shellPolicy{Allowed: true, Login: "account", FilesAllowed: true, SignedOut: policy.SwitchedOn(policies, "security", "allow_shell_signed_out")}
	if security, _ := policies["security"].(map[string]any); security != nil {
		if allowed, isBool := security["allow_shell"].(bool); isBool {
			p.Allowed = allowed
		}
		if login, _ := security["shell_login"].(string); login == "device_password" {
			p.Login = login
		}
	}
	if features, _ := policies["features"].(map[string]any); features != nil {
		if allowed, isBool := features["allow_file_transfer"].(bool); isBool {
			p.FilesAllowed = allowed
		}
	}
	return p
}

// deviceShellBlock is the shell block of a device's policy: the account
// the console set ("" when it set none, the device keeps its own) and the
// organization's settings.
func deviceShellBlock(console string, p shellPolicy) map[string]any {
	return map[string]any{"user": console, "allowed": p.Allowed, "login": p.Login, "files_allowed": p.FilesAllowed}
}

// GET /api/peers/{id}/shell: the device's shell state (shellState).
func (s *Server) handleGetPeerShell(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if peer, err := s.db.GetPeer(id); err != nil || peer == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "device not found"})
		return
	}
	s.writeShellState(w, r, id)
}

// writeShellState answers with the device's shell state, as the account
// that asks may see it.
func (s *Server) writeShellState(w http.ResponseWriter, r *http.Request, id string) {
	st, err := s.shellStateOf(id)
	if err == nil && st.ManagedMac {
		var signedOut signedOutSwitch
		signedOut, err = s.signedOutSwitchFor(r, id)
		st.SignedOut = &signedOut
	}
	if err != nil {
		log.Printf("[shell] state of %s: %v", id, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// PUT /api/peers/{id}/shell with {shell_user}: the account the device's
// shell runs as, "" to go back to the one it was joined with. Answers the
// new state, or
//
//	400 {error: "invalid_user"}       not an account name
//	409 {error: "not_headless"}       the device has a desktop and is no
//	                                  managed Mac that opens such sessions
//	409 {error: "root_not_allowed"}   root for a device that doesn't take it
func (s *Server) handlePutPeerShell(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if peer, err := s.db.GetPeer(id); err != nil || peer == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "device not found"})
		return
	}
	var body struct {
		ShellUser *string `json:"shell_user"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || body.ShellUser == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_user"})
		return
	}
	user := strings.TrimSpace(*body.ShellUser)
	if user != "" && shellUserOf(user) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_user"})
		return
	}
	st, err := s.shellStateOf(id)
	if err != nil {
		log.Printf("[shell] state of %s: %v", id, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if !st.Headless && !st.ManagedMac {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not_headless"})
		return
	}
	if shellIsRoot(user) && !st.RootAllowed {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "root_not_allowed"})
		return
	}
	// Set by the person the console acts for, not the console's own key
	if err := s.db.SetHeadlessShellUser(id, user, actorFromCtx(r), time.Now().UTC().Format(time.RFC3339)); err != nil {
		log.Printf("[shell] set user of %s: %v", id, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	s.writeShellState(w, r, id)
}

// shellCallerBlock is the shell part of the in-process caller answer
// (POST /api/unattended/caller): what the console's shell check needs
// about the device besides the account.
func (s *Server) shellCallerBlock(deviceID string, policies map[string]any) (map[string]any, error) {
	st, err := s.shellStateOf(deviceID)
	if err != nil && !db.IsNoRows(err) {
		return nil, err
	}
	p := shellPolicyOf(policies)
	return map[string]any{
		"headless": st.Headless, "user": st.User, "root_allowed": st.RootAllowed,
		"allowed": p.Allowed, "login": p.Login, "files_allowed": p.FilesAllowed,
	}, nil
}

// POST /api/shell/device with {device_id}, in process only: the device's
// part of the caller answer before a session exists, by which the console's
// bridge decides whether an account opens the device's files as the shell
// account. A managed Mac counts as signed out by its service's word
// (nobodySignedIn).
func (s *Server) handleShellDevice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceID string `json:"device_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return
	}
	device := strings.TrimSpace(body.DeviceID)
	if device == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	rule, policies, code := s.callerRule(device)
	if code != "" {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": code})
		return
	}
	if s.nobodySignedIn(device, s.loadServiceKey(device)) {
		shell := rule["shell"].(map[string]any)
		shell["signed_out"], shell["signed_out_allowed"] = true, shellPolicyOf(policies).SignedOut
	}
	writeJSON(w, http.StatusOK, rule)
}

// POST /api/shell/session with {device_id, session, kind, username}, in
// process only: the console vouched for a terminal or file session of a
// device without a desktop, and the connection session of the relay
// session gets the kind and the account (A284), which a recording links
// to.
func (s *Server) handleShellSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceID string `json:"device_id"`
		Session  string `json:"session"`
		Kind     string `json:"kind"`
		Username string `json:"username"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return
	}
	device, session := strings.TrimSpace(body.DeviceID), strings.TrimSpace(body.Session)
	if device == "" || session == "" || len(session) > 128 || (body.Kind != "terminal" && body.Kind != "files") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	if err := s.db.MarkConnectionSessionKind(session, device, body.Kind, body.Username); err != nil {
		log.Printf("[shell] connection session of %s: %v", device, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}
