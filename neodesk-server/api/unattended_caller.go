package api

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
	eventsModule "github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/policy/unattended"
	"github.com/neodeskapp/neodesk/neodesk-server/relay"
)

// Unattended callers (UNATTENDED-CONTRACT.md, A279): the Companion lets a
// relayed caller in without someone at the computer clicking Allow only
// when the server vouches for the caller. The Companion asks the console
// with its device token (POST /api/nd/unattended/caller, wire format in
// console/routes/onboard/PROTOCOL.md); the console asks this route which
// account opened the relay session and what the device's policy is, then
// checks the account and the rule itself.
//
// The relay session is the anchor, as for quick support callers: signal
// names the account on the ticket (the console's browser viewer with its
// console session, or NeoDesk Desktop signed in with a client session
// token), the relay pairs exactly two sides on it, and a spent uuid is
// never issued again. One claim per uuid is shared with the quick support
// route, so a session is vouched once, whichever route asks.

// unattendedVia names who opened a relay session with an account.
const (
	viaConsole = "console"
	viaDesktop = "desktop"
)

// POST /api/unattended/caller with {device_id, session, secret}, in
// process only: the account behind the live relay session to device_id and
// how it opened it, once per session and only in the session's first
// minute, when secret is the caller secret signal handed the initiator
// (checked before the claim), with the device's inputs of the rule:
//
//	200 {account, via, mode, org_operators, access, shell}
//	409 {error, account?}   session_not_open, no_secret, wrong_secret,
//	                        too_late, already_used, no_account
//
// access is the device's access policy, null without one. account rides
// along on too_late and already_used when the session names one.
func (s *Server) handleUnattendedCaller(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceID string `json:"device_id"`
		Session  string `json:"session"`
		Secret   string `json:"secret"`
		// SignedOut: the app asks at a Mac's login window
		// (shell_signed_out.go)
		SignedOut *signedOutQuestion `json:"signed_out"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return
	}
	device, session := strings.TrimSpace(body.DeviceID), strings.TrimSpace(body.Session)
	if device == "" || session == "" || len(session) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session_required"})
		return
	}
	refuse := func(code string, account int64) {
		out := map[string]any{"error": code}
		if account > 0 {
			out["account"] = account
		}
		writeJSON(w, http.StatusConflict, out)
	}
	pair, live := s.signinLive(session)
	if !live || pair.Target != device {
		refuse("session_not_open", 0)
		return
	}
	// The relay UUID travels in plain text: only the caller secret signal
	// handed the initiator proves the caller, checked before the claim
	if bad := relay.CheckCallerSecret(pair, body.Secret); bad != "" {
		refuse(bad, 0)
		return
	}
	now := s.signinNow()
	if pair.Since.IsZero() || now.Sub(pair.Since) > supportCallerMaxAge {
		refuse("too_late", pair.Account)
		return
	}
	if q := body.SignedOut; q != nil {
		if s.approvedServiceKey(device) == nil {
			refuse("no_approved_key", pair.Account)
			return
		}
		challenge := shellChallenge{Device: device, Session: session, Kind: q.Kind, Account: pair.Account, At: now.UnixMilli()}
		if q.Challenge == "" {
			sealed, err := s.sealShellChallenge(challenge)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
				return
			}
			writeJSON(w, http.StatusConflict, map[string]any{"error": "proof_required", "challenge": sealed})
			return
		}
		if !s.answersShellChallenge(*q, challenge, body.Secret, now) {
			refuse("proof_invalid", pair.Account)
			return
		}
	}
	if !s.callerUses.claim(session, now) {
		refuse("already_used", pair.Account)
		return
	}
	via := ""
	switch {
	case pair.Account <= 0:
	case pair.Initiator == webRemoteInitiator:
		// The browser viewer of a signed-in console session; a guest's
		// bridge names no account and no console session
		if pair.ConsoleSession != "" {
			via = viaConsole
		}
	default:
		// NeoDesk Desktop signed in to NeoDesk: signal took the account
		// from its client session token
		via = viaDesktop
	}
	if via == "" {
		refuse("no_account", 0)
		return
	}
	orgIDs, err := s.db.DeviceOrgIDs(device)
	if err != nil {
		log.Printf("[unattended] organizations of %s: %v", device, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	// An organization policy that can't be read, or has another shape than
	// the policy check stores, refuses: guessing could let everyone in
	policies, err := s.policiesOfDevice(device, orgIDs)
	if err != nil {
		log.Printf("[unattended] organization policy of %s: %v", device, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	mode, operators, err := unattended.OrgInputs(policies)
	if err != nil {
		log.Printf("[unattended] organization policy of %s: %v", device, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "policy_invalid"})
		return
	}
	if operators == nil {
		operators = []string{}
	}
	policy, err := s.db.GetAccessPolicy(device)
	if err != nil && !db.IsNoRows(err) {
		log.Printf("[unattended] access policy of %s: %v", device, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if err != nil {
		policy = nil
	}
	// The shell check of a device without a desktop (A282) asks the same
	// session; the console decides which rule applies
	shell, err := s.shellCallerBlock(device, policies)
	if err != nil {
		log.Printf("[unattended] shell of %s: %v", device, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if body.SignedOut != nil {
		shell["signed_out"], shell["signed_out_allowed"] = true, shellPolicyOf(policies).SignedOut
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"account":       pair.Account,
		"via":           via,
		"mode":          mode,
		"org_operators": operators,
		"access":        unattended.FromDB(policy),
		"shell":         shell,
	})
}

// SetClock replaces the clock the caller checks and the saved sign-in
// read (time.Now when nil). Tests set it to step past the first minute.
func (s *Server) SetClock(now func() time.Time) { s.now = now }

// relayEndedHook is who hears that the relay ended a session: the console
// in this process, which writes the end of an unattended session it
// vouched for.
type relayEndedHook struct {
	fn atomic.Pointer[func(uuid string)]
}

// SetRelayEnded names who hears of the relay's session ends (the
// console's RelayEnded); nil for nobody.
func (s *Server) SetRelayEnded(fn func(uuid string)) {
	if fn == nil {
		s.relayEnded.fn.Store(nil)
		return
	}
	s.relayEnded.fn.Store(&fn)
}

// RelayEnded passes the relay's end of the session uuid on (the relay's
// SessionReporter calls it).
func (s *Server) RelayEnded(uuid string) {
	if s == nil {
		return
	}
	if fn := s.relayEnded.fn.Load(); fn != nil {
		(*fn)(uuid)
	}
	if s.eventBus != nil && uuid != "" {
		s.eventBus.Publish(eventsModule.Event{Type: eventsModule.EventConnectionEnded, Data: map[string]string{"relay_uuid": uuid}})
	}
}
