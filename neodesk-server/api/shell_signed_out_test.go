package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	"github.com/neodeskapp/neodesk/neodesk-server/relay"
)

// signShell is the service's answer to a challenge.
func (r *rootService) signShell(challenge, secret string) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(r.key, shellProofText(challenge, secret)))
}

// admit makes the service's key the approved one.
func (r *rootService) admit(shell *rootShell) {
	r.t.Helper()
	device := base64.StdEncoding.EncodeToString(r.device.Public().(ed25519.PublicKey))
	if err := r.srv.storeServiceKey(r.id, serviceKeyRecord{Approved: &serviceKey{Key: r.text(), DeviceKey: device}, Shell: shell}); err != nil {
		r.t.Fatal(err)
	}
}

// A Mac's app at the login window has to bring a signature of the approved
// service key over a challenge made for this session, this kind, this
// account and this minute. Whatever is wrong refuses, and leaves the session
// for the right answer, which counts once.
func TestTheCallerQuestionAtTheLoginWindowNeedsTheServicesSignature(t *testing.T) {
	srv, id, _, devicePriv, _, _ := newConnectionModeFixture(t)
	now := time.Unix(1_800_000_000, 0)
	srv.now = func() time.Time { return now }
	account := int64(5)
	srv.signinLiveFn = func(uuid string) (relay.LivePair, bool) {
		return relay.LivePair{Initiator: webRemoteInitiator, Target: id, Account: account, ConsoleSession: "console-1",
			Since: now.Add(-time.Second), CallerSecretHash: relay.CallerSecretHash("secret-of-" + uuid)}, true
	}
	ask := func(session string, q signedOutQuestion) (int, map[string]any) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"device_id": id, "session": session, "secret": "secret-of-" + session, "signed_out": q})
		rec := httptest.NewRecorder()
		srv.handleUnattendedCaller(rec, httptest.NewRequest(http.MethodPost, "/api/unattended/caller", bytes.NewReader(body)))
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	refused := func(why, want string, session string, q signedOutQuestion) {
		t.Helper()
		if code, out := ask(session, q); code != http.StatusConflict || out["error"] != want {
			t.Errorf("%s: %d %v, want %s", why, code, out, want)
		}
	}
	challengeOf := func(session, kind string) string {
		t.Helper()
		_, out := ask(session, signedOutQuestion{Kind: kind})
		if out["error"] != "proof_required" {
			t.Fatalf("the first question: %v", out)
		}
		return out["challenge"].(string)
	}

	root := newRootService(t, srv, id, devicePriv)
	refused("no approved key", "no_approved_key", "s1", signedOutQuestion{Kind: "terminal"})
	root.admit(&rootShell{User: "ops"})

	challenge := challengeOf("s1", "terminal")
	right := signedOutQuestion{Kind: "terminal", Challenge: challenge, Proof: root.signShell(challenge, "secret-of-s1")}
	with := func(change func(*signedOutQuestion)) signedOutQuestion {
		q := right
		change(&q)
		return q
	}
	stranger := newRootService(t, srv, id, devicePriv)
	other := challengeOf("s2", "terminal")
	refused("no signature", "proof_invalid", "s1", with(func(q *signedOutQuestion) { q.Proof = "" }))
	refused("another key's signature", "proof_invalid", "s1", with(func(q *signedOutQuestion) { q.Proof = stranger.signShell(challenge, "secret-of-s1") }))
	refused("a signature for another caller's secret", "proof_invalid", "s1", with(func(q *signedOutQuestion) { q.Proof = root.signShell(challenge, "secret-of-s2") }))
	refused("another kind", "proof_invalid", "s1", with(func(q *signedOutQuestion) { q.Kind = "files" }))
	refused("another session's challenge", "proof_invalid", "s1", with(func(q *signedOutQuestion) {
		q.Challenge, q.Proof = other, root.signShell(other, "secret-of-s1")
	}))
	forged := base64.RawURLEncoding.EncodeToString([]byte(`{"device":"`+id+`","session":"s1","kind":"terminal","account":5,"at":1800000000000}`)) + "." +
		base64.RawURLEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))
	refused("a challenge this server didn't make", "proof_invalid", "s1", with(func(q *signedOutQuestion) {
		q.Challenge, q.Proof = forged, root.signShell(forged, "secret-of-s1")
	}))
	account = 6
	refused("another account", "proof_invalid", "s1", right)
	account = 5
	now = now.Add(shellChallengeMaxAge + time.Second)
	refused("a challenge from before", "proof_invalid", "s1", right)
	now = now.Add(-shellChallengeMaxAge - time.Second)

	// Taken back between the challenge and the answer
	if err := root.decide("withdraw", root.fingerprint()); err != nil {
		t.Fatal(err)
	}
	refused("a key that isn't approved any more", "no_approved_key", "s1", right)
	root.admit(&rootShell{User: "ops"})

	code, out := ask("s1", right)
	shell, _ := out["shell"].(map[string]any)
	if code != http.StatusOK || shell["signed_out"] != true || shell["headless"] != false || shell["user"] != "ops" || shell["signed_out_allowed"] != false {
		t.Fatalf("the right answer: %d %v", code, out)
	}
	refused("the same answer again", "already_used", "s1", right)
}

// The account and the word on root of a managed Mac come from its approved
// service, never from the app's heartbeat, and go with the approval.
func TestAManagedMacsShellIsItsServicesWord(t *testing.T) {
	srv, id, uuid, devicePriv, responsePub, responsePriv := newConnectionModeFixture(t)
	state := func() map[string]any {
		t.Helper()
		_, st := shellCall(t, srv, http.MethodGet, id, auth.RoleAdmin, "")
		return st
	}
	app := map[string]any{"id": id, "uuid": uuid, "product_sku": companionSKU, "shell_user": "root", "shell_root": true, "modified_at": 0}
	postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, devicePriv, 1, app, responsePub))
	if st := state(); st["managed_mac"] == true || st["shell_user"] != "" || st["root_allowed"] != false {
		t.Fatalf("the app's word counts: %v", st)
	}
	if code, out := shellCall(t, srv, http.MethodPut, id, auth.RoleAdmin, `{"shell_user":"ops"}`); code != http.StatusConflict || out["error"] != "not_headless" {
		t.Errorf("an account for a Mac without a service: %d %v", code, out)
	}

	ask := func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, raw), responsePriv)
	}
	root := newRootService(t, srv, id, devicePriv)
	says := map[string]any{"shell": map[string]any{"user": "ops", "root": false}}
	ask(root.seal(1, says, responsePub))
	if st := state(); st["managed_mac"] == true {
		t.Fatalf("a service that waits counts: %v", st)
	}
	if err := root.decide("approve", root.fingerprint()); err != nil {
		t.Fatal(err)
	}
	ask(root.seal(2, says, responsePub))
	if st := state(); st["managed_mac"] != true || st["shell_user"] != "ops" || st["source"] != "device" || st["headless"] != false {
		t.Fatalf("the approved service's word: %v", st)
	}
	if code, out := shellCall(t, srv, http.MethodPut, id, auth.RoleAdmin, `{"shell_user":"root"}`); code != http.StatusConflict || out["error"] != "root_not_allowed" {
		t.Errorf("root without the Mac's word: %d %v", code, out)
	}
	if code, out := shellCall(t, srv, http.MethodPut, id, auth.RoleAdmin, `{"shell_user":"deploy"}`); code != http.StatusOK || out["shell_user"] != "deploy" || out["source"] != "console" {
		t.Errorf("the console's account: %d %v", code, out)
	}
	if err := root.decide("withdraw", root.fingerprint()); err != nil {
		t.Fatal(err)
	}
	if st := state(); st["managed_mac"] == true || st["reported_user"] != "" {
		t.Errorf("after the approval was taken back: %v", st)
	}
}

// The bridge learns from the approved service whether nobody is signed in at
// a Mac. Only a recent word of a Mac that is online counts; without one
// somebody is.
func TestNobodyIsSignedInOnlyByTheServicesRecentWord(t *testing.T) {
	srv, id, uuid, devicePriv, responsePub, responsePriv := newConnectionModeFixture(t)
	now := time.Now().Truncate(time.Second)
	srv.now = func() time.Time { return now }
	online := func(last time.Time) { srv.peers.Put(&peer.Entry{ID: id, LastReg: last}) }
	online(now)
	check := func(why string, want bool) {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.handleShellDevice(rec, httptest.NewRequest(http.MethodPost, "/api/shell/device", bytes.NewReader([]byte(`{"device_id":"`+id+`"}`))))
		var out struct {
			Shell map[string]any `json:"shell"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		_, st := shellCall(t, srv, http.MethodGet, id, auth.RoleAdmin, "")
		approved, _ := srv.serviceKeyView(id)["approved"].(map[string]any)
		if got := [3]bool{out.Shell["signed_out"] == true, st["nobody_signed_in"] == true, approved["nobody_signed_in"] == true}; rec.Code != http.StatusOK || got != [3]bool{want, want, want} {
			t.Errorf("%s: %d %v, want %v", why, rec.Code, got, want)
		}
	}
	root, seq := newRootService(t, srv, id, devicePriv), uint64(1)
	says := func(shell map[string]any) {
		t.Helper()
		seq++
		openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, root.seal(seq, map[string]any{"shell": shell}, responsePub)), responsePriv)
	}
	out := map[string]any{"user": "ops", "signed_in": false}
	says(out)
	check("a service that waits for approval", false)
	if err := root.decide("approve", root.fingerprint()); err != nil {
		t.Fatal(err)
	}
	check("approved, and it said nothing since", false)
	says(map[string]any{"user": "ops"})
	check("a service that doesn't say", false)
	says(out)
	check("nobody is signed in", true)
	says(map[string]any{"user": "ops", "signed_in": true})
	check("somebody signed in", false)
	says(out)
	now = now.Add(signedOutReportMaxAge)
	check("the word is as old as it may be", true)
	now = now.Add(time.Second)
	check("the word is too old", false)
	says(out)
	check("it said so again", true)
	online(time.Now().Add(-time.Hour))
	check("the Mac is offline", false)
	online(time.Now())
	if err := root.decide("withdraw", root.fingerprint()); err != nil {
		t.Fatal(err)
	}
	check("the approval was taken back", false)
}

// Sessions while nobody is signed in need every organization of the Mac,
// and only who may see an organization reads its name.
func TestEveryOrganizationHasToOpenAMacNobodyIsSignedInOn(t *testing.T) {
	srv, id, _, devicePriv, _, _ := newConnectionModeFixture(t)
	newRootService(t, srv, id, devicePriv).admit(&rootShell{User: "ops"})
	see := func(role string) map[string]any {
		t.Helper()
		_, st := shellCall(t, srv, http.MethodGet, id, role, "")
		out, _ := st["signed_out"].(map[string]any)
		return out
	}
	if got := see(auth.RoleGlobalAdmin); got["allowed"] != false || len(got["blocked_by"].([]any)) != 0 {
		t.Errorf("without an organization: %v", got)
	}
	for _, org := range []string{"one", "two"} {
		if err := srv.db.CreateOrganization(&db.Organization{ID: org, Name: "Org " + org, Slug: org, Settings: "{}"}); err != nil {
			t.Fatal(err)
		}
		if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: org, DeviceID: id}); err != nil {
			t.Fatal(err)
		}
	}
	set := func(org, value string) {
		t.Helper()
		if err := srv.db.SetOrgSetting(org, "policy_security", value); err != nil {
			t.Fatal(err)
		}
	}
	if got := see(auth.RoleGlobalAdmin); got["allowed"] != false || len(got["blocked_by"].([]any)) != 0 {
		t.Errorf("nobody switched it on, so nobody blocks it: %v", got)
	}
	set("one", `{"allow_shell_signed_out":true}`)
	got := see(auth.RoleGlobalAdmin)
	by, _ := got["blocked_by"].([]any)
	if got["allowed"] != false || len(by) != 1 || by[0].(map[string]any)["name"] != "Org two" || got["blocked_elsewhere"] != false {
		t.Errorf("one organization of two: %v", got)
	}
	if got := see(auth.RoleViewer); got["allowed"] != false || len(got["blocked_by"].([]any)) != 0 || got["blocked_elsewhere"] != true {
		t.Errorf("an account outside the blocking organization reads: %v", got)
	}
	orgs, _ := srv.db.DeviceOrgIDs(id)
	if merged, err := srv.policiesOfDevice(id, orgs); err != nil || shellPolicyOf(merged).SignedOut {
		t.Errorf("the caller check lets one organization decide: %v %v", merged, err)
	}
	set("two", `{"allow_shell_signed_out":true}`)
	if got := see(auth.RoleViewer); got["allowed"] != true || got["blocked_elsewhere"] != false {
		t.Errorf("both switched it on: %v", got)
	}
	if merged, _ := srv.policiesOfDevice(id, orgs); !shellPolicyOf(merged).SignedOut {
		t.Errorf("the caller check refuses what both allow: %v", merged)
	}
}
