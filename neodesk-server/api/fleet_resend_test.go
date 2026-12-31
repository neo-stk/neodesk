package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// resendDevice is PEERAAA1 with a key of its own and one resource it has in
// place.
type resendDevice struct {
	srv      *Server
	database db.Database
	public   ed25519.PublicKey
	private  ed25519.PrivateKey
}

const resendID, resendUUID = "PEERAAA1", "machine-a"

func newResendDevice(t *testing.T) *resendDevice {
	t.Helper()
	d := &resendDevice{}
	d.srv, d.database = fleetServer(t)
	d.public, d.private, _ = ed25519.GenerateKey(rand.Reader)
	if err := d.database.UpsertPeer(&db.Peer{ID: resendID, UUID: resendUUID, PK: d.public, Hostname: "host-a", OS: "Windows"}); err != nil {
		t.Fatal(err)
	}
	if err := d.srv.storeNdMgmtPublicKey(resendID, base64.StdEncoding.EncodeToString(d.public)); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *resendDevice) addResource(t *testing.T) {
	t.Helper()
	status, body := asConsole(t, d.srv, http.MethodPost, "/api/fleet/resources/org-a",
		`{"name":"Office DNS","type":"dns","address":"192.0.2.53","scope":"device","scope_value":"`+resendID+`"}`)
	if status != http.StatusCreated {
		t.Fatalf("create resource: %d %s", status, body)
	}
}

// sent are the lists that wait for the device after a heartbeat that looks
// at its resources.
func (d *resendDevice) sent(t *testing.T) []*db.TelemetryCommand {
	t.Helper()
	d.srv.fleet.syncMu.Lock()
	delete(d.srv.fleet.synced, resendID)
	d.srv.fleet.syncMu.Unlock()
	d.srv.fleetHeartbeat(resendID)
	return commandsNamed(t, d.database, resendID, fleetResourcesCommand)
}

// applies expects one list with the resource and answers it.
func (d *resendDevice) applies(t *testing.T, when string) {
	t.Helper()
	lists := d.sent(t)
	if len(lists) != 1 || !strings.Contains(lists[0].Args, "192.0.2.53") {
		t.Fatalf("%s: want the list with the resource, got %+v", when, lists)
	}
	deviceAnswers(t, d.srv, resendID, map[string]any{"id": lists[0].ID, "status": "ok", "result": map[string]any{"items": []any{}}})
	if again := d.sent(t); len(again) != 0 {
		t.Fatalf("%s: a list in place goes again: %+v", when, again)
	}
}

// registers sends the registration of an app that holds token, and returns
// the token it is given.
func (d *resendDevice) registers(t *testing.T, token string) string {
	t.Helper()
	const path = "/api/devices/register"
	body, _ := json.Marshal(map[string]any{"device_id": resendID, "uuid": resendUUID, "public_key": base64.StdEncoding.EncodeToString(d.public)})
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	applyHeaders(req, signedEnrollmentHeaders(t, d.private, http.MethodPost, path, resendID, d.public))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	d.srv.handleDeviceRegister(rec, req)
	var answer EnrollmentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || answer.Status != "approved" {
		t.Fatalf("register: %d %s", rec.Code, rec.Body)
	}
	return answer.DeviceToken
}

// A reinstall makes a new key for the same ID. Once it is approved, the
// computer gets its resources again.
func TestAReinstalledComputerGetsItsResourcesAgain(t *testing.T) {
	d := newResendDevice(t)
	d.addResource(t)
	d.applies(t, "first")
	key, _ := deviceKey(t)
	if err := d.srv.replaceDeviceKey(resendID, key); err != nil {
		t.Fatal(err)
	}
	d.applies(t, "after the reinstall")
}

// An app keeps the device token of one server. One that comes back from
// another server therefore has none for this one and is given a new one, and
// it took away what this server had set up when it left.
func TestAComputerBackFromAnotherServerGetsItsResourcesAgain(t *testing.T) {
	d := newResendDevice(t)
	token := d.registers(t, "")
	d.addResource(t)
	d.applies(t, "first")

	// The app that stayed shows its token, and nothing goes again
	if given := d.registers(t, token); given != "" {
		t.Fatal("an app with its token was given another one")
	}
	if lists := d.sent(t); len(lists) != 0 {
		t.Fatalf("a computer that never left got its list again: %+v", lists)
	}

	if d.registers(t, "") == "" {
		t.Fatal("no token for the computer that came back")
	}
	d.applies(t, "after the way back")
}

// The same with an invite: the console issues the token of a join.
func TestAComputerThatJoinsAgainGetsItsResourcesAgain(t *testing.T) {
	d := newResendDevice(t)
	d.addResource(t)
	d.applies(t, "first")
	key := joinKey{b64: base64.StdEncoding.EncodeToString(d.public), private: d.private}
	code := makeOnboardCode(t, d.srv, map[string]any{"kind": "join"}).Code
	if status, out := onboardCall(t, d.srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
		"code": code, "kind": "join",
		"device": map[string]any{"device_id": resendID, "uuid": resendUUID, "hostname": "host-a", "platform": "windows",
			"public_key": key.b64, "proof": proofOf(key, resendID, joinPath, "back", time.Now())},
	}); status != http.StatusOK || !out.Success {
		t.Fatalf("join: %d %+v", status, out)
	}
	d.applies(t, "after the join")
}

// Apps know a server by its key. With a new one they take away what the
// server set up under the old one, although its address and their tokens stay.
func TestANewServerKeySendsTheResourcesAgain(t *testing.T) {
	d := newResendDevice(t)
	now := time.Now()
	start := func() {
		t.Helper()
		pair, err := crypto.GenerateKeyPair()
		if err != nil {
			t.Fatal(err)
		}
		d.srv = New(config.DefaultConfig(), d.database, peer.NewMap(), nil, "test")
		d.srv.SetKeyPair(pair)
	}
	start()
	d.srv.fleetTick(now)
	d.addResource(t)
	d.applies(t, "first")
	d.srv.fleetTick(now.Add(3 * time.Hour))
	if lists := d.sent(t); len(lists) != 0 {
		t.Fatalf("sent again under the same key: %+v", lists)
	}

	start()
	now = now.Add(4 * time.Hour)
	d.srv.fleetTick(now)
	// The app may still have the old key: it seals to this server for up to
	// an hour, and takes the resources away when it gets the new one
	d.applies(t, "after the new key")
	d.srv.fleetTick(now.Add(30 * time.Minute))
	if lists := d.sent(t); len(lists) != 0 {
		t.Fatalf("sent again too early: %+v", lists)
	}
	d.srv.fleetTick(now.Add(2 * time.Hour))
	d.applies(t, "once every app has the new key")
	d.srv.fleetTick(now.Add(4 * time.Hour))
	if lists := d.sent(t); len(lists) != 0 {
		t.Fatalf("sent a third time: %+v", lists)
	}
}
