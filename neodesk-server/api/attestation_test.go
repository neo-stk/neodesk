package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	cryptoRand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	bdcrypto "github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// softChip is the TPM simulator for the tests: a software P-256 key that
// signs binding and challenge messages exactly as a real chip key does.
type softChip struct{ key *ecdsa.PrivateKey }

func newSoftChip(t *testing.T) *softChip {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), cryptoRand.Reader)
	if err != nil {
		t.Fatalf("chip key: %v", err)
	}
	return &softChip{key: key}
}

func (c *softChip) pubSEC1() []byte {
	x := c.key.PublicKey.X.Bytes()
	y := c.key.PublicKey.Y.Bytes()
	out := make([]byte, p256PointLen)
	out[0] = 4
	copy(out[33-len(x):33], x)
	copy(out[65-len(y):65], y)
	return out
}

func (c *softChip) pubB64() string { return base64.StdEncoding.EncodeToString(c.pubSEC1()) }

func (c *softChip) sign(t *testing.T, message []byte) []byte {
	t.Helper()
	digest := sha256.Sum256(message)
	r, s, err := ecdsa.Sign(cryptoRand.Reader, c.key, digest[:])
	if err != nil {
		t.Fatalf("chip sign: %v", err)
	}
	out := make([]byte, p256SigLen)
	rb, sb := r.Bytes(), s.Bytes()
	copy(out[32-len(rb):32], rb)
	copy(out[64-len(sb):64], sb)
	return out
}

var attestDeviceSeq atomic.Uint64

// attestServer builds a server instance over a database — several of them
// over one database stand in for the replicas behind one address.
func attestServer(t *testing.T, database db.Database) *Server {
	t.Helper()
	keyPair, err := bdcrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("server key: %v", err)
	}
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	srv.SetKeyPair(keyPair)
	srv.SetAuditLogger(audit.NewLogger(""))
	return srv
}

// registerDevice adds a device with a unique id and its registered key.
func registerDevice(t *testing.T, database db.Database) (string, ed25519.PublicKey) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(cryptoRand.Reader)
	if err != nil {
		t.Fatalf("device key: %v", err)
	}
	deviceID := "attestdev" + strconv.FormatUint(attestDeviceSeq.Add(1), 10)
	if err := database.UpsertPeer(&db.Peer{ID: deviceID, UUID: "u-" + deviceID, PK: pub, Hostname: "office-pc"}); err != nil {
		t.Fatalf("UpsertPeer: %v", err)
	}
	return deviceID, pub
}

// newAttestFixture builds a server and a registered device with a unique id.
func newAttestFixture(t *testing.T) (*Server, string, ed25519.PublicKey) {
	t.Helper()
	database := testSetupDB(t)
	deviceID, pub := registerDevice(t, database)
	return attestServer(t, database), deviceID, pub
}

// report runs the binding report as the app sends it: with a chip, or (chip
// nil) a device that has none. Returns the status the handler reported.
func attReport(t *testing.T, srv *Server, deviceID string, identity []byte, chip *softChip) string {
	t.Helper()
	body := map[string]any{"platform_data": map[string]any{}}
	if chip != nil {
		nonce := "bind-nonce"
		sig := chip.sign(t, attestBindingMessage(deviceID, identity, chip.pubSEC1(), nonce))
		body["platform_data"] = map[string]any{"attestation": map[string]any{
			"chip_kind":     "tpm",
			"chip_pub":      chip.pubB64(),
			"ed25519_pub":   base64.StdEncoding.EncodeToString(identity),
			"binding_nonce": nonce,
			"binding_sig":   base64.StdEncoding.EncodeToString(sig),
		}}
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/peers/"+deviceID+"/attestation", bytes.NewReader(raw))
	req.SetPathValue("id", deviceID)
	rec := httptest.NewRecorder()
	srv.handlePostAttestation(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("report: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Status string `json:"status"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	return out.Status
}

// getChallenge fetches a fresh challenge nonce and the recheck flag.
func attGetChallenge(t *testing.T, srv *Server, deviceID string) (string, bool) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/peers/"+deviceID+"/attestation/challenge", nil)
	req.SetPathValue("id", deviceID)
	rec := httptest.NewRecorder()
	srv.handleGetAttestationChallenge(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("get challenge: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Nonce   string `json:"nonce"`
		Recheck bool   `json:"recheck"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	return out.Nonce, out.Recheck
}

// answer posts a chip's signature over a challenge nonce.
func attAnswer(t *testing.T, srv *Server, deviceID string, identity []byte, chip *softChip, nonce string) (verified bool, status string, staleNonce bool) {
	t.Helper()
	sig := chip.sign(t, attestChallengeMessage(deviceID, identity, nonce))
	body, _ := json.Marshal(map[string]string{"nonce": nonce, "signature": base64.StdEncoding.EncodeToString(sig)})
	req := httptest.NewRequest(http.MethodPost, "/api/peers/"+deviceID+"/attestation/challenge", bytes.NewReader(body))
	req.SetPathValue("id", deviceID)
	rec := httptest.NewRecorder()
	srv.handlePostAttestationChallenge(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Verified   bool   `json:"verified"`
		Status     string `json:"status"`
		StaleNonce bool   `json:"stale_nonce"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	return out.Verified, out.Status, out.StaleNonce
}

// prove is the app's steady cycle: report, get a challenge, answer it.
func attProve(t *testing.T, srv *Server, deviceID string, identity []byte, chip *softChip) string {
	t.Helper()
	attReport(t, srv, deviceID, identity, chip)
	nonce, _ := attGetChallenge(t, srv, deviceID)
	_, status, _ := attAnswer(t, srv, deviceID, identity, chip, nonce)
	return status
}

func attStatusOf(t *testing.T, srv *Server, deviceID string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/attestation/"+deviceID, nil)
	req.SetPathValue("id", deviceID)
	rec := httptest.NewRecorder()
	srv.handleGetAttestation(rec, req)
	var out struct {
		Status string `json:"status"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	return out.Status
}

func attSetAction(t *testing.T, srv *Server, deviceID, action, chipHash string) (int, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"action": action, "chip_hash": chipHash})
	req := httptest.NewRequest(http.MethodPut, "/api/attestation/"+deviceID, bytes.NewReader(body))
	req.SetPathValue("id", deviceID)
	rec := httptest.NewRecorder()
	srv.handleSetAttestation(rec, req)
	var out struct {
		Status string `json:"status"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Status
}

// TestAttestationBeforeTheDeviceKey: an app that has just joined can prove its
// chip before its key is registered. Both routes say so with a code, by which
// the app tries again soon, and nothing is recorded. A device that can't be
// read gets no such code.
func TestAttestationBeforeTheDeviceKey(t *testing.T) {
	database := testSetupDB(t)
	srv := attestServer(t, database)
	deviceID, identity := registerDevice(t, database)
	if err := database.UpsertPeer(&db.Peer{ID: deviceID + "new", UUID: "u-new", Hostname: "office-pc"}); err != nil {
		t.Fatal(err)
	}
	chip := newSoftChip(t)
	send := func(id, route string, body map[string]any, handler http.HandlerFunc) (int, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/peers/"+id+route, bytes.NewReader(raw))
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		handler(rec, req)
		var out struct {
			Code string `json:"code"`
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.Code
	}
	report := func(id string) (int, string) {
		t.Helper()
		sig := chip.sign(t, attestBindingMessage(id, identity, chip.pubSEC1(), "bind"))
		return send(id, "/attestation", map[string]any{"platform_data": map[string]any{"attestation": map[string]any{
			"chip_kind": "tpm", "chip_pub": chip.pubB64(), "ed25519_pub": base64.StdEncoding.EncodeToString(identity),
			"binding_nonce": "bind", "binding_sig": base64.StdEncoding.EncodeToString(sig),
		}}}, srv.handlePostAttestation)
	}

	if status, code := report(deviceID + "new"); status != http.StatusBadRequest || code != "no_device_key" {
		t.Errorf("report without a key: %d %q, want 400 no_device_key", status, code)
	}
	if got := attStatusOf(t, srv, deviceID+"new"); got != "unknown" {
		t.Errorf("the refused report left the status %q", got)
	}
	nonce, _ := attGetChallenge(t, srv, deviceID+"new")
	answer := map[string]any{"nonce": nonce, "signature": base64.StdEncoding.EncodeToString(make([]byte, p256SigLen))}
	if status, code := send(deviceID+"new", "/attestation/challenge", answer, srv.handlePostAttestationChallenge); status != http.StatusBadRequest || code != "no_device_key" {
		t.Errorf("answer without a key: %d %q, want 400 no_device_key", status, code)
	}

	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if status, code := report(deviceID); status != http.StatusInternalServerError || code != "" {
		t.Errorf("a device that can't be read: %d %q, want 500 without a code", status, code)
	}
}

// TestAttestationFirstTime: a first report binds the chip (pending) and the
// first challenge answer verifies.
func TestAttestationFirstTime(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	if s := attReport(t, srv, deviceID, id, chip); s != attestStatePending {
		t.Fatalf("first report = %q, want pending", s)
	}
	nonce, _ := attGetChallenge(t, srv, deviceID)
	verified, status, _ := attAnswer(t, srv, deviceID, id, chip, nonce)
	if !verified || status != attestStateVerified {
		t.Fatalf("first answer verified=%v status=%q", verified, status)
	}
}

// TestAttestationDaily: a steady device re-proving stays verified.
func TestAttestationDaily(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip)
	if s := attProve(t, srv, deviceID, id, chip); s != attestStateVerified {
		t.Fatalf("daily re-proof = %q, want verified", s)
	}
}

// TestAttestationChipChangedAcceptedVerified: a new chip shows chip_changed;
// its challenge answer is noted but does not verify; the admin accepts the
// chip they saw, and only then does a fresh challenge verify.
func TestAttestationChipChangedAcceptedVerified(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	newChip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip)

	if s := attReport(t, srv, deviceID, id, newChip); s != attestStateChipChanged {
		t.Fatalf("new chip report = %q, want chip_changed", s)
	}
	// The new chip answers while chip_changed: noted, not verified.
	nonce, _ := attGetChallenge(t, srv, deviceID)
	verified, status, _ := attAnswer(t, srv, deviceID, id, newChip, nonce)
	if verified || status != attestStateChipChanged {
		t.Fatalf("new chip answer before accept: verified=%v status=%q", verified, status)
	}

	// Accept with a stale hash → 409; with the right hash → pending.
	if code, _ := attSetAction(t, srv, deviceID, "accept", "deadbeef"); code != http.StatusConflict {
		t.Fatalf("accept wrong hash: %d, want 409", code)
	}
	if code, st := attSetAction(t, srv, deviceID, "accept", attestChipHash(newChip.pubB64())); code != http.StatusOK || st != attestStatePending {
		t.Fatalf("accept: %d %q", code, st)
	}
	if s := attProve(t, srv, deviceID, id, newChip); s != attestStateVerified {
		t.Fatalf("after accept = %q, want verified", s)
	}
}

// TestAttestationAcceptOnlyWhenChanged: accept is refused when the chip has
// not changed.
func TestAttestationAcceptOnlyWhenChanged(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip)
	if code, _ := attSetAction(t, srv, deviceID, "accept", attestChipHash(chip.pubB64())); code != http.StatusConflict {
		t.Fatalf("accept a steady device: %d, want 409", code)
	}
}

// TestAttestationTwoComputers: a copy reports its chip, then the original
// reports the known chip — both answer as this device. The finding is sticky
// red and survives a good answer until an admin acts.
func TestAttestationTwoComputers(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	copyChip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip)

	if s := attReport(t, srv, deviceID, id, copyChip); s != attestStateChipChanged {
		t.Fatalf("copy report = %q, want chip_changed", s)
	}
	if s := attReport(t, srv, deviceID, id, chip); s != attestStateTwoComputers {
		t.Fatalf("original back = %q, want two_computers", s)
	}
	// A good answer does not clear it.
	if s := attProve(t, srv, deviceID, id, chip); s != attestStateTwoComputers {
		t.Fatalf("good answer under two_computers = %q, want two_computers", s)
	}
	// The admin keeps the original chip; it re-proves to verified.
	if code, st := attSetAction(t, srv, deviceID, "accept", attestChipHash(chip.pubB64())); code != http.StatusOK || st != attestStatePending {
		t.Fatalf("accept original: %d %q", code, st)
	}
	if s := attProve(t, srv, deviceID, id, chip); s != attestStateVerified {
		t.Fatalf("after accept = %q, want verified", s)
	}
}

// TestAttestationRevokedIsSticky: once revoked, a good report and answer keep
// it revoked until an admin lifts it.
func TestAttestationRevokedIsSticky(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip)
	if code, st := attSetAction(t, srv, deviceID, "revoke", ""); code != http.StatusOK || st != attestStateRevoked {
		t.Fatalf("revoke: %d %q", code, st)
	}
	if s := attProve(t, srv, deviceID, id, chip); s != attestStateRevoked {
		t.Fatalf("good proof under revoke = %q, want revoked", s)
	}
	// A different chip under revoke also stays revoked.
	if s := attReport(t, srv, deviceID, id, newSoftChip(t)); s != attestStateRevoked {
		t.Fatalf("chip change under revoke = %q, want revoked", s)
	}
	if code, st := attSetAction(t, srv, deviceID, "lift", ""); code != http.StatusOK || st != attestStatePending {
		t.Fatalf("lift: %d %q", code, st)
	}
	if s := attProve(t, srv, deviceID, id, chip); s != attestStateVerified {
		t.Fatalf("after lift = %q, want verified", s)
	}
}

// TestAttestationLostNonceNoChange: a replayed or unknown nonce changes
// nothing; the device just gets a new challenge.
func TestAttestationLostNonceNoChange(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	attReport(t, srv, deviceID, id, chip)
	nonce, _ := attGetChallenge(t, srv, deviceID)
	if v, _, _ := attAnswer(t, srv, deviceID, id, chip, nonce); !v {
		t.Fatal("first answer should verify")
	}
	// The same nonce again: already used → no change.
	_, status, stale := attAnswer(t, srv, deviceID, id, chip, nonce)
	if !stale || status != attestStateVerified {
		t.Fatalf("replayed nonce: stale=%v status=%q, want stale and still verified", stale, status)
	}
	// An unknown nonce: no change.
	_, status, stale = attAnswer(t, srv, deviceID, id, chip, "never-issued")
	if !stale || status != attestStateVerified {
		t.Fatalf("unknown nonce: stale=%v status=%q", stale, status)
	}
}

// TestAttestationWrongSignatureFails: a valid nonce with a wrong signature
// (a clone that cannot sign) is failed.
func TestAttestationWrongSignatureFails(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	clone := newSoftChip(t)
	attReport(t, srv, deviceID, id, chip)
	nonce, _ := attGetChallenge(t, srv, deviceID)
	if v, status, _ := attAnswer(t, srv, deviceID, id, clone, nonce); v || status != attestStateFailed {
		t.Fatalf("clone answer: verified=%v status=%q, want failed", v, status)
	}
}

// TestAttestationReportedNoChip: a bound device that reports no chip (BIOS
// toggle, or a chip-less copy) shows "reported without its security chip"
// and stays visible even after the chip comes back and proves itself, until
// an administrator clears it.
func TestAttestationReportedNoChip(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip)

	// The chip is switched off and the device reports none.
	if s := attReport(t, srv, deviceID, id, nil); s != attestStateReportedNoChip {
		t.Fatalf("no-chip report from a bound device = %q, want reported_no_chip", s)
	}
	// The chip comes back and the device proves it — but the finding stays
	// visible; the original's report must not silently erase it.
	if s := attProve(t, srv, deviceID, id, chip); s != attestStateReportedNoChip {
		t.Fatalf("after the chip returned = %q, want reported_no_chip (still visible)", s)
	}
	// An administrator confirms it; then the normal (verified) state shows.
	if code, _ := attSetAction(t, srv, deviceID, "clear", ""); code != http.StatusOK {
		t.Fatalf("clear: %d", code)
	}
	if s := attStatusOf(t, srv, deviceID); s != attestStateVerified {
		t.Fatalf("after clear = %q, want verified", s)
	}
}

// TestAttestationNoChipClearsRecheck: a "Check now" on a bound device that
// then reports no chip is answered by that report. The recheck must clear, or
// the device keeps re-reporting no chip on every poll.
func TestAttestationNoChipClearsRecheck(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip)

	req := httptest.NewRequest(http.MethodPost, "/api/attestation/"+deviceID+"/recheck", nil)
	req.SetPathValue("id", deviceID)
	rec := httptest.NewRecorder()
	srv.handleRecheckAttestation(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("recheck: %d %s", rec.Code, rec.Body.String())
	}
	if _, recheck := attGetChallenge(t, srv, deviceID); !recheck {
		t.Fatal("the challenge GET should flag the recheck before the report")
	}

	// The device answers by reporting no chip; the recheck clears.
	attReport(t, srv, deviceID, id, nil)
	if _, recheck := attGetChallenge(t, srv, deviceID); recheck {
		t.Fatal("a no-chip report should clear the recheck, not leave it re-reporting")
	}
}

// TestAttestationRecheckClearsOnAnyAnswer: a "Check now" on a device whose
// chip changed (its answers do not verify until an admin accepts the new
// chip) must still clear once the device answers the challenge — otherwise it
// opens the chip on every poll for good.
func TestAttestationRecheckClearsOnAnyAnswer(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip) // verified

	// A different chip reports: chip_changed.
	newChip := newSoftChip(t)
	if s := attReport(t, srv, deviceID, id, newChip); s != attestStateChipChanged {
		t.Fatalf("report a different chip = %q, want chip_changed", s)
	}

	// An administrator asks for a fresh proof.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/attestation/"+deviceID+"/recheck", nil)
	req.SetPathValue("id", deviceID)
	srv.handleRecheckAttestation(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("recheck: %d %s", rec.Code, rec.Body.String())
	}
	nonce, recheck := attGetChallenge(t, srv, deviceID)
	if !recheck {
		t.Fatal("the challenge GET should flag the recheck before the answer")
	}

	// The device answers with the new chip: it does not verify (still
	// chip_changed), but the recheck must clear all the same.
	if verified, status, _ := attAnswer(t, srv, deviceID, id, newChip, nonce); verified || status != attestStateChipChanged {
		t.Fatalf("answer while chip_changed: verified=%v status=%q, want false/chip_changed", verified, status)
	}
	if _, recheck := attGetChallenge(t, srv, deviceID); recheck {
		t.Fatal("recheck must clear on a finished answer, even one that does not verify")
	}
}

// TestAttestationNoChipStaysNeutral: a device that never had a chip stays
// neutral and has no recheck action.
func TestAttestationNoChipStaysNeutral(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	if s := attReport(t, srv, deviceID, id, nil); s != attestStateNone {
		t.Fatalf("no-chip report = %q, want none", s)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/attestation/"+deviceID+"/recheck", nil)
	req.SetPathValue("id", deviceID)
	rec := httptest.NewRecorder()
	srv.handleRecheckAttestation(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("recheck no-chip device: %d, want 409", rec.Code)
	}
}

// TestAttestationDeviceDeleted: a hard delete removes the attestation record
// with the device's other data.
func TestAttestationDeviceDeleted(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip)
	if s := attStatusOf(t, srv, deviceID); s != attestStateVerified {
		t.Fatalf("before delete = %q", s)
	}
	if err := srv.db.HardDeletePeer(deviceID); err != nil {
		t.Fatalf("HardDeletePeer: %v", err)
	}
	rec, err := srv.loadAttestRecord(deviceID)
	if err != nil {
		t.Fatalf("load after delete: %v", err)
	}
	if rec.ChipPub != "" || rec.Status != "" {
		t.Fatalf("attestation record survived the delete: %+v", rec)
	}
	if s := attStatusOf(t, srv, deviceID); s != "unknown" {
		t.Fatalf("after delete = %q, want unknown", s)
	}
}

// TestAttestationStaleAfterSilence: a verified device gone silent past the
// stale window is no longer green.
func TestAttestationStaleAfterSilence(t *testing.T) {
	rec := &attestRecord{ChipPub: "x", Status: attestStateVerified, LastVerified: time.Now().UTC().Add(-attestStaleAfter - time.Hour).Format(time.RFC3339)}
	if s := attestDisplayStatus(rec, time.Now().UTC(), time.Time{}); s != attestStateStale {
		t.Fatalf("old verification = %q, want stale", s)
	}
	rec.LastVerified = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if s := attestDisplayStatus(rec, time.Now().UTC(), time.Time{}); s != attestStateVerified {
		t.Fatalf("recent verification = %q, want verified", s)
	}
}

// attCheckNow presses "Check now" and returns the status it answers.
func attCheckNow(t *testing.T, srv *Server, deviceID string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/attestation/"+deviceID+"/recheck", nil)
	req.SetPathValue("id", deviceID)
	rec := httptest.NewRecorder()
	srv.handleRecheckAttestation(rec, req)
	var out struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("recheck: %d %s", rec.Code, rec.Body.String())
	}
	return out.Status
}

// checkedDevice is a verified device in an organization that refuses
// sessions, after an administrator's "Check now".
func checkedDevice(t *testing.T) (*Server, string, ed25519.PublicKey, *softChip) {
	t.Helper()
	srv, id, identity := newAttestFixture(t)
	attestOrg(t, srv.db, "org-check", id)
	setSecurityPolicy(t, srv.db, "org-check", `{"refuse_unverified_sessions":true}`)
	chip := newSoftChip(t)
	attProve(t, srv, id, identity, chip)
	if s := attCheckNow(t, srv, id); s != attestStateVerified {
		t.Fatalf("after Check now = %q, want verified", s)
	}
	return srv, id, identity, chip
}

// expectCheck compares the status, the marker and whether sessions are refused.
func expectCheck(t *testing.T, srv *Server, id, status string, checking bool) {
	t.Helper()
	got := attGet(t, srv, id, context.Background())
	if got["status"] != status || (got["checking"] == true) != checking {
		t.Errorf("status %v, checking %v; want %s, %v", got["status"], got["checking"], status, checking)
	}
	if refused := refuses(t, srv.db, id); refused != (status != attestStateVerified) {
		t.Errorf("sessions refused %v while %s", refused, status)
	}
}

// ageCheck makes the "Check now" older and sets the device's last sign of
// life, both as time before now.
func ageCheck(t *testing.T, srv *Server, id string, asked, seen time.Duration) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := srv.updateAttestRecord(id, func(rec *attestRecord) { rec.Recheck = now.Add(-asked).Format(time.RFC3339) }); err != nil {
		t.Fatal(err)
	}
	p, err := srv.db.GetPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	p.LastOnline = httpx.TimeOf(now.Add(-seen))
	if err := srv.db.UpsertPeer(p); err != nil {
		t.Fatal(err)
	}
	if p, _ = srv.db.GetPeer(id); p.LastOnline.Sub(now.Add(-seen)).Abs() > time.Second {
		t.Fatalf("last sign of life %v, want %v ago", p.LastOnline, seen)
	}
}

// TestCheckNowKeepsAVerifiedDeviceUsable: during an administrator's "Check
// now" the last proof still counts, with a marker beside it, so nobody is
// locked out; the device's answer decides (#1465).
func TestCheckNowKeepsAVerifiedDeviceUsable(t *testing.T) {
	t.Run("a good answer renews it", func(t *testing.T) {
		srv, id, identity, chip := checkedDevice(t)
		expectCheck(t, srv, id, attestStateVerified, true)
		if _, recheck := attGetChallenge(t, srv, id); !recheck {
			t.Error("the device doesn't hear of the Check now")
		}
		if s := attProve(t, srv, id, identity, chip); s != attestStateVerified {
			t.Errorf("after the proof = %q", s)
		}
		expectCheck(t, srv, id, attestStateVerified, false)
	})
	t.Run("a wrong answer fails it at once, and a report doesn't undo that", func(t *testing.T) {
		srv, id, identity, chip := checkedDevice(t)
		nonce, _ := attGetChallenge(t, srv, id)
		attAnswer(t, srv, id, identity, newSoftChip(t), nonce)
		expectCheck(t, srv, id, attestStateFailed, false)
		attReport(t, srv, id, identity, chip)
		expectCheck(t, srv, id, attestStatePending, false)
	})
	t.Run("online for ten minutes without an answer", func(t *testing.T) {
		srv, id, _, _ := checkedDevice(t)
		ageCheck(t, srv, id, 9*time.Minute, 0)
		expectCheck(t, srv, id, attestStateVerified, true)
		ageCheck(t, srv, id, 11*time.Minute, 0)
		expectCheck(t, srv, id, attestStatePending, false)
		// Asking again gives no more time, nor does going offline now
		if s := attCheckNow(t, srv, id); s != attestStatePending {
			t.Errorf("Check now again = %q, want pending", s)
		}
		ageCheck(t, srv, id, 60*time.Minute, 45*time.Minute)
		expectCheck(t, srv, id, attestStatePending, false)
	})
	t.Run("offline before the ten minutes were over", func(t *testing.T) {
		srv, id, _, _ := checkedDevice(t)
		ageCheck(t, srv, id, 60*time.Minute, 55*time.Minute)
		expectCheck(t, srv, id, attestStateVerified, true)
	})
}

// TestCheckNowDoesNotSoftenTheStrictCases: what needs a fresh proof before a
// device counts still does, also when it happens during a "Check now".
func TestCheckNowDoesNotSoftenTheStrictCases(t *testing.T) {
	for name, happens := range map[string]func(t *testing.T, srv *Server, id string, identity ed25519.PublicKey, chip *softChip){
		"a new registration": func(t *testing.T, srv *Server, id string, _ ed25519.PublicKey, _ *softChip) {
			if err := NewDeviceProofs(srv.db).RequireFreshProof(id); err != nil {
				t.Fatal(err)
			}
		},
		"a new key": func(t *testing.T, srv *Server, id string, _ ed25519.PublicKey, _ *softChip) {
			key, _, err := ed25519.GenerateKey(cryptoRand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			if err := srv.replaceDeviceKey(id, base64.StdEncoding.EncodeToString(key)); err != nil {
				t.Fatal(err)
			}
		},
		"an accepted chip": func(t *testing.T, srv *Server, id string, identity ed25519.PublicKey, _ *softChip) {
			replacement := newSoftChip(t)
			attReport(t, srv, id, identity, replacement)
			attSetAction(t, srv, id, "accept", attestChipHash(replacement.pubB64()))
		},
		"a chosen computer": func(t *testing.T, srv *Server, id string, identity ed25519.PublicKey, chip *softChip) {
			attReport(t, srv, id, identity, newSoftChip(t))
			if s := attReport(t, srv, id, identity, chip); s != attestStateTwoComputers {
				t.Fatalf("both reported = %q", s)
			}
			attSetAction(t, srv, id, "accept", attestChipHash(chip.pubB64()))
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, id, identity, chip := checkedDevice(t)
			happens(t, srv, id, identity, chip)
			expectCheck(t, srv, id, attestStatePending, false)
			// Check now can't turn the wait into a proof
			if s := attCheckNow(t, srv, id); s != attestStatePending {
				t.Errorf("Check now after it = %q, want pending", s)
			}
			expectCheck(t, srv, id, attestStatePending, false)
		})
	}
}

// TestTheHeartbeatAsksForAProof: the answer to the app's heartbeat says
// prove_now while an administrator waits for a proof, and not after a new
// registration, when the apps prove themselves unasked.
func TestTheHeartbeatAsksForAProof(t *testing.T) {
	srv, id, identity := newAttestFixture(t)
	asks := func() bool {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(`{"id":"`+id+`","uuid":"u-`+id+`"}`))
		req.RemoteAddr = "198.51.100.10:1234"
		rec := httptest.NewRecorder()
		srv.handleClientHeartbeat(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("heartbeat: %d %s", rec.Code, rec.Body.String())
		}
		return out["prove_now"] == true
	}
	first, second := newSoftChip(t), newSoftChip(t)
	if asks() {
		t.Error("a device without a record is asked")
	}
	attProve(t, srv, id, identity, first)
	if asks() {
		t.Error("a verified device is asked")
	}
	attCheckNow(t, srv, id)
	if !asks() {
		t.Error("Check now doesn't reach the heartbeat")
	}
	attProve(t, srv, id, identity, first)
	if asks() {
		t.Error("asked again after the proof")
	}
	if err := NewDeviceProofs(srv.db).RequireFreshProof(id); err != nil {
		t.Fatal(err)
	}
	if asks() {
		t.Error("asked for a proof after a new registration")
	}
	attReport(t, srv, id, identity, second)
	attSetAction(t, srv, id, "accept", attestChipHash(second.pubB64()))
	if !asks() {
		t.Error("an accepted chip doesn't reach the heartbeat")
	}
	attSetAction(t, srv, id, "revoke", "")
	if asks() {
		t.Error("a revoked device is asked")
	}
}

// TestAttestationConcurrentRequests: two reports of one device at once never
// corrupt the record (the per-device lock serialises load/change/save).
func TestAttestationConcurrentRequests(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); attReport(t, srv, deviceID, id, chip) }()
		go func() {
			defer wg.Done()
			nonce, _ := attGetChallenge(t, srv, deviceID)
			attAnswer(t, srv, deviceID, id, chip, nonce)
		}()
	}
	wg.Wait()
	// The record is still coherent and the device stays a known, verified one.
	loaded, err := srv.loadAttestRecord(deviceID)
	if err != nil {
		t.Fatalf("load after concurrency: %v", err)
	}
	if loaded.ChipPub != chip.pubB64() {
		t.Fatalf("the bound chip changed under concurrency")
	}
	if s := attStatusOf(t, srv, deviceID); s != attestStateVerified && s != attestStatePending {
		t.Fatalf("status after concurrency = %q", s)
	}
}

// TestAttestationSurfacedOnPolicy: the device policy answer carries the
// attestation state, which the console reads.
func TestAttestationSurfacedOnPolicy(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip)

	req := httptest.NewRequest(http.MethodGet, "/api/peers/"+deviceID+"/policy", nil)
	req.SetPathValue("id", deviceID)
	req = req.WithContext(context.WithValue(req.Context(), ctxKeyRole, auth.RoleGlobalAdmin))
	rec := httptest.NewRecorder()
	srv.handleGetPeerPolicy(rec, req)
	var policy struct {
		Attestation map[string]any `json:"attestation"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &policy); err != nil {
		t.Fatalf("decode policy: %v", err)
	}
	if policy.Attestation["status"] != attestStateVerified {
		t.Fatalf("policy attestation = %v, want verified", policy.Attestation)
	}
}

// TestAttestationListHidesChipKeys: the admin list returns records with chip
// short-hashes, never the raw keys.
func TestAttestationListHidesChipKeys(t *testing.T) {
	srv, deviceID, id := newAttestFixture(t)
	chip := newSoftChip(t)
	attProve(t, srv, deviceID, id, chip)

	req := httptest.NewRequest(http.MethodGet, "/api/attestation", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKeyRole, auth.RoleGlobalAdmin))
	rec := httptest.NewRecorder()
	srv.handleListAttestations(rec, req)
	var out struct {
		Records []map[string]any `json:"records"`
		Total   int              `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	found := false
	for _, r := range out.Records {
		if r["device_id"] == deviceID {
			found = true
			if _, leaked := r["chip_pub"]; leaked {
				t.Fatal("the list must not expose the bound chip key")
			}
			if r["chip_hash"] != attestChipHash(chip.pubB64()) {
				t.Fatalf("chip_hash = %v", r["chip_hash"])
			}
		}
	}
	if !found {
		t.Fatalf("device not in the list (total %d)", out.Total)
	}
}

// crossInstanceSequence runs a proof where the challenge is issued by one
// server instance and answered on another, then concurrent reports from
// both, against one shared database — the replicas-behind-one-address case.
func crossInstanceSequence(t *testing.T, database db.Database) {
	t.Helper()
	srv1 := attestServer(t, database)
	srv2 := attestServer(t, database)
	deviceID, id := registerDevice(t, database)
	chip := newSoftChip(t)

	// Bind on srv1.
	if s := attReport(t, srv1, deviceID, id, chip); s != attestStatePending {
		t.Fatalf("report on srv1 = %q, want pending", s)
	}
	// Challenge issued by srv1, answered on srv2: the open challenge is in the
	// database, so srv2 knows the nonce.
	nonce, _ := attGetChallenge(t, srv1, deviceID)
	verified, status, _ := attAnswer(t, srv2, deviceID, id, chip, nonce)
	if !verified || status != attestStateVerified {
		t.Fatalf("answer on srv2: verified=%v status=%q", verified, status)
	}
	// The nonce is single-use across instances: replayed on srv1 → no change.
	_, status, stale := attAnswer(t, srv1, deviceID, id, chip, nonce)
	if !stale || status != attestStateVerified {
		t.Fatalf("replay on srv1: stale=%v status=%q", stale, status)
	}

	// Concurrent reports from both instances must not corrupt the record.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); attReport(t, srv1, deviceID, id, chip) }()
		go func() { defer wg.Done(); attReport(t, srv2, deviceID, id, chip) }()
	}
	wg.Wait()
	rec, err := srv1.loadAttestRecord(deviceID)
	if err != nil {
		t.Fatalf("load after concurrency: %v", err)
	}
	if rec.ChipPub != chip.pubB64() {
		t.Fatalf("the bound chip changed under concurrent instances")
	}
}

// TestAttestationCrossInstanceSQLite runs the sequence with two instances
// over one SQLite database, so it always runs locally.
func TestAttestationCrossInstanceSQLite(t *testing.T) {
	crossInstanceSequence(t, testSetupDB(t))
}

// TestAttestationTwoInstancesOnePostgres runs the same sequence with two
// instances over one PostgreSQL, the real replicas case. It skips without a
// test database (CI sets NEODESK_TEST_POSTGRES_DSN).
func TestAttestationTwoInstancesOnePostgres(t *testing.T) {
	dsn := os.Getenv("NEODESK_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("NEODESK_TEST_POSTGRES_DSN is not set")
	}
	database, err := db.OpenPostgres(dsn)
	if err != nil {
		t.Fatalf("OpenPostgres: %v", err)
	}
	defer database.Close()
	if err := database.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	crossInstanceSequence(t, database)
}

// attCall posts body to a device handler as if the device called from address.
func attCall(t *testing.T, srv *Server, deviceID, address string, h http.HandlerFunc, path string, body any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.SetPathValue("id", deviceID)
	req.RemoteAddr = address + ":40000"
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

// attProveFrom is attProve from an address.
func attProveFrom(t *testing.T, srv *Server, deviceID string, identity []byte, chip *softChip, address string) string {
	t.Helper()
	sig := chip.sign(t, attestBindingMessage(deviceID, identity, chip.pubSEC1(), "bind"))
	attCall(t, srv, deviceID, address, srv.handlePostAttestation, "/api/peers/"+deviceID+"/attestation",
		map[string]any{"platform_data": map[string]any{"attestation": map[string]any{
			"chip_kind": "tpm", "chip_pub": chip.pubB64(), "ed25519_pub": base64.StdEncoding.EncodeToString(identity),
			"binding_nonce": "bind", "binding_sig": base64.StdEncoding.EncodeToString(sig),
		}}})
	nonce, _ := attGetChallenge(t, srv, deviceID)
	answer := chip.sign(t, attestChallengeMessage(deviceID, identity, nonce))
	out := attCall(t, srv, deviceID, address, srv.handlePostAttestationChallenge, "/api/peers/"+deviceID+"/attestation/challenge",
		map[string]string{"nonce": nonce, "signature": base64.StdEncoding.EncodeToString(answer)})
	return out["status"].(string)
}

// attGet is one device's record as the console reads it.
func attGet(t *testing.T, srv *Server, deviceID string, ctx context.Context) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/attestation/"+deviceID, nil).WithContext(ctx)
	req.SetPathValue("id", deviceID)
	rec := httptest.NewRecorder()
	srv.handleGetAttestation(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("record: %v", err)
	}
	return out
}

// backdate moves the chips' first-seen times apart, since they count seconds.
func backdate(t *testing.T, srv *Server, deviceID, known, other string) {
	t.Helper()
	if _, err := srv.updateAttestRecord(deviceID, func(rec *attestRecord) { rec.KnownSince, rec.OtherSince = known, other }); err != nil {
		t.Fatal(err)
	}
}

// TestAttestationChooseTheRealComputer: while two computers answer, the
// record tells them apart, an accept has to name one of the two, and whichever
// is chosen verifies. The other one's answers no longer count, and its next
// report brings the finding back, not a changed chip (#1465).
func TestAttestationChooseTheRealComputer(t *testing.T) {
	const early, late = "2026-12-01T08:00:00Z", "2026-12-30T08:00:00Z"
	const atOriginal, atCopy = "192.0.2.10", "198.51.100.20"
	for _, pickCopy := range []bool{false, true} {
		t.Run(map[bool]string{false: "the known chip", true: "the other chip"}[pickCopy], func(t *testing.T) {
			srv, id, identity := newAttestFixture(t)
			original, clone := newSoftChip(t), newSoftChip(t)
			attProveFrom(t, srv, id, identity, original, atOriginal)
			attProveFrom(t, srv, id, identity, clone, atCopy)
			if s := attProveFrom(t, srv, id, identity, original, atOriginal); s != attestStateTwoComputers {
				t.Fatalf("both answered = %q, want two_computers", s)
			}
			backdate(t, srv, id, early, late)
			// Another report doesn't make the copy look newer
			if s := attProveFrom(t, srv, id, identity, clone, atCopy); s != attestStateTwoComputers {
				t.Fatalf("the copy again = %q, want two_computers", s)
			}

			got := attGet(t, srv, id, context.Background())
			originalHash, cloneHash := attestChipHash(original.pubB64()), attestChipHash(clone.pubB64())
			for key, want := range map[string]any{
				"chip_hash": originalHash, "known_since": early, "chip_address": atOriginal,
				"other_chip_hash": cloneHash, "other_since": late, "other_address": atCopy,
				"first_chip_hash": originalHash,
			} {
				if got[key] != want {
					t.Errorf("%s = %v, want %v", key, got[key], want)
				}
			}
			for _, key := range []string{"chip_answered", "other_answered"} {
				if at, err := time.Parse(time.RFC3339, fmt.Sprint(got[key])); err != nil || time.Since(at) > time.Minute {
					t.Errorf("%s = %v, want now", key, got[key])
				}
			}

			for _, hash := range []string{"", attestChipHash(newSoftChip(t).pubB64())} {
				if code, _ := attSetAction(t, srv, id, "accept", hash); code != http.StatusConflict {
					t.Errorf("accept with the chip %q: %d, want 409", hash, code)
				}
			}
			if s := attStatusOf(t, srv, id); s != attestStateTwoComputers {
				t.Fatalf("after the refused accepts = %q, want two_computers", s)
			}

			chosen, rejected, chosenHash, rejectedHash, rejectedSince := original, clone, originalHash, cloneHash, late
			if pickCopy {
				chosen, rejected, chosenHash, rejectedHash, rejectedSince = clone, original, cloneHash, originalHash, early
			}
			if code, s := attSetAction(t, srv, id, "accept", chosenHash); code != http.StatusOK || s != attestStatePending {
				t.Fatalf("choose: %d %q, want pending", code, s)
			}
			// An answer the rejected chip still had under way
			nonce, _ := attGetChallenge(t, srv, id)
			if v, s, _ := attAnswer(t, srv, id, identity, rejected, nonce); v || s != attestStatePending {
				t.Errorf("an answer of the rejected chip: %v %q, want pending", v, s)
			}
			if _, recheck := attGetChallenge(t, srv, id); !recheck {
				t.Error("an answer of the rejected chip must not count as the chosen one's")
			}
			if s := attProve(t, srv, id, identity, chosen); s != attestStateVerified {
				t.Fatalf("the chosen chip proves itself = %q, want verified", s)
			}

			if s := attReport(t, srv, id, identity, rejected); s != attestStateTwoComputers {
				t.Fatalf("the rejected chip reports again = %q, want two_computers", s)
			}
			got = attGet(t, srv, id, context.Background())
			if got["chip_hash"] != chosenHash || got["other_chip_hash"] != rejectedHash || got["other_since"] != rejectedSince || got["first_chip_hash"] != originalHash {
				t.Errorf("the finding is back with %v", got)
			}

			// Changing one's mind: the chip rejected before becomes the bound one
			if code, _ := attSetAction(t, srv, id, "accept", rejectedHash); code != http.StatusOK {
				t.Fatalf("choose the other one now: %d", code)
			}
			if s := attProve(t, srv, id, identity, rejected); s != attestStateVerified {
				t.Errorf("the chip chosen in the end = %q, want verified", s)
			}
			if s := attReport(t, srv, id, identity, chosen); s != attestStateTwoComputers {
				t.Errorf("the chip chosen before = %q, want two_computers", s)
			}
		})
	}
}

// TestAttestationNewMainboardAfterAChoice: a chip nobody has seen is still a
// changed chip after a choice, and accepting it works as before.
func TestAttestationNewMainboardAfterAChoice(t *testing.T) {
	srv, id, identity := newAttestFixture(t)
	original, clone, mainboard := newSoftChip(t), newSoftChip(t), newSoftChip(t)
	attProve(t, srv, id, identity, original)
	attReport(t, srv, id, identity, clone)
	attReport(t, srv, id, identity, original)
	attSetAction(t, srv, id, "accept", attestChipHash(original.pubB64()))
	attProve(t, srv, id, identity, original)
	if s := attProve(t, srv, id, identity, mainboard); s != attestStateChipChanged {
		t.Fatalf("a new chip = %q, want chip_changed", s)
	}
	if code, _ := attSetAction(t, srv, id, "accept", ""); code != http.StatusConflict {
		t.Errorf("accept without a chip: %d, want 409", code)
	}
	if code, s := attSetAction(t, srv, id, "accept", attestChipHash(mainboard.pubB64())); code != http.StatusOK || s != attestStatePending {
		t.Fatalf("accept the new chip: %d %q", code, s)
	}
	if s := attProve(t, srv, id, identity, mainboard); s != attestStateVerified {
		t.Errorf("the new chip = %q, want verified", s)
	}
	if s := attReport(t, srv, id, identity, clone); s != attestStateTwoComputers {
		t.Errorf("the copy rejected before = %q, want two_computers", s)
	}
}

// TestAttestationSaysWhenItNeedsHTTPS: on a server without HTTPS the Linux
// and macOS devices that never answered are listed with the reason. With
// HTTPS, and for a caller that doesn't say, nothing changes.
func TestAttestationSaysWhenItNeedsHTTPS(t *testing.T) {
	database := testSetupDB(t)
	srv := attestServer(t, database)
	pub, _, err := ed25519.GenerateKey(cryptoRand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for id, p := range map[string]db.Peer{
		"linuxbox":  {OS: "linux / Ubuntu 24.04", PK: pub, Hostname: "build"},
		"macbook":   {OS: "Mac OS / 15.2", PK: pub},
		"winbox":    {OS: "windows / 11", PK: pub},
		"agentonly": {OS: "linux / Debian 12"},
		"answered":  {OS: "linux / Debian 12", PK: pub},
	} {
		p.ID, p.UUID = id, "u-"+id
		if err := database.UpsertPeer(&p); err != nil {
			t.Fatal(err)
		}
	}
	attReport(t, srv, "answered", pub, nil)

	admin := context.WithValue(context.Background(), ctxKeyRole, auth.RoleGlobalAdmin)
	needing := func(ctx context.Context) (list []string, total int) {
		rec := httptest.NewRecorder()
		srv.handleListAttestations(rec, httptest.NewRequest(http.MethodGet, "/api/attestation", nil).WithContext(ctx))
		var out struct {
			Records []struct {
				DeviceID   string `json:"device_id"`
				Status     string `json:"status"`
				NeedsHTTPS bool   `json:"needs_https"`
			} `json:"records"`
			Total int `json:"total"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		for _, r := range out.Records {
			if r.NeedsHTTPS && r.Status == "unknown" {
				list = append(list, r.DeviceID)
			}
		}
		slices.Sort(list)
		return list, out.Total
	}
	if got, total := needing(WithServerHTTPS(admin, false)); !slices.Equal(got, []string{"linuxbox", "macbook"}) || total != 3 {
		t.Errorf("without HTTPS: %v of %d, want linuxbox and macbook of 3", got, total)
	}
	for name, ctx := range map[string]context.Context{"with HTTPS": WithServerHTTPS(admin, true), "not told": admin} {
		if got, total := needing(ctx); len(got) != 0 || total != 1 {
			t.Errorf("%s: %v of %d, want none of 1", name, got, total)
		}
	}
	for id, want := range map[string]bool{"linuxbox": true, "winbox": false, "answered": false, "nobody": false} {
		if got := attGet(t, srv, id, WithServerHTTPS(admin, false))["needs_https"] == true; got != want {
			t.Errorf("%s needs HTTPS: %v, want %v", id, got, want)
		}
	}
}

// TestAttestationReplacedChipComesBack: an accepted new chip replaces the old
// one, which is remembered with the date it was first seen. If it reports
// again, the "new mainboard" was a copy: two computers, not another changed
// chip (#1465).
func TestAttestationReplacedChipComesBack(t *testing.T) {
	const early, late = "2026-12-01T08:00:00Z", "2026-12-30T08:00:00Z"
	srv, id, identity := newAttestFixture(t)
	old, replacement := newSoftChip(t), newSoftChip(t)
	attProve(t, srv, id, identity, old)
	if s := attProve(t, srv, id, identity, replacement); s != attestStateChipChanged {
		t.Fatalf("a new chip = %q, want chip_changed", s)
	}
	backdate(t, srv, id, early, late)
	if code, _ := attSetAction(t, srv, id, "accept", attestChipHash(replacement.pubB64())); code != http.StatusOK {
		t.Fatalf("accept the new chip: %d", code)
	}
	if s := attProve(t, srv, id, identity, replacement); s != attestStateVerified {
		t.Fatalf("the new chip = %q, want verified", s)
	}
	if s := attReport(t, srv, id, identity, old); s != attestStateTwoComputers {
		t.Fatalf("the replaced chip reports again = %q, want two_computers", s)
	}
	got := attGet(t, srv, id, context.Background())
	oldHash := attestChipHash(old.pubB64())
	if got["other_chip_hash"] != oldHash || got["other_since"] != early || got["first_chip_hash"] != oldHash {
		t.Errorf("the replaced chip is back as %v, want %s first seen %s", got, oldHash, early)
	}
}

// TestAttestationRemembersTheLastRejectedChips: a record keeps the latest five
// rejected chips, so it can't grow without bound; older ones count as unknown.
func TestAttestationRemembersTheLastRejectedChips(t *testing.T) {
	srv, id, identity := newAttestFixture(t)
	chips := make([]*softChip, 8)
	for i := range chips {
		chips[i] = newSoftChip(t)
		attReport(t, srv, id, identity, chips[i])
		if i == 0 {
			continue
		}
		if code, _ := attSetAction(t, srv, id, "accept", attestChipHash(chips[i].pubB64())); code != http.StatusOK {
			t.Fatalf("accept chip %d: %d", i, code)
		}
		rec, err := srv.loadAttestRecord(id)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(rec.RejectedChips); n != min(i, 5) {
			t.Fatalf("%d chips remembered after %d accepts, want %d", n, i, min(i, 5))
		}
	}
	// 0 and 1 are forgotten, 2 to 6 remembered
	if s := attReport(t, srv, id, identity, chips[1]); s != attestStateChipChanged {
		t.Errorf("a forgotten chip = %q, want chip_changed", s)
	}
	if s := attReport(t, srv, id, identity, chips[2]); s != attestStateTwoComputers {
		t.Errorf("the oldest one remembered = %q, want two_computers", s)
	}
}

// TestAttestationCheckOnlyRead: the apps' frequent question whether a fresh
// proof is wanted (?check=1) writes nothing, so a proof under way still
// counts; a normal read replaces the open challenge (#1465).
func TestAttestationCheckOnlyRead(t *testing.T) {
	srv, id, identity := newAttestFixture(t)
	chip := newSoftChip(t)
	attReport(t, srv, id, identity, chip)
	stored := func() string {
		value, err := srv.db.GetConfig(attestPendingPrefix + id)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	check := func() map[string]any {
		req := httptest.NewRequest(http.MethodGet, "/api/peers/"+id+"/attestation/challenge?check=1", nil)
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		srv.handleGetAttestationChallenge(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("check: %d %s", rec.Code, rec.Body.String())
		}
		return out
	}

	if got := check(); len(got) != 2 || got["device_id"] != id || got["recheck"] != false || stored() != "" {
		t.Errorf("check without an open challenge = %v, stored %q", got, stored())
	}
	first, _ := attGetChallenge(t, srv, id)
	open := stored()
	if check(); stored() != open {
		t.Error("the check changed the open challenge")
	}
	if verified, _, stale := attAnswer(t, srv, id, identity, chip, first); !verified || stale {
		t.Errorf("the proof under way after a check: verified %v, stale %v", verified, stale)
	}

	replaced, _ := attGetChallenge(t, srv, id)
	current, _ := attGetChallenge(t, srv, id)
	if _, _, stale := attAnswer(t, srv, id, identity, chip, replaced); current == replaced || !stale {
		t.Error("a normal read must replace the open challenge")
	}

	if _, err := srv.updateAttestRecord(id, func(rec *attestRecord) { rec.Recheck = "2026-12-31T10:00:00Z" }); err != nil {
		t.Fatal(err)
	}
	if got := check(); got["recheck"] != true {
		t.Errorf("check after Check now = %v, want recheck", got)
	}
}
