package api

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// enrollmentTokenFixture creates a server in the given enrollment mode with one
// active enrollment token, returning the plain token string.
func enrollmentTokenFixture(t *testing.T, mode string) (*Server, string) {
	t.Helper()
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })

	cfg := config.DefaultConfig()
	cfg.EnrollmentMode = mode
	srv := New(cfg, database, peer.NewMap(), nil, "test")

	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	tokenValue := base64.RawURLEncoding.EncodeToString(raw)
	token := &db.DeviceToken{
		Token:     tokenValue,
		TokenHash: hashToken(tokenValue),
		Name:      "test enrollment token",
		Status:    db.TokenStatusActive,
		MaxUses:   1,
	}
	if err := database.CreateDeviceToken(token); err != nil {
		t.Fatalf("CreateDeviceToken: %v", err)
	}
	return srv, tokenValue
}

func registerWithToken(t *testing.T, srv *Server, deviceID, token string) *httptest.ResponseRecorder {
	t.Helper()
	payload := map[string]any{
		"device_id":   deviceID,
		"uuid":        "machine-" + deviceID,
		"hostname":    "token-host",
		"platform":    "linux",
		"device_type": "neodesk-desktop",
	}
	if token != "" {
		payload["token"] = token
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/devices/register", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.handleDeviceRegister(rec, req)
	return rec
}

// A token in managed mode must admit the device immediately.
//
// Managed mode is the default operator-facing mode, and the approval-queue
// answer it used to give for every request meant a token-bearing unattended
// install waited for a human click forever — the exact scenario the token exists
// to remove.
func TestManagedEnrollmentAdmitsWithToken(t *testing.T) {
	srv, token := enrollmentTokenFixture(t, config.EnrollmentModeManaged)

	rec := registerWithToken(t, srv, "BD-MANAGED-TOKEN", token)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp EnrollmentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "approved" {
		t.Fatalf("status = %q, want approved", resp.Status)
	}
	if resp.DeviceToken == "" {
		t.Fatal("expected a device credential in the approved response")
	}
	// The device must really exist, not merely be reported as approved.
	peerRow, err := srv.db.GetPeer("BD-MANAGED-TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	if peerRow == nil {
		t.Fatal("approved device has no peer row")
	}
}

// No token in managed mode keeps the operator approval queue.
func TestManagedEnrollmentWithoutTokenStaysPending(t *testing.T) {
	srv, _ := enrollmentTokenFixture(t, config.EnrollmentModeManaged)

	rec := registerWithToken(t, srv, "BD-MANAGED-PENDING", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var resp EnrollmentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "pending" {
		t.Fatalf("status = %q, want pending", resp.Status)
	}
}

// A wrong token must be refused loudly, not queued as if it were fine.
func TestManagedEnrollmentRejectsInvalidToken(t *testing.T) {
	srv, _ := enrollmentTokenFixture(t, config.EnrollmentModeManaged)

	rec := registerWithToken(t, srv, "BD-MANAGED-BADTOKEN", "not-a-real-token")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	var resp EnrollmentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "rejected" {
		t.Fatalf("status = %q, want rejected", resp.Status)
	}
	if resp.Error != "enrollment_token_rejected" {
		t.Fatalf("error = %q, want enrollment_token_rejected", resp.Error)
	}
	if pending, _ := srv.db.GetConfig(pendingDevicePrefix + "BD-MANAGED-BADTOKEN"); pending != "" {
		t.Fatal("a device with an invalid token must not enter the pending queue")
	}
}

// A token already bound to one device must not admit a second machine.
func TestEnrollmentTokenCannotAdmitSecondDevice(t *testing.T) {
	srv, token := enrollmentTokenFixture(t, config.EnrollmentModeManaged)

	if rec := registerWithToken(t, srv, "BD-TOKEN-FIRST", token); rec.Code != http.StatusOK {
		t.Fatalf("first device status = %d: %s", rec.Code, rec.Body.String())
	}

	rec := registerWithToken(t, srv, "BD-TOKEN-SECOND", token)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("replayed token status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if second, _ := srv.db.GetPeer("BD-TOKEN-SECOND"); second != nil {
		t.Fatal("replayed token admitted a second device")
	}
}

// Locked mode must keep working after the shared helper was extracted.
func TestLockedEnrollmentAdmitsWithToken(t *testing.T) {
	srv, token := enrollmentTokenFixture(t, "locked")

	rec := registerWithToken(t, srv, "BD-LOCKED-TOKEN", token)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp EnrollmentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "approved" {
		t.Fatalf("status = %q, want approved", resp.Status)
	}
}

// Locked mode without a token stays a hard refusal.
func TestLockedEnrollmentWithoutTokenIsRefused(t *testing.T) {
	srv, _ := enrollmentTokenFixture(t, "locked")

	rec := registerWithToken(t, srv, "BD-LOCKED-NOTOKEN", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
}

// assertRequestClosedBy checks that the waiting request of device is gone
// and its approval history names actor.
func assertRequestClosedBy(t *testing.T, srv *Server, device, actor string) {
	t.Helper()
	if pending, _ := srv.db.GetConfig(pendingDevicePrefix + device); pending != "" {
		t.Errorf("%s still waits for approval after it was admitted: %s", device, pending)
	}
	raw, _ := srv.db.GetConfig(enrollmentDecisionPrefix + device)
	var decision enrollmentDecision
	if err := json.Unmarshal([]byte(raw), &decision); err != nil {
		t.Fatalf("approval history of %s: %q: %v", device, raw, err)
	}
	if decision.Status != "approved" || decision.Actor != actor || decision.IP != "198.51.100.7" {
		t.Errorf("approval history of %s: %+v, want approved by %s from the queued address", device, decision, actor)
	}
}

// queueLikeTheIDServer puts device into the approval queue as the ID server
// does when a new device checks in in Managed mode (recordPendingEnrollment)
// and then sends its key registration from the machine with this uuid
// (notePendingRegisterUUID); "" leaves the request without one.
func queueLikeTheIDServer(t *testing.T, srv *Server, device, machineUUID string) {
	t.Helper()
	entry := map[string]any{"device_id": device, "hostname": "", "platform": "", "version": "", "ip": "198.51.100.7", "created_at": "2026-11-28T09:00:00Z"}
	if machineUUID != "" {
		entry["register_uuid"] = rendezvousUUIDHex([]byte(machineUUID))
	}
	data, _ := json.Marshal(entry)
	if err := srv.db.SetConfig(pendingDevicePrefix+device, string(data)); err != nil {
		t.Fatal(err)
	}
}

// assertRequestLeftForAnAdmin checks that the waiting request of device is
// still there and nothing says it was approved.
func assertRequestLeftForAnAdmin(t *testing.T, srv *Server, device string) {
	t.Helper()
	if pending, _ := srv.db.GetConfig(pendingDevicePrefix + device); pending == "" {
		t.Errorf("the waiting request of %s was closed", device)
	}
	if decision, _ := srv.db.GetConfig(enrollmentDecisionPrefix + device); decision != "" {
		t.Errorf("approval history of %s: %s, want none", device, decision)
	}
}

// A device the ID server queued when it checked in, before its registration
// with an enrollment token arrived, leaves the queue once the token admits
// it: the ID server refuses sessions to a device whose request is still
// open, so it would be in the organization and still unreachable, and
// still listed under Join requests.
func TestManagedTokenAdmissionClosesTheQueuedRequest(t *testing.T) {
	srv, token := enrollmentTokenFixture(t, config.EnrollmentModeManaged)
	queueLikeTheIDServer(t, srv, "BD-QUEUED-TOKEN", "machine-BD-QUEUED-TOKEN")

	rec := registerWithToken(t, srv, "BD-QUEUED-TOKEN", token)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	assertRequestClosedBy(t, srv, "BD-QUEUED-TOKEN", "token:test enrollment token")
}

// assertRefusedAsIDTaken checks a registration answer refused because
// another computer waits under the id: 409, id_taken, a message the app
// shows, no device token, and no peer row.
func assertRefusedAsIDTaken(t *testing.T, srv *Server, device string, code int, resp EnrollmentResponse) {
	t.Helper()
	if code != http.StatusConflict || resp.Status != "rejected" || resp.Error != "id_taken" || resp.DeviceToken != "" ||
		!strings.Contains(resp.Message, "Waiting to join") {
		t.Errorf("registration under %s: %d %+v, want 409 id_taken", device, code, resp)
	}
	if p, _ := srv.db.GetPeer(device); p != nil {
		t.Errorf("%s was enrolled under the id of a computer that waits", device)
	}
}

// A one-computer token does not admit a registration under the id of
// another computer that waits in Join requests (A280): 409 id_taken, as
// deploy answers, the token stays unused, and the waiting request stays for
// an admin. A request that names no uuid or key can't tell whose it is: the
// computer gets in, and the request stays until the ID server takes its
// key.
func TestTokenRefusedUnderAnotherWaitingComputer(t *testing.T) {
	srv, token := enrollmentTokenFixture(t, config.EnrollmentModeManaged)
	queueLikeTheIDServer(t, srv, "BD-OTHER-MACHINE", "the-real-machine")
	rec := registerWithToken(t, srv, "BD-OTHER-MACHINE", token)
	var resp EnrollmentResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	assertRefusedAsIDTaken(t, srv, "BD-OTHER-MACHINE", rec.Code, resp)
	assertRequestLeftForAnAdmin(t, srv, "BD-OTHER-MACHINE")
	tok, err := srv.db.ValidateToken(hashToken(token))
	if err != nil || tok == nil || tok.UseCount != 0 || tok.PeerID != "" {
		t.Errorf("token after the refusal: %+v %v, want it unused and unbound", tok, err)
	}

	srv, token = enrollmentTokenFixture(t, config.EnrollmentModeLocked)
	queueLikeTheIDServer(t, srv, "BD-OTHER-LOCKED", "the-real-machine")
	rec = registerWithToken(t, srv, "BD-OTHER-LOCKED", token)
	resp = EnrollmentResponse{}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	assertRefusedAsIDTaken(t, srv, "BD-OTHER-LOCKED", rec.Code, resp)

	srv, token = enrollmentTokenFixture(t, config.EnrollmentModeManaged)
	queueLikeTheIDServer(t, srv, "BD-NO-UUID", "")
	if rec := registerWithToken(t, srv, "BD-NO-UUID", token); rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	assertRequestLeftForAnAdmin(t, srv, "BD-NO-UUID")
}

// A waiting request is this computer's when every uuid and the key it names
// are the registration's, another computer's when one of them is not, and
// can't tell without any.
func TestRequestQueuedFor(t *testing.T) {
	key := func(b byte) string { return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)) }
	queued := func(uuid, register, publicKey string) pendingDeployEntry {
		e := pendingDeployEntry{RegisterUUID: register}
		e.UUID, e.PublicKey = uuid, publicKey
		return e
	}
	this, other, unknown := queuedForThisComputer, queuedForAnotherComputer, queuedForUnknown
	for _, c := range []struct {
		name   string
		queued pendingDeployEntry
		req    EnrollmentRequest
		want   queuedFor
	}{
		{"key registration of this machine", queued("", rendezvousUUIDHex([]byte("m-1")), ""), EnrollmentRequest{UUID: "m-1"}, this},
		{"own request with its key", queued("m-1", "", key(1)), EnrollmentRequest{UUID: "m-1", PublicKey: key(1)}, this},
		{"own request without a key", queued("m-1", "", ""), EnrollmentRequest{UUID: "m-1", PublicKey: key(1)}, this},
		{"only its key", queued("", "", key(1)), EnrollmentRequest{UUID: "m-1", PublicKey: key(1)}, this},
		{"both uuids", queued("m-1", rendezvousUUIDHex([]byte("m-1")), ""), EnrollmentRequest{UUID: "m-1"}, this},
		{"key registration of another machine", queued("", rendezvousUUIDHex([]byte("m-2")), ""), EnrollmentRequest{UUID: "m-1"}, other},
		{"own request of another machine", queued("m-2", "", ""), EnrollmentRequest{UUID: "m-1"}, other},
		{"one of two uuids differs", queued("m-1", rendezvousUUIDHex([]byte("m-2")), ""), EnrollmentRequest{UUID: "m-1"}, other},
		{"another key", queued("m-1", "", key(1)), EnrollmentRequest{UUID: "m-1", PublicKey: key(2)}, other},
		{"no key sent", queued("m-1", "", key(1)), EnrollmentRequest{UUID: "m-1"}, other},
		{"registration without a uuid", queued("", rendezvousUUIDHex([]byte("m-1")), ""), EnrollmentRequest{}, other},
		{"request without a uuid or key", queued("", "", ""), EnrollmentRequest{UUID: "m-1"}, unknown},
	} {
		if got := requestQueuedFor(c.queued, &c.req); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// tokenStore runs between once, after a token was read, and fails the
// binding of a token with bindErr and the storing of a device with
// createErr.
type tokenStore struct {
	db.Database
	between            func()
	bindErr, createErr error
}

func (d *tokenStore) UpsertPeer(p *db.Peer) error {
	if d.createErr != nil {
		return d.createErr
	}
	return d.Database.UpsertPeer(p)
}

func (d *tokenStore) ValidateToken(hash string) (*db.DeviceToken, error) {
	tok, err := d.Database.ValidateToken(hash)
	if f := d.between; f != nil {
		d.between = nil
		f()
	}
	return tok, err
}

func (d *tokenStore) BindTokenToPeer(hash, peerID string) (bool, error) {
	if d.bindErr != nil {
		return false, d.bindErr
	}
	return d.Database.BindTokenToPeer(hash, peerID)
}

// TestNewTokenAdmitsOneDevice: of two devices that come with one new token
// at once, only the one the token is bound to joins by it, and a failed
// binding admits nobody and asks the device to come again.
func TestNewTokenAdmitsOneDevice(t *testing.T) {
	for _, mode := range []string{config.EnrollmentModeManaged, config.EnrollmentModeLocked, config.EnrollmentModeOpen} {
		srv, _ := enrollmentTokenFixture(t, mode)
		token := "new-token-for-one-device"
		if err := srv.db.CreateDeviceToken(&db.DeviceToken{Token: token, TokenHash: hashToken(token), Name: "one", Status: db.TokenStatusPending}); err != nil {
			t.Fatal(err)
		}
		store := &tokenStore{Database: srv.db, bindErr: errors.New("database is locked")}
		srv.db = store
		if rec := registerWithToken(t, srv, "FAILED01", token); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s, binding failed: %d %s, want 503 with Retry-After", mode, rec.Code, rec.Body)
		}
		store.bindErr = nil
		store.between = func() {
			if rec := registerWithToken(t, srv, "FIRST001", token); rec.Code != http.StatusOK {
				t.Errorf("%s, first device: %d %s, want 200", mode, rec.Code, rec.Body)
			}
		}
		// Open mode takes the second device without its token
		second := http.StatusForbidden
		if mode == config.EnrollmentModeOpen {
			second = http.StatusOK
		}
		if rec := registerWithToken(t, srv, "SECOND02", token); rec.Code != second {
			t.Errorf("%s, second device: %d %s, want %d", mode, rec.Code, rec.Body, second)
		}
		for id, want := range map[string]bool{"FAILED01": false, "FIRST001": true, "SECOND02": second == http.StatusOK} {
			if p, err := srv.db.GetPeer(id); err != nil || (p != nil) != want {
				t.Errorf("%s: device %s there: %v (%v), want %v", mode, id, p != nil, err, want)
			}
		}
		if tok, err := srv.db.GetDeviceTokenByHash(hashToken(token)); err != nil || tok.PeerID != "FIRST001" {
			t.Errorf("%s: the token names %+v (%v), want FIRST001", mode, tok, err)
		}
	}
}

// TestTokenWorksAfterADeviceCouldNotBeStored: a device that could not be
// stored is asked to come again, and the token for one device lets it in
// then.
func TestTokenWorksAfterADeviceCouldNotBeStored(t *testing.T) {
	for _, mode := range []string{config.EnrollmentModeManaged, config.EnrollmentModeLocked, config.EnrollmentModeOpen} {
		for _, kind := range []string{db.TokenKindDevice, db.TokenKindRollout} {
			srv, _ := enrollmentTokenFixture(t, mode)
			token := "new-token-of-kind-" + kind
			if err := srv.db.CreateDeviceToken(&db.DeviceToken{Token: token, TokenHash: hashToken(token), Name: "one", Status: db.TokenStatusPending, Kind: kind, MaxUses: 1}); err != nil {
				t.Fatal(err)
			}
			store := &tokenStore{Database: srv.db, createErr: errors.New("database is locked")}
			srv.db = store
			if rec := registerWithToken(t, srv, "AGAIN001", token); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
				t.Errorf("%s, %s token: %d %s, want 503 with Retry-After", mode, kind, rec.Code, rec.Body)
			}
			store.createErr = nil
			if rec := registerWithToken(t, srv, "AGAIN001", token); rec.Code != http.StatusOK {
				t.Errorf("%s, %s token, next try: %d %s, want 200", mode, kind, rec.Code, rec.Body)
			}
			if tok, err := srv.db.GetDeviceTokenByHash(hashToken(token)); err != nil || tok.UseCount != 1 {
				t.Errorf("%s, %s token: %+v (%v), want one use", mode, kind, tok, err)
			}
		}
	}
}
